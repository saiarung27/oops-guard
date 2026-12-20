package dbguard

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestDetect(t *testing.T) {
	risky := map[string]string{
		`psql -c "DROP TABLE users"`:                "postgres",
		`psql $DATABASE_URL -c 'truncate orders'`:   "postgres",
		`mysql -u root app -e "DELETE FROM users;"`: "mysql",
		`sqlite3 dev.db "drop table posts"`:         "sqlite",
		`sqlite3 dev.db "UPDATE users SET admin=1"`: "sqlite",
		`npx prisma migrate reset --force`:          "",
		`npx prisma db push --accept-data-loss`:     "",
		`bin/rails db:drop`:                         "",
		`rake db:reset`:                             "",
		`python manage.py flush --noinput`:          "",
		`php artisan migrate:fresh --seed`:          "",
		`dropdb myapp_dev`:                          "postgres",
		`supabase db reset`:                         "postgres",
		`docker compose down -v`:                    "",
		`redis-cli FLUSHALL`:                        "redis",
		`mongosh app --eval "db.dropDatabase()"`:    "mongo",
		`python -c "import sqlite3; sqlite3.connect('a.db').execute('DROP TABLE x')"`: "sqlite",
		`psql postgres://u:p@db.example.com/app -c "ALTER TABLE t DROP COLUMN c"`:     "postgres",
	}
	for cmd, engine := range risky {
		r := Detect(cmd)
		if r == nil {
			t.Errorf("not detected: %s", cmd)
			continue
		}
		if r.Engine != engine {
			t.Errorf("%s: engine %q want %q", cmd, r.Engine, engine)
		}
	}
	safe := []string{
		`git commit -m "drop table support from the parser"`,
		`psql -c "select * from users"`,
		`mysql app -e "DELETE FROM users WHERE id = 3"`,
		`sqlite3 dev.db "UPDATE users SET name='x' WHERE id=1"`,
		`npx prisma migrate dev`,
		`rails db:migrate`,
		`docker compose down`,
		`grep -r "DROP TABLE" migrations/`,
		`rm -rf node_modules`,
	}
	for _, cmd := range safe {
		if r := Detect(cmd); r != nil {
			t.Errorf("false positive (%s): %s", r.Reason, cmd)
		}
	}
}

func TestDetectReadsSQLFile(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "wipe.sql")
	os.WriteFile(f, []byte("BEGIN;\nDROP SCHEMA public CASCADE;\nCOMMIT;"), 0o644)
	if r := Detect("psql app -f " + f); r == nil || !strings.Contains(r.Reason, "wipe.sql") {
		t.Fatalf("got %+v", r)
	}
	os.WriteFile(f, []byte("select 1;"), 0o644)
	if r := Detect("psql app -f " + f); r != nil {
		t.Fatalf("false positive %+v", r)
	}
}

func TestResolve(t *testing.T) {
	root := t.TempDir()
	// Command URL wins.
	tg, err := Resolve(`psql "postgresql://me:secret@db:5433/shop" -c "drop table x"`, root, root, "postgres", nil)
	if err != nil || tg.Engine != "postgres" || !strings.Contains(tg.URL, "secret") || strings.Contains(tg.Name(), "secret") {
		t.Fatalf("url: %+v %v", tg, err)
	}
	// psql flags.
	tg, err = Resolve(`psql -h localhost -p 5432 -U bob shop -c "drop table x"`, root, root, "postgres", nil)
	if err != nil || tg.URL != "postgres://bob@localhost:5432/shop" {
		t.Fatalf("flags: %+v %v", tg, err)
	}
	// dropdb positional
	tg, err = Resolve(`dropdb -U bob shop_dev`, root, root, "postgres", nil)
	if err != nil || !strings.HasSuffix(tg.URL, "/shop_dev") {
		t.Fatalf("dropdb: %+v %v", tg, err)
	}
	// .env file, with .env.local overriding.
	os.WriteFile(filepath.Join(root, ".env"), []byte("DATABASE_URL=\"postgres://a@h/one\"\n"), 0o600)
	os.WriteFile(filepath.Join(root, ".env.local"), []byte("export DATABASE_URL=postgres://a@h/two # comment\n"), 0o600)
	tg, err = Resolve(`npx prisma migrate reset`, root, root, "", nil)
	if err != nil || tg.URL != "postgres://a@h/two" || tg.Source != "DATABASE_URL" {
		t.Fatalf(".env: %+v %v", tg, err)
	}
	// Process env beats files.
	tg, _ = Resolve(`npx prisma migrate reset`, root, root, "", []string{"DATABASE_URL=mysql://r:p@h:3307/three"})
	if tg.Engine != "mysql" || !strings.HasSuffix(tg.URL, "/three") {
		t.Fatalf("env: %+v", tg)
	}
	// Prisma sqlite, path relative to the schema file.
	root2 := t.TempDir()
	os.MkdirAll(filepath.Join(root2, "prisma"), 0o755)
	os.WriteFile(filepath.Join(root2, "prisma", "schema.prisma"), []byte("datasource db {\n  provider = \"sqlite\"\n  url      = \"file:./dev.db\"\n}\n"), 0o644)
	tg, err = Resolve(`npx prisma migrate reset`, root2, root2, "", nil)
	if err != nil || tg.Engine != "sqlite" || tg.Path != filepath.Join(root2, "prisma", "dev.db") {
		t.Fatalf("prisma: %+v %v", tg, err)
	}
	// Nothing to find.
	if _, err := Resolve(`npx prisma migrate reset`, t.TempDir(), t.TempDir(), "", nil); err == nil {
		t.Fatal("expected error")
	}
}

func TestMaskURL(t *testing.T) {
	if got := MaskURL("postgres://u:hunter2@h/db?password=x"); strings.Contains(got, "hunter2") || !strings.HasSuffix(got, "password=xxxxx") {
		t.Fatal(got)
	}
}

func makeSQLite(t *testing.T, path, sql string) {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 needed to create a SQLite file")
	}
	out, err := exec.Command(py, "-c", "import sqlite3,sys; c=sqlite3.connect(sys.argv[1]); c.executescript(sys.argv[2]); c.commit()", path, sql).CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
}

func querySQLite(t *testing.T, path, q string) string {
	out, err := exec.Command("python3", "-c", "import sqlite3,sys; c=sqlite3.connect(sys.argv[1]); print(c.execute(sys.argv[2]).fetchall())", path, q).CombinedOutput()
	if err != nil {
		return "ERR " + string(out)
	}
	return strings.TrimSpace(string(out))
}

func TestSQLiteDumpAndRestore(t *testing.T) {
	d := t.TempDir()
	db := filepath.Join(d, "app.db")
	makeSQLite(t, db, "create table users(id int, name text); insert into users values (1,'ada'),(2,'linus');")
	dumps := filepath.Join(d, "dumps")
	dp, err := TakeDump(dumps, &Target{Engine: "sqlite", Path: db}, "sqlite3 app.db 'drop table users'", "DROP statement")
	if err != nil {
		t.Fatal(err)
	}
	makeSQLite(t, db, "drop table users;")
	if q := querySQLite(t, db, "select count(*) from users"); !strings.HasPrefix(q, "ERR") {
		t.Fatalf("table should be gone: %s", q)
	}
	if err := RestoreDump(dumps, *dp, ""); err != nil {
		t.Fatal(err)
	}
	if q := querySQLite(t, db, "select count(*) from users"); q != "[(2,)]" {
		t.Fatalf("after restore: %s", q)
	}
	ds, _ := ListDumps(dumps)
	if len(ds) != 2 { // the dump + the pre-restore copy
		t.Fatalf("dumps: %d", len(ds))
	}
}

func TestMissingToolFailsClearly(t *testing.T) {
	old := lookPath
	lookPath = func(string) (string, error) { return "", os.ErrNotExist }
	defer func() { lookPath = old }()
	_, err := TakeDump(t.TempDir(), &Target{Engine: "postgres", URL: "postgres://x@127.0.0.1:1/db"}, "dropdb db", "dropdb")
	if err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("got %v", err)
	}
}

func TestUnreachablePostgresFails(t *testing.T) {
	if _, err := exec.LookPath("pg_dump"); err != nil {
		t.Skip("pg_dump not installed")
	}
	_, err := TakeDump(t.TempDir(), &Target{Engine: "postgres", URL: "postgres://x@127.0.0.1:1/nope?connect_timeout=2"}, "dropdb nope", "dropdb")
	if err == nil {
		t.Fatal("expected failure")
	}
}

// TestPostgresRoundTrip needs a real server: set OOPS_PG_TEST_URL to a
// superuser URL such as postgres://postgres@127.0.0.1:5432/postgres.
func TestPostgresRoundTrip(t *testing.T) {
	admin := os.Getenv("OOPS_PG_TEST_URL")
	if admin == "" {
		t.Skip("set OOPS_PG_TEST_URL to run")
	}
	psql := func(url, sql string) string {
		out, err := exec.Command("psql", url, "-v", "ON_ERROR_STOP=1", "-tAc", sql).CombinedOutput()
		if err != nil {
			return "ERR " + string(out)
		}
		return strings.TrimSpace(string(out))
	}
	psql(admin, "DROP DATABASE IF EXISTS oops_test")
	if out := psql(admin, "CREATE DATABASE oops_test"); strings.HasPrefix(out, "ERR") {
		t.Fatal(out)
	}
	dbURL := strings.TrimSuffix(admin, "/postgres") + "/oops_test"
	psql(dbURL, "create table users(id int primary key, name text); insert into users values (1,'ada'),(2,'grace')")

	cmd := `psql ` + dbURL + ` -c "DROP DATABASE oops_test"`
	risk := Detect(cmd)
	if risk == nil || risk.Engine != "postgres" {
		t.Fatalf("detect: %+v", risk)
	}
	tg, err := Resolve(cmd, ".", ".", risk.Engine, nil)
	if err != nil {
		t.Fatal(err)
	}
	dumps := t.TempDir()
	dp, err := TakeDump(dumps, tg, cmd, risk.Reason)
	if err != nil {
		t.Fatal(err)
	}
	// The disaster: the whole database is dropped.
	if out := psql(admin, "DROP DATABASE oops_test"); strings.HasPrefix(out, "ERR") {
		t.Fatal(out)
	}
	if err := RestoreDump(dumps, *dp, dbURL); err != nil {
		t.Fatal(err)
	}
	if got := psql(dbURL, "select string_agg(name, ',' order by id) from users"); got != "ada,grace" {
		t.Fatalf("after restore: %q", got)
	}
	psql(admin, "DROP DATABASE IF EXISTS oops_test")
}

func TestPruneDumps(t *testing.T) {
	dir := t.TempDir()
	for i := 1; i <= 5; i++ {
		d := Dump{ID: fmt.Sprintf("d%d", i), Seq: i, Created: time.Now().Add(-time.Duration(6-i) * 24 * time.Hour), File: filepath.Join(dir, fmt.Sprintf("d%d.sql", i)), Size: 10}
		os.WriteFile(d.File, []byte("x"), 0o600)
		b, _ := json.Marshal(d)
		os.WriteFile(filepath.Join(dir, d.ID+".json"), b, 0o600)
	}
	// Keep 3, and nothing older than 2.5 days: leaves d4 and d5.
	if _, err := PruneDumps(dir, 3, 60*time.Hour); err != nil {
		t.Fatal(err)
	}
	ds, _ := ListDumps(dir)
	if len(ds) != 2 || ds[0].Seq != 4 {
		t.Fatalf("%+v", ds)
	}
	if _, err := os.Stat(filepath.Join(dir, "d1.sql")); err == nil {
		t.Fatal("dump file not deleted")
	}
	// The newest is always kept.
	PruneDumps(dir, 0, time.Nanosecond)
	if ds, _ := ListDumps(dir); len(ds) != 1 || ds[0].Seq != 5 {
		t.Fatalf("%+v", ds)
	}
}

func TestOnlyHarmlessPgErrors(t *testing.T) {
	harmless := "pg_restore: error: could not execute query: ERROR:  unrecognized configuration parameter \"transaction_timeout\"\nCommand was: SET transaction_timeout = 0;\npg_restore: warning: errors ignored on restore: 1\n"
	if !onlyHarmlessPgErrors(harmless) {
		t.Fatal("version-skew SET errors should be ignored")
	}
	real := harmless + "pg_restore: error: could not execute query: ERROR:  relation \"users\" does not exist\n"
	if onlyHarmlessPgErrors(real) || onlyHarmlessPgErrors("") {
		t.Fatal("real errors must fail the restore")
	}
}

func TestResolveClientFlags(t *testing.T) {
	cases := map[string]string{
		`mysql -uroot -psecret -h127.0.0.1 -P3307 -e "DROP DATABASE shop"`:                                "mysql://root:secret@127.0.0.1:3307/shop",
		"mysql -u root -e \"DROP SCHEMA IF EXISTS `shop`\"":                                               "mysql://root@localhost/shop",
		`mysql -u root -e "USE shop; DELETE FROM orders"`:                                                 "mysql://root@localhost/shop",
		`mongosh shop --eval "db.dropDatabase()"`:                                                         "mongodb://localhost/shop",
		`mongosh --port 27018 shop --eval "db.users.drop()"`:                                              "mongodb://localhost:27018/shop",
		`mongosh 10.0.0.5:27019/shop --eval "db.dropDatabase()"`:                                          "mongodb://10.0.0.5:27019/shop",
		`mongosh --host db -u admin -p pw --authenticationDatabase admin shop --eval "db.dropDatabase()"`: "mongodb://admin:pw@db/shop?authSource=admin",
		`mongosh --eval "db.dropDatabase()"`:                                                              "mongodb://localhost/test",
	}
	for cmd, want := range cases {
		r := Detect(cmd)
		if r == nil {
			t.Errorf("Detect(%q) = nil", cmd)
			continue
		}
		tg, err := Resolve(cmd, t.TempDir(), t.TempDir(), r.Engine, nil)
		if err != nil || tg.URL != want {
			t.Errorf("Resolve(%q) = %+v, %v; want %s", cmd, tg, err, want)
		}
	}
}

func TestMaskURLUnparseable(t *testing.T) {
	for _, raw := range []string{"postgres://u:pa%ss@h/db", "mysql://root:a#b@127.0.0.1:3306/x", "postgres://u:p@ss@h/db"} {
		if m := MaskURL(raw); strings.Contains(m, "ss@") && strings.Contains(m, "pa%") || strings.Contains(m, "a#b") || strings.Contains(m, "p@ss") {
			t.Errorf("MaskURL(%q) = %q", raw, m)
		}
	}
}

// SQLite URLs in DATABASE_URL: SQLAlchemy/Django/Flask's sqlite:///app.db is
// relative (four slashes for an absolute path); file: URLs follow RFC 8089.
func TestResolveSQLiteURLs(t *testing.T) {
	root := t.TempDir()
	abs := filepath.Join(t.TempDir(), "abs.db")
	absSlash := filepath.ToSlash(abs)
	if !strings.HasPrefix(absSlash, "/") {
		absSlash = "/" + absSlash // file:///C:/x on Windows
	}
	cases := map[string]string{
		"sqlite:///app.db":          filepath.Join(root, "app.db"),
		"sqlite:///data/app.db?x=1": filepath.Join(root, "data", "app.db"),
		"sqlite3:///app.db":         filepath.Join(root, "app.db"),
		"file:./dev.db":             filepath.Join(root, "dev.db"),
		"file:" + "//" + absSlash:   abs,
	}
	if runtime.GOOS != "windows" {
		cases["sqlite:///"+abs] = abs // sqlite:////abs/path
	}
	for u, want := range cases {
		tg, err := Resolve("alembic upgrade head", root, root, "", []string{"DATABASE_URL=" + u})
		if err != nil || tg.Engine != "sqlite" || filepath.Clean(tg.Path) != filepath.Clean(want) {
			t.Errorf("%s: got %+v %v, want %s", u, tg, err, want)
		}
	}
}
