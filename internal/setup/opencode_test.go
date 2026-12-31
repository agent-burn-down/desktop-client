package setup

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testOpenCodeToken = "opencode-test-token"

// writeServiceJSON points setup at a temp OpenCode config directory holding
// content, or an empty one when content is "".
func writeServiceJSON(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(EnvOpenCodeDir, dir)
	path := filepath.Join(dir, "service.json")
	if content != "" {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func applyOpenCode(t *testing.T, port int, token string) (*OpenCodePlan, string) {
	t.Helper()
	plan, err := PlanOpenCode(port, token)
	if err != nil {
		t.Fatalf("PlanOpenCode: %v", err)
	}
	backup, err := plan.Apply()
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	return plan, backup
}

func readServiceJSON(t *testing.T, path string) (settings, env map[string]any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatal(err)
	}
	env, _ = settings["env"].(map[string]any)
	return settings, env
}

func TestPlanOpenCodeFreshThenNoOp(t *testing.T) {
	path := writeServiceJSON(t, "")
	plan, backup := applyOpenCode(t, 9000, testOpenCodeToken)
	if backup != "" {
		t.Errorf("no prior file, got backup %q", backup)
	}
	if out := strings.Join(plan.Descriptions(), "\n"); strings.Contains(out, testOpenCodeToken) {
		t.Errorf("token echoed in plan: %s", out)
	}
	_, env := readServiceJSON(t, path)
	if env[otlpEndpointKey] != "http://127.0.0.1:9000" ||
		env[otlpHeadersKey] != "X-Burndown-Token="+testOpenCodeToken {
		t.Errorf("env = %v", env)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v err = %v, want 0600", info.Mode(), err)
	}
	if again, err := PlanOpenCode(9000, testOpenCodeToken); err != nil || !again.Empty() {
		t.Errorf("second plan: err=%v changes=%v", err, again.Descriptions())
	}
}

func TestPlanOpenCodePreservesOtherSettings(t *testing.T) {
	path := writeServiceJSON(t,
		`{"password":"pw","port":49374,"env":{"FOO":"bar","OTEL_EXPORTER_OTLP_HEADERS":"a=b"}}`)
	if _, backup := applyOpenCode(t, 8765, testOpenCodeToken); backup == "" {
		t.Error("expected a backup of the existing file")
	}
	settings, env := readServiceJSON(t, path)
	if settings["password"] != "pw" || settings["port"] != float64(49374) || env["FOO"] != "bar" {
		t.Errorf("settings lost: %v", settings)
	}
	if want := "a=b,X-Burndown-Token=" + testOpenCodeToken; env[otlpHeadersKey] != want {
		t.Errorf("headers = %v, want %q", env[otlpHeadersKey], want)
	}
}

func TestPlanOpenCodeUpdatesStalePortAndToken(t *testing.T) {
	path := writeServiceJSON(t, "")
	applyOpenCode(t, 8765, "old-token")
	if plan, _ := applyOpenCode(t, 8766, "new-token"); len(plan.Descriptions()) != 2 {
		t.Errorf("changes = %v, want endpoint and header", plan.Descriptions())
	}
	_, env := readServiceJSON(t, path)
	if env[otlpEndpointKey] != "http://127.0.0.1:8766" ||
		env[otlpHeadersKey] != "X-Burndown-Token=new-token" {
		t.Errorf("env = %v", env)
	}
}

// TestPlanOpenCodeRefusesOtherEndpoint includes a loopback one: a local trace
// viewer is just as much someone else's setting as a remote collector.
func TestPlanOpenCodeRefusesOtherEndpoint(t *testing.T) {
	for _, endpoint := range []string{"https://otel.example.com", "http://localhost:4318"} {
		writeServiceJSON(t, `{"env":{"OTEL_EXPORTER_OTLP_ENDPOINT":"`+endpoint+`"}}`)
		if _, err := PlanOpenCode(8765, testOpenCodeToken); !errors.Is(err, ErrOtherOTLPEndpoint) {
			t.Errorf("%s: err = %v, want ErrOtherOTLPEndpoint", endpoint, err)
		}
	}
}

func TestPlanOpenCodeRejectsMalformedFile(t *testing.T) {
	for _, content := range []string{"{not json", `{"env":"nope"}`} {
		writeServiceJSON(t, content)
		if _, err := PlanOpenCode(8765, testOpenCodeToken); err == nil {
			t.Errorf("%s: expected an error", content)
		}
	}
}

func TestOpenCodeDirPrecedence(t *testing.T) {
	t.Setenv("HOME", "/h")
	t.Setenv(EnvOpenCodeDir, "")
	t.Setenv("OPENCODE_CONFIG_DIR", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	for _, step := range []struct{ key, value, want string }{
		{"HOME", "/h", "/h/.config/opencode"},
		{"XDG_CONFIG_HOME", "/x", "/x/opencode"},
		{"OPENCODE_CONFIG_DIR", "/o", "/o"},
		{EnvOpenCodeDir, "/b", "/b"},
	} {
		t.Setenv(step.key, step.value)
		if got, err := OpenCodeDir(); err != nil || got != step.want {
			t.Errorf("with %s: dir = %q err = %v, want %q", step.key, got, err, step.want)
		}
	}
}
