package daemon

import (
	"bytes"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agent-burn-down/desktop-client/internal/api"
	"github.com/agent-burn-down/desktop-client/internal/counters"
	"github.com/agent-burn-down/desktop-client/internal/queue"
)

func openTiny(t *testing.T, path string) *queue.Queue {
	t.Helper()
	q, err := queue.Open(path, queue.Options{MaxRows: 10})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Close() })
	return q
}

func TestEvictionWarningIsRateLimited(t *testing.T) {
	var logs bytes.Buffer
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := &Daemon{
		queue:    openTiny(t, filepath.Join(t.TempDir(), "queue.db")),
		counters: counters.New(),
		logger:   slog.New(slog.NewTextHandler(&logs, nil)),
	}
	d.evictions = newEvictionLog(d.queue)
	d.evictions.now = func() time.Time { return now }
	// Each overflow of the 10-row cap drops all 11 rows.
	enqueue := func() string {
		logs.Reset()
		if err := d.enqueue(make([]api.NormalizedEvent, 11)); err != nil {
			t.Fatal(err)
		}
		return logs.String()
	}

	first := enqueue()
	wants := []string{"level=WARN", "dropped=11", "total=11", "burndown-cli login", "doctor"}
	for _, want := range wants {
		if !strings.Contains(first, want) {
			t.Errorf("first warning missing %q: %s", want, first)
		}
	}
	now = now.Add(59 * time.Minute)
	if got := enqueue(); got != "" {
		t.Errorf("warned again within the hour: %s", got)
	}
	now = now.Add(time.Minute)
	if got := enqueue(); !strings.Contains(got, "dropped=22") || !strings.Contains(got, "total=33") {
		t.Errorf("hourly warning = %q, want dropped=22 total=33", got)
	}
	if got := d.countersSnapshot()[counters.EventsEvicted]; got != 33 {
		t.Errorf("healthz events_evicted = %d, want 33", got)
	}
}

func TestPastEvictionIsNotReannouncedAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "queue.db")
	old := openTiny(t, path)
	if err := old.Enqueue(make([]api.NormalizedEvent, 11)); err != nil {
		t.Fatal(err)
	}
	_ = old.Close()

	var logs bytes.Buffer
	d := &Daemon{
		queue:  openTiny(t, path),
		logger: slog.New(slog.NewTextHandler(&logs, nil)),
	}
	d.evictions = newEvictionLog(d.queue)
	if err := d.enqueue(make([]api.NormalizedEvent, 1)); err != nil {
		t.Fatal(err)
	}
	if logs.Len() != 0 {
		t.Errorf("unexpected warning: %s", logs.String())
	}
}
