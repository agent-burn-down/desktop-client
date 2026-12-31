package setup

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/agent-burn-down/desktop-client/internal/receiver"
)

// EnvOpenCodeDir overrides the OpenCode config directory. Tests point it at a
// temporary path so the real ~/.config/opencode is never touched.
const EnvOpenCodeDir = "BURNDOWN_OPENCODE_DIR"

const (
	otlpEndpointKey = "OTEL_EXPORTER_OTLP_ENDPOINT"
	otlpHeadersKey  = "OTEL_EXPORTER_OTLP_HEADERS"
)

// ErrOtherOTLPEndpoint is returned when OpenCode already exports to a
// collector that isn't this one. It has a single endpoint, so adding ours
// would silently cut that one off.
var ErrOtherOTLPEndpoint = errors.New("already exports telemetry elsewhere")

// OpenCodeDir returns the OpenCode config directory: the BURNDOWN_OPENCODE_DIR
// override, OpenCode's own OPENCODE_CONFIG_DIR, $XDG_CONFIG_HOME/opencode, or
// ~/.config/opencode.
func OpenCodeDir() (string, error) {
	if d := os.Getenv(EnvOpenCodeDir); d != "" {
		return d, nil
	}
	if d := os.Getenv("OPENCODE_CONFIG_DIR"); d != "" {
		return d, nil
	}
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "opencode"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "opencode"), nil
}

// DetectOpenCode reports whether OpenCode appears installed: its config
// directory exists or the `opencode` binary is on PATH.
func DetectOpenCode() (detected bool, dir string, err error) {
	return detect(OpenCodeDir, "opencode")
}

// OpenCodePlan is the pending change to OpenCode's service.json.
type OpenCodePlan struct {
	// Path is the service.json file the plan targets.
	Path     string
	settings map[string]any
	changes  []string
}

// Empty reports whether the plan would change nothing.
func (p *OpenCodePlan) Empty() bool { return len(p.changes) == 0 }

// Descriptions returns "KEY=value" lines for the pending edits, with the
// receiver token redacted.
func (p *OpenCodePlan) Descriptions() []string { return p.changes }

// PlanOpenCode computes the service.json edit that points OpenCode's
// background service at the collector. OpenCode reads its OTLP settings only
// from the environment, and `env` in service.json (what `opencode service set
// env` writes) is the environment that service runs with.
//
// A stale port or token from an earlier setup is updated. An endpoint that
// setup did not write yields ErrOtherOTLPEndpoint.
func PlanOpenCode(port int, token string) (*OpenCodePlan, error) {
	dir, err := OpenCodeDir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "service.json")
	settings, env, err := loadEnvSettings(path)
	if err != nil {
		return nil, err
	}
	endpoint, _ := env[otlpEndpointKey].(string)
	headers, _ := env[otlpHeadersKey].(string)
	target := fmt.Sprintf("http://127.0.0.1:%d", port)
	if endpoint != "" && endpoint != target && !hasReceiverToken(headers) {
		return nil, fmt.Errorf("%w: %s in %s is %s; remove it to use the collector",
			ErrOtherOTLPEndpoint, otlpEndpointKey, path, endpoint)
	}

	plan := &OpenCodePlan{Path: path, settings: settings}
	if endpoint != target {
		env[otlpEndpointKey] = target
		plan.changes = append(plan.changes, otlpEndpointKey+"="+target)
	}
	if merged := withReceiverToken(headers, token); merged != headers {
		env[otlpHeadersKey] = merged
		plan.changes = append(plan.changes, otlpHeadersKey+"=<redacted>")
	}
	settings["env"] = env
	return plan, nil
}

func isReceiverTokenEntry(entry string) bool {
	name, _, _ := strings.Cut(entry, "=")
	return strings.EqualFold(strings.TrimSpace(name), receiver.TokenHeader)
}

func hasReceiverToken(headers string) bool {
	for _, entry := range strings.Split(headers, ",") {
		if isReceiverTokenEntry(entry) {
			return true
		}
	}
	return false
}

// withReceiverToken returns headers with the receiver token set to token,
// keeping any other header.
func withReceiverToken(headers, token string) string {
	var kept []string
	for _, entry := range strings.Split(headers, ",") {
		if entry != "" && !isReceiverTokenEntry(entry) {
			kept = append(kept, entry)
		}
	}
	return strings.Join(append(kept, otlpHeaderValue(token)), ",")
}

// Apply backs up the existing service.json, if any, and writes the new one,
// keeping every other setting, including the service password. The backup path
// is returned, empty when no prior file existed.
func (p *OpenCodePlan) Apply() (backup string, err error) {
	backup, err = backupFile(p.Path, ".bak.")
	if err != nil {
		return "", err
	}
	data, err := json.MarshalIndent(p.settings, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode %s: %w", p.Path, err)
	}
	if err := os.MkdirAll(filepath.Dir(p.Path), 0o750); err != nil {
		return "", fmt.Errorf("create %s: %w", filepath.Dir(p.Path), err)
	}
	if err := os.WriteFile(p.Path, append(data, '\n'), 0o600); err != nil {
		return "", fmt.Errorf("write %s: %w", p.Path, err)
	}
	return backup, nil
}
