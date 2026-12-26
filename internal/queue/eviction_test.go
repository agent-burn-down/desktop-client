package queue

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// fill grows table by about total bytes of undelivered rows, behind the back of
// the enqueue path so that filling it evicts nothing.
func fill(t *testing.T, q *Queue, table string, total int64) {
	t.Helper()
	// Small enough that four rows share a page.
	const size = 900
	insert := "INSERT INTO " + table + "(payload, created_at) VALUES(hex(zeroblob(?)), '')"
	switch table {
	case "queue":
		insert = `INSERT INTO queue(event_id, payload, created_at)
			VALUES('filler', hex(zeroblob(?)), '')`
	case "sessions_queue":
		insert = `INSERT INTO sessions_queue(session_id, payload, updated_at, created_at)
			VALUES(hex(randomblob(16)), hex(zeroblob(?)), '', '')`
	}
	for i := int64(0); i < total/size; i++ {
		if _, err := q.db.Exec(insert, size/2); err != nil {
			t.Fatal(err)
		}
	}
}

// crowders lists, for one row queue, the tables that can take its room.
func crowders(c capQueue) []string {
	other := "queue"
	if c.table == "queue" {
		other = "metrics_queue"
	}
	return []string{"sessions_queue", other}
}

func countState(t *testing.T, q *Queue, table, state string) int64 {
	t.Helper()
	return mustScalar(t, q, "SELECT COUNT(*) FROM "+table+" WHERE state='"+state+"'")
}

func TestPendingRowsSurviveWhenOtherTablesLeaveNoRoom(t *testing.T) {
	sizes := map[string]int64{"over the cap": 2 * testByteCap, "nearly full": testByteCap * 13 / 20}
	for _, c := range capQueues() {
		for _, other := range crowders(c) {
			for name, size := range sizes {
				t.Run(fmt.Sprintf("%s/%s %s", c.name, other, name), func(t *testing.T) {
					q := openTemp(t, Options{MaxBytes: testByteCap})
					fill(t, q, other, size)
					if over := liveBytes(t, q) > testByteCap; over != (size > testByteCap) {
						t.Fatalf("filler left %d bytes, which does not match %q", liveBytes(t, q), name)
					}
					for i := 0; i < 4; i++ {
						if err := c.enqueue(q, 50); err != nil {
							t.Fatal(err)
						}
					}
					if got := countState(t, q, c.table, "pending"); got != 200 {
						t.Fatalf("pending = %d, want all 200", got)
					}
					assertEvicted(t, q, 0)
				})
			}
		}
	}
}

func TestAckedRowsStillGoWhenOtherTablesLeaveNoRoom(t *testing.T) {
	for _, c := range capQueues() {
		t.Run(c.name, func(t *testing.T) {
			q := openTemp(t, Options{MaxBytes: testByteCap})
			if err := c.enqueue(q, 100); err != nil {
				t.Fatal(err)
			}
			c.ackAll(t, q, 100)
			fill(t, q, "sessions_queue", 2*testByteCap)
			if err := c.enqueue(q, 50); err != nil {
				t.Fatal(err)
			}
			acked, pending := countState(t, q, c.table, "acked"), countState(t, q, c.table, "pending")
			if acked != 0 || pending != 50 {
				t.Fatalf("acked=%d pending=%d, want 0 and 50", acked, pending)
			}
			assertEvicted(t, q, 0)
		})
	}
}

func TestEvictingAckedRowsIsEnough(t *testing.T) {
	for _, c := range capQueues() {
		t.Run(c.name, func(t *testing.T) {
			q := openTemp(t, Options{})
			if err := c.enqueue(q, 600); err != nil {
				t.Fatal(err)
			}
			// The delivered rows are the newer ones, so age alone would not pick them.
			if _, err := q.db.Exec("UPDATE " + c.table +
				" SET state='acked', acked_at='' WHERE id > 100"); err != nil {
				t.Fatal(err)
			}
			fill(t, q, "sessions_queue", testByteCap/4)
			q.maxBytes = liveBytes(t, q) - 20*1024
			if err := c.enqueue(q, 50); err != nil {
				t.Fatal(err)
			}
			if got := countState(t, q, c.table, "pending"); got != 150 {
				t.Fatalf("pending = %d, want 150", got)
			}
			if used := liveBytes(t, q); used > q.maxBytes {
				t.Fatalf("used %d, want at most %d", used, q.maxBytes)
			}
			assertEvicted(t, q, 0)
		})
	}
}

func TestEvictingSomePendingRowsIsEnough(t *testing.T) {
	for _, c := range capQueues() {
		for _, other := range crowders(c) {
			t.Run(c.name+"/"+other, func(t *testing.T) {
				q := openTemp(t, Options{MaxBytes: testByteCap})
				fill(t, q, other, testByteCap/2)
				assertByteCapKeepsNewest(t, q, c)
			})
		}
	}
}

func TestRowCapAppliesWhenOtherTablesLeaveNoRoom(t *testing.T) {
	for _, c := range capQueues() {
		t.Run(c.name, func(t *testing.T) {
			q := openTemp(t, Options{MaxRows: 600, MaxBytes: testByteCap})
			fill(t, q, "sessions_queue", 2*testByteCap)
			if err := c.enqueue(q, 700); err != nil {
				t.Fatal(err)
			}
			if got := countState(t, q, c.table, "pending"); got != 700-evictChunk {
				t.Fatalf("pending = %d, want %d", got, 700-evictChunk)
			}
		})
	}
}

func TestLeasedMetricsAreEvictedLast(t *testing.T) {
	q := openTemp(t, Options{MaxRows: 600})
	if err := q.EnqueueMetrics(samplePoints(100)); err != nil {
		t.Fatal(err)
	}
	if _, err := q.LeaseMetricsBatch(100, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := q.EnqueueMetrics(samplePoints(600)); err != nil {
		t.Fatal(err)
	}
	if got := countState(t, q, "metrics_queue", "leased"); got != 100 {
		t.Fatalf("leased = %d, want 100", got)
	}
	// Metric drops must not be reported as dropped events.
	assertEvicted(t, q, 0)
}

func TestFileShrinksAfterSessionPrune(t *testing.T) {
	path := filepath.Join(t.TempDir(), "queue.db")
	q := openAt(t, path, Options{})
	fill(t, q, "sessions_queue", testByteCap)
	if _, err := q.db.Exec("UPDATE sessions_queue SET state='acked', acked_at=''"); err != nil {
		t.Fatal(err)
	}
	before := fileSize(t, q, path)
	if n, err := q.PruneAckedSessions(time.Now()); err != nil || n != testByteCap/900 {
		t.Fatalf("pruned %d (%v), want %d", n, err, testByteCap/900)
	}
	if after := fileSize(t, q, path); after > before/4 {
		t.Fatalf("file %d -> %d bytes, want at most %d", before, after, before/4)
	}
}
