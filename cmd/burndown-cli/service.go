package main

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/agent-burn-down/desktop-client/internal/platform"
	"github.com/agent-burn-down/desktop-client/internal/receiver"
)

// Collector startup wait; variables so tests need not wait in real time. The
// timeout leaves room for launchd to retry a failed launch, which it throttles
// to one attempt every 10 seconds.
var (
	collectorStartTimeout = 30 * time.Second
	collectorStartPoll    = 250 * time.Millisecond
)

// newServiceCmd builds the `service` command group for managing the collector
// as an OS background service (launchd on macOS).
func newServiceCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "service",
		Short: "Manage the collector background service (install, start, status...)",
		Long: "Install and control the collector as a launchd service that runs at\n" +
			"login and restarts on crash. On unsupported platforms every subcommand\n" +
			"reports that service management is unavailable.",
		Args: cobra.NoArgs,
	}
	cmd.AddCommand(
		newServiceInstallCmd(),
		serviceAction("uninstall", "Stop and remove the background service", svcUninstall),
		serviceAction("start", "Start (or restart) the background service", svcStart),
		serviceAction("stop", "Stop the background service without removing it", svcStop),
		serviceAction("status", "Show the background service state", svcStatus),
	)
	return cmd
}

// serviceAction builds a subcommand that resolves the platform service, then
// runs the given action. Resolution errors (including unsupported platforms)
// surface as a non-zero exit.
func serviceAction(
	use, short string, action func(*cobra.Command, platform.Service) error,
) *cobra.Command {
	return &cobra.Command{
		Use:          use,
		Short:        short,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			svc, err := newPlatformService()
			if err != nil {
				return err
			}
			return action(cmd, svc)
		},
	}
}

// newServiceInstallCmd builds `service install`, the one action taking a flag.
func newServiceInstallCmd() *cobra.Command {
	var (
		port int
		repo string
	)
	cmd := serviceAction("install", "Install and load the background service",
		func(cmd *cobra.Command, svc platform.Service) error {
			return svcInstall(cmd, svc, port, repo)
		})
	cmd.Flags().IntVar(&port, "port", receiver.DefaultPort,
		"loopback port for the collector; if omitted, the installed or last used port")
	cmd.Flags().StringVar(&repo, "repo", "", "attribute collected telemetry to this repository name")
	return cmd
}

func svcInstall(cmd *cobra.Command, svc platform.Service, flagPort int, repo string) error {
	if cmd.Flags().Changed("port") && !validPort(flagPort) {
		return fmt.Errorf("invalid --port %d: choose a port from 1 to 65535", flagPort)
	}
	port := servicePort(cmd, svc, flagPort)
	if err := svc.Install(port, repo); err != nil {
		return err
	}
	installed := func() int { return port }
	if err := waitForCollector(cmd.Context(), svc, installed); err != nil {
		return err
	}
	outln(cmd.OutOrStdout(), "Service installed and loaded.")
	return printStatus(cmd, svc)
}

// waitForCollector blocks until the collector answers /healthz. launchd accepts
// a job before its process is known to run, so a loaded service is not proof
// that anything is being collected. It also requires the job to be running,
// because a `serve` started by hand could be the one answering. port is asked
// before every probe, since a starting service may change the saved port.
func waitForCollector(ctx context.Context, svc platform.Service, port func() int) error {
	ctx, cancel := context.WithTimeout(ctx, collectorStartTimeout)
	defer cancel()
	for {
		probed := port()
		if _, err := probeHealthz(ctx, probed); err == nil {
			if status, err := svc.Status(); err == nil && status.State == platform.StateRunning {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("service loaded, but its collector is not running and answering on "+
				"127.0.0.1:%d after %s; run `burndown-cli doctor`",
				probed, collectorStartTimeout)
		case <-time.After(collectorStartPoll):
		}
	}
}

func svcUninstall(cmd *cobra.Command, svc platform.Service) error {
	status, err := svc.Status()
	if err != nil {
		return err
	}
	if status.State == platform.StateNotInstalled {
		outln(cmd.OutOrStdout(), "Service is not installed; nothing to do.")
		return nil
	}
	if err := svc.Uninstall(); err != nil {
		return err
	}
	outln(cmd.OutOrStdout(), "Service stopped and removed.")
	return nil
}

func svcStart(cmd *cobra.Command, svc platform.Service) error {
	if err := svc.Start(); err != nil {
		return err
	}
	// Where the definition's port cannot be read, the saved one stands in, and
	// the starting `serve` may change it.
	port := func() int { return servicePort(cmd, svc, receiver.DefaultPort) }
	if err := waitForCollector(cmd.Context(), svc, port); err != nil {
		return err
	}
	outln(cmd.OutOrStdout(), "Service started.")
	return printStatus(cmd, svc)
}

func svcStop(cmd *cobra.Command, svc platform.Service) error {
	if err := svc.Stop(); err != nil {
		return err
	}
	outln(cmd.OutOrStdout(), "Service stopped.")
	return nil
}

func svcStatus(cmd *cobra.Command, svc platform.Service) error {
	return printStatus(cmd, svc)
}

func printStatus(cmd *cobra.Command, svc platform.Service) error {
	status, err := svc.Status()
	if err != nil {
		return err
	}
	outf(cmd.OutOrStdout(), "Status: %s\n", status)
	return nil
}
