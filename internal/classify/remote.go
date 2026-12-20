package classify

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"
)

// Kinds of effect that happen outside this machine.
const (
	KindPush    = "git-push" // git push: commits and tags land on a remote
	KindPublish = "publish"  // a package or image goes to a registry
	KindMigrate = "migrate"  // database migrations run against a database
)

// Effect is something a command does outside the project folder that a
// snapshot can't undo: a push, a publish, or a database migration.
type Effect struct {
	Kind    string // KindPush, KindPublish or KindMigrate
	Tool    string // the program: git, npm, cargo, docker, prisma, alembic...
	Command string // the simple command that has the effect, as words
	Via     string // the npm script or script file it runs inside, or ""
	What    string // what it does: "force-pushes to origin, rewriting its history"
	Why     string // why it can't be taken back ("" for migrations: that depends on the database)
	Down    bool   // a migration that rolls back rather than forward
}

// Remote lists the effects outside this machine that line would have.
// It reads the line the way Parse does (quotes, ;, &&, ||, pipes,
// newlines, here-documents) and looks through wrappers that run another
// command: env and sudo prefixes, sh -c / bash -c / cmd /c / pwsh
// -Command, npx, pnpm exec, uv run, bundle exec, python -m, npm run and
// the package.json script it names, and shell scripts inside root.
//
// It only reports commands it recognizes, and a dry run (git push
// --dry-run, npm publish --dry-run, alembic upgrade --sql...) is not an
// effect. Words that are only data (an echo, a commit message, quoted
// text) are never read as commands.
func Remote(line, cwd, root string) []Effect {
	r := &remoteScan{cwd: cwd, root: root, seen: map[string]bool{}, budget: 10000}
	r.line(line, "", 0)
	return r.out
}

type remoteScan struct {
	cwd, root string
	out       []Effect
	seen      map[string]bool // effects already reported, and scripts already read
	budget    int             // segments left to look at: bounds pathological input
	pkg       *packageJSON
	pkgRead   bool
}

const maxNesting = 8

func (r *remoteScan) line(line, via string, depth int) {
	if depth > maxNesting {
		return
	}
	for _, s := range Parse(line).Segments {
		r.segment(s, via, depth)
	}
	// $(...), `...` and <(...) run too, wherever they are in the line.
	for _, sub := range substitutions(line) {
		r.line(sub, via, depth+1)
	}
}

// substitutions returns the command lines inside $(...), `...`, <(...)
// and >(...) in line, outside single quotes (where they are only text).
// Nested ones are found when the returned lines are scanned in turn.
func substitutions(line string) []string {
	var out []string
	rs := []rune(line)
	inDouble := false
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == '\\' && !windowsPaths:
			i++
		case c == '\'' && !inDouble:
			for i++; i < len(rs) && rs[i] != '\''; i++ {
			}
		case c == '"':
			inDouble = !inDouble
		case c == '`':
			j := i + 1
			for j < len(rs) && rs[j] != '`' {
				if rs[j] == '\\' {
					j++
				}
				j++
			}
			out = append(out, string(rs[i+1:min(j, len(rs))]))
			i = j
		case (c == '$' || (c == '<' || c == '>') && !inDouble) && i+1 < len(rs) && rs[i+1] == '(':
			if c == '$' && i+2 < len(rs) && rs[i+2] == '(' {
				i += 2 // $(( arithmetic ))
				continue
			}
			depth, j := 1, i+2
			for ; j < len(rs) && depth > 0; j++ {
				switch rs[j] {
				case '(':
					depth++
				case ')':
					depth--
				case '\'':
					for j++; j < len(rs) && rs[j] != '\''; j++ {
					}
				case '\\':
					j++
				}
			}
			end := j - 1
			if depth > 0 {
				end = len(rs)
			}
			out = append(out, string(rs[i+2:max(end, i+2)]))
			i = j - 1
		}
	}
	return out
}

// packageManagerBin returns the command that "pnpm prisma ..." or "yarn
// prisma ..." runs: package managers other than npm run a project binary
// when the word isn't one of their own commands.
func packageManagerBin(name string, args []string) ([]string, bool) {
	if name != "pnpm" && name != "yarn" {
		return nil, false
	}
	a := args
	for len(a) > 0 && strings.HasPrefix(a[0], "-") {
		f := a[0]
		a = a[1:]
		if takesValue(f, []string{"-C", "--dir", "--cwd", "--filter", "-F"}) && len(a) > 0 {
			a = a[1:]
		}
	}
	if len(a) == 0 || packageManagerBuiltin(name, a[0]) {
		return nil, false
	}
	return a, true
}

func (r *remoteScan) segment(s Segment, via string, depth int) {
	if r.budget <= 0 {
		return
	}
	r.budget--
	ws := s.Command()
	if len(ws) == 0 {
		return
	}
	first, args := ws[0], ws[1:]
	name := base(first)

	// Commands that run other commands.
	switch {
	case isShell(name):
		r.shell(name, args, s.Heredocs, via, depth)
		return
	case name == "cmd":
		for i, a := range args {
			if la := strings.ToLower(a); la == "/c" || la == "/k" || la == "/r" {
				r.line(strings.Join(args[i+1:], " "), via, depth+1)
				return
			}
		}
		return
	case name == "powershell" || name == "pwsh":
		r.powershell(args, via, depth)
		return
	}
	if inner, ok := launcherInner(name, args); ok {
		if inner.line != "" {
			r.line(inner.line, via, depth+1)
		} else if len(inner.words) > 0 {
			r.segment(Segment{Words: inner.words, Heredocs: s.Heredocs}, via, depth+1)
		}
		return
	}
	if script, ok := r.packageScript(name, args); ok {
		for _, sc := range script {
			r.line(sc.body, sc.name, depth+1)
		}
		// A builtin like "npm publish" is handled below; a script isn't
		// also a builtin.
		return
	}
	if bin, ok := packageManagerBin(name, args); ok {
		r.segment(Segment{Words: bin, Heredocs: s.Heredocs}, via, depth+1)
		return
	}
	if r.scriptFile(first, via, depth) {
		return
	}

	e, ok := match(name, args)
	if !ok {
		return
	}
	e.Command = joinWords(ws)
	e.Via = via
	key := e.Kind + "\x00" + e.Command
	if r.seen[key] {
		return
	}
	r.seen[key] = true
	r.out = append(r.out, e)
}

// --- wrappers that run a command line ---------------------------------------

func isShell(name string) bool {
	return in(name, "sh", "bash", "zsh", "dash", "ksh", "mksh", "ash", "fish", "yash")
}

// shell handles sh -c 'line', bash script.sh and bash <<EOF ... EOF.
func (r *remoteScan) shell(name string, args, heredocs []string, via string, depth int) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if i+1 < len(args) {
				r.scriptFile(args[i+1], via, depth) // bash -- script.sh
				return
			}
			break
		}
		if a == "-" {
			break // reads the script from its input
		}
		if (strings.HasPrefix(a, "-") || strings.HasPrefix(a, "+")) && len(a) > 1 {
			if a == "-o" || a == "+o" || a == "-O" || a == "+O" || a == "--rcfile" || a == "--init-file" {
				i++ // option with a value
				continue
			}
			if strings.HasPrefix(a, "--") {
				if a == "--command" && i+1 < len(args) { // fish
					r.line(args[i+1], via, depth+1)
					return
				}
				continue
			}
			if strings.ContainsRune(a[1:], 'c') && a[0] == '-' {
				if i+1 < len(args) {
					r.line(args[i+1], via, depth+1)
				}
				return
			}
			continue
		}
		// The first word that isn't an option is a script file.
		r.scriptFile(a, via, depth)
		return
	}
	// No -c and no script: the shell reads its input.
	for _, h := range heredocs {
		r.line(h, via, depth+1)
	}
}

func (r *remoteScan) powershell(args []string, via string, depth int) {
	for i := 0; i < len(args); i++ {
		la := strings.ToLower(args[i])
		if !strings.HasPrefix(la, "-") && !strings.HasPrefix(la, "/") {
			// No -Command or -File: Windows PowerShell treats the rest
			// as a command, pwsh as a script file.
			if strings.HasSuffix(la, ".ps1") {
				r.scriptFile(args[i], via, depth)
			} else {
				r.line(strings.Join(args[i:], " "), via, depth+1)
			}
			return
		}
		opt := strings.TrimLeft(la, "-/")
		switch {
		case opt == "":
			continue
		case strings.HasPrefix("command", opt):
			r.line(strings.Join(args[i+1:], " "), via, depth+1)
			return
		case opt == "e" || opt == "ec" || strings.HasPrefix("encodedcommand", opt) && len(opt) >= 2:
			if i+1 < len(args) {
				if line, ok := decodePowerShell(args[i+1]); ok {
					r.line(line, via, depth+1)
				}
			}
			return
		case strings.HasPrefix("file", opt):
			if i+1 < len(args) {
				r.scriptFile(args[i+1], via, depth)
			}
			return
		case in(opt, "executionpolicy", "ep", "ex", "windowstyle", "w", "workingdirectory", "wd", "configurationname", "settingsfile", "inputformat", "outputformat", "if", "of", "psconsolefile", "version", "v"):
			i++ // takes a value
		}
	}
}

// decodePowerShell decodes -EncodedCommand: base64 of UTF-16LE text.
func decodePowerShell(s string) (string, bool) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b)%2 != 0 {
		return "", false
	}
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
	}
	return string(utf16.Decode(u)), true
}

type innerCommand struct {
	words []string // a command as words
	line  string   // or a whole command line (npx -c '...')
}

// launcherInner returns the command that a launcher (npx, uv run,
// bundle exec, python -m...) runs.
func launcherInner(name string, args []string) (innerCommand, bool) {
	// afterOptions drops leading options; valueFlags take a value.
	afterOptions := func(a []string, valueFlags ...string) []string {
		for len(a) > 0 && strings.HasPrefix(a[0], "-") && len(a[0]) > 1 {
			f := a[0]
			a = a[1:]
			if f == "--" {
				break
			}
			if takesValue(f, valueFlags) && len(a) > 0 {
				a = a[1:]
			}
		}
		return a
	}
	sub := func(n int) string {
		if len(args) > n {
			return strings.ToLower(args[n])
		}
		return ""
	}
	switch name {
	case "npx", "bunx", "pnpx":
		for i, a := range args {
			if (a == "-c" || a == "--call") && i+1 < len(args) {
				return innerCommand{line: args[i+1]}, true
			}
		}
		return innerCommand{words: afterOptions(args, "-p", "--package", "--registry", "--cache", "--userconfig", "-w", "--workspace")}, true
	case "npm":
		if in(sub(0), "exec", "x") {
			rest := args[1:]
			for i, a := range rest {
				if (a == "-c" || a == "--call") && i+1 < len(rest) {
					return innerCommand{line: rest[i+1]}, true
				}
			}
			return innerCommand{words: afterOptions(rest, "-p", "--package", "-w", "--workspace")}, true
		}
	case "pnpm":
		if in(sub(0), "exec", "dlx") {
			return innerCommand{words: afterOptions(args[1:], "-C", "--dir", "--filter", "-F", "--package")}, true
		}
	case "yarn":
		if in(sub(0), "exec", "dlx") {
			return innerCommand{words: afterOptions(args[1:], "-p", "--package")}, true
		}
	case "bun":
		if sub(0) == "x" {
			return innerCommand{words: afterOptions(args[1:])}, true
		}
	case "uvx":
		return innerCommand{words: afterOptions(args, "--from", "--with", "--python", "-p")}, true
	case "pipx":
		if sub(0) == "run" {
			return innerCommand{words: afterOptions(args[1:], "--spec", "--python")}, true
		}
	case "uv", "poetry", "pipenv", "pdm", "hatch", "rye":
		if sub(0) == "run" {
			return innerCommand{words: afterOptions(args[1:], "--with", "--python", "-p", "--env", "-e", "--package", "--directory", "--project")}, true
		}
	case "bundle", "bundler":
		if sub(0) == "exec" {
			return innerCommand{words: afterOptions(args[1:], "--gemfile")}, true
		}
	case "mise", "rtx", "asdf":
		if in(sub(0), "exec", "x") {
			rest := args[1:]
			for i, a := range rest {
				if a == "--" {
					return innerCommand{words: rest[i+1:]}, true
				}
			}
			if name == "asdf" {
				return innerCommand{words: rest}, true
			}
			return innerCommand{}, true // mise exec tool@ver: needs "--" to run something
		}
	case "direnv":
		if sub(0) == "exec" && len(args) > 2 {
			return innerCommand{words: args[2:]}, true
		}
	case "dotenv", "dotenvx", "op", "doppler", "infisical", "with-dotenv", "env-cmd":
		// dotenv -e .env -- cmd, op run -- cmd, doppler run -- cmd...
		for i, a := range args {
			if a == "--" {
				return innerCommand{words: args[i+1:]}, true
			}
		}
		if name == "dotenv" || name == "env-cmd" {
			return innerCommand{words: afterOptions(args, "-e", "-f", "-c", "-v", "--file", "--environments")}, true
		}
	case "python", "python3", "py", "pypy3":
		for i := 0; i < len(args); i++ {
			a := args[i]
			switch {
			case a == "-m" && i+1 < len(args):
				mod := args[i+1]
				if mod == "django" {
					mod = "django-admin"
				}
				return innerCommand{words: append([]string{mod}, args[i+2:]...)}, true
			case a == "-c" || a == "-":
				return innerCommand{}, false // inline code or stdin: not a command line
			case a == "-W" || a == "-X":
				i++
			case strings.HasPrefix(a, "-"):
			default:
				if base(a) == "manage.py" {
					return innerCommand{words: args[i:]}, true
				}
				return innerCommand{}, false
			}
		}
	case "php":
		if len(args) > 0 && base(args[0]) == "artisan" {
			return innerCommand{words: args}, true
		}
	case "ruby":
		if len(args) > 0 && in(base(args[0]), "rails", "rake") {
			return innerCommand{words: args}, true
		}
	case "node", "deno", "tsx", "ts-node":
		// node node_modules/.bin/prisma migrate deploy
		if len(args) > 0 && strings.Contains(filepath.ToSlash(args[0]), "node_modules/") {
			return innerCommand{words: args}, true
		}
	}
	return innerCommand{}, false
}

// --- package.json scripts ---------------------------------------------------

type packageJSON struct {
	Scripts map[string]string `json:"scripts"`
}

type namedScript struct{ name, body string }

// packageScript resolves "npm run release", "yarn release", "pnpm
// release", "bun run release" and "npm test" to the package.json script
// (with its pre and post scripts) they run.
func (r *remoteScan) packageScript(name string, args []string) ([]namedScript, bool) {
	if !in(name, "npm", "pnpm", "yarn", "bun") || len(args) == 0 {
		return nil, false
	}
	a := args
	// Global options before the script name: --silent, -w pkg, --prefix dir.
	for len(a) > 0 && strings.HasPrefix(a[0], "-") {
		f := a[0]
		a = a[1:]
		if takesValue(f, []string{"-w", "--workspace", "--prefix", "-C", "--dir", "--cwd", "--filter", "-F"}) && len(a) > 0 {
			a = a[1:]
		}
	}
	if len(a) == 0 {
		return nil, false
	}
	script := ""
	switch {
	case in(a[0], "run", "run-script", "rum", "urn"):
		rest := a[1:]
		for len(rest) > 0 && strings.HasPrefix(rest[0], "-") {
			f := rest[0]
			rest = rest[1:]
			if takesValue(f, []string{"-w", "--workspace", "--filter", "-F"}) && len(rest) > 0 {
				rest = rest[1:]
			}
		}
		if len(rest) == 0 {
			return nil, false
		}
		script = rest[0]
	case name == "npm" && in(a[0], "test", "t", "tst", "start", "stop", "restart"):
		script = map[string]string{"t": "test", "tst": "test"}[a[0]]
		if script == "" {
			script = a[0]
		}
	case name != "npm" && !packageManagerBuiltin(name, a[0]):
		script = a[0] // yarn release, pnpm release, bun release
	default:
		return nil, false
	}
	pkg := r.packageJSON()
	if pkg == nil || pkg.Scripts[script] == "" {
		return nil, false
	}
	var out []namedScript
	for _, n := range []string{"pre" + script, script, "post" + script} {
		if b := pkg.Scripts[n]; b != "" && !r.seen["script\x00"+n] {
			r.seen["script\x00"+n] = true
			out = append(out, namedScript{name: "the " + n + " script in package.json", body: b})
		}
	}
	return out, true
}

func packageManagerBuiltin(pm, word string) bool {
	return in(word, "add", "audit", "bin", "cache", "config", "create", "dedupe", "dlx", "exec", "global",
		"help", "import", "info", "init", "install", "i", "link", "list", "ls", "login", "logout", "npm",
		"outdated", "pack", "patch", "publish", "rebuild", "remove", "rm", "run", "set", "store", "test",
		"unlink", "unpublish", "up", "update", "upgrade", "version", "versions", "why", "workspace",
		"workspaces", "x", "build", "pm")
}

// packageJSON finds the package.json npm would use: the nearest one at or
// above the working folder, without leaving the project.
func (r *remoteScan) packageJSON() *packageJSON {
	if r.pkgRead {
		return r.pkg
	}
	r.pkgRead = true
	dir := r.cwd
	for dir != "" {
		b, err := os.ReadFile(filepath.Join(dir, "package.json"))
		if err == nil && len(b) < 4<<20 {
			var p packageJSON
			if json.Unmarshal(b, &p) == nil {
				r.pkg = &p
			}
			return r.pkg
		}
		if r.root == "" || filepath.Clean(dir) == filepath.Clean(r.root) {
			return nil
		}
		parent := filepath.Dir(dir)
		if parent == dir || !inside(r.root, parent) {
			return nil
		}
		dir = parent
	}
	return nil
}

// scriptFile reads a shell script the command runs (./release.sh, bash
// deploy.sh) and scans it, when it's a small text file inside the
// project. It reports whether word named such a script.
func (r *remoteScan) scriptFile(word, via string, depth int) bool {
	lw := strings.ToLower(word)
	isScript := strings.HasSuffix(lw, ".sh") || strings.HasSuffix(lw, ".bash") || strings.HasSuffix(lw, ".zsh") || strings.HasSuffix(lw, ".ps1")
	if !isScript && !strings.ContainsAny(word, `/\`) {
		return false
	}
	if r.root == "" || r.cwd == "" || depth > maxNesting {
		return false
	}
	p := word
	if !filepath.IsAbs(p) {
		p = filepath.Join(r.cwd, p)
	}
	p = filepath.Clean(p)
	if !inside(r.root, p) || r.seen["file\x00"+p] {
		return false
	}
	fi, err := os.Stat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > 1<<20 {
		return false
	}
	b, err := os.ReadFile(p)
	if err != nil || strings.ContainsRune(string(b), 0) {
		return false
	}
	text := string(b)
	if !isScript {
		// An executable without a shell extension: only follow shell scripts.
		nl := strings.IndexByte(text, '\n')
		if nl < 0 {
			nl = len(text)
		}
		shebang := text[:nl]
		if !strings.HasPrefix(shebang, "#!") || !strings.Contains(shebang, "sh") { // sh, bash, zsh, fish, pwsh
			return false
		}
	}
	r.seen["file\x00"+p] = true
	rel, err := filepath.Rel(r.root, p)
	if err != nil {
		rel = filepath.Base(p)
	}
	r.line(text, filepath.ToSlash(rel), depth+1)
	return true
}

// --- recognizing the commands ---------------------------------------------

// match recognizes a push, publish or migration.
func match(name string, args []string) (Effect, bool) {
	if name == "git" {
		return gitPush(args)
	}
	if e, ok := matchPublish(name, args); ok {
		return e, true
	}
	return matchMigration(name, args)
}

func gitPush(args []string) (Effect, bool) {
	// Global options: -C dir, -c k=v, --git-dir=x, --no-pager...
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		if in(args[0], "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--exec-path", "--config-env") && len(args) > 1 {
			args = args[2:]
			continue
		}
		args = args[1:]
	}
	if len(args) == 0 {
		return Effect{}, false
	}
	switch {
	case args[0] == "push":
		args = args[1:]
	case args[0] == "subtree" && len(args) > 1 && args[1] == "push":
		args = args[2:]
	default:
		return Effect{}, false
	}
	var force, del, tags bool
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		case a == "--dry-run" || a == "--help" || a == "-h":
			return Effect{}, false
		case a == "--force" || strings.HasPrefix(a, "--force-with-lease") || a == "--force-if-includes":
			force = true
		case a == "--mirror":
			force, del = true, true
		case a == "--delete" || a == "--prune":
			del = true
		case a == "--tags" || a == "--follow-tags":
			tags = true
		case in(a, "--repo", "-o", "--push-option", "--receive-pack", "--exec", "--signed") && !strings.Contains(a, "="):
			if a != "--signed" {
				i++
			}
		case strings.HasPrefix(a, "--"):
		case strings.HasPrefix(a, "-") && len(a) > 1:
			// A cluster of short options: -fu, -nv. -o takes a value.
			for _, c := range a[1:] {
				switch c {
				case 'n':
					return Effect{}, false // dry run
				case 'f':
					force = true
				case 'd':
					del = true
				case 'o':
					i++
				}
			}
		default:
			pos = append(pos, a)
		}
	}
	remote := "the branch's remote"
	if len(pos) > 0 {
		remote = pos[0]
		for _, ref := range pos[1:] {
			if strings.HasPrefix(ref, "+") {
				force = true
			}
			if strings.HasPrefix(ref, ":") {
				del = true
			}
		}
	}
	e := Effect{Kind: KindPush, Tool: "git"}
	switch {
	case force:
		e.What = "force-pushes to " + remote + ", replacing its history"
		e.Why = "Commits it overwrites on the remote may be lost for good, and anyone who already pulled them is affected."
	case del:
		e.What = "deletes branches or tags on " + remote
		e.Why = "What it deletes on the remote can't be brought back from here, and others may be using it."
	default:
		e.What = "pushes commits to " + remote
		if tags {
			e.What = "pushes commits and tags to " + remote
		}
		e.Why = "Once it's there, others can pull it and CI or deploys can run on it; taking it back means another push."
	}
	return e, true
}

// positionals returns the words of args that aren't options. A word right
// after a bare option (--registry URL) is taken as that option's value
// only before the first real positional is found, which is how most CLIs
// with global options before the subcommand behave.
func positionals(args []string) []string {
	var out []string
	afterBareFlag := false
	for _, a := range args {
		if a == "--" {
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			afterBareFlag = !strings.Contains(a, "=")
			continue
		}
		if afterBareFlag && len(out) == 0 {
			afterBareFlag = false
			out = append(out, "\x00"+a) // maybe a value: kept, marked
			continue
		}
		afterBareFlag = false
		out = append(out, a)
	}
	return out
}

// subcommand reports whether args start with the subcommand words sub
// (case-insensitive), allowing for global options with values before it.
func subcommand(args []string, sub ...string) bool {
	pos := positionals(args)
	try := func(p []string) bool {
		if len(p) < len(sub) {
			return false
		}
		for i, s := range sub {
			if !strings.EqualFold(strings.TrimPrefix(p[i], "\x00"), s) {
				return false
			}
		}
		return true
	}
	if try(pos) {
		return true
	}
	if len(pos) > 0 && strings.HasPrefix(pos[0], "\x00") {
		return try(pos[1:]) // the first word was an option's value
	}
	return false
}

// hasFlag reports whether args contain one of flags (as --x, --x=true or
// in a cluster of short options for one-letter flags).
func hasFlag(args []string, flags ...string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		for _, f := range flags {
			if a == f {
				return true
			}
			if strings.HasPrefix(f, "--") && strings.HasPrefix(a, f+"=") {
				if v := strings.ToLower(a[len(f)+1:]); v != "false" && v != "0" && v != "no" {
					return true
				}
			}
		}
	}
	return false
}

func anyPositional(args []string, words ...string) bool {
	for _, p := range positionals(args) {
		if in(strings.ToLower(strings.TrimPrefix(p, "\x00")), words...) {
			return true
		}
	}
	return false
}

const registryWhy = "People and mirrors can fetch it the moment it's up, and most registries never let that version number be used again, even after it's removed."

type publishRule struct {
	names []string
	sub   []string
	dry   []string // options that make it a dry run
	where string
	what  string // overrides "publishes a package to WHERE"
	why   string // overrides registryWhy
}

var publishRules = []publishRule{
	{names: []string{"npm"}, sub: []string{"publish"}, dry: []string{"--dry-run"}, where: "the npm registry"},
	{names: []string{"npm"}, sub: []string{"unpublish"}, dry: []string{"--dry-run"}, where: "the npm registry",
		what: "removes a published version from the npm registry", why: "Projects that depend on it break, and npm never lets that version number be published again."},
	{names: []string{"pnpm"}, sub: []string{"publish"}, dry: []string{"--dry-run"}, where: "the npm registry"},
	{names: []string{"yarn"}, sub: []string{"publish"}, dry: []string{"--dry-run"}, where: "the npm registry"},
	{names: []string{"yarn"}, sub: []string{"npm", "publish"}, dry: []string{"--dry-run"}, where: "the npm registry"},
	{names: []string{"bun"}, sub: []string{"publish"}, dry: []string{"--dry-run"}, where: "the npm registry"},
	{names: []string{"lerna"}, sub: []string{"publish"}, where: "the npm registry", what: "publishes packages to the npm registry and pushes release tags"},
	{names: []string{"changeset", "changesets"}, sub: []string{"publish"}, where: "the npm registry", what: "publishes packages to the npm registry"},
	{names: []string{"nx"}, sub: []string{"release"}, dry: []string{"--dry-run", "-d", "--skip-publish"}, where: "the package registry", what: "releases and publishes packages"},
	{names: []string{"semantic-release"}, dry: []string{"--dry-run", "-d"}, where: "the package registry", what: "publishes a release (package, git tag and release notes)"},
	{names: []string{"cargo"}, sub: []string{"publish"}, dry: []string{"--dry-run"}, where: "crates.io"},
	{names: []string{"cargo"}, sub: []string{"yank"}, where: "crates.io", what: "yanks a published version on crates.io", why: "Projects that depend on that version can no longer add it, and other people's builds may break."},
	{names: []string{"twine"}, sub: []string{"upload"}, where: "PyPI"},
	{names: []string{"uv"}, sub: []string{"publish"}, dry: []string{"--dry-run"}, where: "PyPI"},
	{names: []string{"poetry"}, sub: []string{"publish"}, dry: []string{"--dry-run"}, where: "PyPI"},
	{names: []string{"flit"}, sub: []string{"publish"}, where: "PyPI"},
	{names: []string{"hatch"}, sub: []string{"publish"}, where: "PyPI"},
	{names: []string{"pdm"}, sub: []string{"publish"}, dry: []string{"--dry-run"}, where: "PyPI"},
	{names: []string{"gem"}, sub: []string{"push"}, where: "RubyGems"},
	{names: []string{"gem"}, sub: []string{"yank"}, where: "RubyGems", what: "yanks a published gem version on RubyGems", why: "Projects that depend on that version break, and RubyGems won't take that version number again."},
	{names: []string{"rake"}, sub: []string{"release"}, where: "RubyGems", what: "publishes the gem to RubyGems and pushes a release tag"},
	{names: []string{"docker", "podman", "nerdctl", "buildah"}, sub: []string{"push"}, where: "the container registry", what: "pushes an image to the container registry",
		why: "Everyone who pulls that tag gets the new image, and the image the tag pointed to before may be gone from it for good."},
	{names: []string{"docker", "podman", "nerdctl"}, sub: []string{"image", "push"}, where: "the container registry", what: "pushes an image to the container registry",
		why: "Everyone who pulls that tag gets the new image, and the image the tag pointed to before may be gone from it for good."},
	{names: []string{"docker", "podman"}, sub: []string{"manifest", "push"}, where: "the container registry", what: "pushes an image manifest to the container registry",
		why: "Everyone who pulls that tag gets the new image, and the image the tag pointed to before may be gone from it for good."},
	{names: []string{"docker", "podman"}, sub: []string{"compose", "push"}, where: "the container registry", what: "pushes the compose project's images to the container registry",
		why: "Everyone who pulls those tags gets the new images, and the images they pointed to before may be gone from them for good."},
	{names: []string{"docker-compose", "podman-compose"}, sub: []string{"push"}, where: "the container registry", what: "pushes the compose project's images to the container registry",
		why: "Everyone who pulls those tags gets the new images, and the images they pointed to before may be gone from them for good."},
	{names: []string{"helm"}, sub: []string{"push"}, where: "the chart repository", what: "pushes a Helm chart to the chart repository"},
	{names: []string{"oras", "crane"}, sub: []string{"push"}, where: "the OCI registry", what: "pushes an artifact to the OCI registry"},
	{names: []string{"dotnet"}, sub: []string{"nuget", "push"}, where: "NuGet"},
	{names: []string{"nuget"}, sub: []string{"push"}, where: "NuGet"},
	{names: []string{"dart", "flutter"}, sub: []string{"pub", "publish"}, dry: []string{"--dry-run", "-n"}, where: "pub.dev"},
	{names: []string{"pub"}, sub: []string{"publish"}, dry: []string{"--dry-run", "-n"}, where: "pub.dev"},
	{names: []string{"mix"}, sub: []string{"hex.publish"}, dry: []string{"--dry-run"}, where: "Hex"},
	{names: []string{"deno", "jsr"}, sub: []string{"publish"}, dry: []string{"--dry-run"}, where: "JSR"},
	{names: []string{"vsce"}, sub: []string{"publish"}, where: "the VS Code Marketplace", what: "publishes an extension to the VS Code Marketplace"},
	{names: []string{"vsce"}, sub: []string{"unpublish"}, where: "the VS Code Marketplace", what: "removes an extension from the VS Code Marketplace", why: "Everyone who installed it loses updates, and its statistics and reviews are gone."},
	{names: []string{"ovsx"}, sub: []string{"publish"}, where: "Open VSX", what: "publishes an extension to Open VSX"},
	{names: []string{"pod"}, sub: []string{"trunk", "push"}, where: "CocoaPods trunk"},
}

func matchPublish(name string, args []string) (Effect, bool) {
	for _, ru := range publishRules {
		if !in(name, ru.names...) {
			continue
		}
		if len(ru.sub) > 0 && !subcommand(args, ru.sub...) {
			continue
		}
		if hasFlag(args, ru.dry...) || hasFlag(args, "--help", "-h") {
			return Effect{}, false
		}
		e := Effect{Kind: KindPublish, Tool: name, What: ru.what, Why: ru.why}
		if e.What == "" {
			e.What = "publishes a package to " + ru.where
		}
		if e.Why == "" {
			e.Why = registryWhy
		}
		return e, true
	}
	switch name {
	case "docker", "podman", "nerdctl":
		// docker buildx build --push, docker build --output type=registry, docker buildx bake --push.
		a := args
		if subcommand(a, "buildx") {
			a = a[1:]
		}
		if !subcommand(a, "build") && !subcommand(a, "bake") {
			return Effect{}, false
		}
		push := hasFlag(a, "--push")
		for i, x := range a {
			v := ""
			switch {
			case (x == "--output" || x == "-o") && i+1 < len(a):
				v = a[i+1]
			case strings.HasPrefix(x, "--output="):
				v = x[len("--output="):]
			}
			if strings.Contains(v, "type=registry") || strings.Contains(v, "push=true") {
				push = true
			}
		}
		if push && !hasFlag(a, "--help") {
			return Effect{Kind: KindPublish, Tool: name, What: "builds an image and pushes it to the container registry",
				Why: "Everyone who pulls that tag gets the new image, and the image the tag pointed to before may be gone from it for good."}, true
		}
	case "mvn", "mvnw", "mvnd":
		for _, p := range positionals(args) {
			p = strings.TrimPrefix(p, "\x00")
			if p == "deploy" || strings.HasPrefix(p, "deploy:") || p == "release:perform" {
				return Effect{Kind: KindPublish, Tool: "maven", What: "deploys artifacts to the Maven repository", Why: registryWhy}, true
			}
		}
	case "gradle", "gradlew":
		if hasFlag(args, "--dry-run", "-m") {
			return Effect{}, false
		}
		for _, p := range positionals(args) {
			task := strings.ToLower(strings.TrimPrefix(p, "\x00"))
			if i := strings.LastIndexByte(task, ':'); i >= 0 {
				task = task[i+1:]
			}
			if strings.HasPrefix(task, "publish") && !strings.Contains(task, "mavenlocal") && !strings.Contains(task, "local") {
				return Effect{Kind: KindPublish, Tool: "gradle", What: "publishes artifacts to the package repository", Why: registryWhy}, true
			}
		}
	}
	return Effect{}, false
}

type migrationRule struct {
	names []string
	sub   []string // subcommand words, in order, at the start
	any   []string // or: any of these words anywhere among the positionals
	down  []string // words (in sub or any) that mean it rolls back
	dry   []string
}

var migrationRules = []migrationRule{
	{names: []string{"prisma"}, sub: []string{"migrate", "deploy"}},
	{names: []string{"prisma"}, sub: []string{"migrate", "dev"}, dry: []string{"--create-only"}},
	{names: []string{"prisma"}, sub: []string{"migrate", "resolve"}},
	{names: []string{"prisma"}, sub: []string{"db", "push"}},
	{names: []string{"manage.py", "django-admin"}, sub: []string{"migrate"}, dry: []string{"--plan", "--check"}},
	{names: []string{"artisan"}, any: []string{"migrate", "migrate:rollback", "migrate:refresh", "migrate:reset", "migrate:fresh"}, down: []string{"migrate:rollback", "migrate:reset"}, dry: []string{"--pretend"}},
	{names: []string{"alembic"}, any: []string{"upgrade", "downgrade", "stamp"}, down: []string{"downgrade"}, dry: []string{"--sql"}},
	{names: []string{"knex"}, any: []string{"migrate:latest", "migrate:up", "migrate:down", "migrate:rollback"}, down: []string{"migrate:down", "migrate:rollback"}},
	{names: []string{"sequelize", "sequelize-cli"}, any: []string{"db:migrate", "db:migrate:undo", "db:migrate:undo:all"}, down: []string{"db:migrate:undo", "db:migrate:undo:all"}},
	{names: []string{"drizzle-kit"}, any: []string{"migrate", "push"}},
	{names: []string{"flyway"}, any: []string{"migrate", "repair", "undo", "baseline"}, down: []string{"undo"}},
	{names: []string{"liquibase"}, any: []string{"update", "update-count", "updatecount", "update-to-tag", "updatetotag", "update-testing-rollback", "rollback", "rollback-count", "rollbackcount", "rollback-to-date", "rollbacktodate", "changelog-sync", "changelogsync"}, down: []string{"rollback", "rollback-count", "rollbackcount", "rollback-to-date", "rollbacktodate"}},
	{names: []string{"diesel"}, sub: []string{"migration", "run"}},
	{names: []string{"diesel"}, sub: []string{"migration", "revert"}, down: []string{"revert"}},
	{names: []string{"diesel"}, sub: []string{"migration", "redo"}, down: []string{"redo"}},
	{names: []string{"diesel"}, sub: []string{"database", "setup"}},
	{names: []string{"sqlx"}, sub: []string{"migrate", "run"}, dry: []string{"--dry-run"}},
	{names: []string{"sqlx"}, sub: []string{"migrate", "revert"}, down: []string{"revert"}, dry: []string{"--dry-run"}},
	{names: []string{"dbmate"}, any: []string{"up", "migrate", "rollback", "down"}, down: []string{"rollback", "down"}},
	{names: []string{"goose"}, any: []string{"up", "up-by-one", "up-to", "down", "down-to", "redo", "reset"}, down: []string{"down", "down-to", "reset"}},
	{names: []string{"migrate"}, any: []string{"up", "down", "goto", "force"}, down: []string{"down"}},
	{names: []string{"atlas"}, sub: []string{"migrate", "apply"}, dry: []string{"--dry-run"}},
	{names: []string{"atlas"}, sub: []string{"migrate", "down"}, down: []string{"down"}, dry: []string{"--dry-run"}},
	{names: []string{"atlas"}, sub: []string{"schema", "apply"}, dry: []string{"--dry-run"}},
	{names: []string{"supabase"}, sub: []string{"db", "push"}, dry: []string{"--dry-run"}},
	{names: []string{"supabase"}, sub: []string{"migration", "up"}},
	{names: []string{"supabase"}, sub: []string{"migration", "down"}, down: []string{"down"}},
	{names: []string{"mix"}, any: []string{"ecto.migrate", "ecto.rollback"}, down: []string{"ecto.rollback"}},
	{names: []string{"sqitch"}, any: []string{"deploy", "revert", "rebase", "checkout"}, down: []string{"revert"}},
	{names: []string{"node-pg-migrate", "db-migrate", "migrate-mongo"}, any: []string{"up", "down", "redo"}, down: []string{"down"}},
	{names: []string{"mikro-orm"}, any: []string{"migration:up", "migration:down", "migration:fresh", "schema:update"}, down: []string{"migration:down"}},
	{names: []string{"kysely"}, any: []string{"migrate:latest", "migrate:up", "migrate:down", "migrate:rollback"}, down: []string{"migrate:down", "migrate:rollback"}},
	{names: []string{"kysely"}, sub: []string{"migrate"}, any: []string{"latest", "up", "down", "rollback"}, down: []string{"down", "rollback"}},
	{names: []string{"dotnet"}, sub: []string{"ef", "database", "update"}},
	{names: []string{"dotnet-ef"}, sub: []string{"database", "update"}},
}

func matchMigration(name string, args []string) (Effect, bool) {
	tool := name
	switch {
	case strings.HasPrefix(name, "typeorm"): // typeorm, typeorm-ts-node-commonjs...
		tool = "typeorm"
		if !anyPositional(args, "migration:run", "migration:revert") {
			return Effect{}, false
		}
		return migration(tool, anyPositional(args, "migration:revert")), true
	case in(name, "rails", "rake"):
		down := false
		found := false
		for _, p := range positionals(args) {
			p = strings.ToLower(strings.TrimPrefix(p, "\x00"))
			if (strings.HasPrefix(p, "db:migrate") || strings.HasPrefix(p, "db:rollback") || p == "db:prepare") && !strings.Contains(p, ":status") {
				found = true
				down = down || strings.HasPrefix(p, "db:rollback") || p == "db:migrate:down"
			}
		}
		if found {
			return migration("rails", down), true
		}
		return Effect{}, false
	}
	for _, ru := range migrationRules {
		if !in(name, ru.names...) {
			continue
		}
		if len(ru.sub) > 0 && !subcommand(args, ru.sub...) {
			continue
		}
		if len(ru.any) > 0 && !anyPositional(args, ru.any...) {
			continue
		}
		if hasFlag(args, ru.dry...) || hasFlag(args, "--help", "-h") {
			return Effect{}, false
		}
		down := false
		for _, d := range ru.down {
			if anyPositional(args, d) {
				down = true
			}
		}
		if name == "manage.py" || name == "django-admin" {
			tool = "django"
		}
		return migration(tool, down), true
	}
	return Effect{}, false
}

func migration(tool string, down bool) Effect {
	e := Effect{Kind: KindMigrate, Tool: tool, What: "runs database migrations", Down: down}
	if down {
		e.What = "rolls back database migrations"
	}
	return e
}

// joinWords rebuilds a readable command from its words.
func joinWords(ws []string) string {
	out := make([]string, len(ws))
	for i, w := range ws {
		if w == "" || strings.ContainsAny(w, " \t\n\"'") {
			w = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
		}
		out[i] = w
	}
	return strings.Join(out, " ")
}
