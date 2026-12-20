package classify

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf16"
)

func kinds(es []Effect) string {
	var ks []string
	for _, e := range es {
		ks = append(ks, e.Kind)
	}
	return strings.Join(ks, ",")
}

func TestRemotePushes(t *testing.T) {
	cases := []struct {
		cmd, want, what string
	}{
		{"git push", KindPush, "pushes commits to the branch's remote"},
		{"git push origin main", KindPush, "pushes commits to origin"},
		{"git push -u origin feature/x", KindPush, "pushes commits to origin"},
		{"git push --tags", KindPush, "pushes commits and tags"},
		{"git push --force", KindPush, "force-pushes"},
		{"git push -f origin main", KindPush, "force-pushes to origin"},
		{"git push -fu origin main", KindPush, "force-pushes to origin"},
		{"git push --force-with-lease origin HEAD", KindPush, "force-pushes"},
		{"git push --force-with-lease=main:abc123 origin main", KindPush, "force-pushes"},
		{"git push origin +main", KindPush, "force-pushes to origin"},
		{"git push --mirror backup", KindPush, "force-pushes to backup"},
		{"git push origin --delete old-branch", KindPush, "deletes branches or tags on origin"},
		{"git push origin :old-branch", KindPush, "deletes branches or tags on origin"},
		{"git -C ../lib push", KindPush, "pushes"},
		{"git -c push.default=current push", KindPush, "pushes"},
		{"git --no-pager push origin", KindPush, "pushes"},
		{"git push -o ci.skip origin main", KindPush, "pushes commits to origin"},
		{"git subtree push --prefix=docs origin gh-pages", KindPush, "pushes"},
		{"/usr/bin/git push", KindPush, "pushes"},
		{"git.exe push", KindPush, "pushes"},
	}
	for _, c := range cases {
		es := Remote(c.cmd, "", "")
		if kinds(es) != c.want {
			t.Errorf("%q: got %q want %q", c.cmd, kinds(es), c.want)
			continue
		}
		if !strings.Contains(es[0].What, c.what) || es[0].Why == "" || es[0].Tool != "git" {
			t.Errorf("%q: %+v, want What containing %q", c.cmd, es[0], c.what)
		}
	}
}

func TestRemotePublishes(t *testing.T) {
	yes := []string{
		"npm publish", "npm publish --access public", "npm --registry https://npm.example.com publish",
		"npm -w packages/core publish", "npm unpublish my-pkg@1.0.0", "pnpm publish -r", "pnpm -r publish --no-git-checks",
		"yarn publish", "yarn npm publish", "bun publish", "lerna publish from-package",
		"npx changeset publish", "npx nx release", "npx semantic-release", "cargo publish", "cargo publish -p mycrate",
		"cargo yank --version 1.0.0", "twine upload dist/*", "python -m twine upload dist/*", "python3 -m twine upload -r testpypi dist/*",
		"uv publish", "poetry publish --build", "flit publish", "hatch publish", "pdm publish",
		"gem push my.gem", "gem yank my -v 1.0", "bundle exec rake release",
		"docker push ghcr.io/me/app:latest", "docker image push me/app", "docker --context prod push me/app",
		"podman push me/app", "buildah push me/app", "docker manifest push me/app:1", "docker compose push", "docker-compose push",
		"docker buildx build --push -t me/app .", "docker build --output type=registry -t me/app .", "docker buildx bake --push",
		"docker build -o type=image,push=true .",
		"helm push chart.tgz oci://reg", "oras push reg/x:1 file", "dotnet nuget push pkg.nupkg -k KEY", "nuget push pkg.nupkg",
		"mvn deploy", "mvn clean deploy -DskipTests", "./mvnw -B deploy", "mvn release:perform",
		"./gradlew publish", "gradle :lib:publishAllPublicationsToSonatypeRepository", "gradlew.bat publish",
		"dart pub publish", "flutter pub publish -f", "mix hex.publish", "deno publish", "npx jsr publish",
		"npx @vscode/vsce publish", "vsce publish minor", "npx ovsx publish", "pod trunk push MyLib.podspec",
	}
	no := []string{
		"npm publish --dry-run", "npm publish --dry-run=true", "pnpm publish --dry-run", "cargo publish --dry-run",
		"poetry publish --dry-run", "uv publish --dry-run", "dart pub publish --dry-run", "dart pub publish -n",
		"mix hex.publish --dry-run", "deno publish --dry-run", "npx nx release --dry-run", "npx semantic-release --dry-run",
		"npm pack", "npm install publish", "npm view x", "cargo build", "twine check dist/*", "docker build -t me/app .",
		"docker buildx build -t me/app --load .", "docker pull me/app", "mvn package", "mvn install", "./gradlew build",
		"./gradlew publishToMavenLocal", "gem build x.gemspec", "npm run publish", "npm publish --help",
		"echo npm publish", "echo 'cargo publish'", "git commit -m 'npm publish'", "grep -r 'docker push' .",
	}
	for _, c := range yes {
		if es := Remote(c, "", ""); kinds(es) != KindPublish {
			t.Errorf("%q: got %q want publish", c, kinds(es))
		} else if es[0].What == "" || es[0].Why == "" {
			t.Errorf("%q: empty message parts %+v", c, es[0])
		}
	}
	for _, c := range no {
		if es := Remote(c, "", ""); len(es) != 0 {
			t.Errorf("%q: should not be an effect, got %+v", c, es)
		}
	}
}

func TestRemoteMigrations(t *testing.T) {
	yes := []struct {
		cmd  string
		down bool
	}{
		{"npx prisma migrate deploy", false}, {"pnpm prisma migrate deploy", false}, {"yarn prisma migrate dev", false},
		{"npx prisma db push", false}, {"prisma migrate resolve --applied x", false}, {"node node_modules/.bin/prisma migrate deploy", false},
		{"rails db:migrate", false}, {"bin/rails db:migrate RAILS_ENV=staging", false}, {"bundle exec rake db:migrate", false},
		{"rails db:rollback STEP=2", true}, {"rails db:migrate:down VERSION=1", true}, {"bin/rails db:prepare", false},
		{"python manage.py migrate", false}, {"./manage.py migrate app 0003", false}, {"uv run python manage.py migrate", false},
		{"python -m django migrate", false}, {"django-admin migrate", false},
		{"php artisan migrate", false}, {"php artisan migrate --force", false}, {"php artisan migrate:rollback", true},
		{"alembic upgrade head", false}, {"uv run alembic upgrade head", false}, {"python -m alembic upgrade head", false},
		{"poetry run alembic downgrade -1", true}, {"alembic stamp head", false},
		{"npx knex migrate:latest", false}, {"knex migrate:rollback", true},
		{"npx sequelize-cli db:migrate", false}, {"npx sequelize db:migrate:undo", true},
		{"npx typeorm migration:run -d src/ds.ts", false}, {"npx typeorm-ts-node-commonjs migration:revert -d ds.ts", true},
		{"npx drizzle-kit migrate", false}, {"npx drizzle-kit push", false},
		{"flyway -url=jdbc:postgresql://db/app migrate", false}, {"flyway undo", true},
		{"liquibase update", false}, {"liquibase --changelog-file=x.xml update", false}, {"liquibase rollback-count 1", true},
		{"diesel migration run", false}, {"diesel migration revert", true}, {"sqlx migrate run", false},
		{"dbmate up", false}, {"dbmate -u $DATABASE_URL rollback", true}, {"goose postgres $DB up", false}, {"goose down", true},
		{"migrate -path db/migrations -database $DATABASE_URL up", false}, {"migrate -source file://m -database x down 1", true},
		{"atlas migrate apply --env local", false}, {"atlas schema apply -u $URL --to file://schema.hcl", false},
		{"supabase db push", false}, {"supabase migration up", false}, {"mix ecto.migrate", false}, {"mix ecto.rollback", true},
		{"sqitch deploy", false}, {"sqitch revert --to @HEAD^", true}, {"npx node-pg-migrate up", false},
		{"npx db-migrate up", false}, {"npx migrate-mongo up", false}, {"npx mikro-orm migration:up", false},
		{"npx kysely migrate:latest", false}, {"npx kysely migrate latest", false},
		{"dotnet ef database update", false}, {"dotnet-ef database update", false},
	}
	no := []string{
		"npx prisma migrate status", "npx prisma migrate diff --from-empty --to-schema-datamodel x", "npx prisma generate",
		"npx prisma migrate dev --create-only", "rails db:migrate:status", "rails generate migration AddX", "python manage.py makemigrations",
		"python manage.py migrate --plan", "python manage.py migrate --check", "python manage.py showmigrations",
		"php artisan migrate:status", "php artisan migrate --pretend", "alembic upgrade head --sql", "alembic revision -m x",
		"alembic history", "npx knex migrate:make x", "npx typeorm migration:generate x", "npx drizzle-kit generate",
		"flyway info", "flyway validate", "liquibase update-sql", "liquibase status", "sqlx migrate add x", "sqlx migrate run --dry-run",
		"dbmate new x", "goose create x sql", "atlas migrate apply --dry-run", "atlas migrate diff", "supabase db push --dry-run",
		"mix ecto.gen.migration x", "dotnet ef migrations add X", "echo 'rails db:migrate'", "git commit -m 'run alembic upgrade head'",
		"cat migrate.md", "grep -rn 'prisma migrate deploy' .",
	}
	for _, c := range yes {
		es := Remote(c.cmd, "", "")
		if kinds(es) != KindMigrate {
			t.Errorf("%q: got %q want migrate", c.cmd, kinds(es))
			continue
		}
		if es[0].Down != c.down {
			t.Errorf("%q: Down = %v", c.cmd, es[0].Down)
		}
	}
	for _, c := range no {
		if es := Remote(c, "", ""); len(es) != 0 {
			t.Errorf("%q: should not be an effect, got %+v", c, es)
		}
	}
}

func TestRemoteNoFalsePositives(t *testing.T) {
	no := []string{
		"git push --dry-run", "git push -n origin main", "git push -nv", "git push --help", "git push -h",
		"git status", "git log --grep push", "git commit -m 'git push later'", "git commit -m \"fix; git push\"",
		"git pull", "git fetch origin", "git stash push -m wip", "git config push.default current",
		"echo git push", "echo \"git push && npm publish\"", "printf '%s\\n' 'git push'", "grep -rn 'git push' docs",
		"cat <<EOF > notes.md\ngit push origin main\nnpm publish\nEOF", "cat <<< 'git push'",
		"git commit -F - <<'MSG'\nrelease: npm publish\nMSG", "echo '$(git push)'", "echo 'run `npm publish`'",
		"ls # git push", "man git-push", "git help push", "tldr git-push",
		"echo $((1<<2))", "pushd src", "npm run push-docs", "make push",
	}
	for _, c := range no {
		if es := Remote(c, "", ""); len(es) != 0 {
			t.Errorf("%q: should not be an effect, got %+v", c, es)
		}
	}
}

func TestRemoteChainedAndWrapped(t *testing.T) {
	cases := map[string]string{
		"npm test && git push":                                   KindPush,
		"go test ./... ; git push origin main":                   KindPush,
		"false || git push":                                      KindPush,
		"git add . && git commit -m 'x' && git push":             KindPush,
		"cd sub && git push":                                     KindPush,
		"echo start\ngit push\necho done":                        KindPush,
		"sh -c 'git push'":                                       KindPush,
		"bash -lc \"git push origin main\"":                      KindPush,
		"bash -e -o pipefail -c 'npm ci && npm publish'":         KindPublish,
		"zsh -c 'cd x; git push'":                                KindPush,
		"fish -c 'git push'":                                     KindPush,
		"sh -c \"sh -c 'git push'\"":                             KindPush,
		"bash <<'EOF'\ngit push\nEOF":                            KindPush,
		"bash -s <<EOF\nnpm publish\nEOF":                        KindPublish,
		"bash <<< 'git push'":                                    KindPush,
		"cmd /c git push":                                        KindPush,
		"cmd.exe /C \"npm publish\"":                             KindPublish,
		"powershell -Command \"git push origin main\"":           KindPush,
		"pwsh -NoProfile -c 'npm publish'":                       KindPublish,
		"powershell -NoLogo -ExecutionPolicy Bypass git push":    KindPush,
		"env GIT_TRACE=1 git push":                               KindPush,
		"GIT_SSH_COMMAND='ssh -i k' git push":                    KindPush,
		"env -u FOO -C sub git push":                             KindPush,
		"env -S 'git push origin main'":                          KindPush,
		"sudo -u deploy git push":                                KindPush,
		"sudo -Eu deploy npm publish":                            KindPublish,
		"nice -n 10 cargo publish":                               KindPublish,
		"timeout 60 git push":                                    KindPush,
		"timeout -k 5 60s git push":                              KindPush,
		"time git push":                                          KindPush,
		"nohup git push &":                                       KindPush,
		"command git push":                                       KindPush,
		"exec git push":                                          KindPush,
		"x=$(git push 2>&1)":                                     KindPush,
		"echo \"result: $(npm publish)\"":                        KindPublish,
		"echo `git push`":                                        KindPush,
		"diff <(git push) b":                                     KindPush,
		"npx --yes prisma migrate deploy":                        KindMigrate,
		"npx -p prisma prisma migrate deploy":                    KindMigrate,
		"npm exec -- prisma migrate deploy":                      KindMigrate,
		"npx -c 'prisma migrate deploy'":                         KindMigrate,
		"pnpm exec prisma migrate deploy":                        KindMigrate,
		"pnpm dlx prisma migrate deploy":                         KindMigrate,
		"yarn dlx prisma migrate deploy":                         KindMigrate,
		"bunx prisma migrate deploy":                             KindMigrate,
		"uvx twine upload dist/*":                                KindPublish,
		"pipx run twine upload dist/*":                           KindPublish,
		"dotenv -e .env.prod -- npx prisma migrate deploy":       KindMigrate,
		"op run --env-file=.env -- npm publish":                  KindPublish,
		"doppler run -- alembic upgrade head":                    KindMigrate,
		"mise exec -- npm publish":                               KindPublish,
		"direnv exec . git push":                                 KindPush,
		"git push && npm publish":                                KindPush + "," + KindPublish,
		"npx prisma migrate deploy && git push && docker push x": KindMigrate + "," + KindPush + "," + KindPublish,
		"git push; git push":                                     KindPush, // reported once
	}
	for c, want := range cases {
		if got := kinds(Remote(c, "", "")); got != want {
			t.Errorf("%q: got %q want %q", c, got, want)
		}
	}
	// pwsh -EncodedCommand: base64 of UTF-16LE.
	u := utf16.Encode([]rune("git push origin main"))
	b := make([]byte, 2*len(u))
	for i, x := range u {
		b[2*i], b[2*i+1] = byte(x), byte(x>>8)
	}
	enc := base64.StdEncoding.EncodeToString(b)
	if got := kinds(Remote("powershell -NoProfile -EncodedCommand "+enc, "", "")); got != KindPush {
		t.Errorf("encoded command: got %q", got)
	}
}

func TestRemoteScriptsAndPackageJSON(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "packages", "web")
	os.MkdirAll(sub, 0o755)
	os.MkdirAll(filepath.Join(root, "scripts"), 0o755)
	write := func(rel, body string, mode os.FileMode) {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(rel)), []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("package.json", `{"scripts":{
		"release": "npm run build && npm publish --access public",
		"build": "tsc",
		"db:deploy": "prisma migrate deploy",
		"deploy": "./scripts/deploy.sh",
		"prepush-docs": "echo prep",
		"push-docs": "echo docs",
		"loop": "npm run loop",
		"safe": "npm publish --dry-run"
	}}`, 0o644)
	write("scripts/deploy.sh", "#!/usr/bin/env bash\nset -euo pipefail\n# git push here would be a comment\ndocker build -t x .\ndocker push registry.example.com/x:latest\n", 0o755)
	write("scripts/ship", "#!/bin/sh\ngit push --force origin main\n", 0o755)
	write("scripts/tool.py", "#!/usr/bin/env python3\nprint('git push')\n", 0o755)
	write("release.sh", "git tag v1 && git push --tags", 0o644)
	write("packages/web/package.json", `{"scripts":{"ship":"npm publish"}}`, 0o644)

	cases := []struct{ cmd, cwd, want, via string }{
		{"npm run release", root, KindPublish, "the release script in package.json"},
		{"npm run -s release", root, KindPublish, "the release script in package.json"},
		{"yarn release", root, KindPublish, "the release script in package.json"},
		{"pnpm run db:deploy", root, KindMigrate, "the db:deploy script in package.json"},
		{"bun run deploy", root, KindPublish, "scripts/deploy.sh"},
		{"npm run loop", root, "", ""},
		{"npm run safe", root, "", ""},
		{"npm run push-docs", root, "", ""},
		{"npm run build", root, "", ""},
		{"npm run missing", root, "", ""},
		{"./scripts/deploy.sh", root, KindPublish, "scripts/deploy.sh"},
		{"bash scripts/deploy.sh", root, KindPublish, "scripts/deploy.sh"},
		{"sh -e ./release.sh", root, KindPush, "release.sh"},
		{"./scripts/ship", root, KindPush, "scripts/ship"},
		{"./scripts/tool.py", root, "", ""},
		{"npm run ship", sub, KindPublish, "the ship script in package.json"},
		{"../../release.sh", sub, KindPush, "release.sh"},
	}
	for _, c := range cases {
		es := Remote(c.cmd, c.cwd, root)
		if kinds(es) != c.want {
			t.Errorf("%q in %s: got %q want %q", c.cmd, c.cwd, kinds(es), c.want)
			continue
		}
		if len(es) > 0 && es[0].Via != c.via {
			t.Errorf("%q: via %q want %q", c.cmd, es[0].Via, c.via)
		}
	}
	// A script outside the project isn't read.
	outside := filepath.Join(t.TempDir(), "x.sh")
	os.WriteFile(outside, []byte("git push\n"), 0o755)
	if es := Remote("bash "+outside, root, root); len(es) != 0 {
		t.Errorf("read a script outside the project: %+v", es)
	}
}

func TestParseHeredocs(t *testing.T) {
	p := Parse("cat <<EOF > out.txt\nrm -rf /\nEOF\necho done")
	if len(p.Segments) != 2 || p.Segments[0].Words[0] != "cat" || p.Segments[1].Words[0] != "echo" {
		t.Fatalf("segments: %+v", p.Segments)
	}
	if len(p.Segments[0].Heredocs) != 1 || p.Segments[0].Heredocs[0] != "rm -rf /\n" || p.Segments[0].Redirects[0] != "out.txt" {
		t.Fatalf("heredoc: %+v", p.Segments[0])
	}
	if !p.Dynamic {
		t.Fatal("a here-document should keep the line dynamic")
	}
	// <<- strips tabs; quoted delimiters; two documents on one line.
	p = Parse("a <<-'X'; b <<\"Y\"\n\tone\n\tX\ntwo\nY\nc")
	if len(p.Segments) != 3 || p.Segments[0].Heredocs[0] != "one\n" || p.Segments[1].Heredocs[0] != "two\n" || p.Segments[2].Words[0] != "c" {
		t.Fatalf("two documents: %+v", p.Segments)
	}
	// Arithmetic shift isn't a here-document.
	p = Parse("echo $((1<<2))\nrm -rf x")
	if len(p.Segments) != 2 {
		t.Fatalf("shift: %+v", p.Segments)
	}
	// The body still counts for the existing classifiers in the right way.
	if got := Outside("cat <<EOF\nrm -rf ~/Documents\nEOF", "/home/u/p", "/home/u/p"); len(got) != 0 {
		t.Errorf("heredoc text flagged as a deletion: %v", got)
	}
}

func TestWrapperOptions(t *testing.T) {
	cases := map[string]string{
		"sudo -u deploy rm x":    "rm",
		"sudo -Eu deploy rm x":   "rm",
		"sudo -uroot rm x":       "rm",
		"sudo --user=root rm x":  "rm",
		"nice -n 10 rm x":        "rm",
		"timeout 30 rm x":        "rm",
		"timeout -s KILL 30 rm":  "rm",
		"env -u FOO rm x":        "rm",
		"env -i PATH=/bin rm x":  "rm",
		"sudo -- rm x":           "rm",
		"npm.cmd publish":        "npm",
		"gradlew.bat build":      "gradlew",
		"FOO=1 BAR=2 nohup rm x": "rm",
	}
	for c, want := range cases {
		if got, _ := Parse(c).Segments[0].Name(); got != want {
			t.Errorf("%q: name %q want %q", c, got, want)
		}
	}
	// The wrapper fix also helps the outside-the-project check.
	if runtime.GOOS != "windows" {
		home, _ := os.UserHomeDir()
		root := filepath.Join(home, ".oops-test-project")
		if got := Outside("nice -n 5 rm -rf ~/Documents", root, root); len(got) != 1 {
			t.Errorf("nice -n 5 rm: %v", got)
		}
	}
}
