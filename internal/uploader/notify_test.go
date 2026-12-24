package uploader

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agent-burn-down/desktop-client/internal/api"
	"github.com/agent-burn-down/desktop-client/internal/config"
	"github.com/agent-burn-down/desktop-client/internal/queue"
)

// revokedUploader returns an uploader whose key the backend rejects, with a
// controllable clock and a counting notifier.
func revokedUploader(
	t *testing.T, store *memStore, now *time.Time,
) (*Uploader, *mockBackend, *atomic.Int64) {
	t.Helper()
	mock := newMockBackend()
	mock.acceptedKeys = map[string]bool{}
	mock.authRejectCode = api.CodeKeyRevoked
	srv := mock.server(t)
	up, _, _ := testDeps(t, mock, srv.URL)
	up.store = store
	up.now = func() time.Time { return *now }
	sent := &atomic.Int64{}
	up.notify = func(msg string) error {
		if !strings.Contains(msg, "burndown-cli login") || strings.Contains(msg, "revoked") {
			t.Errorf("notification = %q, want the fixed login prompt", msg)
		}
		sent.Add(1)
		return nil
	}
	return up, mock, sent
}

func cycle(up *Uploader) {
	up.runCycle(context.Background())
	up.notifyWG.Wait()
}

func TestRevokedKeyNotifiesOnceThenDaily(t *testing.T) {
	now := testRotationNow(t)
	store := newMemStore()
	up, _, sent := revokedUploader(t, store, &now)

	for i := 0; i < 5; i++ {
		cycle(up)
		now = now.Add(degradedProbeInterval)
	}
	if got := sent.Load(); got != 1 {
		t.Fatalf("notifications after 5 cycles = %d, want 1", got)
	}
	now = now.Add(24 * time.Hour)
	cycle(up)
	cycle(up)
	if got := sent.Load(); got != 2 {
		t.Fatalf("notifications a day later = %d, want 2", got)
	}
}

func TestRestartDoesNotRenotify(t *testing.T) {
	now := testRotationNow(t)
	store := newMemStore()
	first, _, firstSent := revokedUploader(t, store, &now)
	cycle(first)

	now = now.Add(time.Hour)
	second, _, secondSent := revokedUploader(t, store, &now)
	cycle(second)

	if firstSent.Load() != 1 || secondSent.Load() != 0 {
		t.Fatalf("sent %d then %d, want 1 then 0", firstSent.Load(), secondSent.Load())
	}
}

func TestRecoveryResetsNotificationClock(t *testing.T) {
	now := testRotationNow(t)
	store := newMemStore()
	up, mock, sent := revokedUploader(t, store, &now)
	cycle(up)

	mock.mu.Lock()
	mock.acceptedKeys = nil
	mock.mu.Unlock()
	cycle(up)
	if store.saved.AuthNotifiedAt != "" {
		t.Fatalf("auth_notified_at = %q after recovery, want cleared", store.saved.AuthNotifiedAt)
	}

	mock.mu.Lock()
	mock.acceptedKeys = map[string]bool{}
	mock.mu.Unlock()
	cycle(up)
	if got := sent.Load(); got != 2 {
		t.Fatalf("notifications = %d, want 2 (a new outage prompts again)", got)
	}
}

func TestNotificationFailureIsLoggedNotFatal(t *testing.T) {
	now := testRotationNow(t)
	up, _, _ := revokedUploader(t, newMemStore(), &now)
	var logs bytes.Buffer
	up.logger = slog.New(slog.NewTextHandler(&logs, nil))
	up.notify = func(string) error { return errors.New("osascript missing") }

	cycle(up)

	if up.state() != stateDegraded || !strings.Contains(logs.String(), "osascript missing") {
		t.Fatalf("state = %v, logs = %s", up.state(), logs.String())
	}
}

func TestSlowNotificationDoesNotBlockCycle(t *testing.T) {
	now := testRotationNow(t)
	up, _, _ := revokedUploader(t, newMemStore(), &now)
	release := make(chan struct{})
	up.notify = func(string) error { <-release; return nil }

	done := make(chan struct{})
	go func() { up.runCycle(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("cycle blocked on the notification")
	}
	close(release)
	up.notifyWG.Wait()
}

func TestRevokedKeyWithFullQueue(t *testing.T) {
	now := testRotationNow(t)
	up, _, sent := revokedUploader(t, newMemStore(), &now)
	q, err := queue.Open(t.TempDir()+"/full.db", queue.Options{MaxRows: 1000})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Close() })
	up.queue = q

	if err := q.Enqueue(markedEvents(1000)); err != nil {
		t.Fatal(err)
	}
	cycle(up)
	if err := q.Enqueue(markedEvents(1)); err != nil {
		t.Fatal(err)
	}
	cycle(up)

	depth, _ := q.Depth()
	evicted, _ := q.Evicted()
	if depth != 489 || evicted != 512 || sent.Load() != 1 {
		t.Fatalf("depth %d evicted %d notifications %d, want 489/512/1", depth, evicted, sent.Load())
	}
}

// readOnlyStore fails every save, so the notification time cannot persist.
type readOnlyStore struct{ *memStore }

func (readOnlyStore) Save(*config.Config) error { return errors.New("read-only") }

func TestUnsavableConfigDoesNotRenotifyEveryCycle(t *testing.T) {
	now := testRotationNow(t)
	store := newMemStore()
	up, _, sent := revokedUploader(t, store, &now)
	up.store = readOnlyStore{store}

	cycle(up)
	cycle(up)

	if got := sent.Load(); got != 1 {
		t.Fatalf("notifications = %d, want 1", got)
	}
}
