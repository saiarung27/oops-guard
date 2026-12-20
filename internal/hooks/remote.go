package hooks

import (
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/saiarung27/oops-guard/internal/classify"
	"github.com/saiarung27/oops-guard/internal/dbguard"
	"github.com/saiarung27/oops-guard/internal/redact"
	"github.com/saiarung27/oops-guard/internal/store"
)

// remoteQuestions handles commands whose effects live outside the project:
// git pushes, package and image publishes, and database migrations. A
// snapshot can't undo any of them, so oops stops and asks, the way it does
// for a database it can't back up.
//
// Migrations are the one case oops can partly cover: it backs the database
// up first. Only a SQLite file is fully undone by restoring that backup (the
// whole file is put back), so a migration on one goes ahead with a note.
// On a database server, `oops db restore` puts back the tables in the
// backup but leaves tables created since, so a migration there is never
// fully undone, and on a shared server restoring would also erase other
// people's writes. Those, and databases oops can't find or back up, get
// the question.
//
// Settings:
//
//	OOPS_REMOTE=ask|allow|deny   ask (default), never ask, or block
//	OOPS_REMOTE_ALLOW=list       kinds (git-push, publish, migrate) or tools
//	                             (npm, docker, prisma, ...) that never ask
//	OOPS_MIGRATIONS=ask          ask before every migration, SQLite ones too
func remoteQuestions(o Options, in Input, cmd, cwd, root string, backup *dbBackup, d *Decision, q *question) {
	effects := classify.Remote(cmd, cwd, root)
	if len(effects) == 0 {
		return
	}
	mode := strings.ToLower(getenv(o.Env, "OOPS_REMOTE"))
	allow := allowList(getenv(o.Env, "OOPS_REMOTE_ALLOW"))
	var reasons, kinds []string
	undoable := true // every reason is one oops can fully restore (asked only because of OOPS_MIGRATIONS=ask)
	for _, e := range effects {
		allowed := mode == "allow" || allow[e.Kind] || allow[strings.ToLower(e.Tool)]
		if e.Kind == classify.KindMigrate {
			reason, restorable, ok := migrationCheck(o, in, cmd, cwd, root, e, &backup)
			if ok || allowed {
				d.Notes = append(d.Notes, migrationNote(e, backup))
				continue
			}
			reasons = append(reasons, reason)
			kinds = append(kinds, e.Kind)
			undoable = undoable && restorable
			continue
		}
		if allowed {
			continue
		}
		reasons = append(reasons, fmt.Sprintf("%s %s. %s", describe(e), e.What, e.Why))
		kinds = append(kinds, e.Kind)
		undoable = false
	}
	if len(reasons) == 0 {
		return
	}
	var b strings.Builder
	lead := "oops can't undo this: "
	if undoable {
		lead = "Check before this runs: "
	}
	if len(reasons) == 1 {
		b.WriteString(lead + reasons[0])
	} else {
		b.WriteString(strings.TrimSuffix(lead, "this: ") + "these:")
		if undoable {
			b.Reset()
			b.WriteString("Check before these run:")
		}
		for _, r := range reasons {
			b.WriteString("\n- " + r)
		}
	}
	switch {
	case mode == "deny":
		b.WriteString("\nBlocked because OOPS_REMOTE=deny is set.")
	case undoable:
		b.WriteString("\nApprove if you meant to run it.")
	default:
		fmt.Fprintf(&b, "\noops restores files in %s and its own database backups; it can't take back what this does elsewhere. Approve only if you meant to do this.", root)
	}
	q.add(mode == "deny", "OOPS_REMOTE_ALLOW="+strings.Join(uniq(kinds), ","), b.String())
	if s, err := store.Open(o.Home, root); err == nil {
		logEvent(s.Dir, map[string]any{"event": "remote_ask", "agent": in.Agent, "command": redact.Command(cmd), "kinds": uniq(kinds)})
	}
}

// describe names the command for a message: "`git push --force origin
// main`", or "`npm publish` (in the release script in package.json)".
func describe(e classify.Effect) string {
	s := "`" + redact.Command(e.Command) + "`"
	if e.Via != "" {
		s += " (in " + e.Via + ")"
	}
	return s
}

// migrationCheck backs up the database a migration runs against (once
// per command) and reports whether it may go ahead without asking. When
// it may not, it returns the reason, and whether restoring the backup
// would still fully undo the migration.
func migrationCheck(o Options, in Input, cmd, cwd, root string, e classify.Effect, backup **dbBackup) (reason string, restorable, ok bool) {
	if getenv(o.Env, "OOPS_DB") == "off" {
		return fmt.Sprintf("%s %s, and database backups are off (OOPS_DB=off), so oops has nothing to restore if it goes wrong.", describe(e), e.What), false, false
	}
	if *backup == nil {
		b := backupDB(o, in, cmd, cwd, root, "", "migration ("+e.Tool+")")
		*backup = &b
	}
	b := *backup
	switch {
	case b.err != nil && b.target == nil:
		return fmt.Sprintf("%s %s, and oops couldn't tell which database it runs against (%s), so it couldn't back it up first.", describe(e), e.What, b.err), false, false
	case b.err != nil:
		return fmt.Sprintf("%s %s on %s, and oops couldn't back that database up first: %s.", describe(e), e.What, b.target.Name(), b.err), false, false
	case b.target.Engine != "sqlite" && !localDatabase(b.target):
		return fmt.Sprintf("%s %s on %s, which isn't on this machine. oops backed it up first (backup #%d), but `oops db restore` puts back only the tables in the backup (tables the migration creates stay), and it would also erase whatever other people and apps write in the meantime.",
			describe(e), e.What, b.target.Name(), b.dump.Seq), false, false
	case b.target.Engine != "sqlite":
		return fmt.Sprintf("%s %s on %s. oops backed it up first (backup #%d), but `oops db restore %d` puts back only the tables in the backup: tables the migration creates stay, so it can't fully undo this.",
			describe(e), e.What, b.target.Name(), b.dump.Seq, b.dump.Seq), false, false
	case strings.EqualFold(getenv(o.Env, "OOPS_MIGRATIONS"), "ask"):
		return fmt.Sprintf("%s %s on %s. oops backed it up first (backup #%d), and `oops db restore %d` puts the whole file back.",
			describe(e), e.What, b.target.Name(), b.dump.Seq, b.dump.Seq), true, false
	}
	return "", true, true
}

func migrationNote(e classify.Effect, b *dbBackup) string {
	if b == nil || b.dump == nil {
		return fmt.Sprintf("oops: allowed by your OOPS_REMOTE settings, with no database backup: %s", redact.Command(e.Command))
	}
	return fmt.Sprintf("oops: backed up %s (backup #%d) before: %s", b.target.Name(), b.dump.Seq, redact.Command(e.Command))
}

// localDatabase reports whether t lives on this machine: a SQLite file,
// or a server reached through localhost, a loopback address or a Unix
// socket. It only chooses the message: a port forward or tunnel on
// localhost (cloud-sql-proxy, kubectl port-forward) looks local too.
func localDatabase(t *dbguard.Target) bool {
	if t == nil {
		return false
	}
	if t.Engine == "sqlite" {
		return true
	}
	u, err := url.Parse(t.URL)
	if err != nil {
		return false
	}
	if strings.HasSuffix(strings.ToLower(u.Scheme), "+srv") {
		return false // DNS seed list: a cluster
	}
	hosts := u.Host
	if qh := u.Query().Get("host"); qh != "" {
		hosts = qh // libpq: postgres:///db?host=/var/run/postgresql
	}
	if hosts == "" {
		return true // the client's default: a local socket
	}
	for _, h := range strings.Split(hosts, ",") {
		if !localHost(h) {
			return false
		}
	}
	return true
}

func localHost(hostport string) bool {
	h := hostport
	if hh, _, err := net.SplitHostPort(hostport); err == nil {
		h = hh
	}
	h = strings.Trim(strings.ToLower(h), "[]")
	if h == "" || strings.HasPrefix(h, "/") || h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func allowList(v string) map[string]bool {
	m := map[string]bool{}
	for _, f := range strings.FieldsFunc(strings.ToLower(v), func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
		switch f {
		case "push", "git":
			f = classify.KindPush
		case "migration", "migrations":
			f = classify.KindMigrate
		case "publishes":
			f = classify.KindPublish
		}
		m[f] = true
	}
	return m
}

func uniq(xs []string) []string {
	var out []string
	for _, x := range xs {
		if !contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}
