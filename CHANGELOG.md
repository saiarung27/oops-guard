# Changelog

## Unreleased

- Stops and asks before commands whose effects live outside the project and can't be undone locally: `git push` (force pushes called out), package and image publishes (npm, pnpm, yarn, bun, Cargo, PyPI tools, RubyGems, Docker and Podman, Helm, NuGet, Maven, Gradle, pub.dev, Hex, JSR and more) and database migrations (Prisma, Rails, Django, Laravel, Alembic, Knex, Sequelize, TypeORM, Drizzle, Flyway, Liquibase, diesel, sqlx, dbmate, goose, golang-migrate, Atlas, Supabase, Ecto, sqitch, EF Core and more). Migrations are backed up first; one on a SQLite file (which the backup fully restores) then goes ahead, one on a database server asks.
- Finds them in chains, `sh -c`, `cmd /c`, `pwsh -Command`, `npx` and other launchers, `sudo`/`env` prefixes, `$(...)`, `package.json` scripts and shell scripts in the project. Dry runs and quoted text don't ask.
- New settings: `OOPS_REMOTE`, `OOPS_REMOTE_ALLOW`, `OOPS_MIGRATIONS`.
- One question now covers everything a command would do that oops can't undo (deletions outside the project included), and Codex, Cursor and Gemini CLI are told the exact setting that allows it.
- The command parser understands here-documents and here-strings (their text is no longer read as commands) and wrapper options such as `sudo -u user`, `nice -n 10` and `timeout 60`.
- The event log stores commands with passwords and tokens masked, like everything else oops saves.
- `DATABASE_URL=sqlite:///app.db` (SQLAlchemy, Django, Flask) is read as a file in the project, not at the disk root, so oops can back it up.

## 0.1.0 (2026-12-11)

First public release.

- Snapshots the project before every shell command an agent runs, in Claude Code, Codex, Cursor and Gemini CLI. Read-only commands are skipped.
- `oops` restores the latest change, `oops restore N` any snapshot, `oops redo` undoes a restore.
- Database backups before destructive commands for Postgres, MySQL, MariaDB, SQLite and MongoDB, restored with `oops db restore N`.
- Copy-on-write snapshots on APFS, btrfs and XFS; a stat cache so an unchanged project costs one directory walk.
- Passwords and tokens in commands are replaced by `xxxxx` before anything is saved.
- Linux, macOS, Windows and FreeBSD, amd64 and arm64.
