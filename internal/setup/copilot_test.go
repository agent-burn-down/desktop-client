package setup

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const testToken = "0123456789abcdef"

func rcPath(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".zshrc")
	if contents != "" {
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(EnvShellRC, path)
	return path
}

func applyCopilot(t *testing.T, port int, token string) *CopilotPlan {
	t.Helper()
	plan, err := PlanCopilot(port, token)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Empty() {
		if _, err := plan.Apply(); err != nil {
			t.Fatal(err)
		}
	}
	return plan
}

func TestPlanCopilotAppendsBlockPreservingContent(t *testing.T) {
	path := rcPath(t, "export PATH=/opt/bin:$PATH\nalias ll='ls -l'")
	plan := applyCopilot(t, 8765, testToken)
	if plan.Empty() {
		t.Fatal("first run should add the block")
	}
	got, _ := os.ReadFile(path)
	text := string(got)
	if !strings.HasPrefix(text, "export PATH=/opt/bin:$PATH\nalias ll='ls -l'\n\n"+copilotBlockStart) {
		t.Fatalf("existing content not preserved ahead of block:\n%s", text)
	}
	for _, want := range []string{
		"OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:8765",
		"OTEL_EXPORTER_OTLP_PROTOCOL=http/json",
		"X-Burndown-Token=" + testToken,
		"COPILOT_OTEL_ENABLED=true",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("block missing %q", want)
		}
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o644 {
		t.Errorf("mode = %v, want existing 0644 preserved", info.Mode().Perm())
	}
}

func TestPlanCopilotIsIdempotent(t *testing.T) {
	path := rcPath(t, "")
	applyCopilot(t, 8765, testToken)
	first, _ := os.ReadFile(path)
	if plan := applyCopilot(t, 8765, testToken); !plan.Empty() {
		t.Fatalf("second run should be a no-op, got %v", plan.Descriptions())
	}
	second, _ := os.ReadFile(path)
	if string(first) != string(second) {
		t.Fatal("no-op run changed the file")
	}
	if strings.Count(string(second), copilotBlockStart) != 1 {
		t.Fatal("block duplicated")
	}
}

func TestPlanCopilotReplacesBlockOnTokenRotation(t *testing.T) {
	path := rcPath(t, "# before\n")
	applyCopilot(t, 8765, testToken)
	if err := appendLine(path, "# after"); err != nil {
		t.Fatal(err)
	}
	plan := applyCopilot(t, 9000, "fedcba9876543210")
	if plan.Empty() || !strings.HasPrefix(plan.Descriptions()[0], "update") {
		t.Fatalf("rotation should update the block, got %v", plan.Descriptions())
	}
	got, _ := os.ReadFile(path)
	text := string(got)
	if strings.Contains(text, testToken) || !strings.Contains(text, "fedcba9876543210") {
		t.Fatal("old token not replaced")
	}
	if !strings.Contains(text, "127.0.0.1:9000") || strings.Count(text, copilotBlockStart) != 1 {
		t.Fatalf("block not replaced in place:\n%s", text)
	}
	if !strings.HasPrefix(text, "# before\n") || !strings.HasSuffix(text, "# after\n") {
		t.Fatalf("surrounding content not preserved:\n%s", text)
	}
}

func appendLine(path, line string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // test helper
	_, err = f.WriteString(line + "\n")
	return err
}

func TestPlanCopilotRefusesUnterminatedBlock(t *testing.T) {
	original := "x=1\n" + copilotBlockStart + "\nfunction gh { :; }\n"
	path := rcPath(t, original)
	if _, err := PlanCopilot(8765, testToken); err == nil {
		t.Fatal("expected refusal for a start marker without an end marker")
	}
	got, _ := os.ReadFile(path)
	if string(got) != original {
		t.Fatal("file modified despite refusal")
	}
}

func TestPlanCopilotDescriptionsRedactToken(t *testing.T) {
	rcPath(t, "")
	plan, err := PlanCopilot(8765, testToken)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(plan.Descriptions(), "\n"), testToken) {
		t.Fatal("token leaked into plan descriptions")
	}
}

func TestPlanCopilotApplyBacksUp(t *testing.T) {
	rcPath(t, "original\n")
	plan, err := PlanCopilot(8765, testToken)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := plan.Apply()
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(backup)
	if err != nil || string(got) != "original\n" {
		t.Fatalf("backup %q = %q, %v", backup, got, err)
	}
}

func TestShellRCSelection(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(EnvShellRC, "")
	t.Setenv("ZDOTDIR", "")

	t.Setenv("SHELL", "/bin/zsh")
	if got, _ := ShellRC(); got != filepath.Join(home, ".zshrc") {
		t.Errorf("zsh rc = %q", got)
	}
	zdot := t.TempDir()
	t.Setenv("ZDOTDIR", zdot)
	if got, _ := ShellRC(); got != filepath.Join(zdot, ".zshrc") {
		t.Errorf("zsh rc with ZDOTDIR = %q", got)
	}
	t.Setenv("SHELL", "/opt/homebrew/bin/fish")
	if _, err := ShellRC(); !errors.Is(err, ErrUnsupportedShell) {
		t.Errorf("fish: err = %v, want ErrUnsupportedShell", err)
	}
}

func TestDetectCopilot(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(EnvCopilotDir, dir)
	if detected, got, err := DetectCopilot(); err != nil || !detected || got != dir {
		t.Fatalf("DetectCopilot = %v %q %v, want detected at %q", detected, got, err, dir)
	}
	t.Setenv(EnvCopilotDir, filepath.Join(dir, "missing"))
	t.Setenv("PATH", "")
	if detected, _, _ := DetectCopilot(); detected {
		t.Fatal("missing dir and empty PATH should report not detected")
	}
}

func TestCopilotDirHonoursCopilotHome(t *testing.T) {
	t.Setenv(EnvCopilotDir, "")
	t.Setenv("COPILOT_HOME", "/custom/copilot")
	if got, _ := CopilotDir(); got != "/custom/copilot" {
		t.Fatalf("CopilotDir = %q, want COPILOT_HOME", got)
	}
}

// TestCopilotBlockWrapsOnlyCopilotCommands sources the real block in each
// supported shell with a fake `gh` and `copilot` on PATH that print their
// environment, proving the OTel settings reach Copilot and nothing else.
func TestCopilotBlockWrapsOnlyCopilotCommands(t *testing.T) {
	bin := t.TempDir()
	fake := "#!/bin/sh\necho \"args=$*\"\necho \"endpoint=${OTEL_EXPORTER_OTLP_ENDPOINT-unset}\"\n"
	for _, name := range []string{"gh", "copilot"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(fake), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rc := filepath.Join(t.TempDir(), "rc")
	// A pre-existing alias must not break the function definitions under zsh.
	block := "alias gh='gh'\n" + copilotBlock(8765, testToken) + "\n"
	if err := os.WriteFile(rc, []byte(block), 0o644); err != nil {
		t.Fatal(err)
	}
	script := ". " + rc + "; gh copilot -p hi; gh pr list; copilot --version"
	for _, shell := range []string{"zsh", "bash"} {
		path, err := exec.LookPath(shell)
		if err != nil {
			t.Logf("%s not installed; skipping", shell)
			continue
		}
		t.Run(shell, func(t *testing.T) {
			cmd := exec.Command(path, "-c", script)
			cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + t.TempDir()}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s: %v\n%s", shell, err, out)
			}
			want := strings.Join([]string{
				"args=copilot -p hi", "endpoint=http://127.0.0.1:8765",
				"args=pr list", "endpoint=unset",
				"args=--version", "endpoint=http://127.0.0.1:8765",
			}, "\n") + "\n"
			if string(out) != want {
				t.Fatalf("%s output:\n%s\nwant:\n%s", shell, out, want)
			}
		})
	}
}
