# Privacy

The collector uploads metadata only. Free text never leaves your machine.

## The allowlist

Every uploaded event is built from a fixed allowlist of these 20 fields. The
normalizer copies them out of each incoming OTLP record and drops everything
else. The exception is `repo_key`, which the collector derives itself (see
[Repository identity](#repository-identity)):

| Field | Description |
|-------|-------------|
| `event_name` | Event type (for example `api_request`, `tool_result`) |
| `timestamp` | When the event occurred |
| `session_id` | Agent session or conversation id |
| `model` | Model slug |
| `tool_name` | Tool invoked |
| `mcp_server` | Display-safe MCP server identity |
| `mcp_tool` | Display-safe MCP tool identity |
| `mcp_server_tool_count` | Reported MCP server tool count |
| `mcp_schema_tokens` | Reported MCP schema token count |
| `skill_name` | Explicit display-safe Skill identity |
| `tool_success` | Whether the tool call succeeded |
| `tool_duration_ms` | Tool call duration |
| `cost_usd` | Reported cost |
| `input_tokens` | Prompt token count |
| `output_tokens` | Completion token count |
| `cache_read_tokens` | Cache-read token count |
| `cache_create_tokens` | Cache-write token count |
| `repo` | Privacy-safe repository or project-directory name |
| `repo_key` | Repository identity derived by the collector, or null |
| `error_message` | Error string, truncated to 2 KB |

## Repository label

An agent can send its own `repo` or `repository` attribute on events and metric
points. The collector drops that value when it:

- contains `/`, `\` or a percent-encoded one, or starts with `~` or a drive letter
- looks like `user@host:` or `user:password@host`
- contains text the backend treats as private, such as `api-key`, `token=` or
  `bearer `, or looks like an access token
- is longer than 240 characters or contains a control character

An event then gets the label the collector resolves itself, if it can. A metric
point is sent with a null `repo`. With `serve --repo`, that name is used instead
of the attribute. These checks can't recognize every secret.

Session summaries apply the same checks to every label, including a directory
name. A directory called `api-key-rotator` therefore has a null `repo` in its
session summaries, because the backend would reject the whole upload. Its events
still carry the name.

## Repository identity

`repo_key` lets the backend tell apart two projects that share a directory name.
The collector looks up the working directory recorded for a Claude Code or Codex
session and derives the key in one of three forms. A `repo_key` attribute sent by
an agent is ignored.

If you declared a project for the directory with `burndown-cli project set
<name>`, the key is `named:<name>`, and `repo` is that name too. **The name is
text you choose, and it is uploaded**, so don't use one you wouldn't want your
organization to see. It can only contain lowercase letters, digits and hyphens,
up to 64 characters, and names that look like some common credentials (containing
`api-key`, `sk-proj-`, `sk-ant-` or `glpat-`) are refused.
The directory path stays in `~/.burndown/projects.json` and is never transmitted.
`burndown-cli project show` prints what a directory reports as, and why.

Otherwise, when the repository has a usable `origin` remote, the key is that remote reduced
to host and repository path, lowercased, for example `github.com/owner/name`.
The URL scheme, port, a trailing `.git`, and any user name, password or token
before the host are removed. The repository path is otherwise sent as written in
the remote, including any group or subgroup names. For an SSH remote that
addresses a directory on a server (`host:/srv/git/name`), that server-side
directory is part of the key, including any account name in it.

These remotes are not used:

- `file://` and local-path remotes
- remotes containing `/users/`, `/home/`, `/homes/` or `~`
- URLs with a query string or fragment
- paths containing anything other than letters, digits, spaces and `. _ + - /`
- paths with a segment that starts like a GitHub or GitLab access token
- keys longer than 240 characters

The collector can't recognize every secret. If a remote URL has some other kind
of secret inside its path, that secret is sent as part of the key. Git's
`url.<base>.insteadOf` settings are applied before the remote is read, so they
can add to the path too.

Failing that, the key is `local:` followed by 12 hex characters of a SHA-256 hash of
the project directory path and a random salt. The path is the repository root for
an ordinary Git clone or worktree, and the working directory otherwise. The salt
is generated on your machine, stored in
`~/.burndown/repo_key_salt`, and never transmitted. The path itself is never
transmitted either, and without the salt the hash cannot be used to recover or
confirm it. Because each installation has its own salt, the same directory gets
a different `local:` key on another machine. Deleting the salt file changes
every `local:` key.

`repo_key` is null when the session or its working directory cannot be resolved,
for GitHub Copilot CLI, on `token_rollup` events, and on metric points.

## GitHub Copilot CLI

Copilot CLI exports OpenTelemetry traces rather than log records. The collector
reads only these span attributes into the allowlisted fields above:

| Span | Attribute | Field |
|------|-----------|-------|
| `chat` | `gen_ai.response.model` (else `gen_ai.request.model`) | `model` |
| `chat` | `gen_ai.usage.input_tokens` / `output_tokens` | `input_tokens` / `output_tokens` |
| `chat` | `gen_ai.usage.cache_read.input_tokens` / `cache_write.input_tokens` | `cache_read_tokens` / `cache_create_tokens` |
| `chat`, `invoke_agent` | `gen_ai.conversation.id` | `session_id` |
| `execute_tool` | `gen_ai.tool.name` | `tool_name` |
| any | `error.type` (a short label) | `error_message` |
| span event `github.copilot.skill.invoked` | `github.copilot.skill.name` | `skill_name` |

Span timings supply `timestamp` and `tool_duration_ms`. The span status message
is never read, because it is free text that can echo tool output; a failed span
without an `error.type` is reported as `error`. `github.copilot.cost` is a
billing multiplier rather than a dollar amount, so it is not mapped to
`cost_usd`. Spans whose instrumentation scope is not `github.copilot` and whose
service is not `github-copilot` are dropped, so another program's traces are
never attributed to Copilot.

Copilot only records message content when `OTEL_INSTRUMENTATION_GENAI_CAPTURE_CONTENT`
(or the legacy `..._CAPTURE_MESSAGE_CONTENT`) is enabled, and `setup` never
enables it. Even if you enable it yourself, `gen_ai.input.messages`,
`gen_ai.output.messages`, `gen_ai.system_instructions`, and
`gen_ai.tool.call.arguments`/`result` are not on the allowlist and are never
copied.

## OpenCode

OpenCode also exports traces, covering its whole server. Some of its spans contain
shell commands, file paths and tool error text. All of that reaches the collector
over loopback, and only these attributes are read into the allowlisted fields
above:

| Span | Attribute | Field |
|------|-----------|-------|
| both | `session.id` | `session_id` |
| both | `error.type` (a short label) | `error_message` |
| `SessionStep.attempt` | `gen_ai.request.model` | `model` |
| `SessionStep.attempt` | `gen_ai.usage.input_tokens` (less cached tokens) / `output_tokens` | `input_tokens` / `output_tokens` |
| `SessionStep.attempt` | `gen_ai.usage.cache_read.input_tokens` / `cache_creation.input_tokens` | `cache_read_tokens` / `cache_create_tokens` |
| `SessionStep.attempt` | `opencode.usage.cost_usd` | `cost_usd` |
| `Tool.execute` | `gen_ai.tool.name` | `tool_name` |

`gen_ai.provider.name` is also read, to tell a subscription login from a free
model, but is not uploaded. Span timings supply `timestamp` and
`tool_duration_ms`. Every other span is dropped, and status messages and exception
details are never read; a failure without an `error.type` is reported as `error`.

To name the project, the collector opens OpenCode's local database
(`~/.local/share/opencode/opencode.db`) read-only and reads one column, the
session's working directory. That database also holds your prompts and OpenCode's
credentials; the collector does not query them. As with other agents, the
directory itself is never uploaded, only the project label and `repo_key`.

## What never leaves the machine

No prompt text, no completion text, no tool call arguments or results, and no
file contents are ever read into an uploaded event. Those values are not on the
allowlist, so the normalizer never copies them.

The collector also folds those same allowlisted normalized events into a
session summary. It uploads session id, timestamps, safe repository label,
repository key, source, outcome, token totals, cost/tool/error counters, and a
structured list of actual model token contributions. It does not scan prompts or completions,
and it drops absolute repository paths and composite `mixed:` model labels.

## Optional sanitized inventory

Sanitized Skill, Plugin, MCP, and context inventory is disabled by default and
controlled by organization-admin consent. The collector reads the live
`inventory_enabled` policy on every heartbeat. While disabled it performs no
inventory scan, builds no snapshot, stores no inventory values, and sends no
inventory request. Revocation cancels discovery or upload already in progress.

When enabled, discovery returns only `kind`, display-safe `name` and `source`,
optional display-safe description/version, bounded counts, and presence. Local
paths, file contents, configuration bodies, environment values, prompts,
credentials, secrets, raw MCP schemas, and autonomy controls are excluded. The
snapshot exists only in memory for the duration of one replace request; local
config retains lifecycle status, last-upload time, and item count, never the
discovered values.

`error_message` is the only free-text field that passes through. It is capped at
2 KB on a UTF-8 boundary so a misbehaving agent cannot stream large diagnostics
(or accidental prompt fragments) through it.

On the Codex side, `setup` also writes `log_user_prompt = false`, so Codex does
not emit prompt text to the collector in the first place.

MCP and Skill labels are accepted only from explicit allowlisted attributes, or
derived from Codex's unambiguous `mcp__server__tool` identifier. They are
length-bounded, whitespace-normalized display identities; paths, configuration
or environment assignments, URLs, structured bodies, and control characters
are omitted. A generic `Skill` tool call does not imply a Skill identity.

Each events batch is transmitted with the collector's own build version (the
same version string reported at registration). This lets the backend attribute
usage to the collector build that produced it; it carries no information about
your machine, code, or agent activity.

## Enforced by construction

This is a structural guarantee, not a policy. The normalizer names each field it
copies; anything not named is impossible to include. That code path is covered by
regression tests and fuzz tests that assert no free text escapes the allowlist,
so a future change that tried to widen it would fail the suite.

## Local retention

Uploaded events are kept locally in a SQLite queue at `~/.burndown/queue.db` for
a short window (default 7 days) so `burndown-cli stats` can show your recent
usage. Rows older than the retention window are pruned automatically. The
retention window is configurable via `retention_days` in
`~/.burndown/config.json`.

## Local files

| Path | Contents | Permissions |
|------|----------|-------------|
| `~/.burndown/config.json` | api url, machine, policy, per-installation receiver token, collector key (only when no OS keychain backend is usable) | `0600` |
| `~/.burndown/queue.db` | Queued and recently uploaded events | default |
| `~/.burndown/repo_key_salt` | Random salt for `local:` repository keys | `0600` |
| `~/.burndown/projects.json` | Directory paths and the project names you declared for them | `0600` |
| `~/.burndown/logs/` | Service stdout and stderr | default |
| `~/.zshrc` or `~/.bash_profile` (Copilot CLI only) | Managed `# >>> burndown copilot >>>` block holding the loopback endpoint and per-installation receiver token | unchanged from the existing file |
| `~/.config/opencode/service.json` (OpenCode only) | Loopback endpoint and per-installation receiver token, under `env` | `0600`; unchanged if the file exists |

The config directory itself is created with mode `0700`.

The collector key (and, briefly during rotation, the pending key) is stored in
the macOS login keychain, not `config.json`, whenever a keychain is available.
`config.json`'s `0600` permissions are the fallback for platforms or
environments without one; `burndown-cli doctor` reports which backend is
currently active.
`burndown-cli logout` removes it from this machine; it does not revoke it.
