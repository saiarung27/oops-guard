package dbguard

import (
	"bufio"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/saiarung27/oops-guard/internal/classify"
)

// Target is a database oops can dump.
type Target struct {
	Engine string // postgres, mysql, sqlite, mongo
	URL    string // connection URL including credentials (never written to disk)
	Path   string // sqlite file
	Source string // where it was found, for messages
}

// Name returns a short human description without credentials.
func (t Target) Name() string {
	if t.Engine == "sqlite" {
		return t.Path
	}
	return MaskURL(t.URL)
}

// MaskURL removes the password from a connection URL.
func MaskURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		// Unparseable, often because the password has a raw % or #.
		// Mask everything between user: and the last @ anyway.
		return maskUserinfo(raw)
	}
	if u.User == nil {
		// Parsed, but a raw # or ? in the user name hid the userinfo.
		if i := strings.Index(raw, "://"); i >= 0 {
			rest := raw[i+3:]
			if at := strings.Index(rest, "@"); at >= 0 && !strings.Contains(rest[:at], "/") {
				if colon := strings.Index(rest[:at], ":"); colon >= 0 {
					return raw[:i+3] + rest[:colon+1] + "xxxxx" + rest[at:]
				}
			}
		}
		return raw
	}
	if _, ok := u.User.Password(); ok {
		u.User = url.UserPassword(u.User.Username(), "xxxxx")
	}
	q := u.Query()
	for k := range q {
		if strings.Contains(strings.ToLower(k), "pass") {
			q.Set(k, "xxxxx")
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// maskUserinfo hides the password in scheme://user:password@host...
// without parsing the URL, for URLs url.Parse rejects.
func maskUserinfo(raw string) string {
	i := strings.Index(raw, "://")
	if i < 0 {
		return raw
	}
	rest := raw[i+3:]
	at := strings.LastIndex(rest, "@")
	if at < 0 {
		return raw
	}
	colon := strings.Index(rest[:at], ":")
	if colon < 0 {
		return raw
	}
	return raw[:i+3] + rest[:colon+1] + "xxxxx" + rest[at:]
}

var urlRe = regexp.MustCompile(`(?i)\b(postgres(?:ql)?|mysql|mariadb|mongodb(?:\+srv)?)://[^\s'"]+`)

// Resolve works out which database cmd (run in cwd, inside project root)
// would touch. It looks at the command itself, then the environment, then
// the project's .env files and framework config. hint is the engine
// Detect guessed, or "".
func Resolve(cmd, cwd, root, hint string, env []string) (*Target, error) {
	envs := projectEnv(root, env)

	// 1. A URL written in the command.
	if m := urlRe.FindString(cmd); m != "" {
		t, err := fromURL(m, "the command")
		return relativeTo(t, cwd), err
	}
	words := words(cmd)
	// 2. Client flags.
	if t := fromPsql(words, envs); t != nil {
		return t, nil
	}
	if t := fromMysql(words, envs); t != nil {
		return t, nil
	}
	if t := fromSqlite(words, cwd); t != nil {
		return t, nil
	}
	if t := fromMongo(words); t != nil && (hint == "" || hint == "mongo") {
		return t, nil
	}
	// 3. Environment and .env files.
	for _, k := range []string{"DATABASE_URL", "POSTGRES_URL", "POSTGRES_PRISMA_URL", "POSTGRES_URL_NON_POOLING", "DIRECT_URL", "DB_URL", "MYSQL_URL", "SQLALCHEMY_DATABASE_URI", "MONGODB_URI", "MONGO_URL"} {
		if v := envs[k]; v != "" {
			t, err := fromURL(v, k)
			if err == nil && (hint == "" || hint == t.Engine) {
				return relativeTo(t, root), nil
			}
		}
	}
	// Laravel-style split settings.
	if envs["DB_CONNECTION"] != "" {
		if t := fromParts(envs["DB_CONNECTION"], envs["DB_HOST"], envs["DB_PORT"], envs["DB_USERNAME"], envs["DB_PASSWORD"], envs["DB_DATABASE"], root); t != nil {
			t.Source = ".env DB_* settings"
			return t, nil
		}
	}
	// 4. Framework config files.
	if t := fromPrisma(root, envs); t != nil {
		return t, nil
	}
	if t := fromRails(root); t != nil {
		return t, nil
	}
	for _, f := range []string{"db.sqlite3", "db.sqlite", "dev.db", "database.sqlite", "prisma/dev.db", "database/database.sqlite"} {
		p := filepath.Join(root, f)
		if isSQLite(p) {
			return &Target{Engine: "sqlite", Path: p, Source: f}, nil
		}
	}
	if hint == "postgres" {
		// psql/dropdb with no flags use the libpq defaults.
		if t := fromParts("pgsql", envs["PGHOST"], envs["PGPORT"], envs["PGUSER"], envs["PGPASSWORD"], envs["PGDATABASE"], root); t != nil && envs["PGDATABASE"] != "" {
			t.Source = "PG* environment variables"
			return t, nil
		}
	}
	return nil, fmt.Errorf("couldn't tell which database this command touches")
}

// relativeTo makes a relative SQLite path absolute against dir.
func relativeTo(t *Target, dir string) *Target {
	if t != nil && t.Engine == "sqlite" && t.Path != "" && !filepath.IsAbs(t.Path) && dir != "" {
		t.Path = filepath.Clean(filepath.Join(dir, t.Path))
	}
	return t
}

func words(cmd string) []string {
	var ws []string
	for _, s := range classify.Parse(cmd).Segments {
		ws = append(ws, s.Words...)
		ws = append(ws, ";")
	}
	return ws
}

func fromURL(raw, source string) (*Target, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("bad database URL in %s", source)
	}
	switch strings.ToLower(u.Scheme) {
	case "postgres", "postgresql":
		return &Target{Engine: "postgres", URL: raw, Source: source}, nil
	case "mysql", "mariadb":
		return &Target{Engine: "mysql", URL: raw, Source: source}, nil
	case "mongodb", "mongodb+srv":
		return &Target{Engine: "mongo", URL: raw, Source: source}, nil
	case "file", "sqlite", "sqlite3":
		p := raw[len(u.Scheme)+1:]
		if i := strings.IndexByte(p, '?'); i >= 0 {
			p = p[:i]
		}
		if strings.EqualFold(u.Scheme, "file") {
			// file:///abs/path (RFC 8089) or file:./dev.db (Prisma, relative).
			p = strings.TrimPrefix(p, "//")
			if len(p) > 3 && p[0] == '/' && p[2] == ':' { // file:///C:/x on Windows
				p = p[1:]
			}
		} else if strings.HasPrefix(p, "///") {
			// SQLAlchemy, Django, Flask: sqlite:///app.db is relative to the
			// working folder, sqlite:////abs/app.db is absolute.
			p = p[3:]
		} else {
			p = strings.TrimPrefix(p, "//")
		}
		return &Target{Engine: "sqlite", Path: p, Source: source}, nil
	}
	return nil, fmt.Errorf("unsupported database URL scheme %q in %s", u.Scheme, source)
}

func fromParts(engine, host, port, user, pass, db, root string) *Target {
	switch strings.ToLower(engine) {
	case "pgsql", "postgres", "postgresql":
		engine = "postgres"
	case "mysql", "mariadb":
		engine = "mysql"
	case "sqlite":
		p := db
		if p != "" && !filepath.IsAbs(p) {
			p = filepath.Join(root, p)
		}
		if p == "" {
			p = filepath.Join(root, "database", "database.sqlite")
		}
		return &Target{Engine: "sqlite", Path: p}
	default:
		return nil
	}
	if host == "" {
		host = "localhost"
	}
	u := url.URL{Scheme: engine, Host: host, Path: "/" + db}
	if port != "" {
		u.Host = host + ":" + port
	}
	if user != "" {
		if pass != "" {
			u.User = url.UserPassword(user, pass)
		} else {
			u.User = url.User(user)
		}
	}
	return &Target{Engine: engine, URL: u.String()}
}

// flagValue finds -x value, -xvalue or --long=value / --long value.
func flagValue(ws []string, short, long string) string {
	for i, w := range ws {
		switch {
		case short != "" && w == short && i+1 < len(ws):
			return ws[i+1]
		case short != "" && strings.HasPrefix(w, short) && len(w) > len(short) && !strings.HasPrefix(w, "--"):
			return w[len(short):]
		case long != "" && strings.HasPrefix(w, long+"="):
			return w[len(long)+1:]
		case long != "" && w == long && i+1 < len(ws):
			return ws[i+1]
		}
	}
	return ""
}

func segmentAfter(ws []string, names ...string) []string {
	for i, w := range ws {
		b := strings.ToLower(filepath.Base(w))
		for _, n := range names {
			if b == n || b == n+".exe" {
				rest := ws[i+1:]
				for j, x := range rest {
					if x == ";" {
						return rest[:j]
					}
				}
				return rest
			}
		}
	}
	return nil
}

// positional returns arguments that aren't flags or flag values.
func positional(args []string, withValue map[string]bool) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			if withValue[a] {
				i++
			}
			continue
		}
		out = append(out, a)
	}
	return out
}

func fromPsql(ws []string, envs map[string]string) *Target {
	args := segmentAfter(ws, "psql", "dropdb", "pg_dump")
	if args == nil {
		return nil
	}
	db := flagValue(args, "-d", "--dbname")
	if strings.Contains(db, "://") {
		t, _ := fromURL(db, "the command")
		return t
	}
	pos := positional(args, map[string]bool{"-d": true, "-h": true, "-p": true, "-U": true, "-c": true, "-f": true, "--host": true, "--port": true, "--username": true, "--command": true, "--file": true, "-v": true, "--set": true, "--maintenance-db": true})
	if db == "" && len(pos) > 0 {
		db = pos[0]
	}
	if db == "" {
		db = envs["PGDATABASE"]
	}
	if db == "" {
		return nil
	}
	host := first(flagValue(args, "-h", "--host"), envs["PGHOST"])
	port := first(flagValue(args, "-p", "--port"), envs["PGPORT"])
	user := first(flagValue(args, "-U", "--username"), envs["PGUSER"])
	t := fromParts("postgres", host, port, user, envs["PGPASSWORD"], db, "")
	t.Source = "psql/dropdb arguments"
	return t
}

var mysqlDBInSQL = regexp.MustCompile("(?i)\\b(?:drop\\s+(?:database|schema)\\s+(?:if\\s+exists\\s+)?|use\\s+)`?([A-Za-z0-9_$]+)`?")

// fromMongo reads mongosh/mongo flags: [db | host:port/db] --host --port
// -u -p --authenticationDatabase. A URL in the command is handled earlier.
func fromMongo(ws []string) *Target {
	args := segmentAfter(ws, "mongosh", "mongo")
	if args == nil {
		return nil
	}
	withValue := map[string]bool{"--host": true, "--port": true, "-u": true, "--username": true, "-p": true, "--password": true,
		"--authenticationDatabase": true, "--eval": true, "-f": true, "--file": true, "--authenticationMechanism": true, "--tlsCAFile": true}
	host, port, db := flagValue(args, "", "--host"), flagValue(args, "", "--port"), "test"
	for _, p := range positional(args, withValue) {
		if strings.HasSuffix(p, ".js") || p == "|" {
			continue
		}
		if i := strings.LastIndex(p, "/"); i >= 0 { // host[:port]/db
			hp := p[:i]
			db = p[i+1:]
			if h, pt, ok := strings.Cut(hp, ":"); ok {
				host, port = h, pt
			} else if hp != "" {
				host = hp
			}
		} else {
			db = p
		}
		break
	}
	if host == "" {
		host = "localhost"
	}
	u := url.URL{Scheme: "mongodb", Host: host, Path: "/" + db}
	if port != "" {
		u.Host = host + ":" + port
	}
	if user := flagValue(args, "-u", "--username"); user != "" {
		if pw := flagValue(args, "-p", "--password"); pw != "" && !strings.HasPrefix(pw, "-") {
			u.User = url.UserPassword(user, pw)
		} else {
			u.User = url.User(user)
		}
	}
	if a := flagValue(args, "", "--authenticationDatabase"); a != "" {
		u.RawQuery = "authSource=" + url.QueryEscape(a)
	}
	return &Target{Engine: "mongo", URL: u.String(), Source: "mongosh arguments"}
}

func fromMysql(ws []string, envs map[string]string) *Target {
	args := segmentAfter(ws, "mysql", "mariadb", "mysqladmin")
	if args == nil {
		return nil
	}
	db := flagValue(args, "-D", "--database")
	pos := positional(args, map[string]bool{"-h": true, "-P": true, "-u": true, "-e": true, "-D": true, "--host": true, "--port": true, "--user": true, "--execute": true, "--database": true})
	if db == "" {
		for i, p := range pos {
			if p == "drop" && i+1 < len(pos) { // mysqladmin drop db
				db = pos[i+1]
			}
		}
	}
	if db == "" && len(pos) > 0 && pos[0] != "drop" {
		db = pos[0]
	}
	if db == "" {
		// mysql -e "DROP DATABASE shop" or "USE shop; ..."
		if m := mysqlDBInSQL.FindStringSubmatch(flagValue(args, "-e", "--execute")); m != nil {
			db = m[1]
		}
	}
	pass := envs["MYSQL_PWD"]
	for _, a := range args {
		if strings.HasPrefix(a, "-p") && len(a) > 2 && !strings.HasPrefix(a, "--") {
			pass = a[2:]
		} else if strings.HasPrefix(a, "--password=") {
			pass = strings.TrimPrefix(a, "--password=")
		}
	}
	t := fromParts("mysql", flagValue(args, "-h", "--host"), flagValue(args, "-P", "--port"), first(flagValue(args, "-u", "--user"), envs["USER"]), pass, db, "")
	t.Source = "mysql arguments"
	if db == "" {
		return nil
	}
	return t
}

func fromSqlite(ws []string, cwd string) *Target {
	args := segmentAfter(ws, "sqlite3", "sqlite")
	if args == nil {
		return nil
	}
	ps := positional(args, map[string]bool{"-cmd": true, "-separator": true, "-newline": true})
	if len(ps) == 0 {
		return nil
	}
	p := ps[0] // the database file comes first; SQL follows
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	return &Target{Engine: "sqlite", Path: p, Source: "sqlite3 arguments"}
}

var prismaDS = regexp.MustCompile(`(?s)datasource\s+\w+\s*\{(.*?)\}`)
var prismaKV = regexp.MustCompile(`(?m)^\s*(provider|url)\s*=\s*(.+?)\s*$`)
var prismaEnv = regexp.MustCompile(`env\(\s*"([^"]+)"\s*\)`)

func fromPrisma(root string, envs map[string]string) *Target {
	for _, f := range []string{"prisma/schema.prisma", "schema.prisma", "prisma/schema/schema.prisma"} {
		b, err := os.ReadFile(filepath.Join(root, f))
		if err != nil {
			continue
		}
		m := prismaDS.FindSubmatch(b)
		if m == nil {
			continue
		}
		var provider, u string
		for _, kv := range prismaKV.FindAllSubmatch(m[1], -1) {
			v := strings.Trim(string(kv[2]), `"`)
			if string(kv[1]) == "provider" {
				provider = v
			} else if em := prismaEnv.FindStringSubmatch(string(kv[2])); em != nil {
				u = envs[em[1]]
			} else {
				u = v
			}
		}
		if u == "" {
			continue
		}
		if provider == "sqlite" {
			p := strings.TrimPrefix(u, "file:")
			if !filepath.IsAbs(p) {
				p = filepath.Join(root, filepath.Dir(f), p) // relative to the schema file
			}
			return &Target{Engine: "sqlite", Path: filepath.Clean(p), Source: f}
		}
		if t, err := fromURL(u, f); err == nil {
			return t
		}
	}
	return nil
}

func fromRails(root string) *Target {
	b, err := os.ReadFile(filepath.Join(root, "config", "database.yml"))
	if err != nil {
		return nil
	}
	// Minimal reading of the development block.
	lines := strings.Split(string(b), "\n")
	in := false
	vals := map[string]string{}
	for _, l := range lines {
		if strings.HasPrefix(l, "development:") {
			in = true
			continue
		}
		if in && len(l) > 0 && l[0] != ' ' && l[0] != '\t' {
			break
		}
		if in {
			kv := strings.SplitN(strings.TrimSpace(l), ":", 2)
			if len(kv) == 2 {
				vals[kv[0]] = strings.Trim(strings.TrimSpace(kv[1]), `"'`)
			}
		}
	}
	if strings.Contains(vals["adapter"], "sqlite") && vals["database"] != "" && !strings.Contains(vals["database"], "<%") {
		return &Target{Engine: "sqlite", Path: filepath.Join(root, vals["database"]), Source: "config/database.yml"}
	}
	if strings.Contains(vals["adapter"], "postg") && vals["database"] != "" && !strings.Contains(vals["database"], "<%") {
		t := fromParts("postgres", vals["host"], vals["port"], vals["username"], vals["password"], vals["database"], root)
		t.Source = "config/database.yml"
		return t
	}
	if strings.Contains(vals["adapter"], "mysql") && vals["database"] != "" && !strings.Contains(vals["database"], "<%") {
		t := fromParts("mysql", vals["host"], vals["port"], vals["username"], vals["password"], vals["database"], root)
		t.Source = "config/database.yml"
		return t
	}
	return nil
}

// projectEnv merges .env files (lowest precedence first) with the
// process environment (highest).
func projectEnv(root string, env []string) map[string]string {
	m := map[string]string{}
	for _, f := range []string{".env", ".env.development", ".env.local", ".env.development.local"} {
		for k, v := range readDotenv(filepath.Join(root, f)) {
			m[k] = v
		}
	}
	for _, kv := range env {
		if i := strings.IndexByte(kv, '='); i > 0 {
			m[kv[:i]] = kv[i+1:]
		}
	}
	return m
}

func readDotenv(path string) map[string]string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	m := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		l = strings.TrimPrefix(l, "export ")
		i := strings.IndexByte(l, '=')
		if i <= 0 {
			continue
		}
		k := strings.TrimSpace(l[:i])
		v := strings.TrimSpace(l[i+1:])
		if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
			v = v[1 : len(v)-1]
		} else if j := strings.Index(v, " #"); j >= 0 {
			v = strings.TrimSpace(v[:j])
		}
		m[k] = v
	}
	return m
}

func isSQLite(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	h := make([]byte, 16)
	n, _ := f.Read(h)
	return n == 16 && string(h) == "SQLite format 3\x00"
}

func first(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}
