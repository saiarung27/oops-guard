# Threat model and limits

What oopsguard protects against: an AI coding agent (or a script it runs) deleting, overwriting, or corrupting files and local databases in your project, and commands whose effects leave the machine (pushes, publishes, migrations) running without you seeing them first.

What it does not protect against is listed honestly below — read this before relying on it.

## Limits

Honest limits, so you know when not to rely on it:

- **Ignored folders aren't snapshotted:** `node_modules`, `.venv`, `.next`, `target` (Rust) and other folders that a package manager can rebuild. Add `!node_modules/` to a `.oopsignore` file to include one. Files over 256 MB are skipped too (`OOPS_MAX_FILE_MB`), except git's own pack files, so a deleted `.git` always comes back whole. If a skipped file is gone when you restore, `oops` lists it.
- **Only the project folder.** The project is the nearest folder with `.git` (or the agent's working folder). Changes elsewhere aren't saved; oopsguard asks before deletions it can see outside the project, but it can't see what a script does internally.
- **Most network side effects.** oopsguard asks before the pushes, publishes and migrations it recognizes (see above), but it can't undo them, and it doesn't recognize deploys, API calls, emails, `make release` targets or programs that push from inside their own code. A push in a Makefile or a compiled tool isn't seen; one in a `package.json` script or a shell script in the project is.
- **Remote and production databases need the dump tool installed** (`pg_dump`, `mysqldump`, `mongodump`) and the credentials in your environment or `.env`. Backups don't keep passwords, so `oops db restore` needs them again. If oops can't back up a database, it asks before the command runs; it can't back up a database it can't find, such as one reached only from inside a script.
- **Snapshots are taken before each command, not during it.** If a long command half-finishes and the agent keeps working, `oops` goes back one command at a time.
- **"Ask" isn't supported by Codex and Cursor hooks.** There, oopsguard blocks the risky command and tells the agent to ask you; you run it yourself, or set the variable the message names (`OOPS_OUTSIDE=allow`, `OOPS_DB=off` or `OOPS_REMOTE_ALLOW=...`).
- **oopsguard fails open.** If oopsguard itself breaks (disk full, permission problem), the command still runs and the agent sees a note. Set `OOPS_STRICT=1` to block commands when a snapshot fails.
- **It's a safety net, not a backup.** Snapshots are on the same disk as your project, and old ones are deleted (newest 200 kept, nothing older than 14 days).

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
