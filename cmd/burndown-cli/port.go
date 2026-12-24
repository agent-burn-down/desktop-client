package main

import (
	"github.com/spf13/cobra"

	"github.com/agent-burn-down/desktop-client/internal/config"
	"github.com/agent-burn-down/desktop-client/internal/platform"
)

// resolvePort picks the receiver port a command should target: an
// explicit --port flag wins, then the port `serve` last persisted to
// config.json, then flagPort (already defaulted to receiver.DefaultPort by
// the flag registration).
func resolvePort(cmd *cobra.Command, flagPort int) int {
	if cmd.Flags().Changed("port") {
		return flagPort
	}
	if port, ok := persistedPort(); ok {
		return port
	}
	return flagPort
}

// persistedPort reads the receiver port serve last recorded in config.json,
// tolerating a missing or unreadable config (fresh install, no serve yet). It
// reads the file directly rather than through credstore: the port is not a
// secret, and an unavailable keychain must not make it look unset. The file can
// be hand-edited, so an out-of-range port counts as unset.
func persistedPort() (int, bool) {
	store, err := config.NewFileStore()
	if err != nil {
		return 0, false
	}
	cfg, err := store.Load()
	if err != nil || !validPort(cfg.ReceiverPort) {
		return 0, false
	}
	return cfg.ReceiverPort, true
}

// servicePort picks the background service's port: an explicit --port flag, then
// the port in the installed service definition, then as resolvePort. The
// definition comes first because a manual `serve` changes the saved port.
func servicePort(cmd *cobra.Command, svc platform.Service, flagPort int) int {
	if !cmd.Flags().Changed("port") {
		if port, ok := svc.InstalledPort(); ok {
			return port
		}
	}
	return resolvePort(cmd, flagPort)
}

// validPort reports whether port is one a collector can listen on.
func validPort(port int) bool {
	return port >= 1 && port <= 65535
}
