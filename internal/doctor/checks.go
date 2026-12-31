package doctor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/agent-burn-down/desktop-client/internal/api"
	"github.com/agent-burn-down/desktop-client/internal/config"
	"github.com/agent-burn-down/desktop-client/internal/counters"
	"github.com/agent-burn-down/desktop-client/internal/credstore"
	"github.com/agent-burn-down/desktop-client/internal/platform"
	"github.com/agent-burn-down/desktop-client/internal/queue"
	"github.com/agent-burn-down/desktop-client/internal/setup"
	"github.com/agent-burn-down/desktop-client/internal/version"
)

// loginHint is the remediation shared by every check that needs valid stored
// credentials.
const loginHint = "run `burndown-cli login`"

// checkVersion compares the running version against the latest GitHub release.
// It never fails: no releases or an unreachable GitHub are a pass with a note.
func (d *Doctor) checkVersion(ctx context.Context) Result {
	latest, err := version.LatestRelease(ctx, d.httpClient, d.githubURL)
	cur := version.Version
	switch {
	case err != nil:
		return pass("version", fmt.Sprintf("running %s; could not check latest (%v)", cur, err))
	case latest == "":
		return pass("version", fmt.Sprintf("running %s; no published releases yet", cur))
	case cur == "dev":
		return pass("version", fmt.Sprintf("development build; latest release is %s", latest))
	case normalizeTag(cur) == normalizeTag(latest):
		return pass("version", fmt.Sprintf("up to date (%s)", cur))
	default:
		return warn("version",
			fmt.Sprintf("running %s, latest is %s", cur, latest),
			"download the latest release from GitHub")
	}
}

func normalizeTag(s string) string { return strings.TrimPrefix(s, "v") }

// checkConfig verifies the config exists, holds a key, and has safe file/dir
// permissions.
func checkConfig(cfg *config.Config, cfgErr error, perms configPerms, path string) Result {
	switch {
	case cfgErr != nil:
		return fail("config", "config missing or unreadable: "+cfgErr.Error(), loginHint)
	case cfg.CollectorKey == "":
		return fail("config", "no collector key stored", loginHint)
	case perms.fileKnown && !perms.fileOK:
		return warn("config",
			fmt.Sprintf("config file mode is %04o, want 0600", perms.fileMode),
			fmt.Sprintf("run `chmod 600 %s`", path))
	case perms.dirKnown && !perms.dirOK:
		return warn("config",
			fmt.Sprintf("config dir mode is %04o, want 0700", perms.dirMode),
			fmt.Sprintf("run `chmod 700 %s`", perms.dir))
	default:
		return pass("config", "present, key set, permissions 0600/0700")
	}
}

// credstoreHint is the remediation for a hard credential-backend failure:
// the key is known to exist in the keychain but could not be read.
const credstoreHint = "unlock the login keychain (or run `security unlock-keychain`) and retry"

// checkCredstore reports which backend is protecting the stored collector
// key: the OS keychain, or the plaintext file fallback. A file fallback
// that was deliberately chosen (BURNDOWN_CONFIG_DIR override, no keychain
// on this platform, or nothing stored yet) passes; one caused by a runtime
// keychain failure warns. A hard credstore.ErrBackendUnavailable load error
// — the key is known to live in the keychain but could not be read — fails
// distinctly from a fresh install with no config yet.
func checkCredstore(cfgErr error, store config.Store) Result {
	if cfgErr != nil {
		if errors.Is(cfgErr, credstore.ErrBackendUnavailable) {
			return fail("credstore", "credential backend unavailable: "+cfgErr.Error(), credstoreHint)
		}
		return pass("credstore", "n/a (no config yet)")
	}
	reporter, ok := store.(interface {
		LastBackend() credstore.BackendStatus
	})
	if !ok {
		return pass("credstore", "plaintext file (no credstore wrapper)")
	}
	status := reporter.LastBackend()
	switch {
	case status.Name == credstore.BackendKeychain:
		return pass("credstore", "OS keychain: "+status.Detail)
	case status.Forced:
		return pass("credstore", "plaintext file: "+status.Detail)
	default:
		return warn("credstore", "plaintext file fallback: "+status.Detail, credstoreHint)
	}
}

// checkBackend verifies the backend answers GET /api/health.
func (d *Doctor) checkBackend(ctx context.Context, cfg *config.Config, cfgErr error) Result {
	if cfgErr != nil || cfg.APIURL == "" {
		return fail("backend", "no api_url configured", loginHint)
	}
	if err := d.apiClient(cfg).Health(ctx); err != nil {
		return fail("backend", "GET /api/health failed: "+err.Error(),
			"check api_url and network connectivity")
	}
	return pass("backend", "reachable at "+cfg.APIURL)
}

// checkHeartbeat verifies a heartbeat succeeds with the stored key and
// collector id, distinguishing an auth rejection from a transport failure.
func (d *Doctor) checkHeartbeat(ctx context.Context, cfg *config.Config, cfgErr error) Result {
	if cfgErr != nil || cfg.CollectorKey == "" || cfg.CollectorID == 0 {
		return fail("heartbeat", "collector not registered", loginHint)
	}
	_, err := d.apiClient(cfg).Heartbeat(ctx, cfg.CollectorID, nil)
	if err == nil {
		return pass("heartbeat", fmt.Sprintf("ok (collector_id %d)", cfg.CollectorID))
	}
	var authErr *api.AuthError
	if errors.As(err, &authErr) {
		reason := authErr.Code
		if reason == "" {
			reason = authErr.Detail
		}
		return fail("heartbeat", "authentication rejected: "+reason, loginHint)
	}
	return fail("heartbeat", "heartbeat failed: "+err.Error(),
		"check api_url and network connectivity")
}

// checkKeyExpiry warns when the stored key is nearing expiry or when
// automatic rotation (#17) has been failing, so the user can re-login before
// either becomes an outage.
func checkKeyExpiry(cfg *config.Config, cfgErr error) Result {
	if cfgErr != nil || cfg.CollectorKey == "" {
		return pass("key_expiry", "n/a (no key stored yet)")
	}
	if cfg.RotationFailures > 0 {
		return warn("key_expiry",
			fmt.Sprintf("automatic rotation has failed %d time(s) in a row", cfg.RotationFailures),
			loginHint)
	}
	if cfg.KeyExpiresAt == "" {
		return pass("key_expiry", "key does not expire")
	}
	expires, err := time.Parse(time.RFC3339, cfg.KeyExpiresAt)
	if err != nil {
		return pass("key_expiry", "key expiry unparseable: "+cfg.KeyExpiresAt)
	}
	days := int(time.Until(expires).Hours() / 24)
	switch {
	case days < 0:
		return fail("key_expiry", "key has expired", loginHint)
	case days < 14:
		return warn("key_expiry", fmt.Sprintf("key expires in %dd", days), loginHint)
	default:
		return pass("key_expiry", fmt.Sprintf("expires in %dd", days))
	}
}

func checkInventory(cfg *config.Config, cfgErr error) Result {
	if cfgErr != nil {
		return pass("inventory", "n/a (no collector config yet)")
	}
	if !cfg.Policy.InventoryEnabled {
		return pass("inventory", "disabled by organization policy")
	}
	switch cfg.InventoryStatus {
	case "current":
		observed, err := time.Parse(time.RFC3339, cfg.InventoryLastUploadAt)
		if err != nil || time.Since(observed) >= 24*time.Hour {
			return warn("inventory", "enabled, but the last snapshot is stale",
				"keep the collector running and check network connectivity")
		}
		return pass("inventory", fmt.Sprintf(
			"current (%d items; values hidden)", cfg.InventoryItemCount))
	case "pending", "":
		return warn("inventory", "enabled, waiting for the first sanitized snapshot",
			"keep the collector running through the next heartbeat")
	default:
		return warn("inventory", "enabled, but the last snapshot attempt failed",
			"check network connectivity; the collector retries automatically")
	}
}

// apiClient builds a client with a no-op retry sleep so probes fail fast.
func (d *Doctor) apiClient(cfg *config.Config) *api.Client {
	return api.NewClient(cfg.APIURL, cfg.CollectorKey,
		api.WithHTTPClient(d.httpClient),
		api.WithSleep(func(time.Duration) {}))
}

// checkDaemon verifies the collector daemon answers on /healthz.
func checkDaemon(daemonUp bool, port int) Result {
	if daemonUp {
		return pass("daemon", fmt.Sprintf("listening on 127.0.0.1:%d", port))
	}
	return fail("daemon", "daemon not responding on /healthz",
		"run `burndown-cli service install` or `burndown-cli serve`")
}

// queueWarnDepth is the backlog at which doctor warns that eviction is near.
const queueWarnDepth = queue.DefaultMaxRows * 8 / 10

// queueResult warns on a nearly full queue. Past drops are reported in the
// detail only, so they do not make doctor warn forever.
func queueResult(detail string, depth, evicted int64) Result {
	if evicted > 0 {
		detail += fmt.Sprintf("; %d undelivered events dropped so far", evicted)
	}
	if depth < queueWarnDepth {
		return pass("queue", detail)
	}
	return warn("queue",
		fmt.Sprintf("%s; near the %d limit where the oldest are dropped",
			detail, queue.DefaultMaxRows),
		"if the key was rejected run `burndown-cli login`, "+
			"else check the network and that the collector is running")
}

// checkQueue reports queue depth and integrity. When the daemon is up it reads
// the depth from /healthz (the daemon holds the DB); when down it opens the DB
// directly and runs an integrity check.
func (d *Doctor) checkQueue(daemonUp bool, hz *healthz) Result {
	if daemonUp {
		depth := hz.Counters[counters.QueueDepth]
		return queueResult(fmt.Sprintf("depth %d (reported by daemon)", depth),
			depth, hz.Counters[counters.EventsEvicted])
	}
	if _, err := os.Stat(d.queuePath); errors.Is(err, os.ErrNotExist) {
		return pass("queue", "no queue database yet")
	}
	q, err := queue.Open(d.queuePath, queue.Options{})
	if err != nil {
		return fail("queue", "cannot open queue db: "+err.Error(),
			fmt.Sprintf("file a bug or move %s aside and restart", d.queuePath))
	}
	defer func() { _ = q.Close() }()
	if err := q.Check(); err != nil {
		return fail("queue", "integrity check failed: "+err.Error(),
			fmt.Sprintf("move %s aside and restart the collector", d.queuePath))
	}
	depth, err := q.Depth()
	if err != nil {
		return fail("queue", "cannot read queue depth: "+err.Error(),
			fmt.Sprintf("move %s aside and restart the collector", d.queuePath))
	}
	evicted, err := q.Evicted()
	if err != nil {
		return fail("queue", "cannot read evicted count: "+err.Error(),
			fmt.Sprintf("move %s aside and restart the collector", d.queuePath))
	}
	return queueResult(fmt.Sprintf("intact, depth %d", depth), depth, evicted)
}

// checkService reports the launchd job state; it is skipped where service
// management is unsupported.
func (d *Doctor) checkService() Result {
	if errors.Is(d.serviceErr, platform.ErrUnsupported) {
		return Result{Name: "service", Status: Skip,
			Detail: "service management not supported on this platform"}
	}
	if d.serviceErr != nil {
		return fail("service", "cannot resolve service: "+d.serviceErr.Error(),
			"reinstall burndown-cli")
	}
	status, err := d.service.Status()
	if err != nil {
		return fail("service", "cannot query service: "+err.Error(),
			"run `burndown-cli service install`")
	}
	switch status.State {
	case platform.StateRunning:
		return pass("service", "running ("+status.String()+")")
	case platform.StateNotInstalled:
		return warn("service", "launchd job not installed",
			"run `burndown-cli service install`")
	default:
		return warn("service", "installed but not running",
			"run `burndown-cli service start`")
	}
}

// checkAgents inspects Claude Code, Codex, Copilot CLI, and OpenCode OTEL
// configuration, reusing the setup planner. A detected-but-misconfigured agent
// fails; no agent detected warns; correctly configured agents pass.
//
// token is the persisted receiver token (empty when no config exists yet, or
// on an install that hasn't run `setup` since it was introduced). Codex's
// exporter is a single composite value compared verbatim, so this must be the
// real configured token or a correctly-configured Codex would be misreported
// as pending a change on every doctor run.
func checkAgents(port int, cfg *config.Config, cfgErr error) Result {
	var token string
	if cfgErr == nil {
		token = cfg.ReceiverToken
	}
	inspected := []agentCheck{
		inspectAgent("Claude Code", setup.DetectClaude, planClaude(port, token)),
		inspectAgent("Codex", setup.DetectCodex, planCodex(port, token)),
		inspectAgent("Copilot CLI", setup.DetectCopilot, planCopilot(port, token)),
		inspectAgent("OpenCode", setup.DetectOpenCode, planOpenCode(port, token)),
	}
	var misconfig, configured []string
	anyDetected := false
	for _, c := range inspected {
		if !c.detected {
			continue
		}
		anyDetected = true
		if c.ok {
			configured = append(configured, c.name)
		} else {
			misconfig = append(misconfig, c.name+": "+c.problem)
		}
	}
	switch {
	case len(misconfig) > 0:
		return fail("agents", strings.Join(misconfig, "; "), "run `burndown-cli setup`")
	case !anyDetected:
		return warn("agents", "no supported agent detected (Claude Code, Codex, Copilot CLI, OpenCode)",
			"install Claude Code, Codex, Copilot CLI, or OpenCode, then run `burndown-cli setup`")
	default:
		return pass("agents", "OTEL configured: "+strings.Join(configured, ", "))
	}
}

// emptier is the plan surface checkAgents needs from setup's planners.
type emptier interface{ Empty() bool }

// agentCheck is one agent's inspection outcome.
type agentCheck struct {
	name     string
	detected bool
	ok       bool
	problem  string
}

func planClaude(port int, token string) func() (emptier, error) {
	return func() (emptier, error) { return setup.PlanClaude(port, token) }
}

func planCodex(port int, token string) func() (emptier, error) {
	return func() (emptier, error) { return setup.PlanCodex(port, token) }
}

func planCopilot(port int, token string) func() (emptier, error) {
	return func() (emptier, error) { return setup.PlanCopilot(port, token) }
}

func planOpenCode(port int, token string) func() (emptier, error) {
	return func() (emptier, error) { return setup.PlanOpenCode(port, token) }
}

// inspectAgent detects an agent and, when present, computes whether its OTEL
// settings are already complete.
func inspectAgent(
	name string, detect func() (bool, string, error), plan func() (emptier, error),
) agentCheck {
	detected, _, err := detect()
	if err != nil {
		return agentCheck{name: name, detected: true, problem: err.Error()}
	}
	if !detected {
		return agentCheck{name: name}
	}
	p, err := plan()
	if err != nil {
		return agentCheck{name: name, detected: true, problem: err.Error()}
	}
	if !p.Empty() {
		return agentCheck{name: name, detected: true, problem: "OTEL settings missing or incomplete"}
	}
	return agentCheck{name: name, detected: true, ok: true}
}
