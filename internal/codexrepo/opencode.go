package codexrepo

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // SQLite driver for OpenCode's session database
)

// openCodeTimeout bounds the session lookup, which runs under the Resolver's
// lock like the git calls do.
const openCodeTimeout = 2 * time.Second

// ResolveOpenCode returns the repository identity for an OpenCode session ID,
// from the working directory in OpenCode's local database. As with Resolve, a
// missing or unreadable database degrades to a zero Identity.
//
// The directory is looked up every time because a session can move; only the
// identity derived from it is cached.
func (r *Resolver) ResolveOpenCode(sessionID string) Identity {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.dropStaleCache()
	cwd := openCodeCWD(openCodeDBPath(), sessionID)
	if cwd == "" {
		return Identity{}
	}
	if cached, ok := r.openCodeCache[sessionID]; ok && cached.cwd == cwd {
		return cached.project
	}
	entry := cacheEntry{cwd: cwd, project: identify(cwd)}
	r.openCodeCache[sessionID] = entry
	return entry.project
}

// openCodeDBPath returns OpenCode's database path: OPENCODE_DB (relative to
// the data directory unless absolute), else opencode.db in the data directory.
func openCodeDBPath() string {
	name := os.Getenv("OPENCODE_DB")
	if filepath.IsAbs(name) {
		return name
	}
	if name == "" {
		name = "opencode.db"
	}
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		data = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(data, "opencode", name)
}

// openCodeCWD reads one session's working directory, or "" on any failure.
// The database also holds prompts and credentials, so it is opened read-only
// and no other column is selected.
func openCodeCWD(path, sessionID string) string {
	dsn := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return ""
	}
	defer func() { _ = db.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), openCodeTimeout)
	defer cancel()
	var cwd string
	row := db.QueryRowContext(ctx, "SELECT directory FROM session_v2 WHERE id = ?", sessionID)
	if err := row.Scan(&cwd); err != nil {
		return ""
	}
	return cwd
}
