package hooks

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/saiarung27/oops-guard/internal/dbguard"
	"github.com/saiarung27/oops-guard/internal/store"
)

func guardIn(t *testing.T, proj, home, cmd string, env ...string) Decision {
	t.Helper()
	return Guard(Input{Agent: "claude", Command: cmd, Cwd: proj}, Options{Home: home, Env: append([]string{"PATH=/nonexistent"}, env...)})
}

func dumps(t *testing.T, home, proj string) int {
	t.Helper()
	s, err := store.Open(home, proj)
	if err != nil {
		t.Fatal(err)
	}
	ds, _ := dbguard.ListDumps(filepath.Join(s.Dir, "db"))
	return len(ds)
}

func TestGuardAsksBeforePushAndPublish(t *testing.T) {
	proj, home := newProject(t)
	cases := []struct{ cmd, want string }{
		{"git push", "pushes commits"},
		{"git push --force origin main", "force-pushes to origin, replacing its history"},
		{"npm test && npm publish", "publishes a package to the npm registry"},
		{"cargo publish", "crates.io"},
		{"docker push ghcr.io/me/app:1", "container registry"},
		{"sh -c 'twine upload dist/*'", "PyPI"},
	}
	for _, c := range cases {
		d := guardIn(t, proj, home, c.cmd)
		if d.Action != "ask" || !strings.HasPrefix(d.Reason, "oops can't undo this: `") || !strings.Contains(d.Reason, c.want) {
			t.Errorf("%q: want ask mentioning %q, got %+v", c.cmd, c.want, d)
		}
		// The project path is the resolved root, which on macOS is under
		// /private (the temp folder is a symlink there), so match its end.
		if !strings.Contains(d.Reason, "oops restores files in ") || !strings.Contains(d.Reason, filepath.Base(proj)+" and its own database backups") {
			t.Errorf("%q: the reason should say what oops can restore: %q", c.cmd, d.Reason)
		}
	}
	// The snapshot is still taken before the question.
	if n := count(t, home, proj); n == 0 {
		t.Fatal("no snapshot before asking")
	}
	// Several effects: one question listing each.
	d := guardIn(t, proj, home, "git push && npm publish")
	if d.Action != "ask" || !strings.HasPrefix(d.Reason, "oops can't undo these:\n- `git push`") || !strings.Contains(d.Reason, "\n- `npm publish`") {
		t.Errorf("two effects: %+v", d)
	}
	if strings.Join(d.Settings, " ") != "OOPS_REMOTE_ALLOW=git-push,publish" {
		t.Errorf("settings: %v", d.Settings)
	}
}

func TestGuardRemoteFalsePositivesStaySilent(t *testing.T) {
	proj, home := newProject(t)
	for _, c := range []string{
		"git push --dry-run", "git push -n", "npm publish --dry-run", "cargo publish --dry-run",
		"echo 'git push'", "git commit -m 'npm publish and git push'", "cat <<EOF > notes.md\ngit push\nEOF",
		"git stash push", "npm pack", "docker build -t x .",
	} {
		if d := guardIn(t, proj, home, c); d.Action != "" {
			t.Errorf("%q: should not ask, got %+v", c, d)
		}
	}
}

func TestGuardRemoteSettings(t *testing.T) {
	proj, home := newProject(t)
	if d := guardIn(t, proj, home, "git push", "OOPS_REMOTE=deny"); d.Action != "deny" || !strings.Contains(d.Reason, "Blocked because OOPS_REMOTE=deny") || strings.Contains(d.Reason, "Approve") {
		t.Errorf("OOPS_REMOTE=deny: %+v", d)
	}
	if d := guardIn(t, proj, home, "git push && npm publish", "OOPS_REMOTE=allow"); d.Action != "" {
		t.Errorf("OOPS_REMOTE=allow: %+v", d)
	}
	// Allow-list by kind and by tool, in any case and separator.
	for _, allow := range []string{"git-push", "push", "git", "GIT-PUSH", "publish, git-push"} {
		if d := guardIn(t, proj, home, "git push", "OOPS_REMOTE_ALLOW="+allow); d.Action != "" {
			t.Errorf("OOPS_REMOTE_ALLOW=%s should allow git push: %+v", allow, d)
		}
	}
	d := guardIn(t, proj, home, "git push && npm publish", "OOPS_REMOTE_ALLOW=git-push")
	if d.Action != "ask" || strings.Contains(d.Reason, "git push") || !strings.Contains(d.Reason, "npm publish") {
		t.Errorf("only the publish should be asked about: %+v", d)
	}
	if d := guardIn(t, proj, home, "npm publish && cargo publish", "OOPS_REMOTE_ALLOW=npm"); d.Action != "ask" || strings.Contains(d.Reason, "npm publish") {
		t.Errorf("allow-listing the npm tool leaves cargo: %+v", d)
	}
	if d := guardIn(t, proj, home, "npm publish", "OOPS_REMOTE_ALLOW=cargo"); d.Action != "ask" {
		t.Errorf("another tool's allow-list entry shouldn't allow npm: %+v", d)
	}
	// OOPS_DISABLE still turns everything off.
	if d := guardIn(t, proj, home, "git push", "OOPS_DISABLE=1"); d.Action != "" {
		t.Errorf("OOPS_DISABLE: %+v", d)
	}
	// Deletions outside the project and a push in one line: one question with both.
	other := "/srv/oops-test-x" // outside any temp folder, which Outside ignores
	if runtime.GOOS == "windows" {
		other = `C:\oops-test-x`
	}
	d = guardIn(t, proj, home, "rm -rf "+other+" && git push")
	if d.Action != "ask" || !strings.Contains(d.Reason, "git push") || !strings.Contains(d.Reason, "can't bring back") {
		t.Errorf("combined: %+v", d)
	}
	if strings.Join(d.Settings, " ") != "OOPS_REMOTE_ALLOW=git-push OOPS_OUTSIDE=allow" {
		t.Errorf("combined settings: %v", d.Settings)
	}
	// Either part denied makes the whole thing denied.
	if d := guardIn(t, proj, home, "rm -rf "+other+" && git push", "OOPS_OUTSIDE=deny"); d.Action != "deny" {
		t.Errorf("deny should win: %+v", d)
	}
}

func TestGuardRedactsSecretsInRemoteQuestions(t *testing.T) {
	proj, home := newProject(t)
	d := guardIn(t, proj, home, "twine upload --password pypi-AgEIcHlwaS5vcmcCJGFiY2RlZg dist/*")
	if d.Action != "ask" || strings.Contains(d.Reason, "AgEIcHlwaS5vcmc") {
		t.Fatalf("secret in the question: %+v", d)
	}
	s, _ := store.Open(home, proj)
	b, _ := os.ReadFile(filepath.Join(s.Dir, "events.jsonl"))
	if !strings.Contains(string(b), `"remote_ask"`) || strings.Contains(string(b), "AgEIcHlwaS5vcmc") {
		t.Fatalf("event log: %s", b)
	}
}

func TestGuardMigrations(t *testing.T) {
	// A SQLite database in the project: backed up, then allowed, since
	// the backup fully undoes it and nobody else uses that file.
	proj, home := newProject(t)
	os.WriteFile(filepath.Join(proj, "dev.db"), []byte("SQLite format 3\x00copied as a file"), 0o644)
	d := guardIn(t, proj, home, "npx prisma migrate dev")
	if d.Action != "" {
		t.Fatalf("local SQLite migration should go ahead after a backup, got %+v", d)
	}
	if dumps(t, home, proj) != 1 || len(d.Notes) == 0 || !strings.Contains(strings.Join(d.Notes, "\n"), "backed up") {
		t.Fatalf("want one backup and a note, got %d backups, notes %v", dumps(t, home, proj), d.Notes)
	}
	// Two migrations in one command: one backup.
	guardIn(t, proj, home, "npx prisma migrate deploy && npx prisma db push")
	if n := dumps(t, home, proj); n != 2 {
		t.Fatalf("want one more backup, have %d", n)
	}
	// OOPS_MIGRATIONS=ask asks even then, and names the backup.
	d = guardIn(t, proj, home, "rails db:migrate", "OOPS_MIGRATIONS=ask")
	if d.Action != "ask" || !strings.Contains(d.Reason, "oops db restore 3") || !strings.HasPrefix(d.Reason, "Check before this runs:") || strings.Contains(d.Reason, "can't") {
		t.Fatalf("OOPS_MIGRATIONS=ask on SQLite should say the backup undoes it: %+v", d)
	}
	// OOPS_DB=off: no backup, so oops can't undo it: ask.
	d = guardIn(t, proj, home, "alembic upgrade head", "OOPS_DB=off")
	if d.Action != "ask" || !strings.Contains(d.Reason, "database backups are off") {
		t.Fatalf("OOPS_DB=off: %+v", d)
	}
	// A dry run isn't a migration.
	if d := guardIn(t, proj, home, "alembic upgrade head --sql"); d.Action != "" {
		t.Fatalf("offline alembic: %+v", d)
	}

	// No database oops can find: it can't back up, so it asks.
	proj2, home2 := newProject(t)
	d = guardIn(t, proj2, home2, "python manage.py migrate")
	if d.Action != "ask" || !strings.Contains(d.Reason, "couldn't tell which database") || !strings.Contains(d.Reason, "runs database migrations") {
		t.Fatalf("unknown database: %+v", d)
	}
	if strings.Join(d.Settings, ",") != "OOPS_REMOTE_ALLOW=migrate" {
		t.Fatalf("settings: %v", d.Settings)
	}
	// Allow-listed: goes ahead, with a note that there's no backup.
	d = guardIn(t, proj2, home2, "python manage.py migrate", "OOPS_REMOTE_ALLOW=migrate")
	if d.Action != "" || !strings.Contains(strings.Join(d.Notes, "\n"), "no database backup") {
		t.Fatalf("allow-listed migration: %+v", d)
	}

	// A database on another machine: ask, and never show the password.
	proj3, home3 := newProject(t)
	d = guardIn(t, proj3, home3, "npx prisma migrate deploy", "DATABASE_URL=postgres://app:hunter2@db.internal.example:5432/app")
	if d.Action != "ask" || !strings.Contains(d.Reason, "db.internal.example") || strings.Contains(d.Reason, "hunter2") {
		t.Fatalf("remote database: %+v", d)
	}
	// Rolling back says so.
	d = guardIn(t, proj3, home3, "npx knex migrate:rollback", "DATABASE_URL=postgres://app:hunter2@db.internal.example:5432/app")
	if d.Action != "ask" || !strings.Contains(d.Reason, "rolls back database migrations") {
		t.Fatalf("rollback: %+v", d)
	}
}

func TestLocalDatabase(t *testing.T) {
	cases := map[string]bool{
		"postgres://u:p@localhost:5432/app":                true,
		"postgres://u:p@127.0.0.1/app":                     true,
		"postgres://u:p@127.0.0.53/app":                    true,
		"postgresql://u@[::1]:5432/app":                    true,
		"postgres:///app":                                  true,
		"postgres:///app?host=/var/run/postgresql":         true,
		"postgres://u@db.example.com/app?host=localhost":   true,
		"mysql://root@app.localhost/app":                   true,
		"mongodb://127.0.0.1:27017,localhost:27018/app":    true,
		"postgres://u:p@db.example.com/app":                false,
		"postgres://u:p@10.0.0.5/app":                      false,
		"postgres://u:p@db/app":                            false, // a compose service, a VPN host...
		"mysql://u:p@mydb.abc.us-east-1.rds.amazonaws.com": false,
		"mongodb+srv://u:p@cluster0.mongodb.net/app":       false,
		"mongodb://127.0.0.1,db.example.com/app":           false,
		"postgres://u:p@localhost.example.com/app":         false,
	}
	for u, want := range cases {
		engine := "postgres"
		if strings.HasPrefix(u, "mysql") {
			engine = "mysql"
		} else if strings.HasPrefix(u, "mongo") {
			engine = "mongo"
		}
		if got := localDatabase(&dbguard.Target{Engine: engine, URL: u}); got != want {
			t.Errorf("%s: local = %v", u, got)
		}
	}
	if !localDatabase(&dbguard.Target{Engine: "sqlite", Path: "/x/dev.db"}) || localDatabase(nil) {
		t.Error("sqlite / nil")
	}
}

func TestRenderNamesTheSettingForAgentsThatCantAsk(t *testing.T) {
	d := Decision{Action: "ask", Reason: "oops can't undo this: `git push`.", Settings: []string{"OOPS_REMOTE_ALLOW=git-push"}}
	for _, agent := range []string{"codex", "cursor", "gemini"} {
		var b bytes.Buffer
		Render(agent, d, &b)
		var m map[string]any
		if err := json.Unmarshal(b.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		s := b.String()
		if !strings.Contains(s, "ask the user to run this command themselves") || !strings.Contains(s, "OOPS_REMOTE_ALLOW=git-push for this session") {
			t.Errorf("%s: %s", agent, s)
		}
	}
	// With no setting to name, the sentence still ends cleanly.
	var b bytes.Buffer
	Render("codex", Decision{Action: "ask", Reason: "x."}, &b)
	if !strings.Contains(b.String(), "themselves if they want it.") {
		t.Errorf("no settings: %s", b.String())
	}
	// Claude Code asks, so its reason is left as it is.
	b.Reset()
	Render("claude", d, &b)
	if strings.Contains(b.String(), "Blocked by oopsguard") {
		t.Errorf("claude: %s", b.String())
	}
}
