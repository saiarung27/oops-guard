# oopsguard: undo for AI coding agents

[![CI](https://github.com/saiarung27/oops-guard/actions/workflows/ci.yml/badge.svg)](https://github.com/saiarung27/oops-guard/actions/workflows/ci.yml) [![Live demo](https://github.com/saiarung27/oops-guard/actions/workflows/demo.yml/badge.svg)](https://github.com/saiarung27/oops-guard/actions/workflows/demo.yml) [![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

Your coding agent just ran `rm -rf`, `git clean -fdx`, or `prisma migrate reset` on the wrong thing. Type `oops` and your files (and your database) come back.

![An agent deletes the source folder and .env and drops a database table; one oops brings all of it back](demo/demo.gif)

```console
$ oops
✔ Restored the state before: rm -rf src docs (claude), 12s ago (snapshot #41).
  1,204 brought back, 3 reverted, 0 removed (newer than the snapshot)
Changed your mind? oops redo
```

oopsguard hooks into **Claude Code, Codex, Cursor and Gemini CLI**. Before the agent runs a shell command, it takes a snapshot of the project folder. Before a command that can wipe a database, it takes a database backup. Before a command it can't undo at all, like a `git push`, a package publish or a migration on a shared database, it stops and asks you. It's one Go binary with no daemon and no account, and your files never leave your machine. You use it through one short command: `oops`.

## Install

macOS and Linux:

```sh
curl -fsSL https://raw.githubusercontent.com/saiarung27/oops-guard/main/install.sh | sh
oops install          # adds the hook to every agent it finds
```

Windows (PowerShell):

```powershell
irm https://raw.githubusercontent.com/saiarung27/oops-guard/main/install.ps1 | iex
oops install
```

From source (Go 1.24+): `go install github.com/saiarung27/oops-guard/cmd/oops@latest`

The install scripts download a release binary and check its SHA-256 before installing it. Every release's `checksums.txt` is signed with [Sigstore](https://www.sigstore.dev/) by the release workflow itself, and each file has a GitHub build attestation. To check a download by hand:

```sh
cosign verify-blob checksums.txt --signature checksums.txt.sig --certificate checksums.txt.pem \
  --certificate-identity-regexp '^https://github.com/saiarung27/oops-guard/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
sha256sum --ignore-missing -c checksums.txt
gh attestation verify oopsguard_linux_amd64.tar.gz --repo saiarung27/oops-guard
```

Restart running agent sessions after `oops install`. Codex asks you to trust new hooks once: run `/hooks` in Codex and approve it.

## Why

Agents run shell commands in your project all day, and you approve most of them without reading closely. Every so often one is wrong: a cleanup that deletes the source folder, a "reset" that drops the dev database, a `git checkout .` that throws away an afternoon of uncommitted work. Git only protects what you committed, and agents usually work on what you haven't committed yet.

oopsguard is a safety net for that gap. It doesn't try to guess which commands are dangerous; it snapshots before every command that could change files, and makes undoing it one word.

## Demo

Every command in the GIF above runs for real. [`demo/demo.sh`](demo/demo.sh) does the same thing in a throwaway folder, in about 20 seconds:

1. Creates a small project with a SQLite database.
2. Sends oops the same JSON Claude Code sends before `rm -rf src .env && sqlite3 app.db "DROP TABLE users"`.
3. Runs the command for real.
4. Runs `oops` and `oops db restore 1`, then shows everything is back.

The [Live demo workflow](https://github.com/saiarung27/oops-guard/actions/workflows/demo.yml) runs it on Linux and macOS for every push, checks that every file and row came back byte for byte, and records a fresh GIF you can download from the run. [`demo/gif.py`](demo/gif.py) makes the GIF.

## Commands

| Command | What it does |
|---|---|
| `oops` | Put files back the way they were before the last change. Run it again to go further back. |
| `oops redo` | Undo the last `oops`. |
| `oops list` | Snapshots, newest first, with the command each one came before. |
| `oops diff [N]` | What changed since snapshot N. |
| `oops restore N [PATH...]` | Restore snapshot N, or just some files from it. `--dry-run` shows what would change. |
| `oops snap [note]` | Take a snapshot by hand. |
| `oops db list` / `oops db restore N` | Database backups. |
| `oops run -- CMD` | Snapshot, then run CMD. For agents and scripts without hooks. |
| `oops install` / `oops uninstall` | Add or remove the hook for `claude`, `codex`, `cursor`, `gemini`. |
| `oops status` / `oops prune` | Disk use and cleanup. |

Every command takes `-C DIR` to act on another folder, including one that was deleted.

## How it works

- **Snapshots live outside the project**, in `~/.local/share/oops` (Linux and macOS) or `%LOCALAPPDATA%\oops` (Windows). Deleting the project, or `rm -rf .git`, can't delete them.
- **Content-addressed and incremental.** Each file is stored once by its SHA-256. A snapshot is a compact list of paths and hashes. Files whose size, modification time, inode and change time are unchanged aren't read again.
- **Copy-on-write where the disk supports it.** On APFS (macOS) and btrfs/XFS (Linux) new files are cloned, so a snapshot costs almost no time or space. Elsewhere they're copied.
- **Read-only commands are skipped.** `ls`, `cat`, `git status`, `grep` and about 80 other commands that can't change files don't trigger a snapshot. Anything oopsguard isn't sure about gets one.
- **Restores are safe to interrupt and to undo.** oops saves the current state before every restore (that's what `oops redo` uses), writes each file to a temporary name, checks its hash, then renames it into place. A restore that was killed halfway can simply be run again.
- **Databases.** Before a command that can destroy data (`DROP`, `TRUNCATE`, `DELETE` without `WHERE`, `prisma migrate reset`, `rails db:drop`, `manage.py flush`, `artisan migrate:fresh`, `supabase db reset`, `docker compose down -v` and the reset commands of about 15 other migration tools), oopsguard finds the database from the command, the environment and the project's `.env`, Prisma schema or Rails `database.yml`, and backs it up with `pg_dump`, `mysqldump`, `mongodump` or a SQLite copy. **If it can't make a backup, it stops and asks you** instead of letting the command run.
- **Outside the project.** If a command deletes or overwrites something outside the project folder (`rm -rf ~/Documents`), oopsguard can't undo that, so it asks you first.
- **Pushes, publishes and migrations.** Some commands change things that live on another machine, so no snapshot can bring them back. oopsguard stops and asks before:
  - `git push`, including force pushes (`--force`, `--force-with-lease`, `+branch`), `--mirror` and deleting remote branches;
  - package and image publishes: `npm`/`pnpm`/`yarn`/`bun publish`, `npm unpublish`, `cargo publish`/`yank`, `twine upload`, `uv`/`poetry`/`flit`/`hatch`/`pdm publish`, `gem push`, `docker`/`podman push` and `docker buildx build --push`, `helm push`, `dotnet nuget push`, `mvn deploy`, `gradle publish`, `dart pub publish`, `mix hex.publish`, `deno publish`, `vsce publish`, `lerna`/`changeset publish`, `semantic-release` and others;
  - database migrations: `prisma migrate deploy`/`dev` and `db push`, `rails db:migrate`/`db:rollback`, `manage.py migrate`, `artisan migrate`, `alembic upgrade`/`downgrade`, `knex`, `sequelize`, `typeorm`, `drizzle-kit`, `flyway`, `liquibase`, `diesel`, `sqlx`, `dbmate`, `goose`, `golang-migrate`, `atlas`, `supabase db push`, `ecto`, `sqitch`, `dotnet ef database update` and others. oopsguard backs the database up first. On a SQLite file, restoring that backup puts the whole file back, so the migration goes ahead without a question. On a database server (local or remote) it still asks, because `oops db restore` puts back the tables in the backup but leaves tables the migration created, and on a shared server it would also erase other people's writes. It asks too when it can't find or back up the database.

  It finds these inside chains and wrappers (`npm test && git push`, `sh -c '...'`, `sudo -u deploy ...`, `npx`, `uv run`, `bundle exec`, `$(...)`), in the `package.json` script that `npm run release` runs, and in shell scripts inside the project (`./deploy.sh`). Dry runs (`git push --dry-run`, `npm publish --dry-run`, `alembic upgrade --sql`) and words that are only text (`echo "git push"`, a commit message) don't ask. The question says what the command does and why oopsguard can't take it back:

  ```text
  oops can't undo this: `git push --force origin main` force-pushes to origin, replacing its history. Commits it overwrites on the remote may be lost for good, and anyone who already pulled them is affected.
  oops restores files in /home/you/app and its own database backups; it can't take back what this does elsewhere. Approve only if you meant to do this.
  ```

More: [how it works](docs/how-it-works.md) · [threat model and limits](docs/threat-model.md) · [FAQ](docs/faq.md) · [DESIGN.md](DESIGN.md) for full design and failure behavior.

## Speed

Measured on a copy of [microsoft/vscode](https://github.com/microsoft/vscode): 22,595 files, 532 MB, on ext4 (no copy-on-write), Linux, 4 cores. Times are for the whole hook call, as the agent sees it. Reproduce with [`scripts/bench.sh`](scripts/bench.sh).

| What | Time |
|---|---|
| First snapshot of the repo | 1.0 s |
| Snapshot when nothing changed | 85 ms |
| Snapshot after one file changed | 112 ms |
| Read-only command (`git status`) | 3 ms |
| `oops` after `rm -rf src` (15,043 files restored) | 0.8 s |

On a much bigger repo, a shallow clone of the Linux kernel (97,399 files, 2.2 GB with `.git`), same machine:

| What | Time |
|---|---|
| First snapshot | 8.9 s |
| Snapshot when nothing changed | 0.3 s |
| Snapshot after 20,000 files changed | 3.4 s |
| `oops` after `rm -rf drivers` | 5.1 s |
| `oops` after deleting everything, `.git` included | 22.8 s, exact match |

A synthetic folder of 250,000 small files takes 0.8 s per snapshot when nothing changed, with about 400 MB of memory at the peak. Each saved file is its own object, so many tiny files cost about 4 KB of disk each in the store.

The first snapshot copies everything once (on ext4 the store was 517 MB for this repo; on APFS or btrfs it's close to zero because files are cloned). After that, a snapshot only reads files that changed. What made the difference, measured on this repo:

- **Skipping read-only commands** removes the snapshot entirely for most agent commands.
- **A stat cache** (size, mtime, inode, ctime) means unchanged files aren't read. Files changed within 2 seconds of the previous snapshot are always re-read, because their timestamps can't be trusted yet.
- **A binary index** of the newest snapshot loads in about 10 ms instead of 80 ms for compressed JSON.
- **Parallel directory walking, hashing and restoring.** The restore above took 4.6 s before it was parallel.

What we tried and didn't ship: path-scoped snapshots based on parsing the command (easy to get wrong when commands call scripts), hard links instead of copies (an in-place edit would change the snapshot too), reusing `.gitignore` (it usually lists `.env`, which is exactly what you'd want back) and a background file watcher (can miss events, and a daemon is one more thing to break).

## Platforms

| | Linux | macOS | Windows |
|---|---|---|---|
| Snapshots and restore | ✔ | ✔ | ✔ |
| Copy-on-write | btrfs, XFS, bcachefs | APFS | not yet: plain copies |
| Hooks run from | bash, zsh, sh | bash, zsh | Git Bash, PowerShell, cmd |
| Case-insensitive file names | n/a | ✔ | ✔ |
| Files locked by another program | n/a | n/a | retried, then reported |
| Symlinks | ✔ | ✔ | needs Developer Mode, like Git |
| Permissions | full mode bits | full mode bits | read-only flag only |

Windows is the least tested platform: CI runs the full test suite there, but I haven't used it on a real Windows machine with each agent yet. Windows snapshots don't use ReFS/Dev Drive block cloning yet, so they use more disk space.

## What oopsguard doesn't do

Honest limits, so you know when not to rely on it:

- **Ignored folders aren't snapshotted:** `node_modules`, `.venv`, `.next`, `target` (Rust) and other folders that a package manager can rebuild. Add `!node_modules/` to a `.oopsignore` file to include one. Files over 256 MB are skipped too (`OOPS_MAX_FILE_MB`), except git's own pack files, so a deleted `.git` always comes back whole. If a skipped file is gone when you restore, `oops` lists it.
- **Only the project folder.** The project is the nearest folder with `.git` (or the agent's working folder). Changes elsewhere aren't saved; oopsguard asks before deletions it can see outside the project, but it can't see what a script does internally.
- **Most network side effects.** oopsguard asks before the pushes, publishes and migrations it recognizes (see above), but it can't undo them, and it doesn't recognize deploys, API calls, emails, `make release` targets or programs that push from inside their own code. A push in a Makefile or a compiled tool isn't seen; one in a `package.json` script or a shell script in the project is.
- **Remote and production databases need the dump tool installed** (`pg_dump`, `mysqldump`, `mongodump`) and the credentials in your environment or `.env`. Backups don't keep passwords, so `oops db restore` needs them again. If oops can't back up a database, it asks before the command runs; it can't back up a database it can't find, such as one reached only from inside a script.
- **Snapshots are taken before each command, not during it.** If a long command half-finishes and the agent keeps working, `oops` goes back one command at a time.
- **"Ask" isn't supported by Codex and Cursor hooks.** There, oopsguard blocks the risky command and tells the agent to ask you; you run it yourself, or set the variable the message names (`OOPS_OUTSIDE=allow`, `OOPS_DB=off` or `OOPS_REMOTE_ALLOW=...`).
- **oopsguard fails open.** If oopsguard itself breaks (disk full, permission problem), the command still runs and the agent sees a note. Set `OOPS_STRICT=1` to block commands when a snapshot fails.
- **It's a safety net, not a backup.** Snapshots are on the same disk as your project, and old ones are deleted (newest 200 kept, nothing older than 14 days).

## Settings

| Variable | Default | Meaning |
|---|---|---|
| `OOPS_HOME` | see above | Where snapshots and backups are kept |
| `OOPS_KEEP`, `OOPS_KEEP_DAYS` | 200, 14 | How many snapshots to keep per project |
| `OOPS_MAX_FILE_MB`, `OOPS_MAX_FILES` | 256, 300000 | Size limits |
| `OOPS_DB` | on | `off` turns off database backups |
| `OOPS_DB_TIMEOUT` | 90 | Seconds to wait for a database dump |
| `OOPS_OUTSIDE` | ask | `allow` or `deny` for deletions outside the project |
| `OOPS_REMOTE` | ask | `allow` or `deny` for pushes, publishes and migrations |
| `OOPS_REMOTE_ALLOW` | none | Never ask about these, comma-separated: `git-push`, `publish`, `migrate`, or a tool name (`npm`, `docker`, `cargo`, `prisma`, `alembic`...) |
| `OOPS_MIGRATIONS` | auto | `ask` also asks before migrations on a SQLite file |
| `OOPS_STRICT` | off | `1` blocks commands when a snapshot fails |
| `OOPS_DISABLE` | off | `1` turns oopsguard off |

## Similar projects

Other people have had the same idea, including [oops-agent](https://github.com/theturuk/oops-agent), [peaktwilight/agent-undo](https://github.com/peaktwilight/agent-undo) and [unwreck](https://github.com/ayushdoesdev/unwreck). oopsguard focuses on database backups, the four main agents, Windows support and restore safety.

## Contributing

Bug reports and pull requests are welcome; [CONTRIBUTING.md](CONTRIBUTING.md) says how to run the tests, including against real databases. Please report security problems privately, as [SECURITY.md](SECURITY.md) describes.

## License

MIT
