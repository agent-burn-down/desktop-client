package codexrepo

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

// openCodeDB creates an OpenCode database at the default path under a temp
// data directory (with a space, to exercise DSN escaping) and runs stmts.
func openCodeDB(t *testing.T, stmts ...string) *sql.DB {
	t.Helper()
	data := filepath.Join(t.TempDir(), "data home")
	t.Setenv("XDG_DATA_HOME", data)
	t.Setenv("OPENCODE_DB", "")
	if err := os.MkdirAll(filepath.Join(data, "opencode"), 0o750); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(data, "opencode", "opencode.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, stmt := range append([]string{"PRAGMA journal_mode=WAL"}, stmts...) {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	return db
}

const openCodeSchema = "CREATE TABLE session_v2 (id text PRIMARY KEY, directory text NOT NULL)"

func TestResolveOpenCodeFollowsSessionDirectory(t *testing.T) {
	db := openCodeDB(t, openCodeSchema)
	first, second := filepath.Join(t.TempDir(), "alpha"), filepath.Join(t.TempDir(), "beta")
	if _, err := db.Exec("INSERT INTO session_v2 VALUES ('ses_1', ?)", first); err != nil {
		t.Fatal(err)
	}
	r := NewWithHomes(t.TempDir(), t.TempDir())
	if got := r.ResolveOpenCode("ses_1"); got.Repo != "alpha" || got.Key == "" {
		t.Fatalf("identity = %+v, want alpha with a key", got)
	}
	if _, err := db.Exec("UPDATE session_v2 SET directory = ?", second); err != nil {
		t.Fatal(err)
	}
	if got := r.ResolveOpenCode("ses_1"); got.Repo != "beta" {
		t.Errorf("after move: repo = %q, want beta", got.Repo)
	}
	if got := r.ResolveOpenCode("ses_missing"); got != (Identity{}) {
		t.Errorf("unknown session = %+v, want zero", got)
	}
}

// TestResolveOpenCodeAfterServiceExit covers a cleanly closed WAL database,
// whose -wal and -shm files are gone.
func TestResolveOpenCodeAfterServiceExit(t *testing.T) {
	db := openCodeDB(t, openCodeSchema, "INSERT INTO session_v2 VALUES ('ses_1', '/nowhere/gamma')")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if got := NewWithHomes(t.TempDir(), t.TempDir()).ResolveOpenCode("ses_1"); got.Repo != "gamma" {
		t.Errorf("repo = %q, want gamma", got.Repo)
	}
}

func TestResolveOpenCodeUnreadableDatabase(t *testing.T) {
	r := NewWithHomes(t.TempDir(), t.TempDir())
	openCodeDB(t, "CREATE TABLE other (id text)")
	if got := r.ResolveOpenCode("ses_1"); got != (Identity{}) {
		t.Errorf("changed schema = %+v, want zero", got)
	}
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	if got := r.ResolveOpenCode("ses_1"); got != (Identity{}) {
		t.Errorf("missing database = %+v, want zero", got)
	}
	if entries, err := os.ReadDir(data); err != nil || len(entries) != 0 {
		t.Errorf("lookup created files: %v (err %v)", entries, err)
	}
}
