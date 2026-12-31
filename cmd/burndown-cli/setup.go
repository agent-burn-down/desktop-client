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
	port                             int
	check, all                       bool
	claude, codex, copilot, opencode bool
	yes                              bool
}

// newSetupCmd builds the `setup` command: write OTEL config for detected agents
// idempotently, with a --check dry-run and per-agent force flags.
func newSetupCmd() *cobra.Command {
	f := &setupFlags{}
	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Configure detected coding agents to export telemetry to the collector",
		Long: "Detect installed agents and add the OTEL settings that point them at\n" +
			"the local collector. Only missing keys are added; existing values are\n" +
			"preserved; changed files are backed up first. A second run is a no-op.\n\n" +
			"Copilot CLI reads OTEL settings only from its environment, so setup adds a\n" +
			"marked block to your zsh/bash rc file that wraps `copilot` and `gh copilot`.\n\n" +
			"OpenCode reads them from its background service's environment, so setup adds\n" +
			"them to `env` in OpenCode's service.json.",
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
	cmd.Flags().BoolVar(&f.opencode, "opencode", false,
		"configure OpenCode (even if not detected)")
	cmd.Flags().BoolVar(&f.yes, "yes", false, "skip the confirmation prompt")
	return cmd
}

// pendingPlan is the plan surface every agent's planner returns.
type pendingPlan interface {
	Empty() bool
	Descriptions() []string
	Apply() (string, error)
}

// agentPlan pairs an agent name with its computed plan for uniform handling.
type agentPlan struct {
	name string
	plan pendingPlan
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
	claude, codex, copilot, opencode             bool
	detClaude, detCodex, detCopilot, detOpenCode bool
	claudeDir, codexDir, copilotDir, openCodeDir string
}

// none reports whether no agent is selected.
func (t targets) none() bool {
	return !t.claude && !t.codex && !t.copilot && !t.opencode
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
	reportDetection(out, "OpenCode", t.openCodeDir, t.detOpenCode, t.opencode)
	if t.none() {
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
	detOpenCode, openCodeDir, err := setup.DetectOpenCode()
	if err != nil {
		return targets{}, err
	}
	t := targets{
		detClaude: detClaude, detCodex: detCodex,
		detCopilot: detCopilot, detOpenCode: detOpenCode,
		claudeDir: claudeDir, codexDir: codexDir,
		copilotDir: copilotDir, openCodeDir: openCodeDir,
	}
	selectAgents(f, &t)
	return t, nil
}

// selectAgents targets detected agents by default, or exactly those named by
// --all or the per-agent force flags when any is set.
func selectAgents(f *setupFlags, t *targets) {
	t.claude, t.codex, t.copilot, t.opencode = f.claude, f.codex, f.copilot, f.opencode
	switch {
	case f.all:
		t.claude, t.codex, t.copilot, t.opencode = true, true, true, true
	case t.none():
		t.claude, t.codex = t.detClaude, t.detCodex
		t.copilot, t.opencode = t.detCopilot, t.detOpenCode
	}
}

// buildPlans computes the pending change set for each selected agent. An
// unsupported login shell (Copilot) or an existing telemetry destination
// (OpenCode) skips that agent with a warning instead of failing the whole run,
// since the other agents' edits don't depend on it.
func buildPlans(w io.Writer, t targets, port int, token string) ([]agentPlan, error) {
	agents := []struct {
		selected bool
		name     string
		plan     func() (pendingPlan, error)
	}{
		{t.claude, "Claude Code",
			func() (pendingPlan, error) { return setup.PlanClaude(port, token) }},
		{t.codex, "Codex",
			func() (pendingPlan, error) { return setup.PlanCodex(port, token) }},
		{t.copilot, "Copilot CLI",
			func() (pendingPlan, error) { return setup.PlanCopilot(port, token) }},
		{t.opencode, "OpenCode",
			func() (pendingPlan, error) { return setup.PlanOpenCode(port, token) }},
	}
	var plans []agentPlan
	for _, a := range agents {
		if !a.selected {
			continue
		}
		p, err := a.plan()
		if errors.Is(err, setup.ErrUnsupportedShell) || errors.Is(err, setup.ErrOtherOTLPEndpoint) {
			outf(w, "%s: skipped: %v\n", a.name, err)
			continue
		}
		if err != nil {
			return nil, err
		}
		plans = append(plans, agentPlan{name: a.name, plan: p})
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
	outln(w, "Restart Claude Code and Codex, open a new shell for Copilot CLI, and run "+
		"`opencode service restart` for OpenCode, so the new OTEL settings take effect.")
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
