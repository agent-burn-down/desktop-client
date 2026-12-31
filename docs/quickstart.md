# Quickstart

A fresh machine goes from nothing to a running collector in five steps. The
[README](https://github.com/agent-burn-down/desktop-client#quickstart) is the
canonical version; this page adds a little more detail.

macOS only. The installer selects the correct Apple silicon or Intel archive,
verifies its published checksum, and installs the CLI:

```
curl -fsSL https://github.com/agent-burn-down/desktop-client/releases/latest/download/install.sh | sh
```

Run the same command to upgrade. If the collector service is loaded, the
installer restarts it on the new version.

The binary is not notarized yet (issue #14); fetching it with `curl` avoids
Gatekeeper quarantine. To build from source instead (requires Go 1.26 or newer):

```
git clone https://github.com/agent-burn-down/desktop-client.git
cd desktop-client
make build
cp bin/burndown-cli /usr/local/bin/
```

## 1. Have an account

Sign up or sign in at [app.agentburndown.com](https://app.agentburndown.com).
`login` (next step) issues the collector key for you — there's no key to
create or copy first.

## 2. Log in

`login` pairs this machine with your account via a short device code: it
opens a browser to approve the request, then registers the machine and
stores the credentials in `~/.burndown/config.json` (file mode `0600`,
directory `0700`). The reporting email isn't entered locally — the backend
resolves it from the collector key it issues.

```
burndown-cli login
```

```
To finish logging in, visit:

    https://app.agentburndown.com/activate

And enter code: ABCD-1234

Waiting for approval...
Logged in. key abd_a1b2c3d4… collector_id 1 machine your-hostname
```

On a headless machine, or if a browser can't be opened automatically, visit
the printed URL from any other device to approve.

```
burndown-cli login --machine your-hostname
```

The collector backend is fixed to the production
`https://collector.agentburndown.com` endpoint; installation and login do not
accept a backend URL. If your key ever changes, run `login` again; use
`register` to refresh the collector id and policy without re-pairing.

Clients upgrading from a release that used `https://app.agentburndown.com` as
the default automatically migrate that exact stored URL to the dedicated
`https://collector.agentburndown.com` endpoint.

## 3. Configure your agents

`setup` detects Claude Code, Codex, GitHub Copilot CLI, and OpenCode and adds the OTEL
settings that point them
at the local collector. It only adds missing keys, preserves every existing
value, and backs up each file it touches with a timestamped copy first. A second
run is a no-op.

```
burndown-cli setup
```

What it writes to `~/.claude/settings.json` (under `env`):

| Key | Value |
|-----|-------|
| `CLAUDE_CODE_ENABLE_TELEMETRY` | `1` |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `http://localhost:8765` |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `http/json` |
| `OTEL_METRICS_EXPORTER` | `otlp` |
| `OTEL_LOGS_EXPORTER` | `otlp` |
| `OTEL_LOG_TOOL_DETAILS` | `1` |
| `OTEL_EXPORTER_OTLP_HEADERS` | `X-Burndown-Token=<generated per-installation token>` |

What it writes to `~/.codex/config.toml` (under `[otel]`):

| Key | Value |
|-----|-------|
| `environment` | `"control-center"` |
| `metrics_exporter` | `"none"` |
| `trace_exporter` | `"none"` |
| `log_user_prompt` | `false` |
| `exporter` | `{ otlp-http = { endpoint = "http://127.0.0.1:8765/v1/logs", protocol = "json", headers = { "X-Burndown-Token" = "<generated per-installation token>" } } }` |

The token is generated once (via `crypto/rand`) and stored in `config.json`;
re-running `setup` reuses it rather than rotating it. The receiver currently
still accepts a request with no token — this is a tolerate phase ahead of a
future release that requires it.

Note `log_user_prompt = false`: Codex never sends prompt text to the collector.

Copilot CLI reads its OTEL settings only from the environment and has no
settings-file equivalent, so `setup` adds a marked block to your shell rc file
(`$ZDOTDIR/.zshrc` or `~/.zshrc` for zsh, `~/.bash_profile` on macOS or
`~/.bashrc` for bash; override with `BURNDOWN_SHELL_RC`). The block wraps
`copilot` and `gh copilot` so only Copilot sees these values:

| Variable | Value |
|----------|-------|
| `COPILOT_OTEL_ENABLED` | `true` |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `http://127.0.0.1:8765` |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `http/json` |
| `OTEL_EXPORTER_OTLP_HEADERS` | `X-Burndown-Token=<generated per-installation token>` |

The variables are deliberately not exported shell-wide: that would point every
OTel-instrumented program you run at the collector. Re-running `setup` rewrites
the block in place (for example after a port change); delete everything
between `# >>> burndown copilot >>>` and `# <<< burndown copilot <<<` to stop.
Other shells (fish, nushell) are skipped with a warning. Copilot CLI 1.0.106 or
later is required, since earlier releases refused plain-`http://` endpoints.

What it writes to `~/.config/opencode/service.json` (under `env`), tested with
OpenCode 2.7.0:

| Key | Value |
|-----|-------|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `http://127.0.0.1:8765` |
| `OTEL_EXPORTER_OTLP_HEADERS` | `X-Burndown-Token=<generated per-installation token>` |

This is the environment of OpenCode's background service, the same setting that
`opencode service set env` changes. Run `opencode service restart` to apply it;
`setup` doesn't, because a restart interrupts any session in progress. Re-running
`setup` updates a changed port or token. If OpenCode already exports to an
endpoint `setup` didn't write, it is skipped with a warning, because OpenCode can
only export to one.

Useful flags:

- `--check` — dry run; prints pending changes and exits non-zero if any are pending.
- `--claude` / `--codex` / `--copilot` / `--opencode` — configure a specific agent even if it was not detected.
- `--all` — configure every agent regardless of detection.
- `--port <port>` — point agents at a non-default receiver port.
- `--yes` — skip the confirmation prompt.

Restart Claude Code and Codex, open a new terminal for Copilot CLI, and run
`opencode service restart` for OpenCode afterward so they pick up the new settings. If the
collector daemon is already running as the managed service, `setup` restarts it
automatically so it picks up the new token; otherwise it prints a reminder to
restart it yourself.

## 4. Install the background service

`service install` writes a launchd agent
(`~/Library/LaunchAgents/com.agentburndown.collector.plist`) that starts the
collector at login and restarts it if it crashes. Reinstalling keeps the port in
the installed service definition; without one, it takes the port the collector
last used, or 8765. To choose another, pass `--port <port>`, and give `setup` the
same port so agents export to it.

```
burndown-cli service install
burndown-cli service status
```

To run the collector in the foreground instead (for example while debugging),
use `burndown-cli serve --verbose`.

## 5. Verify

`doctor` checks version, config, backend reachability, heartbeat, the daemon,
agent OTEL setup, queue integrity, and the service. Exit code is 0 (pass), 1
(warn), or 2 (fail).

```
burndown-cli doctor
```

```
[pass] version    running dev; no published releases yet
[pass] config     present, key set, permissions 0600/0700
[pass] backend    reachable at https://collector.agentburndown.com
[pass] heartbeat  ok (collector_id 1)
[pass] daemon     listening on 127.0.0.1:8765
[pass] agents     OTEL configured: Claude Code, Codex
[pass] queue      depth 0 (reported by daemon)
[pass] service    running (running (pid 51234))

overall: pass
```

Then use your agents and confirm data flows:

```
burndown-cli status   # received/queued/uploaded counters
burndown-cli stats     # local daily tokens, cost, and top tools
```

`burndown-cli send-test` posts a synthetic event through the receiver-to-queue
path if you want to confirm the pipeline without running an agent.
