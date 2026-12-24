package queue

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/agent-burn-down/desktop-client/internal/api"
)

// Rows written by the previous binary have no repo_key in their payload.
const oldRowStamp = "2026-07-15T12:00:00.000000000Z"

func assertNullRepoKey(t *testing.T, wire any) {
	t.Helper()
	data, err := json.Marshal(wire)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(data), `"repo_key":null`) {
		t.Fatalf("payload = %s, want repo_key null", data)
	}
}

func execOldRow(t *testing.T, q *Queue, stmt string, args ...any) {
	t.Helper()
	if _, err := q.db.Exec(stmt, args...); err != nil {
		t.Fatalf("insert old row: %v", err)
	}
}

func TestOldEventRowLeasesWithNullRepoKey(t *testing.T) {
	q := openTemp(t, Options{})
	execOldRow(t, q, "INSERT INTO queue(payload, created_at, event_id) VALUES(?, ?, ?)",
		`{"event_id":null,"event_name":"api_request","repo":"app"}`, oldRowStamp, "old-1")
	items, err := q.LeaseBatch(10, time.Minute)
	if err != nil || len(items) != 1 {
		t.Fatalf("lease = %d, %v", len(items), err)
	}
	assertNullRepoKey(t, items[0].Event)
}

func TestOldMetricRowLeasesWithNullRepoKey(t *testing.T) {
	q := openTemp(t, Options{})
	execOldRow(t, q, "INSERT INTO metrics_queue(payload, created_at) VALUES(?, ?)",
		`{"metric_name":"claude_code.commit.count","value":1,"repo":"app"}`, oldRowStamp)
	items, err := q.LeaseMetricsBatch(10, time.Minute)
	if err != nil || len(items) != 1 {
		t.Fatalf("lease = %d, %v", len(items), err)
	}
	assertNullRepoKey(t, items[0].Point)
}

func TestOldSessionRowLeasesWithNullRepoKey(t *testing.T) {
	q := openTemp(t, Options{})
	execOldRow(t, q, `INSERT INTO sessions_queue(session_id, payload, updated_at, created_at)
		VALUES(?, ?, ?, ?)`, "old", `{"session_id":"old","repo":"app","models":[]}`,
		oldRowStamp, oldRowStamp)
	items, err := q.LeaseSessionsBatch(10, time.Minute)
	if err != nil || len(items) != 1 {
		t.Fatalf("lease = %d, %v", len(items), err)
	}
	assertNullRepoKey(t, items[0].Summary)
}

func TestSessionSummaryKeepsFirstRepoKeyUnaltered(t *testing.T) {
	q := openTemp(t, Options{})
	session, first, second := "s", "github.com/acme/api", "local:0123456789ab"
	now := time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC)
	batches := [][]api.NormalizedEvent{
		{{SessionID: &session}},
		{{SessionID: &session, RepoKey: &first}},
		{{SessionID: &session, RepoKey: &second}},
	}
	for _, batch := range batches {
		if _, err := q.UpsertSessionEvents(batch, now); err != nil {
			t.Fatal(err)
		}
	}
	items, err := q.LeaseSessionsBatch(1, time.Minute)
	if err != nil || len(items) != 1 {
		t.Fatalf("lease = %d, %v", len(items), err)
	}
	if got := items[0].Summary.RepoKey; got == nil || *got != first {
		t.Fatalf("repo_key = %v, want %q", got, first)
	}
}
