package main

// The database path end to end with real servers: the agent's hook gets a
// destructive command, the real client runs it, and `oops db restore`
// brings the data back. Skipped unless the servers are configured (see
// internal/dbguard/live_test.go for the variables; CI sets them).

import (
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func liveRun(t *testing.T, extra []string, name string, args ...string) string {
	t.Helper()
	c := exec.Command(name, args...)
	c.Env = append(os.Environ(), extra...)
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func firstOnPath(names ...string) string {
	for _, n := range names {
		if _, err := exec.LookPath(n); err == nil {
			return n
		}
	}
	return ""
}

func hookThenRestore(t *testing.T, e *env, agent, cmd string, runIt func(), check func() string, restoreArgs ...string) {
	t.Helper()
	want := check()
	out, stderr, code := e.oops(e.proj, payload(agent, cmd, e.proj), "hook", agent)
	if code != 0 || strings.Contains(out, "deny") || strings.Contains(out, `"ask"`) {
		t.Fatalf("hook didn't allow (it should have backed up first): %q %q", out, stderr)
	}
	runIt()
	if got := check(); got == want {
		t.Fatal("the command changed nothing; the test is broken")
	}
	list, _, _ := e.oops(e.proj, "", "db", "list")
	if !strings.Contains(list, "#1") {
		t.Fatalf("no backup listed:\n%s", list)
	}
	if out, stderr, code := e.oops(e.proj, "", append([]string{"db", "restore", "1", "-y"}, restoreArgs...)...); code != 0 {
		t.Fatalf("db restore: %s %s", out, stderr)
	}
	if got := check(); got != want {
		t.Fatalf("after restore %q, want %q", got, want)
	}
}

func TestLivePostgresThroughHook(t *testing.T) {
	admin := os.Getenv("OOPS_PG_TEST_URL")
	if admin == "" || firstOnPath("psql") == "" {
		t.Skip("set OOPS_PG_TEST_URL to run")
	}
	liveRun(t, nil, "psql", admin, "-c", "DROP DATABASE IF EXISTS oops_e2e")
	liveRun(t, nil, "psql", admin, "-c", "CREATE DATABASE oops_e2e")
	db := strings.TrimSuffix(admin, "/postgres") + "/oops_e2e"
	liveRun(t, nil, "psql", db, "-c", "create table users(id int primary key, name text); insert into users values (1,'ada'),(2,'grace')")
	e := newEnv(t)
	cmd := `psql "` + db + `" -c "DROP TABLE users"`
	hookThenRestore(t, e, "codex", cmd,
		func() { liveRun(t, nil, "psql", db, "-c", "DROP TABLE users") },
		func() string {
			out, _ := exec.Command("psql", db, "-tAc", "select string_agg(name, ',' order by id) from users").CombinedOutput()
			return strings.TrimSpace(string(out))
		},
		// Backups never store a password. If the URL had one, the user
		// passes it again, as the error message tells them to.
		"--url", db)
	liveRun(t, nil, "psql", admin, "-c", "DROP DATABASE IF EXISTS oops_e2e")
}

func TestLiveMySQLThroughHook(t *testing.T) {
	for _, v := range []string{"OOPS_MYSQL_TEST_URL", "OOPS_MARIADB_TEST_URL"} {
		t.Run(v, func(t *testing.T) {
			raw := os.Getenv(v)
			client := firstOnPath("mysql", "mariadb")
			if raw == "" || client == "" {
				t.Skip("set " + v + " to run")
			}
			u, _ := url.Parse(raw)
			pw, _ := u.User.Password()
			pwEnv := []string{"MYSQL_PWD=" + pw}
			base := []string{"-h", u.Hostname(), "-P", u.Port(), "-u", u.User.Username()}
			sql := func(db, q string) string {
				args := append(append([]string{}, base...), "-N", "-B")
				if db != "" {
					args = append(args, db)
				}
				return liveRun(t, pwEnv, client, append(args, "-e", q)...)
			}
			sql("", "DROP DATABASE IF EXISTS oops_e2e")
			sql("", "CREATE DATABASE oops_e2e")
			sql("oops_e2e", "CREATE TABLE users(id INT PRIMARY KEY, name VARCHAR(20)); INSERT INTO users VALUES (1,'ada'),(2,'grace')")
			e := newEnv(t)
			e.extra = pwEnv // the agent's environment has the password, as it would to run the command
			cmd := client + " " + strings.Join(base, " ") + ` oops_e2e -e "DROP DATABASE oops_e2e"`
			hookThenRestore(t, e, "gemini", cmd,
				func() { sql("", "DROP DATABASE oops_e2e") },
				func() string {
					c := exec.Command(client, append(append([]string{}, base...), "-N", "-B", "-e", "SELECT GROUP_CONCAT(name ORDER BY id) FROM oops_e2e.users")...)
					c.Env = append(os.Environ(), pwEnv...)
					out, _ := c.CombinedOutput()
					return strings.TrimSpace(string(out))
				})
			sql("", "DROP DATABASE IF EXISTS oops_e2e")
		})
	}
}

func TestLiveMongoThroughHook(t *testing.T) {
	raw := os.Getenv("OOPS_MONGO_TEST_URL")
	if raw == "" || firstOnPath("mongosh") == "" {
		t.Skip("set OOPS_MONGO_TEST_URL to run")
	}
	u, _ := url.Parse(raw)
	u.Path = "/oops_e2e"
	db := u.String()
	sh := func(js string) string {
		out, _ := exec.Command("mongosh", db, "--quiet", "--eval", js).CombinedOutput()
		return strings.TrimSpace(string(out))
	}
	sh(`db.dropDatabase(); db.users.insertMany([{_id: 1, name: "ada"}, {_id: 2, name: "grace"}])`)
	e := newEnv(t)
	cmd := `mongosh --host ` + u.Hostname() + ` --port ` + u.Port() + ` oops_e2e --eval "db.dropDatabase()"`
	hookThenRestore(t, e, "cursor", cmd,
		func() { sh("db.dropDatabase()") },
		func() string { return sh(`db.users.find().sort({_id: 1}).toArray().map(u => u.name).join(",")`) })
	sh("db.dropDatabase()")
}

// A migration on a real Postgres server: oops backs it up, then asks,
// because restoring a server backup leaves tables the migration creates.
func TestLivePostgresMigrationThroughHook(t *testing.T) {
	admin := os.Getenv("OOPS_PG_TEST_URL")
	if admin == "" || firstOnPath("psql") == "" {
		t.Skip("set OOPS_PG_TEST_URL to run")
	}
	liveRun(t, nil, "psql", admin, "-c", "DROP DATABASE IF EXISTS oops_mig")
	liveRun(t, nil, "psql", admin, "-c", "CREATE DATABASE oops_mig")
	defer liveRun(t, nil, "psql", admin, "-c", "DROP DATABASE IF EXISTS oops_mig")
	db := strings.TrimSuffix(admin, "/postgres") + "/oops_mig"
	liveRun(t, nil, "psql", db, "-c", "create table users(id int primary key)")
	e := newEnv(t)
	e.extra = []string{"DATABASE_URL=" + db}
	for _, agent := range []string{"claude", "codex"} {
		dec, reason := hookDecision(t, e, agent, "npx prisma migrate deploy")
		if dec == "" || !strings.Contains(reason, "runs database migrations") || !strings.Contains(reason, "backed it up first") ||
			!strings.Contains(reason, "tables the migration creates stay") || !strings.Contains(reason, ":xxxxx@") {
			t.Errorf("%s: %q %q", agent, dec, reason)
		}
		if u, err := url.Parse(db); err == nil {
			// CI's password is "oops", which is also the tool's name, so
			// look for it where a URL would carry it.
			if pw, ok := u.User.Password(); ok && pw != "" && strings.Contains(reason, ":"+pw+"@") {
				t.Errorf("%s: password in the question", agent)
			}
		}
	}
	if list, _, _ := e.oops(e.proj, "", "db", "list"); !strings.Contains(list, "#1") || !strings.Contains(list, "postgres") {
		t.Fatalf("no backup listed:\n%s", list)
	}
}
