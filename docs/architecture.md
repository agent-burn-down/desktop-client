# Architecture

The collector is a single daemon (`burndown-cli serve`) with a linear pipeline.
Claude Code, Codex, Copilot CLI, and OpenCode export OTLP telemetry to a loopback
endpoint; the daemon
normalizes it to metadata, queues it durably, and uploads it to the backend.

```mermaid
flowchart LR
    A["Claude Code / Codex"] -->|"OTLP logs over HTTP<br/>127.0.0.1:8765/v1/logs"| R[receiver]
    C["Copilot CLI / OpenCode"] -->|"OTLP traces over HTTP<br/>127.0.0.1:8765/v1/traces"| R
    R --> N[normalize]
    N --> F[filter]
    F --> Q[("event + session queues<br/>~/.burndown/queue.db")]
    Q --> U[uploader]
    U -->|"POST /ingest/v1/events<br/>POST /ingest/v1/sessions"| B["collector.agentburndown.com"]
```

## Stages

**receiver** — binds `127.0.0.1:8765` and accepts OTLP/HTTP JSON batches at
`/v1/logs` (Claude Code, Codex), `/v1/metrics`, and `/v1/traces` (Copilot CLI, OpenCode). It refuses to bind any non-loopback address, so telemetry never
leaves the machine unencrypted or reaches the network. `setup` also writes a
random per-installation token into the agents' `OTEL_EXPORTER_OTLP_HEADERS`;
the receiver validates it when present but currently still accepts a request
with no token (tolerate phase), counting it under `/healthz`'s
`token_missing` so a future release can safely start requiring it.

**normalize** — flattens each OTLP log record into a `NormalizedEvent` built from
a fixed metadata allowlist (see [Privacy](privacy.md)). Records without a usable
event name are dropped; free text is never copied.

Copilot CLI spans take the same path after conversion: each `chat` span becomes
a `copilot.api_request` with model and token usage, each `execute_tool` span a
`copilot.tool_result`, and the `github.copilot.session.shutdown` span event a
`copilot.session.end` that closes the session summary. `invoke_agent` spans
produce no event of their own because their token totals repeat the `chat`
spans beneath them. Copilot omits `gen_ai.conversation.id` from `execute_tool`
spans, so the daemon keeps a bounded trace-id → session map (4,096 traces) to
attribute tool calls that arrive in a later export batch than their chat span.
Copilot telemetry carries no working directory, so Copilot events have no
`repo` unless `serve --repo` is set.

OpenCode traces its whole server, hundreds of spans per prompt, and two of them
become events: `SessionStep.attempt` (one LLM request) becomes an
`opencode.api_request`, and `Tool.execute` an `opencode.tool_result`. The rest are
dropped and show up in the `received` counter. OpenCode counts cached tokens
inside its input tokens, so they are subtracted. A cost of zero from OpenAI or
Anthropic is treated as a subscription login and left unset, so the backend
estimates list price; any other zero, such as an Ollama model, is kept. These are
OpenCode's internal span names, so a future release could rename them.

For agent logs, the daemon resolves the session id against local metadata. Codex
uses `~/.codex/sessions/**/*.jsonl` and archived sessions; Claude Code uses
`~/.claude/projects/**/*.jsonl`; OpenCode uses the `session_v2` table in
`~/.local/share/opencode/opencode.db`, opened read-only. Only session ids and
working directories are read. The latest working directory is preferred, Git worktrees are collapsed to
their common repository, known agent worktree layouts are collapsed even after
deletion, and non-Git directories use their directory name as the project key.
A name declared with `project set` replaces all of that for its directory. Names
are kept in `~/.burndown/projects.json`, not `config.json`, because the daemon
rewrites `config.json` while it runs; the daemon picks up a change without a
restart.
Only that project label and a `repo_key` (see
[Repository identity](privacy.md#repository-identity)) are attached before
queueing. Missing or unreadable metadata leaves both unset and does not drop the
event. Each `git` call is limited to 3 seconds.

**filter** — drops events that are not worth uploading and enforces the metadata
contract before anything reaches the queue.

The session accumulator reads the complete normalized metadata batch immediately
before that noise filter. Token-bearing noise is uploaded only as aggregate
rollups, while the session summary retains its per-session token contribution;
the two totals therefore reconcile for telemetry observed by the daemon.

**queue** — a local SQLite database (`~/.burndown/queue.db`) that persists events
across restarts and network outages. Uploaded rows are retained for the
configured window (default 7 days) so `stats` can summarize local usage, then
pruned. The database uses incremental auto-vacuum so the file shrinks when rows
are removed. The same database stores one revisioned, retry-safe metadata-only
snapshot per observed session.

Events and metric points are each limited to 50,000 rows, and session snapshots
to 10,000. The three also share a 100 MB size limit. Over that limit, an event or
metric enqueue removes delivered rows of its own kind first. It removes
undelivered ones only if the rest of the database is 75 MB or less, so each queue
keeps about 25 MB. Session snapshots are never removed for size. The file can
therefore stay above 100 MB, where the row limits bound it.

**uploader** — drains the queue to `POST /ingest/v1/events` on the cadence set by
the backend policy (`flush_interval_seconds`, `max_batch_size`), which the daemon
refreshes on each heartbeat. It also uploads session snapshots to
`POST /ingest/v1/sessions`; revision-aware acknowledgements keep a newer local
snapshot pending if an older revision was in flight.

When heartbeat policy explicitly enables sanitized inventory, a separate
worker discovers allowlisted display metadata and posts a replace-only snapshot
to `POST /ingest/v1/inventory`. This worker has independent retry/backoff so an
inventory outage cannot delay event, metric, or session delivery. A disabled
policy cancels it before further discovery or upload.

## Backend endpoints

| Endpoint | Purpose |
|----------|---------|
| `POST /ingest/v1/register` | Register the machine, resolve collector id, fetch policy |
| `POST /ingest/v1/heartbeat` | Liveness ping; refreshes policy |
| `POST /ingest/v1/events` | Upload a batch of normalized events |
| `POST /ingest/v1/sessions` | Upload idempotent structured session summaries |
| `POST /ingest/v1/inventory` | Replace an opted-in sanitized local inventory snapshot |
| `GET /api/health` | Unauthenticated reachability check |

## Background service

On macOS the daemon runs under launchd. `service install` writes
`~/Library/LaunchAgents/com.agentburndown.collector.plist` with `RunAtLoad`
(start at login), `KeepAlive` (restart on crash), and a 20-second `ExitTimeOut`
so a stopping collector can finish its final upload. The service runs
`burndown-cli serve --port N`, where `N` comes from `service install --port`,
else the `--port` already in the installed plist, else the saved `receiver_port`,
else 8765. `serve` without `--port` uses the saved port, and saves its port only
once it has bound it. The service writes stdout and stderr to
`~/.burndown/logs/collector.out.log` and `~/.burndown/logs/collector.err.log`.
