package main

import (
	"github.com/spf13/cobra"

	"github.com/agent-burn-down/desktop-client/internal/config"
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
// secret, and an unavailable keychain must not make it look unset. serve saves
// its port before binding it, so an out-of-range one counts as unset.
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

// validPort reports whether port is one a collector can listen on.
func validPort(port int) bool {
	return port >= 1 && port <= 65535
}
