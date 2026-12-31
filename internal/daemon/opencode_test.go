package daemon

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/agent-burn-down/desktop-client/internal/api"
)

// TestEnrichReposOpenCode proves opencode.* events are attributed from
// OpenCode's own database rather than Claude or Codex session files.
func TestEnrichReposOpenCode(t *testing.T) {
	data := t.TempDir()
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
	if _, err := db.Exec(`CREATE TABLE session_v2 (id text, directory text);
		INSERT INTO session_v2 VALUES ('ses_1', '/nowhere/widget')`); err != nil {
		t.Fatal(err)
	}

	mock := &backendMock{}
	d := newTestDaemon(t, mock, mock.server(t).URL)
	name, session := "opencode.api_request", "ses_1"
	events := []api.NormalizedEvent{{EventName: &name, SessionID: &session}}
	d.enrichRepos(events)
	if derefStr(events[0].Repo) != "widget" || derefStr(events[0].RepoKey) == "" {
		t.Fatalf("repo = %q key = %q, want widget with a key",
			derefStr(events[0].Repo), derefStr(events[0].RepoKey))
	}
}
