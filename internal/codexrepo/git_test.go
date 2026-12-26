//go:build !windows

package codexrepo

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// hangGit puts a git on PATH that never answers in time. Its child keeps the
// output pipe open after git itself is killed, as a stuck helper would.
func hangGit(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	script := []byte("#!/bin/sh\nsleep 5 &\nwait\n")
	// #nosec G306 -- the fake git has to be executable.
	if err := os.WriteFile(filepath.Join(bin, "git"), script, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	previous := gitTimeout
	gitTimeout = 200 * time.Millisecond
	t.Cleanup(func() { gitTimeout = previous })
}

func TestGitCallsTimeOut(t *testing.T) {
	calls := map[string]func(string) string{
		"origin remote": gitOriginRemote, "common root": gitCommonRoot,
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			hangGit(t)
			start := time.Now()
			if got := call(t.TempDir()); got != "" {
				t.Errorf("got %q, want \"\"", got)
			}
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Errorf("took %v, want the timeout to end it", elapsed)
			}
		})
	}
}

func TestAttributeFallsBackWhenGitHangs(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "project")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := os.Getenv("PATH")
	t.Setenv("PATH", "")
	without, err := Attribute(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", path)
	hangGit(t)
	got, err := Attribute(dir)
	if err != nil || got != without || got.Tier != TierHashed {
		t.Fatalf("Attribute = %+v, %v; want %+v as without git", got, err, without)
	}
}
