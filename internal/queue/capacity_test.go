package queue

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const testByteCap int64 = 400 * 1024

// capQueue adapts one of the two row queues to the shared capacity tests.
type capQueue struct {
	name    string
	table   string
	enqueue func(q *Queue, n int) error
	ackAll  func(t *testing.T, q *Queue, n int)
	prune   func(q *Queue, cutoff time.Time) (int64, error)
}

func capQueues() []capQueue {
	return []capQueue{
		{
			name:    "events",
			table:   "queue",
			enqueue: func(q *Queue, n int) error { return q.Enqueue(sampleEvents(n)) },
			ackAll:  leaseAndAck,
			prune:   (*Queue).PruneAcked,
		},
		{
			name:    "metrics",
			table:   "metrics_queue",
			enqueue: func(q *Queue, n int) error { return q.EnqueueMetrics(samplePoints(n)) },
			ackAll:  leaseAndAckMetrics,
			prune:   (*Queue).PruneAckedMetrics,
		},
	}
}

func leaseAndAck(t *testing.T, q *Queue, n int) {
	t.Helper()
	items, err := q.LeaseBatch(n, time.Minute)
	if err != nil || len(items) != n {
		t.Fatalf("leased %d (%v), want %d", len(items), err, n)
	}
	if err := q.Ack(idsOf(items)); err != nil {
		t.Fatal(err)
	}
}

func leaseAndAckMetrics(t *testing.T, q *Queue, n int) {
	t.Helper()
	items, err := q.LeaseMetricsBatch(n, time.Minute)
	if err != nil || len(items) != n {
		t.Fatalf("leased %d (%v), want %d", len(items), err, n)
	}
	if err := q.AckMetrics(metricIDsOf(items)); err != nil {
		t.Fatal(err)
	}
}

func mustScalar(t *testing.T, q *Queue, query string) int64 {
	t.Helper()
	n, err := q.scalar(query)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func liveBytes(t *testing.T, q *Queue) int64 {
	t.Helper()
	used := mustScalar(t, q, "PRAGMA page_count") - mustScalar(t, q, "PRAGMA freelist_count")
	return used * mustScalar(t, q, "PRAGMA page_size")
}

// assertByteCapKeepsNewest drives the queue well past testByteCap and checks
// that only the oldest rows needed to get back under it were removed.
func assertByteCapKeepsNewest(t *testing.T, q *Queue, c capQueue) {
	t.Helper()
	const batches, batch = 40, 50
	rowCount := "SELECT COUNT(*) FROM " + c.table
	maxID := "SELECT COALESCE(MAX(id), 0) FROM " + c.table
	start := mustScalar(t, q, maxID)
	seeded := mustScalar(t, q, rowCount)
	evictedBefore, err := q.Evicted()
	if err != nil {
		t.Fatal(err)
	}
	full := false
	for i := 0; i < batches; i++ {
		before := mustScalar(t, q, rowCount)
		if err := c.enqueue(q, batch); err != nil {
			t.Fatal(err)
		}
		depth := mustScalar(t, q, rowCount)
		full = full || depth < before+batch
		if full && liveBytes(t, q) < testByteCap*9/10 {
			t.Fatalf("enqueue %d left %d bytes (%d rows), want near %d",
				i, liveBytes(t, q), depth, testByteCap)
		}
	}
	if !full || liveBytes(t, q) > testByteCap {
		t.Fatalf("evicted=%v used=%d, want eviction down to %d", full, liveBytes(t, q), testByteCap)
	}
	depth := mustScalar(t, q, rowCount)
	newest := mustScalar(t, q, maxID)
	oldest := mustScalar(t, q, "SELECT COALESCE(MIN(id), 0) FROM "+c.table)
	if newest != start+batches*batch || newest-oldest+1 != depth {
		t.Fatalf("rows %d..%d (depth %d), want the newest up to %d",
			oldest, newest, depth, start+batches*batch)
	}
	if c.table == "queue" {
		assertEvicted(t, q, evictedBefore+seeded+batches*batch-depth)
	}
}

func TestByteCapRemovesOnlyOldestRows(t *testing.T) {
	for _, c := range capQueues() {
		t.Run(c.name, func(t *testing.T) {
			q := openTemp(t, Options{MaxBytes: testByteCap})
			if mode := mustScalar(t, q, "PRAGMA auto_vacuum"); mode != 2 {
				t.Fatalf("auto_vacuum = %d, want 2 (incremental)", mode)
			}
			assertByteCapKeepsNewest(t, q, c)
		})
	}
}

// createLegacyDB writes a queue.db the way releases up to 0.11.0 did: WAL first,
// which leaves the later auto_vacuum setting without effect.
func createLegacyDB(t *testing.T, rows int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "queue.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer func() { _ = db.Close() }()
	for _, s := range []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA auto_vacuum=INCREMENTAL",
		`CREATE TABLE queue (id INTEGER PRIMARY KEY, event_id TEXT NOT NULL,
			payload TEXT NOT NULL, created_at TEXT NOT NULL,
			attempts INTEGER NOT NULL DEFAULT 0, state TEXT NOT NULL DEFAULT 'pending',
			leased_until TEXT, acked_at TEXT)`,
		"CREATE INDEX idx_queue_state ON queue(state, id)",
		"CREATE TABLE queue_counters (name TEXT PRIMARY KEY, value INTEGER NOT NULL)",
	} {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	old := &Queue{db: db}
	if err := old.initMetrics(); err != nil {
		t.Fatal(err)
	}
	if err := old.initSessions(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < rows; i++ {
		if _, err := db.Exec(`INSERT INTO queue(event_id, payload, created_at)
			VALUES('legacy', '{}', '2026-01-01T00:00:00.000000000Z')`); err != nil {
			t.Fatal(err)
		}
	}
	if mode := mustScalar(t, old, "PRAGMA auto_vacuum"); mode != 0 {
		t.Fatalf("legacy auto_vacuum = %d, want 0", mode)
	}
	return path
}

func openAt(t *testing.T, path string, opts Options) *Queue {
	t.Helper()
	q, err := Open(path, opts)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = q.Close() })
	return q
}

func TestLegacyDatabaseIsConvertedAndKeepsRows(t *testing.T) {
	for _, c := range capQueues() {
		t.Run(c.name, func(t *testing.T) {
			q := openAt(t, createLegacyDB(t, 100), Options{MaxBytes: testByteCap})
			kept := mustScalar(t, q, "SELECT COUNT(*) FROM queue WHERE event_id='legacy'")
			mode := mustScalar(t, q, "PRAGMA auto_vacuum")
			if kept != 100 || mode != 2 {
				t.Fatalf("rows=%d auto_vacuum=%d, want 100 and 2", kept, mode)
			}
			assertByteCapKeepsNewest(t, q, c)
		})
	}
}

// fileSize checkpoints first: under WAL the main file only shrinks then.
func fileSize(t *testing.T, q *Queue, path string) int64 {
	t.Helper()
	if _, err := q.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

func TestFileShrinksAfterEviction(t *testing.T) {
	for _, c := range capQueues() {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "queue.db")
			q := openAt(t, path, Options{})
			if err := c.enqueue(q, 2000); err != nil {
				t.Fatal(err)
			}
			before := fileSize(t, q, path)
			q.maxBytes = before / 2
			if err := c.enqueue(q, 1); err != nil {
				t.Fatal(err)
			}
			if after := fileSize(t, q, path); after > before/2 {
				t.Fatalf("file %d -> %d bytes, want at most %d", before, after, before/2)
			}
		})
	}
}

func TestFileShrinksAfterRetentionPrune(t *testing.T) {
	for _, c := range capQueues() {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "queue.db")
			q := openAt(t, path, Options{})
			if err := c.enqueue(q, 2000); err != nil {
				t.Fatal(err)
			}
			c.ackAll(t, q, 2000)
			before := fileSize(t, q, path)
			if n, err := c.prune(q, time.Now().Add(time.Hour)); err != nil || n != 2000 {
				t.Fatalf("pruned %d (%v), want 2000", n, err)
			}
			if after := fileSize(t, q, path); after > before/4 {
				t.Fatalf("file %d -> %d bytes, want at most %d", before, after, before/4)
			}
		})
	}
}

// holdWriteLock keeps a write transaction open on path, as a busy daemon would,
// until the returned release func runs.
func holdWriteLock(t *testing.T, path string) (release func()) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	return func() {
		_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		_ = conn.Close()
		_ = db.Close()
	}
}

func TestFailedConversionStillOpensAndKeepsRows(t *testing.T) {
	path := createLegacyDB(t, 100)
	release := holdWriteLock(t, path)
	q := openAt(t, path, Options{MaxBytes: testByteCap})
	release()
	if q.AutoVacuumErr() == nil {
		t.Fatal("AutoVacuumErr() = nil, want the conversion failure")
	}
	depth, err := q.Depth()
	if err != nil || depth != 100 {
		t.Fatalf("depth = %d, %v; want 100", depth, err)
	}
	// Eviction has to stay correct on a file that cannot shrink.
	assertByteCapKeepsNewest(t, q, capQueues()[0])
	_ = q.Close()

	retried := openAt(t, path, Options{})
	if err := retried.AutoVacuumErr(); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if mode := mustScalar(t, retried, "PRAGMA auto_vacuum"); mode != 2 {
		t.Fatalf("auto_vacuum after retry = %d, want 2", mode)
	}
}
