package main

import (
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/agent-burn-down/desktop-client/internal/credstore"
	"github.com/agent-burn-down/desktop-client/internal/platform"
	"github.com/agent-burn-down/desktop-client/internal/receiver"
	"github.com/agent-burn-down/desktop-client/internal/setup"
)

// setupFlags holds the parsed `setup` command flags.
type setupFlags struct {
	port                               int
	check, all, claude, codex, copilot bool
	yes                                bool
}

// newSetupCmd builds the `setup` command: write OTEL config for detected agents
// idempotently, with a --check dry-run and per-agent force flags.
func newSetupCmd() *cobra.Command {
	f := &setupFlags{}
	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Configure Claude Code, Codex, and Copilot CLI to export telemetry to the collector",
		Long: "Detect installed agents and add the OTEL settings that point them at\n" +
			"the local collector. Only missing keys are added; existing values are\n" +
			"preserved; changed files are backed up first. A second run is a no-op.\n\n" +
			"Copilot CLI reads OTEL settings only from its environment, so setup adds a\n" +
			"marked block to your zsh/bash rc file that wraps `copilot` and `gh copilot`.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runSetup(cmd, f)
		},
	}
	cmd.Flags().IntVar(&f.port, "port", receiver.DefaultPort, "receiver port the agents export to")
	cmd.Flags().BoolVar(&f.check, "check", false, "dry run: print changes, nonzero exit if pending")
	cmd.Flags().BoolVar(&f.all, "all", false, "configure every agent regardless of detection")
	cmd.Flags().BoolVar(&f.claude, "claude", false, "configure Claude Code (even if not detected)")
	cmd.Flags().BoolVar(&f.codex, "codex", false, "configure Codex (even if not detected)")
	cmd.Flags().BoolVar(&f.copilot, "copilot", false,
		"configure GitHub Copilot CLI (even if not detected)")
	cmd.Flags().BoolVar(&f.yes, "yes", false, "skip the confirmation prompt")
	return cmd
}

// agentPlan pairs an agent name with its computed plan for uniform handling.
type agentPlan struct {
	name string
	plan interface {
		Empty() bool
		Descriptions() []string
		Apply() (string, error)
	}
}

func runSetup(cmd *cobra.Command, f *setupFlags) error {
	out := cmd.OutOrStdout()
	plans, err := gatherPlans(cmd, f)
	if err != nil {
		return err
	}
	pending := printPlan(out, plans)
	if !pending {
		outln(out, "All detected agents already configured. Nothing to do.")
		return nil
	}
	if f.check {
		return errors.New("changes pending; run `burndown-cli setup` to apply them")
	}
	if !f.yes {
		ok, err := confirm(cmd)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("aborted")
		}
	}
	return applyPlans(out, plans)
}

// targets records which agents to configure plus the detection facts used to
// report honestly on those left out.
type targets struct {
	claude, codex, copilot          bool
	detClaude, detCodex, detCopilot bool
	claudeDir, codexDir, copilotDir string
}

// gatherPlans resolves targets, reports detection honestly, ensures the
// per-installation receiver token exists, and builds each selected agent's
// plan.
func gatherPlans(cmd *cobra.Command, f *setupFlags) ([]agentPlan, error) {
	t, err := resolveTargets(f)
	if err != nil {
		return nil, err
	}
	out := cmd.OutOrStdout()
	reportDetection(out, "Claude Code", t.claudeDir, t.detClaude, t.claude)
	reportDetection(out, "Codex", t.codexDir, t.detCodex, t.codex)
	reportDetection(out, "Copilot CLI", t.copilotDir, t.detCopilot, t.copilot)
	if !t.claude && !t.codex && !t.copilot {
		return nil, nil
	}
	store, err := credstore.Open()
	if err != nil {
		return nil, err
	}
	token, err := setup.EnsureReceiverToken(store)
	if err != nil {
		return nil, err
	}
	port := resolvePort(cmd, f.port)
	if svc, err := newPlatformService(); err == nil {
		port = servicePort(cmd, svc, f.port)
	}
	return buildPlans(out, t, port, token)
}

// resolveTargets runs detection and applies the force flags to decide which
// agents to configure.
func resolveTargets(f *setupFlags) (targets, error) {
	detClaude, claudeDir, err := setup.DetectClaude()
	if err != nil {
		return targets{}, err
	}
	detCodex, codexDir, err := setup.DetectCodex()
	if err != nil {
		return targets{}, err
	}
	detCopilot, copilotDir, err := setup.DetectCopilot()
	if err != nil {
		return targets{}, err
	}
	t := targets{
		detClaude: detClaude, detCodex: detCodex, detCopilot: detCopilot,
		claudeDir: claudeDir, codexDir: codexDir, copilotDir: copilotDir,
	}
	selectAgents(f, &t)
	return t, nil
}

// selectAgents targets detected agents by default, or exactly those named by
// the --all/--claude/--codex/--copilot force flags when any is set.
func selectAgents(f *setupFlags, t *targets) {
	if !f.all && !f.claude && !f.codex && !f.copilot {
		t.claude, t.codex, t.copilot = t.detClaude, t.detCodex, t.detCopilot
		return
	}
	t.claude, t.codex, t.copilot = f.all || f.claude, f.all || f.codex, f.all || f.copilot
}

// buildPlans computes the pending change set for each selected agent. An
// unsupported login shell skips Copilot with a warning instead of failing the
// whole run, since the Claude and Codex edits don't depend on it.
func buildPlans(w io.Writer, t targets, port int, token string) ([]agentPlan, error) {
	var plans []agentPlan
	if t.claude {
		p, err := setup.PlanClaude(port, token)
		if err != nil {
			return nil, err
		}
		plans = append(plans, agentPlan{name: "Claude Code", plan: p})
	}
	if t.codex {
		p, err := setup.PlanCodex(port, token)
		if err != nil {
			return nil, err
		}
		plans = append(plans, agentPlan{name: "Codex", plan: p})
	}
	if t.copilot {
		p, err := setup.PlanCopilot(port, token)
		switch {
		case errors.Is(err, setup.ErrUnsupportedShell):
			outf(w, "Copilot CLI: skipped: %v\n", err)
		case err != nil:
			return nil, err
		default:
			plans = append(plans, agentPlan{name: "Copilot CLI", plan: p})
		}
	}
	return plans, nil
}

func reportDetection(w io.Writer, name, dir string, detected, targeted bool) {
	switch {
	case detected && targeted:
		outf(w, "%s: detected (%s)\n", name, dir)
	case !detected && targeted:
		outf(w, "%s: not detected, configuring anyway (%s)\n", name, dir)
	case detected && !targeted:
		outf(w, "%s: detected but not selected\n", name)
	default:
		outf(w, "%s: not detected, skipping\n", name)
	}
}

// printPlan prints each targeted agent's pending edits and reports whether any
// change is pending.
func printPlan(w io.Writer, plans []agentPlan) bool {
	pending := false
	for _, ap := range plans {
		if ap.plan.Empty() {
			outf(w, "%s: up to date\n", ap.name)
			continue
		}
		pending = true
		outf(w, "%s: will add\n", ap.name)
		for _, line := range ap.plan.Descriptions() {
			outf(w, "  %s\n", line)
		}
	}
	return pending
}

func applyPlans(w io.Writer, plans []agentPlan) error {
	for _, ap := range plans {
		if ap.plan.Empty() {
			continue
		}
		backup, err := ap.plan.Apply()
		if err != nil {
			return fmt.Errorf("%s: %w", ap.name, err)
		}
		if backup != "" {
			outf(w, "%s: backed up to %s\n", ap.name, backup)
		}
		outf(w, "%s: updated\n", ap.name)
	}
	outln(w, "Restart Claude Code and Codex, and open a new shell for Copilot CLI, "+
		"so the new OTEL settings take effect.")
	restartCollectorService(w)
	return nil
}

// newPlatformService resolves the platform service; a package var so tests
// can stub it and never touch a real launchd job.
var newPlatformService = platform.New

// restartCollectorService restarts the background collector daemon, if it is
// running as the managed service, so it picks up the token this run just
// wrote — without this, a daemon already running with no token loaded (or an
// old one) keeps rejecting the now-tokened agent requests with 401 until it
// happens to restart on its own. A restart failure here is never fatal to
// `setup`: the agent config files, the actual deliverable, are already
// written. When the daemon isn't running as the managed service (not
// installed, not darwin, or run manually via `serve` in another terminal),
// there is nothing this process can restart, so it falls back to telling the
// operator to do it themselves.
func restartCollectorService(w io.Writer) {
	svc, err := newPlatformService()
	if err != nil {
		promptManualDaemonRestart(w)
		return
	}
	status, err := svc.Status()
	if err != nil || status.State != platform.StateRunning {
		promptManualDaemonRestart(w)
		return
	}
	if err := svc.Start(); err != nil {
		outf(w, "warning: could not restart the collector service automatically: %v\n", err)
		promptManualDaemonRestart(w)
		return
	}
	outln(w, "Collector service restarted so it picks up the new token.")
}

func promptManualDaemonRestart(w io.Writer) {
	outln(w, "If the collector daemon is already running, restart it "+
		"(`burndown-cli service start`, or restart `serve`) so it picks up the new token.")
}

// confirm prompts for confirmation, defaulting to yes on an empty line.
func confirm(cmd *cobra.Command) (bool, error) {
	p := &prompter{cmd: cmd}
	ans, err := p.line("Apply? [Y/n] ")
	if err != nil {
		return false, err
	}
	switch ans {
	case "", "y", "Y", "yes", "Yes":
		return true, nil
	default:
		return false, nil
	}
}
