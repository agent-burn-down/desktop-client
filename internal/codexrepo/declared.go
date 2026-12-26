package codexrepo

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/agent-burn-down/desktop-client/internal/config"
)

// declaredFile maps canonical project paths to user-declared slugs. It is
// separate from config.json because the running daemon rewrites that file, and
// could overwrite a declaration made at the same moment.
const declaredFile = "projects.json"

// slugPattern matches the named: slugs the API accepts.
var slugPattern = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

var nonSlugRun = regexp.MustCompile(`[^a-z0-9]+`)

// privateSlugMarkers are the credential markers that fit in a slug. The API drops
// a repo_key containing one of the first two, and rejects the whole session batch
// when the project label does; it doesn't check for the others.
var privateSlugMarkers = []string{"api-key", "sk-proj-", "sk-ant-", "glpat-"}

// tokenLike matches the start of an access token before it is made into a slug,
// so a pasted token isn't suggested back in a form that passes.
var tokenLike = regexp.MustCompile(`(?i)gh[pousr]_|github_pat_|glpat-|sk-`)

// ErrNotDeclared reports that a directory has no declaration of its own.
var ErrNotDeclared = errors.New("no project is declared for this directory")

// ValidateSlug reports why slug cannot be used as a project name, suggesting a
// valid form when there is one.
func ValidateSlug(slug string) error {
	for _, marker := range privateSlugMarkers {
		if strings.Contains(slug, marker) {
			return fmt.Errorf("invalid project name %q: names containing %q are refused "+
				"because they can be credentials", slug, marker)
		}
	}
	if slugPattern.MatchString(slug) {
		return nil
	}
	msg := fmt.Sprintf(
		"invalid project name %q: use 1 to 64 lowercase letters, digits and hyphens", slug)
	if suggestion := suggestSlug(slug); suggestion != "" {
		msg += fmt.Sprintf("; try %q", suggestion)
	}
	return errors.New(msg)
}

// suggestSlug returns the closest valid slug, or "". Only the last segment of a
// path is used, so the suggestion never spells out where a project lives.
func suggestSlug(name string) string {
	if tokenLike.MatchString(name) {
		return ""
	}
	name = strings.TrimRight(strings.ReplaceAll(name, `\`, "/"), "/")
	name = name[strings.LastIndex(name, "/")+1:]
	slug := strings.Trim(nonSlugRun.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(slug) > 64 {
		slug = strings.TrimRight(slug[:64], "-")
	}
	if slug == "" || ValidateSlug(slug) != nil {
		return ""
	}
	return slug
}

// Declare records slug as the project for dir and returns the path it is stored
// under. Inside a Git worktree that is the matching path in the main checkout.
func Declare(dir, slug string) (string, error) {
	if err := ValidateSlug(slug); err != nil {
		return "", err
	}
	path, _ := declarationPath(dir)
	return path, updateDeclared(func(declared map[string]string) error {
		declared[path] = slug
		return nil
	})
}

// Undeclare removes dir's own declaration and returns the path it was stored
// under. It returns ErrNotDeclared when there is none, including when dir
// inherits one from a parent directory.
func Undeclare(dir string) (string, error) {
	path, _ := declarationPath(dir)
	return path, updateDeclared(func(declared map[string]string) error {
		if _, ok := declared[path]; !ok {
			return ErrNotDeclared
		}
		delete(declared, path)
		return nil
	})
}

// lookupDeclared returns the slug declared for cwd or its nearest declared
// parent, and the path it was declared on. The search stops at the root of the
// enclosing Git repository, so a repository inside a declared directory keeps
// its own identity.
func lookupDeclared(cwd string) (slug, path string, err error) {
	declared, err := loadDeclared()
	if err != nil || len(declared) == 0 {
		return "", "", err
	}
	path, repoRoot := declarationPath(cwd)
	for _, inMain := range removedWorktreePaths(path, repoRoot) {
		slug, declaredOn := nearestDeclared(declared, inMain, repoRoot)
		// The root is left to the search below: another way of splitting the
		// worktree's name could still match something more specific.
		if slug != "" && declaredOn != repoRoot {
			return slug, declaredOn, nil
		}
	}
	slug, path = nearestDeclared(declared, path, repoRoot)
	return slug, path, nil
}

// nearestDeclared returns the declaration on path or its closest parent, going
// no higher than top.
func nearestDeclared(declared map[string]string, path, top string) (slug, declaredOn string) {
	for {
		// The file can be edited by hand, and a slug is sent to the server.
		if slug := declared[path]; slug != "" && ValidateSlug(slug) == nil {
			return slug, path
		}
		parent := filepath.Dir(path)
		if path == top || parent == path {
			return "", ""
		}
		path = parent
	}
}

// updateDeclared applies change to the declarations and saves them, unless change
// returns an error. A lock keeps two commands run at once from each saving a copy
// without the other's change.
func updateDeclared(change func(declared map[string]string) error) error {
	path, err := declaredPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	// The lock is a separate file because saving replaces projects.json.
	// #nosec G304 -- path is built from config.Dir(), never from telemetry.
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open declared projects lock: %w", err)
	}
	defer func() { _ = lock.Close() }()
	if err := lockFile(lock); err != nil {
		return fmt.Errorf("lock declared projects: %w", err)
	}
	declared, err := loadDeclared()
	if err != nil {
		return err
	}
	if err := change(declared); err != nil {
		return err
	}
	return saveDeclared(declared)
}

func declaredPath() (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, declaredFile), nil
}

func loadDeclared() (map[string]string, error) {
	path, err := declaredPath()
	if err != nil {
		return nil, err
	}
	// #nosec G304 -- path is built from config.Dir(), never from telemetry.
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read declared projects: %w", err)
	}
	declared := map[string]string{}
	if err := json.Unmarshal(data, &declared); err != nil {
		return nil, fmt.Errorf("declared projects file %s is corrupt; fix or delete it, then "+
			"run `burndown-cli project set` again: %w", path, err)
	}
	if declared == nil {
		declared = map[string]string{}
	}
	return declared, nil
}

func saveDeclared(declared map[string]string) error {
	path, err := declaredPath()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(declared, "", "  ")
	if err != nil {
		return fmt.Errorf("encode declared projects: %w", err)
	}
	return config.WriteFile(path, append(data, '\n'))
}

// declaredVersion identifies the contents of the declarations file, so a
// Resolver can tell when a cached identity may be out of date.
type declaredVersion struct {
	modTime time.Time
	size    int64
}

func currentDeclaredVersion() declaredVersion {
	path, err := declaredPath()
	if err != nil {
		return declaredVersion{}
	}
	info, err := os.Stat(path)
	if err != nil {
		return declaredVersion{}
	}
	return declaredVersion{modTime: info.ModTime(), size: info.Size()}
}
