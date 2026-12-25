package platform

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// notifyTimeout bounds a notification command that never returns.
const notifyTimeout = 5 * time.Second

// notifyRunner runs the notification command to completion; a package-level var
// so tests can stub it. Unlike commander it waits, so the long-running daemon
// reaps the child and sees a script failure.
var notifyRunner = func(name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
	defer cancel()
	//nolint:gosec // G204: name is the fixed "osascript", message is escaped by Notify
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("run %s: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

var appleScriptEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

// Notify best-effort shows a desktop notification on macOS and does nothing
// elsewhere. It is never fatal: callers should log a failure and keep going.
func Notify(message string) error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	script := `display notification "` + appleScriptEscaper.Replace(message) +
		`" with title "Agent Burndown"`
	return notifyRunner("osascript", "-e", script)
}
