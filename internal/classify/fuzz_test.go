package classify

import (
	"path/filepath"
	"strings"
	"testing"
)

var fuzzSeeds = []string{
	"rm -rf build", "git reset --hard && git clean -fdx", `echo "a;b" > x`,
	"find . -name '*.o' -delete", "rm -rf ~/Documents", "cat <<EOF\nx\nEOF",
	"Remove-Item -Recurse -Force src", "rd /s /q build", "$(rm -rf /)",
	"a | b || c && d ; e &", `"unterminated`, `\`, "mv a b 2>&1 >/dev/null",
	"git push -f origin +main", "sh -c 'npm publish'", "bash <<'EOF'\ngit push\nEOF", "x=$(git push `y`)",
	"npx prisma migrate deploy && docker buildx build --push .", "pwsh -EncodedCommand ZwBpAHQA", "cat <<-X\n\tX",
	"echo $((1<<2))", "env -S 'sudo -u a git push'", "cmd /c git push", "$(((((",
}

// The parser and classifiers see every command an agent runs; none of
// them may panic on any input.
func FuzzParse(f *testing.F) {
	for _, s := range fuzzSeeds {
		f.Add(s)
	}
	root := filepath.Join(string(filepath.Separator), "home", "u", "proj")
	f.Fuzz(func(t *testing.T, line string) {
		Parse(line)
		ReadOnly(line)
		for _, e := range Remote(line, root, root) {
			if e.Kind == "" || e.Command == "" || e.What == "" {
				t.Fatalf("Remote(%q) gave an incomplete effect %+v", line, e)
			}
		}
		for _, p := range Outside(line, root, root) {
			if !filepath.IsAbs(p) {
				t.Fatalf("Outside(%q) gave a relative path %q", line, p)
			}
			if p == root || strings.HasPrefix(p, root+string(filepath.Separator)) {
				t.Fatalf("Outside(%q) flagged %q inside the project", line, p)
			}
		}
	})
}
