package main

import (
	"context"
	"errors"
	"fmt"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/agent-burn-down/desktop-client/internal/config"
	"github.com/agent-burn-down/desktop-client/internal/credstore"
	"github.com/agent-burn-down/desktop-client/internal/daemon"
	"github.com/agent-burn-down/desktop-client/internal/platform"
	"github.com/agent-burn-down/desktop-client/internal/receiver"
)

// notifyUser is platform.Notify by a package var so tests can stub it, as with
// openURL: `go test` must never raise a real notification.
var notifyUser = platform.Notify

// newServeCmd builds the `serve` subcommand that runs the collector daemon.
func newServeCmd() *cobra.Command {
	var (
		port    int
		verbose bool
		repo    string
	)
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the collector daemon (receiver, normalize, filter, queue, upload)",
		Long: "Run the local collector: bind the loopback OTLP receiver, normalize and\n" +
			"filter incoming telemetry, queue it durably, and upload to the backend on\n" +
			"the server policy cadence. Runs until SIGTERM/SIGINT, then drains cleanly.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runServe(cmd.Context(), resolvePort(cmd, port), verbose, repo)
		},
	}
	cmd.Flags().IntVar(&port, "port", receiver.DefaultPort,
		"loopback port for the OTLP receiver; if omitted, the port it last used")
	cmd.Flags().BoolVar(&verbose, "verbose", false, "also log to stderr")
	cmd.Flags().StringVar(&repo, "repo", "", "attribute collected telemetry to this repository name")
	return cmd
}

// runServe loads and validates config, builds the daemon, and runs it until a
// termination signal arrives.
func runServe(ctx context.Context, port int, verbose bool, repo string) error {
	store, err := credstore.Open()
	if err != nil {
		return err
	}
	cfg, err := loadServeConfig(store)
	if err != nil {
		return err
	}
	d, err := startDaemon(store, cfg, port, verbose, repo)
	if err != nil {
		return err
	}
	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return d.Run(sigCtx)
}

// startDaemon builds the daemon and saves its port only once the receiver holds
// it, so a failed start cannot change where later commands look.
func startDaemon(
	store config.Store, cfg *config.Config, port int, verbose bool, repo string,
) (*daemon.Daemon, error) {
	d, err := daemon.New(daemon.Options{
		Config: cfg, Store: store, Port: port, Verbose: verbose, Repo: repo, Notify: notifyUser,
	})
	if err != nil {
		return nil, err
	}
	if err := persistReceiverPort(store, cfg, port); err != nil {
		return nil, errors.Join(fmt.Errorf("save receiver port %d: %w", port, err), d.Close())
	}
	return d, nil
}

// loadServeConfig loads the collector config and verifies it is registered,
// pointing the user at login when it is not.
func loadServeConfig(store config.Store) (*config.Config, error) {
	cfg, err := store.Load()
	if err != nil {
		return nil, fmt.Errorf("%w\nrun `burndown-cli login` to register this collector first", err)
	}
	if cfg.APIURL == "" || cfg.CollectorKey == "" || cfg.CollectorID == 0 {
		return nil, fmt.Errorf(
			"config is incomplete (need api_url, collector_key, collector_id); " +
				"run `burndown-cli login` to register this collector first")
	}
	return cfg, nil
}

// persistReceiverPort records the port the receiver is bound to so
// `doctor`/`status` can find it later even when invoked without an explicit
// --port. It is a no-op when the port has not changed, avoiding a redundant
// config write on every restart.
func persistReceiverPort(store config.Store, cfg *config.Config, port int) error {
	if cfg.ReceiverPort == port {
		return nil
	}
	cfg.ReceiverPort = port
	return store.Save(cfg)
}
