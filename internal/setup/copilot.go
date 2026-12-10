package setup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Environment overrides for Copilot setup. Tests point these at temporary
// paths so the real ~/.copilot and shell rc file are never touched.
const (
	EnvCopilotDir = "BURNDOWN_COPILOT_DIR"
	EnvShellRC    = "BURNDOWN_SHELL_RC"
)

// Markers delimiting the block setup manages in the shell rc file. Everything
// between them (inclusive) is owned by setup and rewritten on every run.
const (
	copilotBlockStart = "# >>> burndown copilot >>>"
	copilotBlockEnd   = "# <<< burndown copilot <<<"
)

// ErrUnsupportedShell is returned when the login shell is neither zsh nor
// bash, so setup cannot know which rc file to edit or which syntax it takes.
var ErrUnsupportedShell = errors.New("unsupported shell")

// CopilotDir returns the Copilot CLI config directory, honouring the
// BURNDOWN_COPILOT_DIR override, then Copilot's own COPILOT_HOME, and
// otherwise defaulting to ~/.copilot.
func CopilotDir() (string, error) {
	if d := os.Getenv(EnvCopilotDir); d != "" {
		return d, nil
	}
	return agentDir("COPILOT_HOME", ".copilot")
}

// DetectCopilot reports whether Copilot CLI appears installed: its config
// directory exists (created by both `copilot` and `gh copilot`) or the
// `copilot` binary is on PATH.
func DetectCopilot() (detected bool, dir string, err error) {
	return detect(CopilotDir, "copilot")
}

// ShellRC returns the interactive rc file for the user's login shell: the
// BURNDOWN_SHELL_RC override, else $ZDOTDIR/.zshrc (or ~/.zshrc) for zsh, and
// ~/.bash_profile on macOS or ~/.bashrc elsewhere for bash. Any other shell
// yields ErrUnsupportedShell.
func ShellRC() (string, error) {
	if p := os.Getenv(EnvShellRC); p != "" {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	switch shell := filepath.Base(os.Getenv("SHELL")); shell {
	case "zsh":
		if zdot := os.Getenv("ZDOTDIR"); zdot != "" {
			return filepath.Join(zdot, ".zshrc"), nil
		}
		return filepath.Join(home, ".zshrc"), nil
	case "bash":
		if runtime.GOOS == "darwin" {
			return filepath.Join(home, ".bash_profile"), nil
		}
		return filepath.Join(home, ".bashrc"), nil
	default:
		return "", fmt.Errorf("%w %q: add the Copilot settings manually, or set %s "+
			"to a bash/zsh rc file", ErrUnsupportedShell, shell, EnvShellRC)
	}
}

// copilotBlock renders the managed rc block. Copilot CLI reads its OTel
// settings only from the environment, so the block wraps the `copilot` and
// `gh copilot` commands in functions that set them for that process alone.
// Exporting them globally would point every OTel-instrumented program in the
// shell at the collector, and their logs would be misread as agent telemetry.
//
// `env` runs the real binary from PATH, so the wrappers never recurse. The
// `function name {` form is used because zsh rejects `name() {` when an alias
// of the same name already exists.
func copilotBlock(port int, token string) string {
	endpoint := fmt.Sprintf("http://127.0.0.1:%d", port)
	return strings.Join([]string{
		copilotBlockStart,
		"# Managed by `burndown-cli setup`: sends GitHub Copilot CLI telemetry to the",
		"# local Agent Burndown collector. Re-run setup to update; delete to disable.",
		"function _burndown_copilot_env {",
		"  env COPILOT_OTEL_ENABLED=true \\",
		"    OTEL_EXPORTER_OTLP_ENDPOINT=" + endpoint + " \\",
		"    OTEL_EXPORTER_OTLP_PROTOCOL=http/json \\",
		"    OTEL_EXPORTER_OTLP_HEADERS=" + otlpHeaderValue(token) + " \\",
		`    "$@"`,
		"}",
		`function copilot { _burndown_copilot_env copilot "$@"; }`,
		"function gh {",
		`  if [ "${1-}" = copilot ]; then _burndown_copilot_env gh "$@"; else command gh "$@"; fi`,
		"}",
		copilotBlockEnd,
	}, "\n")
}

// CopilotPlan is the pending change to the shell rc file's managed block.
type CopilotPlan struct {
	// Path is the shell rc file the plan targets.
	Path string
	// text is the full desired file contents after the edit.
	text    string
	changes []string
}

// Empty reports whether the plan would change nothing.
func (p *CopilotPlan) Empty() bool { return len(p.changes) == 0 }

// Descriptions returns the human-readable edit lines. The receiver token is
// never included.
func (p *CopilotPlan) Descriptions() []string { return p.changes }

// PlanCopilot computes the managed-block edit for the user's shell rc file.
// The block is appended when absent and replaced when it differs (a new port
// or rotated token). A start marker without its end marker is refused rather
// than guessed at, leaving the file untouched.
func PlanCopilot(port int, token string) (*CopilotPlan, error) {
	path, err := ShellRC()
	if err != nil {
		return nil, err
	}
	text, err := readIfExists(path)
	if err != nil {
		return nil, err
	}
	updated, action, err := upsertCopilotBlock(text, copilotBlock(port, token))
	if err != nil {
		return nil, fmt.Errorf("refusing to edit %s: %w; file left unchanged", path, err)
	}
	plan := &CopilotPlan{Path: path, text: updated}
	if action != "" {
		plan.changes = []string{fmt.Sprintf(
			"%s Copilot CLI wrapper block in %s (endpoint http://127.0.0.1:%d, token <redacted>)",
			action, path, port)}
	}
	return plan, nil
}

// upsertCopilotBlock returns text with block appended or swapped in for an
// existing managed block, plus the action taken ("add", "update", or "" when
// already current).
func upsertCopilotBlock(text, block string) (string, string, error) {
	start := strings.Index(text, copilotBlockStart)
	if start < 0 {
		sep := ""
		if text != "" {
			sep = "\n"
			if !strings.HasSuffix(text, "\n") {
				sep = "\n\n"
			}
		}
		return text + sep + block + "\n", "add", nil
	}
	rel := strings.Index(text[start:], copilotBlockEnd)
	if rel < 0 {
		return "", "", fmt.Errorf("found %q without a matching %q", copilotBlockStart, copilotBlockEnd)
	}
	end := start + rel + len(copilotBlockEnd)
	if text[start:end] == block {
		return text, "", nil
	}
	return text[:start] + block + text[end:], "update", nil
}

// Apply backs up the existing rc file (if any) and writes the new contents,
// keeping the file's existing permissions. The backup path is returned, empty
// when no prior file existed.
func (p *CopilotPlan) Apply() (backup string, err error) {
	backup, err = backupFile(p.Path, ".bak.")
	if err != nil {
		return "", err
	}
	mode := os.FileMode(0o600)
	if info, statErr := os.Stat(p.Path); statErr == nil {
		mode = info.Mode().Perm()
	}
	if err := os.MkdirAll(filepath.Dir(p.Path), 0o750); err != nil {
		return "", fmt.Errorf("create %s: %w", filepath.Dir(p.Path), err)
	}
	if err := os.WriteFile(p.Path, []byte(p.text), mode); err != nil {
		return "", fmt.Errorf("write %s: %w", p.Path, err)
	}
	return backup, nil
}
