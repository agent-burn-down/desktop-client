package codexrepo

import (
	"os"
	"path/filepath"
	"strings"
)

// worktreeMarkers are the directories agents and developers keep linked
// worktrees in.
var worktreeMarkers = []string{"/.claude/worktrees/", "/.codex/worktrees/", "/.worktrees/"}

// declarationPath returns the canonical path a declaration for dir is stored
// under, and the root of the Git repository containing it ("" when there is
// none). A path in a linked worktree maps to the same path in the main checkout.
func declarationPath(dir string) (path, repoRoot string) {
	path = canonicalPath(filepath.Clean(dir))
	checkout := enclosingCheckout(path)
	if checkout == "" {
		return path, ""
	}
	repoRoot = mainCheckout(checkout)
	return filepath.Join(repoRoot, strings.TrimPrefix(path, checkout)), repoRoot
}

// removedWorktreePaths returns the main-checkout paths that path could have
// meant if it is inside a worktree that no longer exists. There can be several,
// because a worktree's name can contain slashes and nothing records where it
// ended.
func removedWorktreePaths(path, repoRoot string) []string {
	slashPath := filepath.ToSlash(strings.TrimPrefix(path, repoRoot))
	var paths []string
	for _, marker := range worktreeMarkers {
		_, rest, ok := strings.Cut(slashPath, marker)
		if !ok {
			continue
		}
		for _, inside, more := strings.Cut(rest, "/"); more; _, inside, more = strings.Cut(inside, "/") {
			paths = append(paths, filepath.Join(repoRoot, filepath.FromSlash(inside)))
		}
	}
	return paths
}

// enclosingCheckout returns the nearest Git repository root at or above path,
// or "". Unlike asking git, it works for a deleted subdirectory and recognizes a
// submodule as its own repository.
func enclosingCheckout(path string) string {
	for {
		if isRepoRoot(path) {
			return path
		}
		parent := filepath.Dir(path)
		if parent == path {
			return ""
		}
		path = parent
	}
}

// isRepoRoot reports whether dir is a checkout or a bare repository. Git skips
// an invalid .git directory, such as an empty one, so this does too.
func isRepoRoot(dir string) bool {
	dotGit := filepath.Join(dir, ".git")
	if info, err := os.Stat(dotGit); err == nil {
		return !info.IsDir() || isGitDir(dotGit)
	}
	return filepath.Base(dir) != ".git" && isGitDir(dir)
}

func isGitDir(dir string) bool {
	for _, name := range []string{"HEAD", "objects", "refs"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			return false
		}
	}
	return true
}

// mainCheckout returns the repository a linked worktree belongs to: its main
// checkout, or the repository itself when that is bare. Anything else is its own
// main checkout. It reads the worktree's .git file rather than asking git, which
// fails once the main repository has pruned the worktree.
func mainCheckout(checkout string) string {
	// #nosec G304 -- the path is a .git file above a session's directory, and
	// only a directory name parsed from it is used, locally.
	data, err := os.ReadFile(filepath.Join(checkout, ".git"))
	if err != nil {
		return checkout
	}
	gitDir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir: ")
	if !ok {
		return checkout
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(checkout, gitDir)
	}
	// A worktree's gitdir is <repository>/worktrees/<name>. A submodule's is
	// <repository>/modules/<name>, and it is a repository of its own.
	worktrees := filepath.Dir(gitDir)
	if filepath.Base(worktrees) != "worktrees" {
		return checkout
	}
	repo := filepath.Dir(worktrees)
	if filepath.Base(repo) == ".git" {
		repo = filepath.Dir(repo)
	}
	return canonicalPath(repo)
}

// canonicalPath resolves symlinks and letter case in the part of path that
// exists, so a deleted directory still matches a declaration on its parent.
func canonicalPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return onDiskCase(resolved)
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(canonicalPath(parent), filepath.Base(path))
}

// onDiskCase returns path spelled the way the filesystem stores it. macOS opens
// ~/myapp when the directory is ~/MyApp, and a shell keeps what was typed while
// an agent can report either.
func onDiskCase(path string) string {
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(onDiskCase(parent), onDiskName(parent, filepath.Base(path)))
}

func onDiskName(parent, name string) string {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return name
	}
	match := name
	for _, entry := range entries {
		if entry.Name() == name {
			return name
		}
		if strings.EqualFold(entry.Name(), name) && sameFile(parent, entry.Name(), name) {
			match = entry.Name()
		}
	}
	return match
}

func sameFile(dir, a, b string) bool {
	// #nosec G703 -- compares two spellings of one directory entry; nothing is
	// opened or sent.
	infoA, errA := os.Stat(filepath.Join(dir, a))
	// #nosec G703 -- as above.
	infoB, errB := os.Stat(filepath.Join(dir, b))
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}
