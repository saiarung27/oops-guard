# How oopsguard works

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

The details, including the threat model and what happens when things fail, are in [DESIGN.md](../DESIGN.md).

See also [DESIGN.md](../DESIGN.md) for the full design and failure behavior.
