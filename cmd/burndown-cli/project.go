package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/agent-burn-down/desktop-client/internal/codexrepo"
)

// newProjectCmd builds the `project` command group, which overrides the project
// a directory's telemetry is reported under.
func newProjectCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "project",
		Short: "Choose the project a directory reports as (set, unset, show)",
		Long: "By default a directory reports as its Git remote or, without one, as a\n" +
			"hash of its path. Declare a name when that is wrong: for a directory with\n" +
			"no Git remote, or part of a monorepo that is its own project.",
		Args: cobra.NoArgs,
	}
	cmd.AddCommand(newProjectSetCmd(), newProjectUnsetCmd(), newProjectShowCmd())
	return cmd
}

func newProjectSetCmd() *cobra.Command {
	return projectAction(&cobra.Command{
		Use:   "set <name>",
		Short: "Report a directory's telemetry under a name you choose",
		Long: "Report telemetry from a directory under a name you choose. The name is\n" +
			"uploaded; the directory path is not. Subdirectories inherit it, except Git\n" +
			"repositories inside the directory, which keep their own identity.\n\n" +
			"Only new telemetry changes, so existing history stays under the old project.\n" +
			"If you move the directory, run this again there with the same name.",
		Args: cobra.ExactArgs(1),
	}, runProjectSet)
}

func newProjectUnsetCmd() *cobra.Command {
	return projectAction(&cobra.Command{
		Use:   "unset",
		Short: "Go back to the automatic project for a directory",
		Args:  cobra.NoArgs,
	}, runProjectUnset)
}

func newProjectShowCmd() *cobra.Command {
	return projectAction(&cobra.Command{
		Use:   "show",
		Short: "Show the project a directory reports as, and why",
		Args:  cobra.NoArgs,
	}, runProjectShow)
}

// projectAction adds --path to cmd and runs action on that directory.
func projectAction(
	cmd *cobra.Command, action func(cmd *cobra.Command, dir string, args []string) error,
) *cobra.Command {
	var path string
	cmd.Flags().StringVar(&path, "path", ".", "directory to act on")
	cmd.SilenceUsage = true
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		dir, err := filepath.Abs(path)
		if err != nil {
			return fmt.Errorf("resolve --path %s: %w", path, err)
		}
		return action(cmd, dir, args)
	}
	return cmd
}

func runProjectSet(cmd *cobra.Command, dir string, args []string) error {
	if err := requireDir(dir); err != nil {
		return err
	}
	declaredOn, err := codexrepo.Declare(dir, args[0])
	if err != nil {
		return err
	}
	outf(cmd.OutOrStdout(), "New telemetry from %s is reported as %s.\n", declaredOn, args[0])
	return nil
}

func runProjectUnset(cmd *cobra.Command, dir string, _ []string) error {
	declaredOn, err := codexrepo.Undeclare(dir)
	if errors.Is(err, codexrepo.ErrNotDeclared) {
		return explainNotDeclared(dir, declaredOn)
	}
	if err != nil {
		return err
	}
	outf(cmd.OutOrStdout(), "Removed the project declared on %s.\n", declaredOn)
	return printProject(cmd, dir)
}

// explainNotDeclared points at the parent whose declaration dir inherits, since
// that is the one to unset.
func explainNotDeclared(dir, path string) error {
	project, err := codexrepo.Attribute(dir)
	if err != nil {
		return err
	}
	if project.Tier != codexrepo.TierDeclared {
		return fmt.Errorf("no project is declared on %s", path)
	}
	return fmt.Errorf("no project is declared on %s: it inherits %q; "+
		"to remove that, run `burndown-cli project unset --path %q`",
		path, project.Repo, project.DeclaredPath)
}

func runProjectShow(cmd *cobra.Command, dir string, _ []string) error {
	if err := requireDir(dir); err != nil {
		return err
	}
	return printProject(cmd, dir)
}

func printProject(cmd *cobra.Command, dir string) error {
	project, err := codexrepo.Attribute(dir)
	if err != nil {
		return err
	}
	w := cmd.OutOrStdout()
	outf(w, "directory: %s\n", dir)
	if project.Key == "" {
		outln(w, "project:   none (telemetry from this directory has no project)")
		return nil
	}
	outf(w, "project:   %s\n", project.Repo)
	outf(w, "repo_key:  %s\n", project.Key)
	outf(w, "source:    %s\n", describeTier(project))
	return nil
}

func describeTier(project codexrepo.Attribution) string {
	switch project.Tier {
	case codexrepo.TierDeclared:
		return "declared with `project set` on " + project.DeclaredPath
	case codexrepo.TierRemote:
		return "Git remote `origin`"
	default:
		return "hash of the project path (no usable Git remote)"
	}
}

func requireDir(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("check --path: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("--path %s is not a directory", dir)
	}
	return nil
}
