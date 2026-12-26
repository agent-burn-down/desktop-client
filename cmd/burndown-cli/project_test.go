package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agent-burn-down/desktop-client/internal/config"
)

// projectDir returns a directory named "scratch" and isolates local state.
func projectDir(t *testing.T) string {
	t.Helper()
	t.Setenv(config.EnvConfigDir, filepath.Join(t.TempDir(), "burndown"))
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "scratch")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func mustProject(t *testing.T, args ...string) string {
	t.Helper()
	out, err := runCmd(t, append([]string{"project"}, args...)...)
	if err != nil {
		t.Fatalf("project %v: %v", args, err)
	}
	return out
}

func TestProjectSetShowUnset(t *testing.T) {
	dir := projectDir(t)
	automatic := mustProject(t, "show", "--path", dir)
	if !strings.Contains(automatic, "project:   scratch") ||
		!strings.Contains(automatic, "source:    hash of the project path") {
		t.Fatalf("show before set:\n%s", automatic)
	}

	mustProject(t, "set", "acme", "--path", dir)
	shown := mustProject(t, "show", "--path", filepath.Join(dir, "sub"))
	for _, want := range []string{
		"project:   acme", "repo_key:  named:acme", "declared with `project set` on " + dir + "\n",
	} {
		if !strings.Contains(shown, want) {
			t.Errorf("show after set is missing %q:\n%s", want, shown)
		}
	}

	if out := mustProject(t, "unset", "--path", dir); !strings.Contains(out, automatic) {
		t.Errorf("unset should print the automatic project again:\n%s", out)
	}
}

func TestProjectDefaultsToCurrentDirectory(t *testing.T) {
	dir := projectDir(t)
	t.Chdir(dir)
	mustProject(t, "set", "acme")
	if out := mustProject(t, "show"); !strings.Contains(out, "named:acme") {
		t.Fatalf("show in the current directory:\n%s", out)
	}
}

func TestProjectSetRejectsBadInput(t *testing.T) {
	dir := projectDir(t)
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"set", "My App", "--path", dir}, `try "my-app"`},
		{[]string{"set", "acme", "--path", filepath.Join(dir, "typo")}, "no such file"},
		{[]string{"set", "acme", "--path", file}, "is not a directory"},
		{[]string{"show", "--path", filepath.Join(dir, "typo")}, "no such file"},
		{[]string{"set"}, "accepts 1 arg"},
	}
	for _, c := range cases {
		_, err := runCmd(t, append([]string{"project"}, c.args...)...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("project %v = %v, want an error containing %q", c.args, err, c.want)
		}
	}
}

func TestProjectUnsetExplainsWhatIsDeclared(t *testing.T) {
	dir := projectDir(t)
	if _, err := runCmd(t, "project", "unset", "--path", dir); err == nil ||
		!strings.Contains(err.Error(), "no project is declared on "+dir) {
		t.Fatalf("unset with nothing declared = %v", err)
	}
	mustProject(t, "set", "acme", "--path", dir)
	_, err := runCmd(t, "project", "unset", "--path", filepath.Join(dir, "sub"))
	if err == nil || !strings.Contains(err.Error(), `project unset --path "`+dir+`"`) {
		t.Fatalf("unset on an inheriting directory = %v, want it to name %s", err, dir)
	}
}

func TestProjectShowReportsCorruptDeclarations(t *testing.T) {
	dir := projectDir(t)
	mustProject(t, "set", "acme", "--path", dir)
	configDir, err := config.Dir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "projects.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runCmd(t, "project", "show", "--path", dir); err == nil ||
		!strings.Contains(err.Error(), "corrupt") {
		t.Fatalf("show with a corrupt file = %v, want an error", err)
	}
}
