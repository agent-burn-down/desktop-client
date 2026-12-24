package daemon

import (
	"sync"
	"time"

	"github.com/agent-burn-down/desktop-client/internal/api"
	"github.com/agent-burn-down/desktop-client/internal/queue"
)

// evictionWarnInterval limits how often ongoing eviction is logged.
const evictionWarnInterval = time.Hour

// evictionLog tracks which dropped events have already been reported.
type evictionLog struct {
	mu       sync.Mutex
	reported int64
	lastWarn time.Time
	now      func() time.Time
}

// newEvictionLog starts from the persisted total, so drops reported by an
// earlier run are not announced again.
func newEvictionLog(q *queue.Queue) evictionLog {
	// A failed read only means the first warning also counts earlier drops.
	total, _ := q.Evicted()
	return evictionLog{reported: total, now: time.Now}
}

// enqueue appends events to the durable queue and reports any it pushed out.
func (d *Daemon) enqueue(events []api.NormalizedEvent) error {
	err := d.queue.Enqueue(events)
	d.reportEvictions()
	return err
}

// reportEvictions warns when the full queue has dropped undelivered events, at
// most once per evictionWarnInterval.
func (d *Daemon) reportEvictions() {
	d.evictions.mu.Lock()
	defer d.evictions.mu.Unlock()
	total, err := d.queue.Evicted()
	if err != nil {
		d.logger.Error("read evicted event count failed", "err", err)
		return
	}
	now := d.evictions.now()
	if total <= d.evictions.reported || now.Sub(d.evictions.lastWarn) < evictionWarnInterval {
		return
	}
	d.logger.Warn("queue full; oldest undelivered events dropped",
		"dropped", total-d.evictions.reported, "total", total,
		"hint", "run `burndown-cli doctor`; if the key was rejected, run `burndown-cli login`")
	d.evictions.reported, d.evictions.lastWarn = total, now
}
