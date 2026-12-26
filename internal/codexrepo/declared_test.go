package codexrepo

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/agent-burn-down/desktop-client/internal/config"
)

// isolateConfig gives the test its own declarations file.
func isolateConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(config.EnvConfigDir, dir)
	return dir
}

func mustDeclare(t *testing.T, dir, slug string) {
	t.Helper()
	if _, err := Declare(dir, slug); err != nil {
		t.Fatalf("Declare(%q, %q): %v", dir, slug, err)
	}
}

// newRepo creates a Git repository with one commit and a GitHub remote.
func newRepo(t *testing.T, dir, remote string) {
	t.Helper()
	requireGit(t)
	mustRun(t, "init", dir)
	mustGitIn(t, dir, "remote", "add", "origin", remote)
	mustGitIn(t, dir, "-c", "user.email=t@example.com", "-c", "user.name=T",
		"commit", "--allow-empty", "-m", "init")
}

func assertProject(t *testing.T, dir, label, key string, tier Tier) {
	t.Helper()
	got, err := Attribute(dir)
	if err != nil {
		t.Fatalf("Attribute(%q): %v", dir, err)
	}
	if got.Repo != label || got.Key != key || got.Tier != tier {
		t.Fatalf("Attribute(%q) = %+v, want label %q key %q tier %q", dir, got, label, key, tier)
	}
}

func TestValidateSlugMatchesAPIRules(t *testing.T) {
	for _, slug := range []string{"a", "acme-workspace", "2024", strings.Repeat("a", 64)} {
		if err := ValidateSlug(slug); err != nil {
			t.Errorf("ValidateSlug(%q) = %v, want nil", slug, err)
		}
	}
	cases := []struct{ slug, suggestion string }{
		{"Acme Workspace", "acme-workspace"},
		{"acme_workspace", "acme-workspace"},
		{"--Acme!!", "acme"},
		{strings.Repeat("a", 65), strings.Repeat("a", 64)},
		{"/Users/jon/clients/Secret Co/api", "api"},
		{`C:\Users\jon\Acme\`, "acme"},
		{"", ""},
		{"日本", ""},
		{"acme\n", "acme"},
		{"My API Key", ""}, // would become a name the server rejects
		{"my-api-key-service", ""},
		{"sk-proj-abc", ""},
		{"sk-ant-api03-abc", ""},
		{"glpat-abcdef0123", ""},
		{"ghp_AbCdEf0123", ""}, // a slug of it would pass
	}
	for _, c := range cases {
		err := ValidateSlug(c.slug)
		if err == nil {
			t.Errorf("ValidateSlug(%q) = nil, want an error", c.slug)
			continue
		}
		_, suggestion, _ := strings.Cut(err.Error(), "; try ")
		if strings.Trim(suggestion, `"`) != c.suggestion {
			t.Errorf("ValidateSlug(%q) = %v, want suggestion %q", c.slug, err, c.suggestion)
		}
	}
}

func TestDeclareSetsLabelAndKeyThenUndeclareRestores(t *testing.T) {
	isolateConfig(t)
	dir := filepath.Join(t.TempDir(), "scratch")
	mustMkdir(t, dir)
	before, _ := Attribute(dir)
	if before.Tier != TierHashed || before.Repo != "scratch" {
		t.Fatalf("automatic attribution = %+v, want the hashed tier labeled scratch", before)
	}

	mustDeclare(t, dir, "acme")
	assertProject(t, dir, "acme", "named:acme", TierDeclared)

	if _, err := Undeclare(dir); err != nil {
		t.Fatal(err)
	}
	if after, _ := Attribute(dir); after != before {
		t.Fatalf("after Undeclare = %+v, want %+v", after, before)
	}
}

func TestDeclareRejectsInvalidSlugWithoutWriting(t *testing.T) {
	configDir := isolateConfig(t)
	if _, err := Declare(t.TempDir(), "Not Valid"); err == nil {
		t.Fatal("Declare accepted an invalid slug")
	}
	if _, err := os.Stat(filepath.Join(configDir, declaredFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("declarations file exists after a rejected slug: %v", err)
	}
}

func TestDeclarationWinsOverGitRemote(t *testing.T) {
	isolateConfig(t)
	repo := filepath.Join(t.TempDir(), "api")
	newRepo(t, repo, "https://github.com/acme/api.git")
	mustDeclare(t, repo, "billing")
	assertProject(t, repo, "billing", "named:billing", TierDeclared)
}

func TestDeclarationIsInheritedByNonGitChildrenOnly(t *testing.T) {
	isolateConfig(t)
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	mustMkdir(t, filepath.Join(workspace, "notes", "deep"))
	mustMkdir(t, filepath.Join(root, "workspace-two"))
	newRepo(t, filepath.Join(workspace, "api"), "https://github.com/acme/api.git")
	mustRun(t, "init", filepath.Join(workspace, "no-remote"))
	mustDeclare(t, workspace, "acme")

	assertProject(t, filepath.Join(workspace, "notes", "deep"), "acme", "named:acme", TierDeclared)
	assertProject(t, filepath.Join(workspace, "api"), "api", "github.com/acme/api", TierRemote)
	for _, dir := range []string{
		filepath.Join(workspace, "no-remote"), filepath.Join(root, "workspace-two"), root,
	} {
		if got, _ := Attribute(dir); got.Tier != TierHashed {
			t.Errorf("Attribute(%q) = %+v, want its own hashed identity", dir, got)
		}
	}

	mustDeclare(t, filepath.Join(workspace, "notes"), "notes")
	assertProject(t, filepath.Join(workspace, "notes", "deep"), "notes", "named:notes", TierDeclared)
}

// A deleted directory can't be asked for its Git root, so it must not fall
// through to the workspace around its repository.
func TestDeletedDirectoryInChildRepoDoesNotInheritWorkspace(t *testing.T) {
	isolateConfig(t)
	workspace := t.TempDir()
	newRepo(t, filepath.Join(workspace, "api"), "https://github.com/acme/api.git")
	mustDeclare(t, workspace, "acme")

	if got, _ := Attribute(filepath.Join(workspace, "api", "deleted")); got.Tier == TierDeclared {
		t.Fatalf("deleted repo subdirectory = %+v, want no inherited declaration", got)
	}
	assertProject(t, filepath.Join(workspace, "deleted", "sub"), "acme", "named:acme", TierDeclared)
}

func TestSubmoduleDoesNotInheritFromSuperproject(t *testing.T) {
	isolateConfig(t)
	root := t.TempDir()
	lib, super := filepath.Join(root, "lib"), filepath.Join(root, "super")
	newRepo(t, lib, "https://github.com/acme/lib.git")
	newRepo(t, super, "https://github.com/acme/super.git")
	mustGitIn(t, super, "-c", "protocol.file.allow=always", "submodule", "add", lib, "vendor/lib")
	mustDeclare(t, super, "acme")

	if got, _ := Attribute(filepath.Join(super, "vendor", "lib")); got.Tier == TierDeclared {
		t.Fatalf("submodule = %+v, want its own identity", got)
	}
}

func TestMonorepoSubdirectoryAppliesInEveryWorktree(t *testing.T) {
	isolateConfig(t)
	root := t.TempDir()
	repo := filepath.Join(root, "mono")
	newRepo(t, repo, "https://github.com/acme/mono.git")
	inside, outside := filepath.Join(repo, ".worktrees", "a"), filepath.Join(root, "b")
	mustGitIn(t, repo, "worktree", "add", "-b", "a", inside)
	mustGitIn(t, repo, "worktree", "add", "-b", "b", outside)
	for _, checkout := range []string{repo, inside, outside} {
		mustMkdir(t, filepath.Join(checkout, "services", "billing", "src"))
		mustMkdir(t, filepath.Join(checkout, "services", "auth"))
	}

	// Declared from a worktree, so it must be stored against the main checkout.
	mustDeclare(t, filepath.Join(inside, "services", "billing"), "billing")

	for _, checkout := range []string{repo, inside, outside} {
		assertProject(t, filepath.Join(checkout, "services", "billing", "src"),
			"billing", "named:billing", TierDeclared)
		assertProject(t, filepath.Join(checkout, "services", "auth"),
			"mono", "github.com/acme/mono", TierRemote)
	}
}

// The path is part of a local: key, so a move changes it. A declared name is
// the same wherever the directory is declared.
func TestDeclaredKeySurvivesDirectoryMove(t *testing.T) {
	isolateConfig(t)
	root := t.TempDir()
	from, to := filepath.Join(root, "old"), filepath.Join(root, "new")
	mustMkdir(t, from)
	hashedBefore, _ := Attribute(from)
	mustDeclare(t, from, "acme")

	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
	if hashedAfter, _ := Attribute(to); hashedAfter.Key == hashedBefore.Key {
		t.Fatal("test setup: the automatic key should change with the path")
	}
	mustDeclare(t, to, "acme")
	assertProject(t, to, "acme", "named:acme", TierDeclared)
	if _, err := Undeclare(from); err != nil {
		t.Fatalf("Undeclare of the old, now missing path: %v", err)
	}
	assertProject(t, to, "acme", "named:acme", TierDeclared)
}

func TestDeclarationMatchesThroughSymlink(t *testing.T) {
	isolateConfig(t)
	root := t.TempDir()
	target, link := filepath.Join(root, "real"), filepath.Join(root, "link")
	mustMkdir(t, target)
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	mustDeclare(t, link, "acme")
	assertProject(t, target, "acme", "named:acme", TierDeclared)
	assertProject(t, filepath.Join(link, "deleted"), "acme", "named:acme", TierDeclared)
}

func TestUndeclareOnInheritingDirectoryLeavesParent(t *testing.T) {
	isolateConfig(t)
	workspace := t.TempDir()
	child := filepath.Join(workspace, "notes")
	mustMkdir(t, child)
	mustDeclare(t, workspace, "acme")

	if _, err := Undeclare(child); !errors.Is(err, ErrNotDeclared) {
		t.Fatalf("Undeclare(child) = %v, want ErrNotDeclared", err)
	}
	assertProject(t, child, "acme", "named:acme", TierDeclared)
}

func TestCorruptDeclarationsFallBackAndAreNotOverwritten(t *testing.T) {
	configDir := isolateConfig(t)
	file := filepath.Join(configDir, declaredFile)
	if err := os.WriteFile(file, []byte(`{"/x": `), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()

	got, err := Attribute(dir)
	if err == nil || got.Tier != TierHashed {
		t.Fatalf("Attribute = %+v, %v, want the automatic identity and an error", got, err)
	}
	if _, err := Declare(dir, "acme"); err == nil {
		t.Fatal("Declare overwrote a corrupt declarations file")
	}
	if data, _ := os.ReadFile(file); string(data) != `{"/x": ` {
		t.Fatalf("corrupt file was changed to %q", data)
	}
}

func TestHandEditedInvalidSlugIsNeverUsed(t *testing.T) {
	configDir := isolateConfig(t)
	dir := t.TempDir()
	path, _ := declarationPath(dir)
	data := `{"` + path + `": "/Users/jon/secret"}`
	if err := os.WriteFile(filepath.Join(configDir, declaredFile), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := Attribute(dir); got.Tier != TierHashed {
		t.Fatalf("Attribute = %+v, want the invalid slug ignored", got)
	}
}

// Declaring a project must reach sessions already cached by a running
// collector, even if their session files don't change again.
func TestResolversPickUpDeclarationWithoutSessionChange(t *testing.T) {
	isolateConfig(t)
	codexHome, claudeHome := t.TempDir(), t.TempDir()
	dir := filepath.Join(t.TempDir(), "scratch")
	mustMkdir(t, dir)
	writeSession(t, sessionPath(codexHome, testConversationID),
		line("session_meta", testConversationID, dir))
	writeSession(t, filepath.Join(claudeHome, "projects", "p", testConversationID+".jsonl"),
		claudeLine(dir))
	r := NewWithHomes(codexHome, claudeHome)
	resolvers := map[string]func(string) Identity{"codex": r.Resolve, "claude": r.ResolveClaude}

	assertAll := func(want string) {
		t.Helper()
		for name, resolve := range resolvers {
			if got := resolve(testConversationID).Repo; got != want {
				t.Errorf("%s project = %q, want %q", name, got, want)
			}
		}
	}
	assertAll("scratch")
	mustDeclare(t, dir, "acme")
	assertAll("acme")
	if _, err := Undeclare(dir); err != nil {
		t.Fatal(err)
	}
	assertAll("scratch")
}

// A shell keeps the case that was typed, while an agent can report the case on
// disk, so both have to find the same declaration.
func TestDeclarationIgnoresTypedCaseOnCaseInsensitiveDisk(t *testing.T) {
	isolateConfig(t)
	root := t.TempDir()
	onDisk, typed := filepath.Join(root, "MyApp"), filepath.Join(root, "myapp")
	mustMkdir(t, filepath.Join(onDisk, "Services"))
	if _, err := os.Stat(typed); err != nil {
		t.Skip("filesystem is case-sensitive")
	}
	mustDeclare(t, filepath.Join(typed, "services"), "acme")
	assertProject(t, filepath.Join(onDisk, "Services"), "acme", "named:acme", TierDeclared)
	assertProject(t, filepath.Join(typed, "SERVICES", "gone"), "acme", "named:acme", TierDeclared)
	if _, err := Undeclare(filepath.Join(onDisk, "Services")); err != nil {
		t.Fatal(err)
	}
}

// Agents record a working directory that is often gone by the time it is looked
// up: a deleted subdirectory, or a whole worktree that was removed.
func TestMonorepoSubdirectorySurvivesDeletedDirectories(t *testing.T) {
	isolateConfig(t)
	repo := filepath.Join(t.TempDir(), "mono")
	newRepo(t, repo, "https://github.com/acme/mono.git")
	billing := filepath.Join("services", "billing")
	mustMkdir(t, filepath.Join(repo, billing))
	live := filepath.Join(repo, ".worktrees", "live")
	mustGitIn(t, repo, "worktree", "add", "-b", "live", live)
	mustDeclare(t, repo, "whole")
	mustDeclare(t, filepath.Join(repo, billing), "billing")

	for _, cwd := range []string{
		filepath.Join(live, billing, "deleted"),
		filepath.Join(repo, ".claude", "worktrees", "gone", billing),
		filepath.Join(repo, ".worktrees", "feat", "issue-78", billing, "src"),
	} {
		assertProject(t, cwd, "billing", "named:billing", TierDeclared)
	}
	gone := filepath.Join(repo, ".claude", "worktrees", "gone", "services", "auth")
	assertProject(t, gone, "whole", "named:whole", TierDeclared)
}

func TestUndeclareDeletedWorktreeDirectoryKeepsRepoDeclaration(t *testing.T) {
	isolateConfig(t)
	repo := filepath.Join(t.TempDir(), "mono")
	newRepo(t, repo, "https://github.com/acme/mono.git")
	live := filepath.Join(repo, ".worktrees", "live")
	mustGitIn(t, repo, "worktree", "add", "-b", "live", live)
	mustDeclare(t, repo, "whole")

	for _, dir := range []string{
		filepath.Join(live, "deleted"), filepath.Join(repo, ".worktrees", "gone", "sub"),
	} {
		if _, err := Undeclare(dir); !errors.Is(err, ErrNotDeclared) {
			t.Errorf("Undeclare(%q) = %v, want ErrNotDeclared", dir, err)
		}
	}
	assertProject(t, repo, "whole", "named:whole", TierDeclared)
}

func TestPrunedWorktreeStillBelongsToItsRepository(t *testing.T) {
	isolateConfig(t)
	repo := filepath.Join(t.TempDir(), "mono")
	newRepo(t, repo, "https://github.com/acme/mono.git")
	worktree := filepath.Join(repo, ".worktrees", "b")
	mustGitIn(t, repo, "worktree", "add", "-b", "b", worktree)
	if err := os.RemoveAll(filepath.Join(repo, ".git", "worktrees", "b")); err != nil {
		t.Fatal(err)
	}
	mustDeclare(t, repo, "whole")
	assertProject(t, worktree, "whole", "named:whole", TierDeclared)
}

func TestInvalidGitDirectoryIsPartOfItsRepository(t *testing.T) {
	isolateConfig(t)
	repo := filepath.Join(t.TempDir(), "mono")
	newRepo(t, repo, "https://github.com/acme/mono.git")
	tool := filepath.Join(repo, "tools", "x")
	mustMkdir(t, filepath.Join(tool, ".git"))
	mustDeclare(t, tool, "xtool")

	assertProject(t, tool, "xtool", "named:xtool", TierDeclared)
	assertProject(t, repo, "mono", "github.com/acme/mono", TierRemote)

	if _, err := Undeclare(tool); err != nil {
		t.Fatal(err)
	}
	mustDeclare(t, repo, "whole")
	assertProject(t, tool, "whole", "named:whole", TierDeclared)
}

func TestBareRepositoryKeepsItsIdentityAndSharesItWithWorktrees(t *testing.T) {
	isolateConfig(t)
	root := t.TempDir()
	workspace, source := filepath.Join(root, "ws"), filepath.Join(root, "source")
	newRepo(t, source, "https://github.com/acme/source.git")
	bare := filepath.Join(workspace, "api.git")
	mustRun(t, "clone", "--bare", source, bare)
	mustGitIn(t, bare, "remote", "set-url", "origin", "https://github.com/acme/api.git")
	mustDeclare(t, workspace, "acme")
	assertProject(t, bare, "api.git", "github.com/acme/api", TierRemote)

	one, two := filepath.Join(root, "one"), filepath.Join(root, "two")
	mustGitIn(t, bare, "worktree", "add", "-b", "one", one)
	mustGitIn(t, bare, "worktree", "add", "-b", "two", two)
	mustDeclare(t, one, "shared")
	assertProject(t, two, "shared", "named:shared", TierDeclared)
}

func TestConcurrentDeclarationsAreAllKept(t *testing.T) {
	isolateConfig(t)
	root := t.TempDir()
	const count = 20
	errs := make(chan error, count)
	for i := range count {
		go func() {
			_, err := Declare(filepath.Join(root, strconv.Itoa(i)), "p"+strconv.Itoa(i))
			errs <- err
		}()
	}
	for range count {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	declared, err := loadDeclared()
	if err != nil || len(declared) != count {
		t.Fatalf("kept %d declarations (%v), want %d", len(declared), err, count)
	}
}
