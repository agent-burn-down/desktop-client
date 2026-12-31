# Troubleshooting

Run `burndown-cli doctor` first. It checks version, config, backend reachability,
heartbeat, the daemon, agent OTEL setup, queue integrity, and the service, and
prints a one-line fix for each failing check. Exit code is 0 (pass), 1 (warn), or
2 (fail); add `--json` for machine-readable output.

## Daemon not running

`status` reports `daemon: not running`, or `doctor` fails the daemon check. Start
the service:

```
burndown-cli service start
burndown-cli service status
```

To run in the foreground instead (for example while debugging), use
`burndown-cli serve --verbose`.

## Port 8765 already in use

`serve` exits with `cannot bind 127.0.0.1:8765 (another burndown instance may be
running)`. Either a collector is already running or another process holds the
port.

```
burndown-cli service status          # is a collector already running?
lsof -iTCP:8765 -sTCP:LISTEN         # what holds the port?
```

To use a different port, point both the agents and the daemon at it:

```
burndown-cli setup --port <port>
burndown-cli service install --port <port>
```

`setup` never changes a value that is already set. If Claude Code is already
configured, first remove `OTEL_EXPORTER_OTLP_ENDPOINT` from `env` in
`~/.claude/settings.json`, or it keeps exporting to the old port.

To run in the foreground instead of as a service, use
`burndown-cli serve --port <port>`. That does not move the background service;
only `service install --port` does.

## Key rejected

`login` reports `collector key rejected`. The device-issued key was revoked or
expired before registration completed; run `burndown-cli login` again.

## Uploads paused

The backend rejected the collector key (revoked, invalid, or expired). The
collector stops uploading, keeps queueing locally, and on macOS shows a
notification, at most once a day until it recovers. `status` shows
`auth: DEGRADED`. Run `burndown-cli login`; a running daemon picks up the new key
within about five minutes and uploads the backlog.

The notification comes from `osascript`, so macOS lists it under Script Editor in
System Settings > Notifications. Check there if you never see it.

## Events dropped

The event queue holds 50,000 rows. `queue.db`, which also holds metric points and
session snapshots, is limited to 100 MB. When either limit is passed the
collector deletes delivered history first, then the oldest events that were never
uploaded. Those cannot be recovered. Over the row limit it deletes at least 512
rows at a time; over the size limit, only about as many as it takes to get back
under it.

If metric points and session snapshots take up more than 75 MB, the size limit
no longer deletes undelivered events, and `queue.db` can stay above 100 MB.
Metric points follow the same rules, but dropped ones are not counted.

The number of events dropped is logged (at most hourly while it continues), kept
across restarts, and shown as `evicted` in `status`, as `events_evicted` on
`/healthz`, and in the `doctor` queue check.

A `queue.db` created by 0.11.0 or earlier is rewritten once so that it can shrink.
This needs free disk space of about twice the file's size. If it fails, for
example because the disk is full or another process holds the database, the
collector starts anyway, logs a warning that mentions `auto_vacuum`, and tries
again on the next start.

`doctor` warns when 40,000 events are waiting. Check for a rejected key (above),
an unreachable backend, or a stopped collector.

## Agent not detected

`setup` skips an agent it cannot detect (no config directory and no binary on
`PATH`). Force it:

```
burndown-cli setup --claude
burndown-cli setup --codex
burndown-cli setup --copilot
burndown-cli setup --opencode
burndown-cli setup --all
```

## No data in the dashboard or stats

1. Confirm you restarted Claude Code and Codex after running `setup`; they read
   the OTEL settings at startup. For Copilot CLI, open a new terminal (or
   `source` your rc file) and confirm `type gh` reports a shell function; if it
   shows the plain binary, the managed block is not loaded. Copilot CLI must be
   1.0.106 or later; earlier releases silently refuse `http://` endpoints.
   `/healthz`'s `traces_received` counter (`burndown-cli status`) climbs once
   Copilot is exporting. For OpenCode, see
   [OpenCode sessions don't appear](#opencode-sessions-dont-appear).
2. Check counters:

   ```
   burndown-cli status
   ```

   `received` should climb as you use the agents, and `uploaded` should follow on
   the next flush.
3. Confirm the receiver-to-queue path directly:

   ```
   burndown-cli send-test
   ```

   A healthy run prints `send-test ok: receiver accepted 1, queued advanced by 1`.
4. Check `burndown-cli stats` for recent local usage. Note that `stats` only
   counts events already uploaded and still inside the retention window (default
   7 days), so a brand-new event appears after the next upload cycle.

## OpenCode sessions don't appear

OpenCode exports from its background service, which reads the settings only when it
starts. Run `opencode service restart`, then check that `traces_received` on
`/healthz` climbs as you use it.

If it doesn't, the session probably isn't running in that service.
`opencode --standalone` doesn't read `service.json`, and neither does the
in-process server OpenCode falls back to when the service can't start, for example
because its port is taken. `opencode service start` prints the reason. To report
from a standalone run, set `OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:8765` for
that command.

If `setup` prints `OpenCode: skipped`, OpenCode already exports to another
endpoint. Remove it with
`opencode service unset env OTEL_EXPORTER_OTLP_ENDPOINT` and run `setup` again.

Totals run slightly below OpenCode's own, because its session-title requests don't
report usage in their spans.

## Agent events show an unknown project

Repository attribution applies to new telemetry received after installing the
fixed client. The collector resolves Codex `conversation.id` and Claude Code
`session.id` values against local session metadata; it does not rewrite events
or rollups that the hosted service already ingested as `(unknown)`.

For a new Codex session, confirm its file exists below `~/.codex/sessions` (or
`~/.codex/archived_sessions`) and contains `session_meta.payload.cwd` or
`turn_context.payload.cwd`. For Claude Code, confirm the session UUID exists as
a JSONL filename below `~/.claude/projects` and its records contain `cwd`.
Missing or unreadable metadata safely leaves the project unknown without
dropping telemetry. Historical repair is deliberately out of scope for the
client: it must be performed as a separate, auditable backend migration using
the original event timestamps and session IDs, rather than mutating local queue
history.

## A directory reports as the wrong project

See what a directory reports as, and which rule decided it:

```
burndown-cli project show --path ~/work/acme
```

A directory with no Git remote is identified by a hash of its path, so moving it,
or using it on another machine, makes it a different project. Declare a name to
give it the same identity everywhere:

```
burndown-cli project set acme --path ~/work/acme
```

- Subdirectories inherit the name. A Git repository inside the directory keeps
  its own identity; declare a name on that repository to change it.
- To report part of a monorepo as its own project, declare a name on that
  subdirectory. It applies in every worktree of the repository.
- The name replaces both the project label and its key for new telemetry.
  Existing history stays under the old project, so a dashboard shows two projects
  if you rename one you already use. A session already in progress keeps its old
  project in its session summary.
- Declarations are stored by path on this machine. After moving a directory, or on
  another machine, run `project set` again with the same name.

If `git` doesn't answer within 3 seconds, for example on a hung network drive, the
collector carries on as if `git` weren't installed. The session can then report
its directory name and a path hash instead of the repository's. That result is
kept until the session file changes or the collector restarts.

`burndown-cli project unset` goes back to the automatic identity. Declared names
don't apply to Copilot CLI, whose telemetry carries no working directory.

## Copilot CLI sessions show an unknown project

Copilot CLI's telemetry carries no working directory or repository, so the
collector has nothing to resolve a project from. Run `serve --repo <name>` to
stamp a fixed project on all events if you work in a single repository.

## Logs

The service writes stdout and stderr to:

```
~/.burndown/logs/collector.out.log
~/.burndown/logs/collector.err.log
```

## Reset

To start over, log out, uninstall the service, remove local state, and re-run
the quickstart:

```
burndown-cli logout
burndown-cli service uninstall
rm -rf ~/.burndown
```

Run `logout` first. It stops the service and removes the collector key, which on
a machine with a working keychain lives in the macOS login keychain, so
`rm -rf ~/.burndown` alone does not remove it. The key is not revoked: it stays
valid on the server until it expires (after 90 days by default) unless an org
admin revokes it in the dashboard.

`logout` itself leaves queued telemetry in `~/.burndown` alone. To switch keys
without losing it, skip the other two commands:

```
burndown-cli logout
burndown-cli login
burndown-cli service start
```

Then revert the agent config changes as described in the
[README uninstall section](https://github.com/agent-burn-down/desktop-client#uninstall).
