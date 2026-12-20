# oopsguard design notes

This document explains what oopsguard (command: `oops`) protects against, how it stores and restores data, and how it behaves when something goes wrong. The code is the final word; this is the reasoning behind it.

## 1. Threat model

**In scope: an honest agent making a destructive mistake.** The agent runs a shell command through its normal tool, the user (or an auto-approve rule) lets it run, and the command deletes or overwrites files or database data that the user wanted. Examples: `rm -rf` on the wrong folder, `git clean -fdx`, `git checkout .`, `git reset --hard`, a script that rewrites files, `prisma migrate reset` against the wrong database, `DROP TABLE` in a `psql -c`.

**Partly in scope:**

- *Deletions outside the project.* oops can't snapshot your whole disk. It parses the command for paths that `rm`, `mv`, `Remove-Item`, `find -delete`, `rsync --delete`, `dd of=`, redirects and similar would touch, and asks before any that resolve outside the project (temp folders excepted). A command that hides its targets (a script, `eval`, `xargs` fed by another program) can't be seen.
- *Databases.* Covered when oops can find the database and has the dump tool. Detection is pattern-based (section 6), so a destructive statement built at runtime inside a program isn't seen.
- *Pushes, publishes and migrations.* oops can't undo a `git push`, a package or image publish, or a migration on a shared database, so it asks before the ones it recognizes (section 6a). It can't see one that a program does from inside its own code.

**Out of scope:**

- *A malicious agent or prompt injection trying to evade oops.* A determined attacker can edit the hook config, delete `~/.local/share/oops`, or do its damage through a channel oops doesn't watch (file edit tools, network calls). oops is a seatbelt, not a sandbox; use the agent's sandboxing for hostile code.
- *Undoing side effects outside the machine:* pushes, publishes, deploys, API calls, emails, payments. oops asks before the pushes, publishes and migrations it recognizes; it can't take them back.
- *Edits made through the agent's own file-editing tools* (not the shell). These are usually small and reviewable, and most agents already have checkpoints for them. Shell commands are where the large, silent damage happens. A future version can hook file edit tools too.
- *Disk failure.* Snapshots are on the same disk. Use real backups.

## 2. Where oops runs

Each agent runs `oops hook <agent>` before a shell command, sending JSON on stdin (the command and the working folder). oops:

1. Finds the project root: the nearest folder above the working folder containing `.git`, otherwise the working folder. If that's `/` or the user's home folder, it doesn't snapshot (that would be enormous) and leaves a note.
2. Skips commands that can't change files. A small shell parser splits the line into commands (`;`, `&&`, `||`, `|`, subshells), strips wrappers (`env`, `sudo`, `time`, `nohup`...) and checks each command against an allow-list of read-only programs, with argument checks for programs that are sometimes read-only (`git status` yes, `git checkout` no; `find` yes, `find -delete` no; `sed` yes, `sed -i` no). Any output redirection, command substitution or unknown program means "might write", and the snapshot happens. The parser only needs to be right in one direction: calling a read-only command "might write" costs ~85 ms; the reverse would lose data, so the list is deliberately short.
3. Takes the snapshot, takes a database backup if needed, and checks for effects it can't undo: deletions outside the project, pushes, publishes and migrations. All of these go into one question.
4. Answers in the agent's format. When oops is happy it outputs nothing (or `{}` for Gemini), so the agent's own permission rules still apply: oops never auto-approves anything.

**Fail open, loudly.** If oops itself fails (store unwritable, disk full), the command is allowed and a note goes to stderr, which the agents show. Blocking the user's work because the safety net broke would make people uninstall it. `OOPS_STRICT=1` flips this.

The one exception is databases: if a command looks able to destroy database data and oops can't back it up, it asks (Claude Code) or blocks with an explanation (Codex, Cursor and Gemini CLI, which can't ask from a hook). A file snapshot failure is rare and visible; a silent unbackupable `DROP DATABASE` is exactly the case oops exists for.

## 3. The store

```
$OOPS_HOME/
  objects/ab/cdef...            file contents, named by SHA-256
  projects/<name>-<hash>/
    project.json                 the project root path
    lock                         held during snapshot and restore
    snaps/000041-<time>.m        manifest (compressed)
    snaps/000041-<time>.json     metadata: command, agent, counts, timing
    index/000041-<time>.bin      uncompressed copy of the newest manifest
    state.json                   what the last restore did (for redo and repeated oops)
    db/                          database backups and their metadata
    events.jsonl                 log of database backups
```

**Outside the project.** `rm -rf project` or `rm -rf .git` can't reach the snapshots. oops refuses to use a store inside the project it's protecting.

**Content addressing.** A file's contents are stored once under their SHA-256, however many snapshots or projects contain them. Objects are never modified after being written (they're written to a temp name, renamed into place and made read-only). Objects aren't fsynced one by one, which would make the first snapshot of a big repo several times slower; if a power cut truncates one, the restore's hash check catches it and leaves that file alone.

**Copies, not hard links.** Hard-linking objects to project files would be instant, but many tools edit files in place (`>>`, `sed -i` on some systems, editors that don't use atomic saves), which would change the snapshot through the link. A test (`TestInPlaceEditDoesNotCorruptSnapshot`) guards this.

**Copy-on-write.** Where the filesystem supports it, objects are created with `clonefile` (APFS) or the `FICLONE` ioctl (btrfs, XFS, bcachefs). The clone shares disk blocks with the original until one of them is changed, so it's both a true copy and nearly free. On other filesystems, or when the store is on a different volume from the project, oops falls back to a streaming copy that hashes as it copies. Windows currently always uses the streaming copy.

**Manifests.** A snapshot is a sorted list of entries: path, type (file, folder, symlink, or "present but not saved"), mode, size, mtime, inode, ctime, hash or link target. The binary format is front-coded (each path stores only the suffix that differs from the previous one) with varints and raw 32-byte hashes, ends with an `END` trailer so truncation is detected, and is deflate-compressed on disk. The newest manifest is also kept uncompressed in `index/` because every snapshot reads it. On the 22,595-file test repo this took manifest loading from ~80 ms (gzipped JSON) to ~10 ms.

**Atomic writes.** Every manifest and metadata file is written to a temp file, fsynced and renamed. A crash leaves either the old state or the new one. The metadata file is written last, so a snapshot without metadata is invisible.

**Locking.** One snapshot or restore per project at a time, using an operating-system lock on the project's `lock` file (`flock` on Unix, `LockFileEx` on Windows). The kernel releases it when the process exits, so an oops run that is killed or crashes can't leave the project locked. (An earlier version used an `O_EXCL` lock file, and killing a run left every later hook waiting; `TestKilledHalfway` covers this.) Waiting is capped at 60 seconds, after which the hook fails open.

## 4. Taking a snapshot

1. Walk the project in parallel (up to 32 workers), skipping ignored folders: built-in defaults for rebuildable folders (`node_modules`, `.venv`, `.next`, `target` when there's a `Cargo.toml`...) plus a `.oopsignore` with gitignore-style patterns and `!` to re-include. `.gitignore` is not used, because it typically lists `.env` and other local files that are exactly what you'd want back. `.git` is included: losing it means losing history.
2. For each file, reuse the previous snapshot's hash if size, mtime, inode and ctime all match **and** the file's mtime and ctime are at least 2 seconds older than the start of the previous snapshot. The second condition handles the "racy git" problem: a file modified in the same clock tick as the previous scan can have its contents change without its timestamp changing, so it's re-read.
3. Hash and store the remaining files in parallel. Files that can't be read (permissions, Windows locks), files over `OOPS_MAX_FILE_MB` (except git's read-only object and pack files, which git never changes, so they are copied once and reused; without them a restored `.git` is broken), and fifos, sockets and devices (never opened, since reading a fifo blocks) are recorded as **present but not saved**, and the hook lists them in its note. If a readable file can't be *written to the store* (disk full, quota, I/O error), the whole snapshot fails instead, so a full disk is never mistaken for an unreadable file. This matters: if they were simply left out, a restore would think they didn't exist and delete them.
4. If the result is identical to the previous automatic snapshot, don't write a new one; just append the command to the previous snapshot's list. An agent running `npm test` 40 times makes one snapshot, not 40.
5. Prune if the project has more than `OOPS_KEEP + 20` snapshots.

## 5. Restoring

`oops` picks the most recent automatic snapshot that differs from the current files. Snapshots identical to the current state are skipped because they were taken after the damage (the agent kept running commands). Running `oops` again steps one snapshot further back; `state.json` remembers where the last restore went, and is ignored once a newer snapshot exists.

A restore:

1. **Takes a snapshot of the current state first** (kind `pre-restore`). That's what `oops redo` restores, so a restore never loses anything, even if it was the wrong one.
2. Computes the difference between the current state and the target.
3. Deletes paths the target doesn't have, deepest first. Never deletes "present but not saved" paths. Leaves folders that still contain ignored content (for example a `node_modules` inside a folder that didn't exist in the snapshot).
4. Creates folders (temporarily writable), then writes files and symlinks in parallel. Each file is copied from the store to a temp name in its destination folder, **its hash is checked against the manifest**, its mode and mtime are set, and it's renamed over the destination. A corrupt or missing object is reported and the existing file is left alone.
5. Before writing under any folder, resolves the nearest existing folder through symlinks and refuses if it lands outside the project. Without this, an agent that replaced `src/` with a symlink to `~` would make the restore write into your home folder.
6. Applies folder modes last, so read-only folders can be filled first.
7. Reports any paths it couldn't restore. It doesn't stop at the first problem: restoring 14,999 of 15,000 files and naming the one is more useful than restoring none.

**Interrupted restores.** If a restore is killed, the project is partly restored and may contain `.oops-tmp-*` files. These are never included in snapshots, and the next restore (which holds the lock, so no other restore is running) deletes them. Running `oops` again restores the same target, because the half-restored state still differs from it. `TestInterruptedRestoreCanBeRerun` covers this.

**Windows specifics.** Renames and deletes retry a few times with backoff, because antivirus scanners and editors briefly hold files open, and clear the read-only attribute, which otherwise blocks replacing a file. Paths are stored with `/` and converted on use. Case-only renames (`README.md` → `readme.md`) are handled on case-insensitive filesystems (macOS, Windows) by deleting before creating.

## 6. Databases

**Detection.** Two kinds of rules:

- *Tool commands* that drop or reset a database: `dropdb`, `prisma migrate reset`, `prisma db push --force-reset`, `rails db:drop/reset/...`, `manage.py flush`, `artisan migrate:fresh`, `supabase db reset`, `drizzle-kit drop`, `alembic downgrade`, `flyway clean`, `docker compose down -v`, `docker volume rm`, and others.
- *SQL* (`DROP`, `TRUNCATE`, `DELETE`/`UPDATE` without `WHERE`, `ALTER TABLE ... DROP`, Mongo `.drop()`, Redis `FLUSHALL`), only when the command runs a database client or an inline script (`psql`, `mysql`, `sqlite3`, `mongosh`, `python -c`, `node -e`...). Without that condition, a commit message mentioning `DROP TABLE` would trigger it. SQL files passed with `-f`, `<` or `.read` are read and checked too.

**Finding the database,** in order: a connection URL in the command; `psql`/`mysql`/`sqlite3` flags; `DATABASE_URL` and similar variables in the environment, then `.env`, `.env.local`, `.env.development(.local)`; Laravel `DB_*` variables; the Prisma schema; Rails `config/database.yml`; common SQLite file names; `PG*` variables.

**Backing up:** `pg_dump --format=custom`, `mysqldump --single-transaction --routines --triggers`, the SQLite online backup (or a file copy with its WAL), `mongodump --archive --gzip`. Dumps have a timeout (`OOPS_DB_TIMEOUT`, default 90 s) so a hung connection can't hang the agent forever. Passwords are passed through environment variables, never on the command line, and never stored: the recorded target has the password masked.

**Restoring** is always explicit (`oops db restore N`) and asks for confirmation, because it overwrites a live database. Postgres uses `pg_restore --clean --if-exists` and recreates the database first if it was dropped. SQLite saves the current file before replacing it.

**Tested:** a real Postgres 16 `DROP DATABASE` → backup → restore round trip, and SQLite end to end. MySQL and Mongo paths are implemented but only tested for argument construction and failure handling, not against a live server.

## 6a. Pushes, publishes and migrations

Some commands change things on another machine: `git push` changes a remote, `npm publish` puts a version on a registry that usually can never be reused, `prisma migrate deploy` changes a database that other people and running apps use. No local snapshot can undo those, so oops treats them like a database it can't back up: it stops and asks (Claude Code), or blocks with an explanation that names the setting to allow it (Codex, Cursor and Gemini CLI). The message says what the command does and why oops can't take it back.

**Reading the command.** Detection works on the parsed command (section 2), never on raw text, so `echo "git push"`, `git commit -m "npm publish"` and a here-document's body are text, not commands. It looks through:

- chains and pipes (`;`, `&&`, `||`, `|`, newlines), command substitution (`$(...)`, backticks, `<(...)`);
- prefixes and wrappers with their options: `FOO=1`, `env -u X -C dir`, `env -S '...'`, `sudo -u deploy`, `nice -n 10`, `timeout 60`, `nohup`, `time`, `command`, `exec`;
- shells and launchers: `sh -c`/`bash -lc`/`zsh -c`/`fish -c`, `bash <<EOF`, `cmd /c`, `powershell -Command` and `-EncodedCommand`, `npx`/`bunx`/`pnpm exec`/`yarn dlx`/`npm exec`, `pnpm <bin>`/`yarn <bin>`, `uv run`/`uvx`/`poetry run`/`pipx run`, `bundle exec`, `python -m`, `python manage.py`, `php artisan`, `dotenv --`, `op run --`, `doppler run --`, `mise exec --`, `direnv exec`;
- `npm run X`, `yarn X`, `pnpm X` and `bun run X`: the script in the nearest `package.json` (inside the project), with its `pre` and `post` scripts;
- shell scripts the command runs (`./deploy.sh`, `bash scripts/release`), when they're text files under 1 MB inside the project. Scripts outside the project aren't read.

Nesting is bounded (8 levels, 10,000 simple commands), so a script that runs itself can't loop.

**What it recognizes.** `git push` (and `git subtree push`), with force pushes (`-f`, `--force`, `--force-with-lease`, `--mirror`, `+refspec`) and deletions (`--delete`, `:branch`) described as such; about 40 publish commands across npm, Cargo, PyPI, RubyGems, container registries, Helm, NuGet, Maven, Gradle, pub.dev, Hex, JSR and editor marketplaces; and the forward and rollback commands of about 25 migration tools. Dry runs and help (`--dry-run`, `-n`, `--sql`, `--pretend`, `--plan`, `--create-only`, `--help`) are not effects. The lists are in `internal/classify/remote.go`; each entry has tests for what should and shouldn't ask.

**Migrations get a backup first.** oops finds the database the same way as for destructive commands and backs it up once per command. Then:

| Database | What oops does |
|---|---|
| SQLite file, and the backup worked | Goes ahead with a note naming the backup. `oops db restore N` puts the whole file back, which undoes the migration exactly. |
| A server on this machine (localhost, loopback, Unix socket) | Asks. The backup exists, but `oops db restore` puts back only the tables in it (`pg_restore --clean`, `mysqldump`'s `DROP TABLE`), so tables the migration created stay. |
| A server anywhere else, a `+srv` cluster or several hosts | Asks, for the same reason, and because restoring would also erase what others wrote since. |
| Can't find the database, can't back it up, or `OOPS_DB=off` | Asks, and says why. |

`OOPS_MIGRATIONS=ask` makes SQLite migrations ask too. SQLite URLs follow SQLAlchemy's convention (`sqlite:///app.db` is relative to the project, `sqlite:////abs/app.db` absolute) and `file:` URLs RFC 8089.

**Settings.** `OOPS_REMOTE=allow|deny` turns the questions off or into blocks. `OOPS_REMOTE_ALLOW` lists kinds (`git-push`, `publish`, `migrate`) or tools (`npm`, `docker`, `prisma`...) that never ask; migrations are still backed up. Like the other settings, these are environment variables, so they can be set per shell, per project (direnv) or in the agent's own environment settings.

## 7. Storage and cleanup

- Keep the newest `OOPS_KEEP` (200) snapshots per project, and nothing older than `OOPS_KEEP_DAYS` (14 days). The newest snapshot is never pruned.
- Objects are garbage collected with mark and sweep across all projects. **GC refuses to run if any manifest can't be read**, since it can't know which objects that manifest needs. Objects newer than an hour are kept, so a snapshot being written concurrently isn't swept.
- Database backups: the newest 20 per project are kept, none older than 14 days, and the newest one always.
- `oops status` shows disk use. Deleting `$OOPS_HOME` removes everything.

## 8. Failure modes

| What happens | What oops does |
|---|---|
| Disk full during a snapshot | Temp files are removed, the snapshot isn't recorded, the command runs (fail open) with a note. |
| oops crashes or is killed during a snapshot | No metadata file is written, so the snapshot doesn't exist. Leftover objects are valid and reused or collected. |
| Killed during a restore | Rerun `oops`; temp files are cleaned up; `oops redo` still has the pre-restore state. |
| Two agents in the same project | The lock serializes them. |
| oops killed mid-snapshot or mid-restore | The OS lock is released; half-written objects are ignored and removed by `oops prune` after an hour; rerunning the restore finishes it. |
| A file changes while being snapshotted | Its hash is of the bytes actually copied, so the snapshot is internally consistent. It may not match the exact instant the command started. |
| Corrupt object in the store | Detected by hash on restore; that file is reported and left alone. |
| Corrupt manifest | That snapshot is reported unreadable and skipped; GC refuses to run. |
| Project deleted along with the shell's working folder | `oops` matches the deleted path against known projects; or use `oops -C path`. |
| Project or file too big | Over `OOPS_MAX_FILES`: no snapshot, with a note. Over `OOPS_MAX_FILE_MB`: that file is "present but not saved", and if it is missing after a restore, the restore lists it. |
| Hook config file is invalid JSON | `oops install` refuses to rewrite it. It saves a `.oops-backup` of the original the first time it edits a file. |

## 9. Testing

- Unit tests for the parser, classifier, database detection and target resolution, manifest encoding.
- Tables of pushes, publishes and migrations that must ask, and of near misses that must not (dry runs, `echo`, commit messages, here-documents, `git stash push`, `npm pack`, `publishToMavenLocal`, `migrate status`...), including chained, wrapped, nested-shell, encoded-PowerShell, `package.json` script and script-file forms. The fuzz test runs this detector too.
- End-to-end: each agent's hook stops a push, a publish (direct and through an npm script) and a remote migration; a real `git push` to a real bare remote through `oops run` doesn't happen on "n" and does on "y"; a local SQLite migration is backed up and goes ahead; against a real Postgres server (CI service), a migration is backed up and then asks.
- Store tests for every failure mode above that can be simulated: interrupted restores, corrupt objects and manifests, symlink escapes, read-only files and folders, unreadable and oversized files, case-only renames, concurrent snapshots, 10,000-file folders.
- End-to-end tests that build the binary, send each agent's real hook JSON, wreck the project and run `oops`; install into a fake home and run the installed hook command through a shell.
- Database tests with live round trips against real Postgres, MySQL, MariaDB and MongoDB servers (CI runs all four as services and fails if any of these tests is skipped), both directly and through each agent's hook.
- Real destructive commands (`rm -rf`, `git reset --hard`, `git clean -fdx`, `git checkout .`, `mv`, `find -delete` and more) run through each of the four agents' hooks against a real git repo with uncommitted work, ignored files, symlinks, binaries and a nested repo, then checked byte for byte after `oops`.
- Edge cases: fifos, odd file names, very deep folders, symlink loops, a 150 MB file and a 1 TB sparse file, 24 agents at once, processes killed halfway through a snapshot or restore, a full disk, restores over files that changed shape.
- Stress runs on the Linux kernel and on 250,000 small files (numbers in the README).
- CI runs everything with the race detector on Linux, macOS and Windows.
