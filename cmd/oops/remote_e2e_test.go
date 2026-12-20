package main

// End-to-end tests for commands whose effects live outside the project
// (git push, package publishes, database migrations): the real binary,
// each agent's real hook JSON, and a real git push to a real remote.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// hookDecision runs the hook and returns the decision and reason in a
// common form ("" when oops leaves it to the agent).
func hookDecision(t *testing.T, e *env, agent, cmd string) (string, string) {
	t.Helper()
	out, stderr, code := e.oops(e.proj, payload(agent, cmd, e.proj), "hook", agent)
	if code != 0 {
		t.Fatalf("%s hook exited %d: %s", agent, code, stderr)
	}
	out = strings.TrimSpace(out)
	if out == "" || out == "{}" {
		return "", ""
	}
	var m struct {
		H struct {
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
		Permission string `json:"permission"`
		Agent      string `json:"agent_message"`
		Decision   string `json:"decision"`
		Reason     string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("%s: %v: %q", agent, err, out)
	}
	switch agent {
	case "claude", "codex":
		return m.H.Decision, m.H.Reason
	case "cursor":
		return m.Permission, m.Agent
	}
	return m.Decision, m.Reason
}

func TestOutsideEffectsStopEveryAgent(t *testing.T) {
	e := newEnv(t)
	os.WriteFile(filepath.Join(e.proj, "package.json"), []byte(`{"scripts":{"release":"npm publish --access public"}}`), 0o644)
	asks := []struct{ cmd, want string }{
		{"git push origin main", "pushes commits to origin"},
		{"git push --force-with-lease origin main", "force-pushes to origin"},
		{"npm run release", "the release script in package.json"},
		{"cargo test && cargo publish", "crates.io"},
		{"bash -c 'docker push ghcr.io/me/app:1'", "container registry"},
	}
	for _, agent := range []string{"claude", "codex", "cursor", "gemini"} {
		for _, c := range asks {
			dec, reason := hookDecision(t, e, agent, c.cmd)
			want := "deny" // only Claude Code's hooks can ask
			if agent == "claude" {
				want = "ask"
			}
			if dec != want || !strings.Contains(reason, c.want) || !strings.Contains(reason, "oops can't undo this") {
				t.Errorf("%s %q: got %q %q", agent, c.cmd, dec, reason)
			}
			if agent != "claude" && !strings.Contains(reason, "OOPS_REMOTE_ALLOW=") {
				t.Errorf("%s %q: should name the setting that allows it: %q", agent, c.cmd, reason)
			}
		}
		for _, cmd := range []string{"git push --dry-run origin main", "npm publish --dry-run", "git commit -am 'then git push and npm publish'"} {
			if dec, reason := hookDecision(t, e, agent, cmd); dec != "" {
				t.Errorf("%s %q: should not stop, got %q %q", agent, cmd, dec, reason)
			}
		}
	}
	// Allow-listed for the session: no question.
	e.extra = []string{"OOPS_REMOTE_ALLOW=git-push"}
	if dec, reason := hookDecision(t, e, "claude", "git push origin main"); dec != "" {
		t.Errorf("allow-listed push: %q %q", dec, reason)
	}
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	c.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid",
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=maintenance.auto", "GIT_CONFIG_VALUE_0=false", "GIT_CONFIG_KEY_1=gc.auto", "GIT_CONFIG_VALUE_1=0")
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// A real push, through `oops run`: refused until the human says yes.
func TestRealPushWaitsForYes(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	e := newEnv(t)
	remote := filepath.Join(filepath.Dir(e.proj), "remote.git")
	gitIn(t, filepath.Dir(e.proj), "init", "-q", "--bare", "-b", "main", remote)
	os.RemoveAll(filepath.Join(e.proj, ".git"))
	gitIn(t, e.proj, "init", "-q", "-b", "main")
	gitIn(t, e.proj, "add", "-A")
	gitIn(t, e.proj, "commit", "-q", "-m", "one")
	gitIn(t, e.proj, "remote", "add", "origin", remote)
	// The push runs as a child of oops, so give it the same quiet git setup.
	e.extra = []string{"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1"}

	_, stderr, code := e.oops(e.proj, "n\n", "run", "--", "git", "push", "origin", "main")
	if code == 0 || !strings.Contains(stderr, "pushes commits to origin") || !strings.Contains(stderr, "Run it anyway?") {
		t.Fatalf("want a refused question, got exit %d: %s", code, stderr)
	}
	if refs := strings.TrimSpace(gitIn(t, e.proj, "ls-remote", remote)); refs != "" {
		t.Fatalf("pushed although the answer was no: %s", refs)
	}

	_, stderr, code = e.oops(e.proj, "y\n", "run", "--", "git", "push", "origin", "main")
	if code != 0 || !strings.Contains(gitIn(t, e.proj, "ls-remote", remote), "refs/heads/main") {
		t.Fatalf("push after yes: exit %d: %s", code, stderr)
	}

	// Allow-listed: runs without a question.
	os.WriteFile(filepath.Join(e.proj, "b.txt"), []byte("b"), 0o644)
	gitIn(t, e.proj, "add", "-A")
	gitIn(t, e.proj, "commit", "-q", "-m", "two")
	e.extra = append(e.extra, "OOPS_REMOTE_ALLOW=git-push")
	_, stderr, code = e.oops(e.proj, "", "run", "--", "git", "push", "origin", "main")
	if code != 0 || strings.Contains(stderr, "Run it anyway?") {
		t.Fatalf("allow-listed push: exit %d: %s", code, stderr)
	}
	head := strings.TrimSpace(gitIn(t, e.proj, "rev-parse", "HEAD"))
	if !strings.Contains(gitIn(t, e.proj, "ls-remote", remote), head) {
		t.Fatal("second push didn't land")
	}
}

func TestMigrations(t *testing.T) {
	// A SQLite database in the project: backed up, then allowed.
	e := newEnv(t)
	os.WriteFile(filepath.Join(e.proj, "dev.db"), []byte("SQLite format 3\x00copied as a file"), 0o644)
	out, stderr, _ := e.oops(e.proj, payload("claude", "npx prisma migrate deploy", e.proj), "hook", "claude")
	if strings.TrimSpace(out) != "" || !strings.Contains(stderr, "backed up") {
		t.Fatalf("local migration should go ahead after a backup: %q / %q", out, stderr)
	}
	if list, _, _ := e.oops(e.proj, "", "db", "list"); !strings.Contains(list, "#1") {
		t.Fatalf("no backup listed:\n%s", list)
	}

	// A database on another machine: stopped, password never shown.
	e = newEnv(t)
	e.extra = []string{"DATABASE_URL=postgres://app:hunter2@db.oops-test.invalid:5432/app"}
	for _, agent := range []string{"claude", "codex"} {
		dec, reason := hookDecision(t, e, agent, "bundle exec rails db:migrate")
		if dec == "" || !strings.Contains(reason, "runs database migrations") || !strings.Contains(reason, "db.oops-test.invalid") || strings.Contains(reason, "hunter2") {
			t.Errorf("%s remote migration: %q %q", agent, dec, reason)
		}
	}
}
