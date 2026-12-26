package queue

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/agent-burn-down/desktop-client/internal/api"
)

func openTemp(t *testing.T, opts Options) *Queue {
	t.Helper()
	path := filepath.Join(t.TempDir(), "queue.db")
	q, err := Open(path, opts)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = q.Close() })
	return q
}

func sampleEvents(n int) []api.NormalizedEvent {
	events := make([]api.NormalizedEvent, n)
	for i := range events {
		name := "sse_event"
		events[i] = api.NormalizedEvent{EventName: &name}
	}
	return events
}

func TestEnqueueLeaseAckRoundTrip(t *testing.T) {
	q := openTemp(t, Options{})
	if err := q.Enqueue(sampleEvents(3)); err != nil {
		t.Fatal(err)
	}
	depth, _ := q.Depth()
	if depth != 3 {
		t.Fatalf("depth = %d, want 3", depth)
	}
	items, err := q.LeaseBatch(10, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("leased %d, want 3", len(items))
	}
	for _, it := range items {
		if it.EventID == "" || it.Event.EventName == nil || *it.Event.EventName != "sse_event" {
			t.Fatalf("bad item: %+v", it)
		}
	}
	// Leased rows are not re-leased while the lease is valid.
	again, _ := q.LeaseBatch(10, time.Minute)
	if len(again) != 0 {
		t.Fatalf("expected no re-lease of valid leases, got %d", len(again))
	}
	if err := q.Ack(idsOf(items)); err != nil {
		t.Fatal(err)
	}
	depth, _ = q.Depth()
	if depth != 0 {
		t.Fatalf("depth after ack = %d, want 0", depth)
	}
	s, _ := q.Stats()
	if s.Acked != 3 {
		t.Fatalf("acked stat = %d, want 3", s.Acked)
	}
}

func TestAttributionSurvivesQueueRoundTrip(t *testing.T) {
	q := openTemp(t, Options{})
	server := "github"
	tool := "get_issue"
	skill := "issue tracker"
	toolCount := int64(42)
	schemaTokens := int64(12000)
	event := sampleEvents(1)[0]
	event.MCPServer = &server
	event.MCPTool = &tool
	event.MCPServerToolCount = &toolCount
	event.MCPSchemaTokens = &schemaTokens
	event.SkillName = &skill
	if err := q.Enqueue([]api.NormalizedEvent{event}); err != nil {
		t.Fatal(err)
	}
	items, err := q.LeaseBatch(1, time.Minute)
	if err != nil || len(items) != 1 {
		t.Fatalf("lease = %d items, %v", len(items), err)
	}
	got := items[0].Event
	if got.MCPServer == nil || *got.MCPServer != server ||
		got.MCPTool == nil || *got.MCPTool != tool ||
		got.MCPServerToolCount == nil || *got.MCPServerToolCount != toolCount ||
		got.MCPSchemaTokens == nil || *got.MCPSchemaTokens != schemaTokens ||
		got.SkillName == nil || *got.SkillName != skill {
		t.Fatalf("attribution changed after queue round trip: %+v", got)
	}
}

func TestNackRequeuesAndCountsAttempts(t *testing.T) {
	q := openTemp(t, Options{})
	_ = q.Enqueue(sampleEvents(1))
	items, _ := q.LeaseBatch(1, time.Minute)
	if err := q.Nack(idsOf(items)); err != nil {
		t.Fatal(err)
	}
	relesed, _ := q.LeaseBatch(1, time.Minute)
	if len(relesed) != 1 {
		t.Fatalf("nacked row should be leasable, got %d", len(relesed))
	}
	if relesed[0].Attempts != 1 {
		t.Fatalf("attempts = %d, want 1", relesed[0].Attempts)
	}
}

func TestExpiredLeaseReLeasedAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "queue.db")
	q, err := Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	_ = q.Enqueue(sampleEvents(2))
	// Lease with an already-expired duration to simulate a crash mid-upload.
	items, _ := q.LeaseBatch(2, -time.Second)
	if len(items) != 2 {
		t.Fatalf("leased %d, want 2", len(items))
	}
	// Ack one; the other stays leased-but-expired.
	_ = q.Ack(idsOf(items[:1]))
	_ = q.Close()

	// Reopen (simulated restart) and confirm the expired lease is re-leasable
	// and the acked row is never returned.
	q2, err := Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = q2.Close() }()
	reLeased, _ := q2.LeaseBatch(10, time.Minute)
	if len(reLeased) != 1 {
		t.Fatalf("re-leased %d, want 1 (expired lease only)", len(reLeased))
	}
	if reLeased[0].ID == items[0].ID {
		t.Fatal("acked row must never be re-leased")
	}
}

func TestEvictionRespectsRowCap(t *testing.T) {
	q := openTemp(t, Options{MaxRows: 10})
	for i := 0; i < 5; i++ {
		if err := q.Enqueue(sampleEvents(5)); err != nil {
			t.Fatal(err)
		}
	}
	count, _ := q.scalar("SELECT COUNT(*) FROM queue")
	if count > 10 {
		t.Fatalf("row count %d exceeds cap 10", count)
	}
	s, _ := q.Stats()
	if s.Evicted == 0 {
		t.Fatal("expected eviction counter > 0")
	}
}

func TestEvictionRespectsByteCap(t *testing.T) {
	// A small byte cap forces eviction regardless of row count. It has to leave
	// room beside the empty schema, or the events are not what is filling it.
	const byteCap = 256 * 1024
	q := openTemp(t, Options{MaxBytes: byteCap})
	for i := 0; i < 40; i++ {
		if err := q.Enqueue(sampleEvents(50)); err != nil {
			t.Fatal(err)
		}
	}
	size, _ := q.usedBytes()
	// Allow one chunk of slack: eviction runs after each enqueue commit.
	if size > byteCap+evictChunk*512 {
		t.Fatalf("db size %d far exceeds byte cap", size)
	}
	s, _ := q.Stats()
	if s.Evicted == 0 {
		t.Fatal("expected eviction under byte cap")
	}
}

func TestCheckHealthy(t *testing.T) {
	q := openTemp(t, Options{})
	_ = q.Enqueue(sampleEvents(2))
	if err := q.Check(); err != nil {
		t.Fatalf("healthy db failed integrity check: %v", err)
	}
}

func TestConcurrentEnqueueLease(t *testing.T) {
	q := openTemp(t, Options{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_ = q.Enqueue(sampleEvents(3))
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				items, _ := q.LeaseBatch(5, time.Minute)
				_ = q.Ack(idsOf(items))
			}
		}()
	}
	wg.Wait()
	if err := q.Check(); err != nil {
		t.Fatalf("post-concurrency integrity: %v", err)
	}
}

func idsOf(items []Item) []int64 {
	ids := make([]int64, len(items))
	for i, it := range items {
		ids[i] = it.ID
	}
	return ids
}

func TestEvictionSacrificesAckedFirst(t *testing.T) {
	// 300 acked + 400 pending = 700 rows over a 600 cap. One evict round
	// removes evictChunk (512) victims; every acked row must be among them
	// before any pending row is touched.
	q := openTemp(t, Options{MaxRows: 600})
	if err := q.Enqueue(sampleEvents(300)); err != nil {
		t.Fatal(err)
	}
	items, err := q.LeaseBatch(300, time.Minute)
	if err != nil || len(items) != 300 {
		t.Fatalf("leased %d (%v), want 300", len(items), err)
	}
	if err := q.Ack(idsOf(items)); err != nil {
		t.Fatal(err)
	}
	if err := q.Enqueue(sampleEvents(400)); err != nil {
		t.Fatal(err)
	}
	acked, _ := q.scalar("SELECT COUNT(*) FROM queue WHERE state='acked'")
	if acked != 0 {
		t.Fatalf("%d acked rows survived eviction; delivered history must go first", acked)
	}
	depth, _ := q.Depth()
	if depth == 0 {
		t.Fatal("all pending rows evicted; undelivered backlog must outlive acked history")
	}
}

func TestEvictedCountsOnlyUndeliveredRows(t *testing.T) {
	q := openTemp(t, Options{MaxRows: 600})
	ackAll(t, q, 300)
	// 700 rows over a 600 cap: one round removes 512, 300 of them delivered.
	if err := q.Enqueue(sampleEvents(400)); err != nil {
		t.Fatal(err)
	}
	assertEvicted(t, q, 212)
}

// An upload in flight may still succeed, so its rows go last: evicting them would
// report delivered events as dropped.
func TestEvictionSparesEventsBeingUploaded(t *testing.T) {
	q := openTemp(t, Options{MaxRows: 700})
	if err := q.Enqueue(sampleEvents(700)); err != nil {
		t.Fatal(err)
	}
	items, err := q.LeaseBatch(100, time.Minute)
	if err != nil || len(items) != 100 {
		t.Fatalf("leased %d (%v), want 100", len(items), err)
	}
	if err := q.Enqueue(sampleEvents(1)); err != nil {
		t.Fatal(err)
	}
	s, err := q.Stats()
	if err != nil || s.Leased != 100 || s.Evicted != 512 {
		t.Fatalf("stats = %+v, %v; want 100 leased and 512 evicted", s, err)
	}
}

func TestEvictingDeliveredHistoryIsNotReportedAsLoss(t *testing.T) {
	q := openTemp(t, Options{MaxRows: 600})
	ackAll(t, q, 600)
	if err := q.Enqueue(sampleEvents(100)); err != nil {
		t.Fatal(err)
	}
	assertEvicted(t, q, 0)
}

func TestEvictedSurvivesReopenAndAccumulates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "queue.db")
	// A cap below evictChunk means one overflow evicts every row.
	for _, want := range []int64{11, 22} {
		q, err := Open(path, Options{MaxRows: 10})
		if err != nil {
			t.Fatal(err)
		}
		if err := q.Enqueue(sampleEvents(11)); err != nil {
			t.Fatal(err)
		}
		assertEvicted(t, q, want)
		_ = q.Close()
	}
}

// TestExistingDatabaseGainsCounterTable covers upgrading a queue.db written
// before the eviction total was persisted.
func TestExistingDatabaseGainsCounterTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "queue.db")
	old, err := Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.db.Exec("DROP TABLE queue_counters"); err != nil {
		t.Fatal(err)
	}
	_ = old.Close()

	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ro.Stats()
	if err != nil || s.Evicted != 0 {
		t.Fatalf("read-only stats on old db = %+v, %v; want 0 evicted and no error", s, err)
	}
	_ = ro.Close()

	q, err := Open(path, Options{MaxRows: 10})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = q.Close() }()
	if err := q.Enqueue(sampleEvents(11)); err != nil {
		t.Fatal(err)
	}
	assertEvicted(t, q, 11)
}

func ackAll(t *testing.T, q *Queue, n int) {
	t.Helper()
	if err := q.Enqueue(sampleEvents(n)); err != nil {
		t.Fatal(err)
	}
	items, err := q.LeaseBatch(n, time.Minute)
	if err != nil || len(items) != n {
		t.Fatalf("leased %d (%v), want %d", len(items), err, n)
	}
	if err := q.Ack(idsOf(items)); err != nil {
		t.Fatal(err)
	}
}

func assertEvicted(t *testing.T, q *Queue, want int64) {
	t.Helper()
	got, err := q.Evicted()
	if err != nil || got != want {
		t.Fatalf("Evicted() = %d, %v; want %d", got, err, want)
	}
	s, err := q.Stats()
	if err != nil || s.Evicted != want {
		t.Fatalf("Stats().Evicted = %d, %v; want %d", s.Evicted, err, want)
	}
}
