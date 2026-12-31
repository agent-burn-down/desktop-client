// Package daemon composes the collector pipeline into a single long-running
// process: the loopback OTLP receiver feeds normalize → filter → durable queue,
// and the uploader drains the queue to the backend on the policy cadence. It
// owns structured logging, a shared counters registry served on /healthz, and
// graceful drain on SIGTERM/SIGINT.
package daemon

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/agent-burn-down/desktop-client/internal/api"
	"github.com/agent-burn-down/desktop-client/internal/codexrepo"
	"github.com/agent-burn-down/desktop-client/internal/config"
	"github.com/agent-burn-down/desktop-client/internal/counters"
	"github.com/agent-burn-down/desktop-client/internal/filter"
	"github.com/agent-burn-down/desktop-client/internal/normalize"
	"github.com/agent-burn-down/desktop-client/internal/queue"
	"github.com/agent-burn-down/desktop-client/internal/receiver"
	"github.com/agent-burn-down/desktop-client/internal/uploader"
)

const (
	// rollupInterval bounds how often the filter's accumulated token/cost
	// rollups are flushed into the queue while traffic flows.
	rollupInterval = time.Minute
	// drainTimeout bounds the receiver's graceful shutdown.
	drainTimeout = 5 * time.Second
	// finalFlushTimeout bounds the best-effort final upload on shutdown.
	finalFlushTimeout = 10 * time.Second
	// retentionInterval is how often acked rows older than the retention window
	// are pruned while the daemon runs; a prune also happens once at startup.
	retentionInterval = time.Hour
)

// Options configures a Daemon. Config and Store are required.
type Options struct {
	Config    *config.Config
	Store     config.Store
	Port      int
	Verbose   bool
	Repo      string
	CodexHome string
	// Notify shows the user a desktop notification; nil disables it.
	Notify func(message string) error
}

// Daemon is the composed collector process.
type Daemon struct {
	queue        *queue.Queue
	filter       *filter.Filter
	metricFilter *filter.MetricFilter
	receiver     *receiver.Server
	uploader     *uploader.Uploader
	counters     *counters.Registry
	logger       *slog.Logger
	logFile      io.Closer
	repo         string
	repoResolver *codexrepo.Resolver
	traceSession *normalize.TraceSessions

	retentionDays int
	evictions     evictionLog

	rollupMu   sync.Mutex
	lastRollup time.Time
}

// New builds the daemon: logger, counters, queue, filter, api client, uploader,
// and receiver wired to the pipeline handler. The caller owns Run, or Close
// if it will not Run.
func New(opts Options) (*Daemon, error) {
	dir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	logger, logFile, err := newLogger(dir, opts.Verbose)
	if err != nil {
		return nil, err
	}
	d, err := assemble(opts, dir, logger, logFile)
	if err != nil {
		_ = logFile.Close()
		return nil, err
	}
	return d, nil
}

// assemble constructs the queue-backed pipeline and receiver.
func assemble(opts Options, dir string, logger *slog.Logger, logFile io.Closer) (*Daemon, error) {
	q, err := openQueue(dir+"/queue.db", logger)
	if err != nil {
		return nil, err
	}
	reg := counters.New()
	cfg := opts.Config
	client := api.NewClient(cfg.APIURL, cfg.CollectorKey, api.WithLogger(logger))
	d := &Daemon{
		queue:         q,
		filter:        filter.New(nil, nil),
		metricFilter:  filter.NewMetricFilter(nil),
		counters:      reg,
		logger:        logger,
		logFile:       logFile,
		repo:          opts.Repo,
		repoResolver:  codexrepo.New(opts.CodexHome),
		traceSession:  normalize.NewTraceSessions(),
		retentionDays: cfg.Retention(),
		lastRollup:    time.Now(),
		evictions:     newEvictionLog(q),
	}
	d.uploader = uploader.New(uploader.Config{
		Client: client, Queue: q, Store: opts.Store, Counters: reg,
		Logger: logger, CollectorID: cfg.CollectorID, Policy: cfg.Policy,
		InventoryStatus:       cfg.InventoryStatus,
		InventoryLastUploadAt: cfg.InventoryLastUploadAt,
		Notify:                opts.Notify,
	})
	if err := d.startReceiver(opts.Port, cfg.ReceiverToken); err != nil {
		_ = q.Close()
		return nil, err
	}
	return d, nil
}

// openQueue opens the upload queue and logs a failed vacuum conversion, which
// does not stop the collector.
func openQueue(path string, logger *slog.Logger) (*queue.Queue, error) {
	q, err := queue.Open(path, queue.Options{})
	if err != nil {
		return nil, err
	}
	if err := q.AutoVacuumErr(); err != nil {
		logger.Warn("queue.db will not shrink until auto_vacuum can be enabled; "+
			"retrying on next start", "path", path, "err", err)
	}
	return q, nil
}

// startReceiver builds and binds the loopback receiver.
func (d *Daemon) startReceiver(port int, token string) error {
	srv, err := receiver.New(receiver.Config{
		Port:           port,
		Handler:        d.handleLogs,
		MetricsHandler: d.handleMetrics,
		TracesHandler:  d.handleTraces,
		Counters:       d.countersSnapshot,
		Logger:         d.logger,
		Token:          token,
	})
	if err != nil {
		return err
	}
	if err := srv.Start(); err != nil {
		return err
	}
	d.receiver = srv
	return nil
}

// handleLogs is the receiver's logs handler: normalize → filter → enqueue kept
// events plus any due rollups. It returns (accepted, dropped) counts for the
// OTLP response; the receiver always answers 200 regardless.
func (d *Daemon) handleLogs(payload map[string]any) (accepted, dropped int) {
	events, normDropped := normalize.NormalizeLogBatch(payload, d.repo)
	return d.ingestEvents(events, normDropped)
}

// handleTraces is the receiver's traces handler. Copilot CLI and OpenCode export
// spans, not log records; NormalizeTraceBatch turns them into the same normalized
// events, which then follow the logs pipeline exactly.
func (d *Daemon) handleTraces(payload map[string]any) (accepted, dropped int) {
	events, normDropped := normalize.NormalizeTraceBatch(payload, d.repo, d.traceSession)
	return d.ingestEvents(events, normDropped)
}

// ingestEvents runs normalized events through repo enrichment, session
// summaries, the noise filter, and the durable queue.
func (d *Daemon) ingestEvents(
	events []api.NormalizedEvent, normDropped int,
) (accepted, dropped int) {
	d.enrichRepos(events)
	d.counters.Add(counters.Received, int64(len(events)+normDropped))
	d.counters.Add(counters.Normalized, int64(len(events)))
	kept := d.filter.Apply(events)
	d.counters.Add(counters.Filtered, int64(len(events)-len(kept)))
	// Session summaries fold the full normalized metadata stream before the
	// event noise filter. Dropped token-bearing events are represented in the
	// upload stream by aggregate rollups, so this keeps session token totals
	// reconcilable without retaining or uploading their raw payloads.
	if _, err := d.queue.UpsertSessionEvents(events, time.Now()); err != nil {
		d.counters.Add(counters.Errors, 1)
		d.logger.Error("session summary upsert failed", "err", err)
	}
	toEnqueue := append(kept, d.dueRollups()...)
	if err := d.enqueue(toEnqueue); err != nil {
		d.counters.Add(counters.Errors, 1)
		d.logger.Error("enqueue failed", "err", err)
		return 0, len(events) + normDropped
	}
	d.counters.Add(counters.Queued, int64(len(toEnqueue)))
	return len(kept), normDropped + (len(events) - len(kept))
}

// enrichRepos resolves repository attribution independently for each agent
// session before filtering and durable queueing. A per-batch lookup cache avoids
// rescanning the same active session for every record in one request. A repo
// already supplied by the agent is kept, unless the user declared a project for
// the directory; repo_key is still derived for it.
func (d *Daemon) enrichRepos(events []api.NormalizedEvent) {
	if d.repo != "" || d.repoResolver == nil {
		return
	}
	resolved := make(map[string]codexrepo.Identity)
	for i := range events {
		id := eventSessionID(events[i])
		if id == "" {
			continue
		}
		identity, seen := resolved[id]
		if !seen {
			identity = d.resolveEventRepo(events[i], id)
			resolved[id] = identity
		}
		applyIdentity(&events[i], identity)
	}
}

func applyIdentity(event *api.NormalizedEvent, identity codexrepo.Identity) {
	declared := identity.Tier == codexrepo.TierDeclared
	if declared || (event.Repo == nil && identity.Repo != "") {
		event.Repo = &identity.Repo
	}
	if identity.Key != "" {
		event.RepoKey = &identity.Key
	}
}

func eventSessionID(event api.NormalizedEvent) string {
	if event.SessionID == nil {
		return ""
	}
	return *event.SessionID
}

func derefName(name *string) string {
	if name == nil {
		return ""
	}
	return *name
}

func (d *Daemon) resolveEventRepo(
	event api.NormalizedEvent, sessionID string,
) codexrepo.Identity {
	name := derefName(event.EventName)
	if strings.HasPrefix(name, "codex.") {
		return d.repoResolver.Resolve(sessionID)
	}
	if strings.HasPrefix(name, "opencode.") {
		return d.repoResolver.ResolveOpenCode(sessionID)
	}
	// Copilot session IDs never appear in Claude or Codex session files, and
	// Copilot telemetry carries no working directory, so there is nothing to
	// resolve against.
	if strings.HasPrefix(name, "copilot.") {
		return codexrepo.Identity{}
	}
	if identity := d.repoResolver.ResolveClaude(sessionID); identity.Repo != "" {
		return identity
	}
	// Older Codex versions emitted unprefixed event names. Retaining this
	// fallback attributes those sessions when their local metadata still exists.
	return d.repoResolver.Resolve(sessionID)
}

// handleMetrics is the receiver's metrics handler: normalize → allowlist
// filter → enqueue kept points. Unlike handleLogs, the filter is a true
// allowlist (default-deny), so an unrecognized metric name is counted and
// dropped, never enqueued or uploaded raw. It returns (accepted, dropped)
// counts for the OTLP response; the receiver always answers 200 regardless.
func (d *Daemon) handleMetrics(payload map[string]any) (accepted, dropped int) {
	points, normDropped := normalize.NormalizeMetricsBatch(payload, d.repo)
	d.counters.Add(counters.MetricsNormalized, int64(len(points)))
	kept := d.metricFilter.Apply(points)
	d.counters.Add(counters.MetricsFiltered, int64(len(points)-len(kept)))
	if err := d.queue.EnqueueMetrics(kept); err != nil {
		d.counters.Add(counters.Errors, 1)
		d.logger.Error("enqueue metrics failed", "err", err)
		return 0, len(points) + normDropped
	}
	d.counters.Add(counters.MetricsQueued, int64(len(kept)))
	return len(kept), normDropped + (len(points) - len(kept))
}

// dueRollups flushes the filter's accumulated rollups when rollupInterval has
// elapsed since the last flush, at most one flush per interval.
func (d *Daemon) dueRollups() []api.NormalizedEvent {
	d.rollupMu.Lock()
	if time.Since(d.lastRollup) < rollupInterval {
		d.rollupMu.Unlock()
		return nil
	}
	d.lastRollup = time.Now()
	d.rollupMu.Unlock()
	rollups := d.filter.Flush()
	d.counters.Add(counters.Rollups, int64(len(rollups)))
	return rollups
}

// countersSnapshot merges the shared registry with the live queue depth and
// eviction total for the receiver's /healthz response.
func (d *Daemon) countersSnapshot() map[string]int64 {
	snap := d.counters.Snapshot()
	if depth, err := d.queue.Depth(); err == nil {
		snap[counters.QueueDepth] = depth
	}
	if evicted, err := d.queue.Evicted(); err == nil {
		snap[counters.EventsEvicted] = evicted
	}
	return snap
}

// runRetention prunes acked rows older than the retention window once at
// startup and then every retentionInterval until ctx is cancelled.
func (d *Daemon) runRetention(ctx context.Context) {
	d.pruneOnce()
	ticker := time.NewTicker(retentionInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.pruneOnce()
		}
	}
}

// pruneOnce deletes acked rows (events and metrics) older than the retention
// window, keeping the local stats database bounded. Failures are logged, not
// fatal.
func (d *Daemon) pruneOnce() {
	cutoff := time.Now().Add(-time.Duration(d.retentionDays) * 24 * time.Hour)
	deleted, err := d.queue.PruneAcked(cutoff)
	if err != nil {
		d.logger.Error("retention prune failed", "err", err)
	} else if deleted > 0 {
		d.logger.Info("retention pruned acked rows",
			"deleted", deleted, "retention_days", d.retentionDays)
	}
	deletedMetrics, err := d.queue.PruneAckedMetrics(cutoff)
	if err != nil {
		d.logger.Error("metrics retention prune failed", "err", err)
		return
	}
	if deletedMetrics > 0 {
		d.logger.Info("retention pruned acked metric rows",
			"deleted", deletedMetrics, "retention_days", d.retentionDays)
	}
	deletedSessions, err := d.queue.PruneAckedSessions(cutoff)
	if err != nil {
		d.logger.Error("session retention prune failed", "err", err)
		return
	}
	if deletedSessions > 0 {
		d.logger.Info("retention pruned acked session rows",
			"deleted", deletedSessions, "retention_days", d.retentionDays)
	}
}

// ReceiverAddr returns the receiver's bound address (useful when Port is 0).
func (d *Daemon) ReceiverAddr() string { return d.receiver.Addr() }
