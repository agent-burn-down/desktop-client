package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agent-burn-down/desktop-client/internal/config"
	"github.com/agent-burn-down/desktop-client/internal/platform"
	"github.com/agent-burn-down/desktop-client/internal/setup"
)

// setupDirs points every agent config directory, the shell rc file the
// Copilot block lands in, and the collector config
// directory (which now holds the generated receiver token), at fresh temp
// dirs so tests never touch the developer's real ~/.burndown.
//
// It also stubs the platform service to a not-installed fake, so applying a
// plan never shells out to the real launchd (`newPlatformService` otherwise
// defaults to the real platform.New on darwin). Tests that care about the
// restart behavior itself override it again with stubPlatformService.
func setupDirs(t *testing.T) (claudeDir, codexDir string) {
	t.Helper()
	claudeDir = t.TempDir()
	codexDir = t.TempDir()
	t.Setenv(setup.EnvClaudeDir, claudeDir)
	t.Setenv(setup.EnvCodexDir, codexDir)
	t.Setenv(setup.EnvCopilotDir, t.TempDir())
	t.Setenv(setup.EnvOpenCodeDir, t.TempDir())
	t.Setenv(setup.EnvShellRC, filepath.Join(t.TempDir(), ".zshrc"))
	t.Setenv(config.EnvConfigDir, t.TempDir())
	stubPlatformService(t, &fakeSetupService{status: platform.Status{State: platform.StateNotInstalled}})
	return claudeDir, codexDir
}

// fakeSetupService is an injectable platform.Service for setup's tests.
type fakeSetupService struct {
	status     platform.Status
	statusErr  error
	startErr   error
	startCalls int
	// installed is the port each Install call was given.
	installed []int
	// installedPort is the port in the service definition; 0 means none.
	installedPort int
}

func (f *fakeSetupService) Install(port int) error {
	f.installed = append(f.installed, port)
	return nil
}
func (f *fakeSetupService) InstalledPort() (int, bool) {
	return f.installedPort, f.installedPort != 0
}
func (f *fakeSetupService) Uninstall() error { return nil }
func (f *fakeSetupService) Start() error {
	f.startCalls++
	return f.startErr
}
func (f *fakeSetupService) Stop() error { return nil }
func (f *fakeSetupService) Status() (platform.Status, error) {
	return f.status, f.statusErr
}

// stubPlatformService overrides newPlatformService for the duration of the
// test, restoring the original afterward.
func stubPlatformService(t *testing.T, svc platform.Service) {
	t.Helper()
	original := newPlatformService
	newPlatformService = func() (platform.Service, error) { return svc, nil }
	t.Cleanup(func() { newPlatformService = original })
}

func TestSetupCheckReportsPendingAndExitsNonZero(t *testing.T) {
	claudeDir, codexDir := setupDirs(t)

	out, err := runCmd(t, "setup", "--check", "--all")
	if err == nil {
		t.Fatal("expected non-zero exit (error) when changes are pending")
	}
	if !strings.Contains(out, "will add") {
		t.Errorf("expected a plan in output, got: %q", out)
	}
	// --check must not write anything.
	if _, statErr := os.Stat(filepath.Join(claudeDir, "settings.json")); statErr == nil {
		t.Error("--check wrote settings.json")
	}
	if _, statErr := os.Stat(filepath.Join(codexDir, "config.toml")); statErr == nil {
		t.Error("--check wrote config.toml")
	}
}

func TestSetupApplyThenCheckNoOp(t *testing.T) {
	claudeDir, codexDir := setupDirs(t)

	if _, err := runCmd(t, "setup", "--all", "--yes"); err != nil {
		t.Fatalf("setup apply: %v", err)
	}
	if _, err := os.Stat(filepath.Join(claudeDir, "settings.json")); err != nil {
		t.Errorf("settings.json not written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(codexDir, "config.toml")); err != nil {
		t.Errorf("config.toml not written: %v", err)
	}

	// Second run via --check must be a clean no-op (exit 0).
	out, err := runCmd(t, "setup", "--check", "--all")
	if err != nil {
		t.Fatalf("second --check should exit 0, got: %v", err)
	}
	if !strings.Contains(out, "Nothing to do") {
		t.Errorf("expected no-op message, got: %q", out)
	}
}

// TestSetupRestartsRunningCollectorService proves setup automatically
// restarts the collector daemon when it's running as the managed service, so
// it picks up the token setup just wrote instead of continuing to reject
// tokened agent requests until it happens to restart on its own.
func TestSetupRestartsRunningCollectorService(t *testing.T) {
	setupDirs(t)
	svc := &fakeSetupService{status: platform.Status{State: platform.StateRunning}}
	stubPlatformService(t, svc)

	out, err := runCmd(t, "setup", "--all", "--yes")
	if err != nil {
		t.Fatalf("setup apply: %v", err)
	}
	if svc.startCalls != 1 {
		t.Errorf("service Start() called %d times, want 1", svc.startCalls)
	}
	if !strings.Contains(out, "Collector service restarted") {
		t.Errorf("expected a restart confirmation, got: %q", out)
	}
}

// TestSetupPromptsManualRestartWhenServiceNotRunning proves that when the
// daemon isn't running as the managed service (not installed, or running
// manually via `serve` in another terminal — indistinguishable from here),
// setup falls back to telling the operator to restart it themselves, rather
// than silently leaving a stale token loaded.
func TestSetupPromptsManualRestartWhenServiceNotRunning(t *testing.T) {
	setupDirs(t) // stubs the service as StateNotInstalled by default

	out, err := runCmd(t, "setup", "--all", "--yes")
	if err != nil {
		t.Fatalf("setup apply: %v", err)
	}
	if !strings.Contains(out, "restart it") {
		t.Errorf("expected a manual-restart hint, got: %q", out)
	}
	if strings.Contains(out, "Collector service restarted") {
		t.Errorf("should not claim an automatic restart happened, got: %q", out)
	}
}

// TestSetupWarnsWhenServiceRestartFails proves a failed automatic restart
// warns and falls back to the manual hint, but never fails `setup` itself —
// the agent config files are already written by the time this runs.
func TestSetupWarnsWhenServiceRestartFails(t *testing.T) {
	setupDirs(t)
	svc := &fakeSetupService{
		status:   platform.Status{State: platform.StateRunning},
		startErr: errors.New("boom"),
	}
	stubPlatformService(t, svc)

	out, err := runCmd(t, "setup", "--all", "--yes")
	if err != nil {
		t.Fatalf("a failed service restart must not fail setup: %v", err)
	}
	if !strings.Contains(out, "warning") || !strings.Contains(out, "restart it") {
		t.Errorf("expected a warning plus a manual-restart hint, got: %q", out)
	}
}

func TestSetupNotDetectedIsHonest(t *testing.T) {
	// Non-existent dirs and empty PATH: neither agent is detected.
	t.Setenv(setup.EnvClaudeDir, filepath.Join(t.TempDir(), "nope"))
	t.Setenv(setup.EnvCodexDir, filepath.Join(t.TempDir(), "nope"))
	t.Setenv(setup.EnvCopilotDir, filepath.Join(t.TempDir(), "nope"))
	t.Setenv(setup.EnvOpenCodeDir, filepath.Join(t.TempDir(), "nope"))
	t.Setenv(setup.EnvShellRC, filepath.Join(t.TempDir(), ".zshrc"))
	t.Setenv(config.EnvConfigDir, t.TempDir())
	t.Setenv("PATH", "")

	out, err := runCmd(t, "setup", "--check")
	if err != nil {
		t.Fatalf("no detected agents should exit 0: %v", err)
	}
	if !strings.Contains(out, "not detected") {
		t.Errorf("expected honest 'not detected' output, got: %q", out)
	}
}

// TestSetupTargetsPersistedReceiverPort proves setup points agents at the
// port serve persisted rather than the 8765 flag default (#80).
func TestSetupTargetsPersistedReceiverPort(t *testing.T) {
	claudeDir, _ := setupDirs(t)
	saveReceiverPort(t, 8766)

	if _, err := runCmd(t, "setup", "--claude", "--yes"); err != nil {
		t.Fatalf("setup apply: %v", err)
	}
	settings, err := os.ReadFile(filepath.Join(claudeDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(settings), "localhost:8766") {
		t.Errorf("settings.json does not target the persisted port 8766: %s", settings)
	}
}

// A manual serve elsewhere leaves its port saved; agents belong on the service's.
func TestSetupPrefersInstalledServicePort(t *testing.T) {
	claudeDir, _ := setupDirs(t)
	saveReceiverPort(t, 9000)
	stubPlatformService(t, &fakeSetupService{
		status: platform.Status{State: platform.StateStopped}, installedPort: 8766,
	})

	if _, err := runCmd(t, "setup", "--claude", "--yes"); err != nil {
		t.Fatalf("setup apply: %v", err)
	}
	settings, err := os.ReadFile(filepath.Join(claudeDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(settings), "localhost:8766") {
		t.Errorf("settings.json does not target the service's port 8766: %s", settings)
	}
}

// TestSetupCopilotWritesShellBlockOnce proves --copilot writes the managed rc
// block with the persisted port and a real token, and a rerun is a no-op.
func TestSetupCopilotWritesShellBlockOnce(t *testing.T) {
	setupDirs(t)
	rc := os.Getenv(setup.EnvShellRC)

	out, err := runCmd(t, "setup", "--copilot", "--yes")
	if err != nil {
		t.Fatalf("setup apply: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Copilot CLI: updated") {
		t.Errorf("expected Copilot CLI to be updated, got: %q", out)
	}
	data, err := os.ReadFile(rc)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, "OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:8765") ||
		!strings.Contains(text, "X-Burndown-Token=") ||
		strings.Contains(out, "X-Burndown-Token=") {
		t.Fatalf("rc block wrong or token echoed to output:\n%s\n---\n%s", text, out)
	}

	out, err = runCmd(t, "setup", "--copilot", "--check")
	if err != nil || !strings.Contains(out, "Copilot CLI: up to date") {
		t.Fatalf("rerun should be a no-op, got err=%v out=%q", err, out)
	}
}

// TestSetupCopilotUnsupportedShellSkipsWithoutFailing proves a fish user's
// setup still configures the other agents and only warns about Copilot.
func TestSetupCopilotUnsupportedShellSkipsWithoutFailing(t *testing.T) {
	claudeDir, _ := setupDirs(t)
	t.Setenv(setup.EnvShellRC, "")
	t.Setenv("SHELL", "/usr/local/bin/fish")

	out, err := runCmd(t, "setup", "--all", "--yes")
	if err != nil {
		t.Fatalf("unsupported shell must not fail setup: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Copilot CLI: skipped") {
		t.Errorf("expected a Copilot skip warning, got: %q", out)
	}
	if _, err := os.Stat(filepath.Join(claudeDir, "settings.json")); err != nil {
		t.Errorf("Claude Code should still be configured: %v", err)
	}
}

// TestSetupOpenCodeWritesServiceEnvOnce proves --opencode writes the persisted
// token to service.json without echoing it, and a rerun is a no-op.
func TestSetupOpenCodeWritesServiceEnvOnce(t *testing.T) {
	setupDirs(t)
	path := filepath.Join(os.Getenv(setup.EnvOpenCodeDir), "service.json")

	out, err := runCmd(t, "setup", "--opencode", "--yes")
	if err != nil {
		t.Fatalf("setup apply: %v\n%s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"OTEL_EXPORTER_OTLP_ENDPOINT": "http://127.0.0.1:8765"`) ||
		!strings.Contains(string(data), "X-Burndown-Token=") ||
		strings.Contains(out, "X-Burndown-Token=") {
		t.Fatalf("service.json wrong or token echoed:\n%s\n---\n%s", data, out)
	}
	if !strings.Contains(out, "opencode service restart") {
		t.Errorf("expected the restart instruction, got: %q", out)
	}
	out, err = runCmd(t, "setup", "--opencode", "--check")
	if err != nil || !strings.Contains(out, "OpenCode: up to date") {
		t.Fatalf("rerun should be a no-op, got err=%v out=%q", err, out)
	}
}

// TestSetupOpenCodeOtherEndpointSkipsWithoutFailing proves an OpenCode that
// already exports elsewhere is left alone while the other agents are set up.
func TestSetupOpenCodeOtherEndpointSkipsWithoutFailing(t *testing.T) {
	claudeDir, _ := setupDirs(t)
	path := filepath.Join(os.Getenv(setup.EnvOpenCodeDir), "service.json")
	const existing = `{"env":{"OTEL_EXPORTER_OTLP_ENDPOINT":"https://otel.example.com"}}`
	if err := os.WriteFile(path, []byte(existing), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runCmd(t, "setup", "--claude", "--opencode", "--yes")
	if err != nil || !strings.Contains(out, "OpenCode: skipped") {
		t.Fatalf("err=%v out=%q", err, out)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != existing {
		t.Errorf("service.json changed: %s (err %v)", data, err)
	}
	if _, err := os.Stat(filepath.Join(claudeDir, "settings.json")); err != nil {
		t.Errorf("Claude Code not configured: %v", err)
	}
}
