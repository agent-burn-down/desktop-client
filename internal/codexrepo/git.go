package codexrepo

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

// gitTimeout bounds each git call. They run under the Resolver's lock, so one
// stuck on a hung filesystem would stall ingestion. Tests shorten it.
var gitTimeout = 3 * time.Second

// gitOutput runs git in path and returns its trimmed output.
func gitOutput(path string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	// #nosec G204 -- git and every option are fixed; path is a single argument
	// to -C and is never interpreted by a shell.
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", path}, args...)...)
	// Killing git doesn't close a pipe that one of its children still holds.
	cmd.WaitDelay = gitTimeout / 3
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}
