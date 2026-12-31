# Changelog

All notable changes to `burndown-cli` are documented here.

## [Unreleased]

## [0.13.0] - 2026-12-31

### Added

- OpenCode support, tested with 2.7.0. Requests become `opencode.api_request`
  events (model, input/output/cache tokens, cost) and tool calls become
  `opencode.tool_result` events (tool name, success, duration). Local models such
  as Ollama's report a cost of zero. OpenCode's other spans, some of which contain
  shell commands and paths, are dropped (#127).
- `setup --opencode` (included in `--all` and detection) adds the collector
  endpoint and token to `env` in OpenCode's `service.json`. Run
  `opencode service restart` to apply it. An OpenCode that already exports to
  another endpoint is skipped. `doctor` checks the settings (#127).
- OpenCode events carry `repo` and `repo_key`, from the session directory in
  OpenCode's local database (#127).

## [0.12.0] - 2026-12-25

### Added

- `burndown-cli project set <name>` reports a directory under a name you choose,
  for directories with no Git remote and for parts of a monorepo. `project show`
  prints what a directory reports as and why, and `project unset` goes back to the
  automatic identity. Subdirectories inherit the name; Git repositories inside the
  directory don't. The name is uploaded, the path isn't (#78).
- Events and session summaries carry `repo_key`, so the backend can tell apart two
  projects that share a directory name. It's the `origin` remote reduced to host
  and path (`github.com/owner/name`), or a salted hash of the project path when
  there's no usable remote. The path itself is never sent. See
  [Repository identity](docs/privacy.md#repository-identity) (#76).

### Fixed

- A `queue.db` over 100 MB no longer has its whole event and metric queue deleted
  on the next enqueue. Only enough of the oldest rows are removed to get back
  under the cap, and the file now shrinks after eviction and the retention prune.
  An existing database is rewritten once, on the first start, to allow this
  (#104).
- Large session summaries or metrics no longer empty the event queue, and large
  events no longer empty the metric queue. When the rest of `queue.db` is over
  75 MB, the size limit removes only delivered rows from a queue, and the file can
  stay above 100 MB. Metric points being uploaded are now removed last, and the
  file shrinks after the session retention prune (#115).
- A `repo` or `repository` attribute from an agent is no longer uploaded when it
  looks like a path, URL or credential. Session summaries also omit a label the
  backend would reject, such as a directory name containing `api-key`, including
  in summaries already queued (#113).
- A `git` call that hangs is stopped after 3 seconds instead of stalling
  ingestion (#113).

## [0.11.0] - 2026-12-24

### Added

- `burndown-cli logout` removes the collector key from this machine. It stops the
  background service, deletes the keychain entries, and prints the prefix of each
  key it found so an org admin can revoke it. It doesn't revoke the key on the
  server (#71).
- On macOS, a rejected collector key shows a notification that says to run
  `burndown-cli login`, at most once a day while uploads are paused (#99).
- Events deleted from a full queue before they were uploaded are counted. The
  total survives restarts and is shown in `status`, `doctor` and `/healthz`, and
  the log warns when it grows (#99).

### Changed

- `serve` without `--port` uses the port the collector last used instead of
  always 8765 (#101).
- `doctor` warns when 40,000 of the 50,000 queued events are waiting (#99).
- Events that are being uploaded are the last to be deleted from a full
  queue (#99).

### Fixed

- Running `serve` once by hand no longer moves the background service to another
  port at the next upgrade. `service install`, `service start` and `setup` use the
  port the service was installed with (#101).
- `serve` saves its port only after it has bound it (#101).
- `login` clears the previous key's rotation state, so a leftover pending key
  can't replace the new one (#71).

## [0.10.2] - 2026-12-23

### Fixed

- `service install` keeps the collector on the port it last used instead of
  moving it back to 8765, so upgrading through `install.sh` no longer breaks a
  custom port. The service runs `serve --port N`, and `service install --port`
  chooses the port. `service install` and `service start` wait for the collector
  on that port (#98).

## [0.10.1] - 2026-12-22

### Fixed

- Records whose OTLP `timeUnixNano` is `0` ("unknown") are no longer dated
  1970-01-01. Events fall back to `observedTimeUnixNano` and then the current
  time; metrics use the current time, and spans fall back to their start time
  first. A span with no start time reports no duration (#89).
- Codex events named after a source location (`event otel/src/provider.rs:583`)
  are reported as `codex.unnamed_event`, so they count toward Codex instead of
  creating a new source for each location (#90).
- Stopping or restarting the background service lets the collector finish its
  shutdown upload. The launchd plist now sets `ExitTimeOut` to 20 seconds;
  launchd's 5-second default killed the process partway through. Existing
  installs pick this up from `burndown-cli service install` (#91).
- `service install` over a running service waits for the old process to exit
  instead of failing with a launchd bootstrap error. `service stop` and
  `service uninstall` also return only once it has exited (#91).
- `install.sh` reloads the collector service when it is loaded, so an upgrade
  takes effect immediately instead of leaving the old version running (#92).
- `service install` and `service start` wait up to 30 seconds for the collector
  to answer, and fail with a hint if it does not, instead of reporting success
  as soon as launchd accepts the job (#92).

## [0.10.0] - 2026-12-09

### Added

- GitHub Copilot CLI support. The receiver accepts OTLP/HTTP JSON traces at
  `/v1/traces`; Copilot's `chat` spans become `copilot.api_request` events
  (model, input/output/cache tokens), `execute_tool` spans become
  `copilot.tool_result` events (tool name, success, duration), and the session
  shutdown and skill-invoked span events become `copilot.session.end` and
  `copilot.skill_invoked`. Spans from any other instrumentation scope are
  dropped, and no captured message content is ever read. `/healthz` reports a
  `traces_received` counter.
- `setup --copilot` (included in `--all` and detection via `~/.copilot` or
  `$COPILOT_HOME`) writes a managed `# >>> burndown copilot >>>` block to the
  zsh or bash rc file that wraps `copilot` and `gh copilot` with the collector
  endpoint and token, since Copilot reads OTEL settings only from its
  environment. Other shells are skipped with a warning. `doctor` checks the
  block alongside the Claude Code and Codex settings.

### Changed

- Releases publish from CI: pushing a `v*` tag runs `make test` and then
  goreleaser in `.github/workflows/release.yml` (#83).

## [0.9.0] - 2026-08-08

### Added

- Groundwork for stable repository identity: the resolver now derives a
  privacy-safe `repo_key` (normalized git remote, or a salted hash for
  directories without one) alongside the existing `repo` label. Nothing is
  transmitted yet — the field goes on the wire in a later release (#76). The
  hash salt persists at the config directory as `repo_key_salt`; deleting it
  would change the identity of non-git projects (#75).

### Changed

- `login` is now device-flow only. The `--key` flag and the piped-stdin key
  fallback are removed — the dashboard no longer mints pasteable collector
  keys, so there is no longer a source for either. The `--email` flag and the
  interactive email prompt are also removed: the reporting email is resolved
  server-side from the device-issued key's owner and returned in the device
  token response. A server response missing the email (an API that hasn't
  deployed the field yet) fails `login` with an actionable error rather than
  prompting (#77).

### Security

- `setup` now generates a random per-installation token and writes it into the
  agents' `OTEL_EXPORTER_OTLP_HEADERS`. The receiver validates it when
  present and rejects a wrong token with 401, but still accepts a request
  with no token — a tolerate phase so existing installs don't stop reporting
  until they re-run `setup`. `/healthz`'s new `token_missing` counter tracks
  how many requests are still arriving without one, gating a future release
  that requires it (#69, follow-up to #66).

## [0.8.0] - 2026-08-05

### Security

- The receiver now rejects cross-origin, off-host and non-JSON writes. It is a
  loopback-only listener, but a page in the user's browser could previously
  POST to it; the Origin guard and stricter `Content-Type` parsing close that
  (#66).

### Added

- The collector key is stored in the macOS keychain instead of on disk. The key
  is read back through the `security` tool, so the released `CGO_ENABLED=0`
  binaries keep working (#67).

> Note: `0.6.0` through `0.7.1` were released without changelog entries. The two
> items previously sitting under "Unreleased" had in fact already shipped, and
> are filed below under the releases that contained them. Those sections are
> partial — they list only what was recoverable, not everything in the release.

## [0.7.0] - 2026-07-21

### Fixed

- `doctor` and `status` now probe the receiver port `serve` last actually ran
  on (persisted to config.json), instead of always defaulting to 8765. This
  also fixes `doctor` incorrectly flagging Codex OTEL settings as missing when
  they were written for a non-default port (#59).

## [0.6.0] - 2026-07-17

### Changed

- Document installing from the prebuilt release binaries so a new machine can
  install the collector without cloning the repository. Build-from-source is
  retained as an alternative.

## [0.5.0] - 2026-07-15

### Added

- Build privacy-safe session summaries from allowlisted normalized telemetry,
  including structured per-model token contributions.
- Persist revisioned summaries in the local SQLite queue and upload them to the
  hosted Session Explorer with bounded batches, retry, and stale-ack safety.
- Attribute Claude Code telemetry to project directories using local session
  metadata, including non-Git directories and transient worktree layouts.

### Changed

- Retain session summaries across restarts and prune acknowledged snapshots on
  the configured local retention schedule.
- Use directory names as privacy-safe project keys when no Git repository can
  be resolved.

## [0.4.0] - 2026-07-15

### Changed

- Point new installations at the dedicated
  `https://collector.agentburndown.com` API endpoint.
- Automatically migrate existing configurations that still use the former
  `https://app.agentburndown.com` default. Explicit custom API URLs remain
  unchanged.
- Update collector architecture and diagnostics documentation for the dedicated
  endpoint while keeping dashboard and key-management links on
  `app.agentburndown.com`.

## [0.3.0] - 2026-07-14

### Fixed

- Attribute Codex telemetry to repositories using local session metadata,
  including worktree normalization and per-conversation caching.

## [0.2.0] - 2026-07-14

### Added

- Forward allowlisted OTLP metrics through the collector pipeline.
- Add event idempotency keys and gzip compression for larger upload batches.

## [0.1.0] - 2026-07-13

### Added

- Initial macOS collector release with device-code login, collector key
  rotation, service management, local retention, diagnostics, and metadata-only
  telemetry ingestion.

[Unreleased]: https://github.com/agent-burn-down/desktop-client/compare/v0.5.0...HEAD
[0.5.0]: https://github.com/agent-burn-down/desktop-client/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/agent-burn-down/desktop-client/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/agent-burn-down/desktop-client/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/agent-burn-down/desktop-client/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/agent-burn-down/desktop-client/releases/tag/v0.1.0
