# FAQ

**Is this a backup?** No. Snapshots live on the same disk as your project and old ones are deleted (newest 200, nothing older than 14 days). It is an undo button for agent mistakes, not disaster recovery.

**Does it slow my agent down?** Read-only commands skip snapshots entirely (about 3 ms). A snapshot with nothing changed measured 85 ms on a 22,595-file repo; see the Speed section in the [README](../README.md).

**What if oopsguard itself breaks?** It fails open: the command still runs and the agent sees a note. Set `OOPS_STRICT=1` to block commands when a snapshot fails.

**Can it undo a `git push` or a publish?** No — those change things on another machine. oopsguard stops and asks before the pushes, publishes, and migrations it recognizes. See [how it works](how-it-works.md).

**Which agents?** Claude Code, Codex, Cursor, and Gemini CLI hooks. "Ask" is not supported by Codex and Cursor hooks; there oopsguard blocks and tells the agent to ask you.

**Where are snapshots stored?** Outside the project: `~/.local/share/oops` on Linux/macOS, `%LOCALAPPDATA%\oops` on Windows, so deleting the project cannot delete them.
