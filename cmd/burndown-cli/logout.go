package main

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/agent-burn-down/desktop-client/internal/credstore"
	"github.com/agent-burn-down/desktop-client/internal/platform"
	"github.com/agent-burn-down/desktop-client/internal/receiver"
)

// purger removes the stored collector credentials.
type purger interface {
	Purge() ([]credstore.RemovedKey, error)
}

// openPurger and probeCollector are package vars so tests can stub them.
var (
	openPurger     = func() (purger, error) { return credstore.Open() }
	probeCollector = probeHealthz
)

// newLogoutCmd builds the `logout` command.
func newLogoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Remove the collector key from this machine",
		Long: "Stop the background service and remove the collector key from this\n" +
			"machine. The key is not revoked: it stays valid on the server until it\n" +
			"expires unless an org admin revokes it in the dashboard. Queued\n" +
			"telemetry is kept.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runLogout(cmd)
		},
	}
}

func runLogout(cmd *cobra.Command) error {
	store, err := openPurger()
	if err != nil {
		return err
	}
	// The daemon holds the key in memory and could save a rotated one back.
	stopped, err := stopRunningService()
	if err != nil {
		return fmt.Errorf("the collector key was not removed: could not stop the collector "+
			"service; run `burndown-cli service stop`, then logout again: %w", err)
	}
	if stopped {
		outln(cmd.OutOrStdout(), "Stopped the collector service.")
	}
	keys, err := store.Purge()
	if err != nil {
		return fmt.Errorf("logout incomplete, fix the problem and run it again: %w", err)
	}
	reportLogout(cmd, keys, stopped)
	warnIfStillRunning(cmd)
	return nil
}

// stopRunningService stops the managed service, reporting whether it was
// running. An installed service is stopped even when it has no process, since
// launchd may be about to relaunch it after a crash.
func stopRunningService() (bool, error) {
	svc, err := newPlatformService()
	if errors.Is(err, platform.ErrUnsupported) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	status, err := svc.Status()
	if err != nil || status.State == platform.StateNotInstalled {
		return false, err
	}
	if err := svc.Stop(); err != nil {
		return false, err
	}
	return status.State == platform.StateRunning, nil
}

func reportLogout(cmd *cobra.Command, keys []credstore.RemovedKey, stopped bool) {
	w := cmd.OutOrStdout()
	if len(keys) == 0 {
		outln(w, "No collector key was stored on this machine; nothing to remove.")
	} else {
		outln(w, "Removed the collector key from this machine.")
		for _, k := range keys {
			printRemovedKey(cmd, k)
		}
		outln(w, "The key is still valid on the server until it expires (up to 90 days)\n"+
			"unless an org admin revokes it in the dashboard.")
	}
	outln(w, "Run `burndown-cli login` to sign back in.")
	if stopped {
		outln(w, "Then run `burndown-cli service start` to resume collecting.\n"+
			"If you are not signing back in, run `burndown-cli service uninstall`, or the\n"+
			"service will start again at your next macOS login.")
	}
}

// printRemovedKey identifies a removed key so an admin can revoke it.
func printRemovedKey(cmd *cobra.Command, k credstore.RemovedKey) {
	w := cmd.OutOrStdout()
	switch {
	case k.Key != "" && k.ID != 0:
		outf(w, "  key %s… (key id %d)\n", keyPrefix(k.Key), k.ID)
	case k.Key != "":
		outf(w, "  key %s…\n", keyPrefix(k.Key))
	case k.ID != 0:
		outf(w, "  key id %d\n", k.ID)
	}
}

// warnIfStillRunning flags a collector that outlived the purge, such as a
// `serve` started by hand. Another program could be answering on the port.
func warnIfStillRunning(cmd *cobra.Command) {
	port := resolvePort(cmd, receiver.DefaultPort)
	if _, err := probeCollector(cmd.Context(), port); err != nil {
		return
	}
	outf(cmd.OutOrStdout(), "warning: a collector is still answering on 127.0.0.1:%d. Stop it: "+
		"it still holds the key\nand can save it again. Then run `burndown-cli logout` once more.\n",
		port)
}
