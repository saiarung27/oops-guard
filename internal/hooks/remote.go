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
// up first. When that database is on this machine (a SQLite file, or a
// server on localhost or a local socket), the backup undoes the migration
// and nobody else is affected, so the command goes ahead with a note.
// Anything else (a shared or remote database, one oops can't find or back
// up) gets the question.
//
// Settings:
//
//	OOPS_REMOTE=ask|allow|deny   ask (default), never ask, or block
//	OOPS_REMOTE_ALLOW=list       kinds (git-push, publish, migrate) or tools
//	                             (npm, docker, prisma, ...) that never ask
//	OOPS_MIGRATIONS=ask          ask before every migration, local ones too
func remoteQuestions(o Options, in Input, cmd, cwd, root string, backup *dbBackup, d *Decision, q *question) {
	effects := classify.Remote(cmd, cwd, root)
	if len(effects) == 0 {
		return
	}
	mode := strings.ToLower(getenv(o.Env, "OOPS_REMOTE"))
	allow := allowList(getenv(o.Env, "OOPS_REMOTE_ALLOW"))
	var reasons, kinds []string
	for _, e := range effects {
		allowed := mode == "allow" || allow[e.Kind] || allow[strings.ToLower(e.Tool)]
		if e.Kind == classify.KindMigrate {
			reason, ok := migrationCheck(o, in, cmd, cwd, root, e, &backup)
			if ok || allowed {
				d.Notes = append(d.Notes, migrationNote(e, backup))
				continue
			}
			reasons = append(reasons, reason)
			kinds = append(kinds, e.Kind)
			continue
		}
		if allowed {
			continue
		}
		reasons = append(reasons, fmt.Sprintf("%s %s. %s", describe(e), e.What, e.Why))
		kinds = append(kinds, e.Kind)
	}
	if len(reasons) == 0 {
		return
	}
	var b strings.Builder
	if len(reasons) == 1 {
		b.WriteString("oops can't undo this: " + reasons[0])
	} else {
		b.WriteString("oops can't undo these:")
		for _, r := range reasons {
			b.WriteString("\n- " + r)
		}
	}
	fmt.Fprintf(&b, "\noops only restores files in %s and databases on this machine that it backed up. Approve only if you meant to do this.", root)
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
// it may not, it returns the reason.
func migrationCheck(o Options, in Input, cmd, cwd, root string, e classify.Effect, backup **dbBackup) (string, bool) {
	if getenv(o.Env, "OOPS_DB") == "off" {
		return fmt.Sprintf("%s %s, and database backups are off (OOPS_DB=off), so oops has nothing to restore if it goes wrong.", describe(e), e.What), false
	}
	if *backup == nil {
		b := backupDB(o, in, cmd, cwd, root, "", "migration ("+e.Tool+")")
		*backup = &b
	}
	b := *backup
	if b.err != nil {
		if b.target == nil {
			return fmt.Sprintf("%s %s, and oops couldn't tell which database it runs against (%s), so it couldn't back it up first.", describe(e), e.What, b.err), false
		}
		return fmt.Sprintf("%s %s on %s, and oops couldn't back that database up first: %s.", describe(e), e.What, b.target.Name(), b.err), false
	}
	if !localDatabase(b.target) {
		return fmt.Sprintf("%s %s on %s, which isn't on this machine. oops backed it up first (backup #%d), but restoring that later would also erase whatever other people and apps write to it in the meantime.",
			describe(e), e.What, b.target.Name(), b.dump.Seq), false
	}
	if strings.EqualFold(getenv(o.Env, "OOPS_MIGRATIONS"), "ask") {
		return fmt.Sprintf("%s %s on %s. oops backed it up first (backup #%d); `oops db restore %d` brings it back.",
			describe(e), e.What, b.target.Name(), b.dump.Seq, b.dump.Seq), false
	}
	return "", true
}

func migrationNote(e classify.Effect, b *dbBackup) string {
	if b == nil || b.dump == nil {
		return fmt.Sprintf("oops: allowed by your OOPS_REMOTE settings, with no database backup: %s", redact.Command(e.Command))
	}
	return fmt.Sprintf("oops: backed up %s (backup #%d) before: %s", b.target.Name(), b.dump.Seq, redact.Command(e.Command))
}

// localDatabase reports whether t lives on this machine: a SQLite file,
// or a server reached through localhost, a loopback address or a Unix
// socket. A port forward or tunnel on localhost (cloud-sql-proxy,
// kubectl port-forward) looks local too; OOPS_MIGRATIONS=ask covers that.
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
