package bridge

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"sync"
	"time"

	ar "github.com/alibaba/cc-stand/agent/runtime"
)

const usagePendingLimit = 1024
const usageWriteBudget = 50 * time.Millisecond
const usagePendingTTL = 5 * time.Minute

type usageKey struct{ source, session, turn string }
type usageJob struct {
	key       usageKey
	record    storedUsage
	finish    bool
	execution bool
	at        time.Time
	retryAt   time.Time
	attempts  int
}

// UsageCollection describes this process's best-effort collector, not account usage.
type UsageCollection struct {
	Pending      int       `json:"pending"`
	OldestAgeMS  int64     `json:"oldest_age_ms"`
	Received     uint64    `json:"received"`
	Coalesced    uint64    `json:"coalesced"`
	Duplicate    uint64    `json:"duplicate"`
	Committed    uint64    `json:"committed"`
	Deferred     uint64    `json:"deferred"`
	Failed       uint64    `json:"failed"`
	Dropped      uint64    `json:"dropped"`
	DropInvalid  uint64    `json:"drop_invalid"`
	DropOverflow uint64    `json:"drop_overflow"`
	DropExpired  uint64    `json:"drop_expired"`
	DropShutdown uint64    `json:"drop_shutdown"`
	DropConflict uint64    `json:"drop_conflict"`
	LastSuccess  time.Time `json:"last_success"`
}
type usageWriter struct {
	store  *Store
	mu     sync.Mutex // Only bounded in-memory work; never held across I/O.
	jobs   map[usageKey]*usageJob
	stats  UsageCollection
	closed bool
	stop   chan struct{}
	done   chan struct{}
	once   sync.Once
}

func newUsageWriter(s *Store) *usageWriter {
	w := &usageWriter{store: s, jobs: make(map[usageKey]*usageJob), stop: make(chan struct{}), done: make(chan struct{})}
	go w.run()
	return w
}
func usageRef(k usageKey) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(k.source+"\x00"+k.session+"\x00"+k.turn)))[:16]
}
func (w *usageWriter) snapshot() UsageCollection {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.stats
	out.Pending = len(w.jobs)
	for _, job := range w.jobs {
		if age := time.Since(job.at).Milliseconds(); age > out.OldestAgeMS {
			out.OldestAgeMS = age
		}
	}
	return out
}
func validQueuedUsage(item, sub, name, role, agent, exec string, u *ar.TokenUsageSnapshot) bool {
	if u.Source != "codex_app_server" || u.SessionID == "" || u.TurnID == "" || item == "" || (u.Total == nil) != (u.Last == nil) {
		return false
	}
	for _, v := range []string{item, sub, role, agent, exec, u.SessionID, u.TurnID, u.Model} {
		if len(v) > 256 {
			return false
		}
	}
	if len(name) > 512 {
		return false
	}
	switch u.Status {
	case "running", "completed", "failed", "interrupted":
		return true
	}
	return false
}
func (w *usageWriter) enqueue(item, sub, name, role, agent, exec string, u *ar.TokenUsageSnapshot) *ar.TokenCounts {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stats.Received++
	if w.closed {
		w.stats.Dropped++
		w.stats.DropShutdown++
		return nil
	}
	if u == nil || !validQueuedUsage(item, sub, name, role, agent, exec, u) {
		w.stats.Dropped++
		w.stats.DropInvalid++
		return nil
	}
	key := usageKey{u.Source, u.SessionID, u.TurnID}
	old := w.jobs[key]
	if old == nil && len(w.jobs) >= usagePendingLimit {
		w.stats.Dropped++
		w.stats.DropOverflow++
		return nil
	}
	now := time.Now()
	observedAt := now
	if !u.ObservedAt.IsZero() && !u.ObservedAt.After(now) {
		observedAt = u.ObservedAt
	}
	next := &usageJob{key: key, at: now, record: storedUsage{UsageRecord: UsageRecord{Source: u.Source, SessionID: u.SessionID, TurnID: u.TurnID, ItemID: item, SubscriptionID: sub, Subscription: name, Role: role, AgentName: agent, AgentType: "codex", ExecutionID: exec, At: observedAt, Model: u.Model, Status: "running"}, Started: u.Total == nil && u.Status == "running"}}
	if old != nil {
		*next = *old
		if next.record.ItemID != item || next.record.SubscriptionID != sub || next.record.Role != role || next.record.ExecutionID != exec {
			w.stats.Dropped++
			w.stats.DropConflict++
			return nil
		}
	}
	if err := updateUsageRecord(&next.record, u, now); err != nil {
		w.stats.Dropped++
		w.stats.DropInvalid++
		return nil
	}
	if old != nil {
		before, after := old.record, next.record
		before.UpdatedAt = after.UpdatedAt
		if reflect.DeepEqual(before, after) {
			w.stats.Duplicate++
			counts := old.record.Tokens
			return &counts
		}
		w.stats.Coalesced++
	}
	w.jobs[key] = next
	counts := next.record.Tokens
	return &counts
}
func (w *usageWriter) finish(u *ar.TokenUsageSnapshot) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	if u == nil || !validQueuedUsage("finish", "", "", "", "", "", u) {
		w.stats.Dropped++
		w.stats.DropInvalid++
		return
	}
	key := usageKey{u.Source, u.SessionID, u.TurnID}
	if p := w.jobs[key]; p != nil {
		if p.record.Status == "running" {
			n := *p
			n.record.Status = "interrupted"
			n.record.Partial = true
			w.jobs[key] = &n
		}
		return
	}
	key.source = "finish:" + key.source
	if len(w.jobs) >= usagePendingLimit {
		w.stats.Dropped++
		w.stats.DropOverflow++
		return
	}
	w.jobs[key] = &usageJob{key: key, finish: true, at: time.Now(), record: storedUsage{UsageRecord: UsageRecord{Source: u.Source, SessionID: u.SessionID, TurnID: u.TurnID}}}
}
func (w *usageWriter) finishExecution(item, exec string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || exec == "" {
		return
	}
	if len(item) > 256 || len(exec) > 256 {
		w.stats.Dropped++
		w.stats.DropInvalid++
		return
	}
	for k, p := range w.jobs {
		if !p.finish && p.record.ItemID == item && p.record.ExecutionID == exec && p.record.Status == "running" {
			n := *p
			n.record.Status = "interrupted"
			n.record.Partial = true
			w.jobs[k] = &n
		}
	}
	key := usageKey{"finish_execution", item, exec}
	if len(w.jobs) >= usagePendingLimit {
		w.stats.Dropped++
		w.stats.DropOverflow++
		return
	}
	w.jobs[key] = &usageJob{key: key, finish: true, execution: true, at: time.Now(), record: storedUsage{UsageRecord: UsageRecord{ItemID: item, ExecutionID: exec}}}
}
func (w *usageWriter) close() {
	_ = w.closeContext(context.Background())
}

func (w *usageWriter) closeContext(ctx context.Context) error {
	w.once.Do(func() { w.mu.Lock(); w.closed = true; w.mu.Unlock(); close(w.stop) })
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// StopUsageCollection stops only the optional usage collector and waits within
// ctx for its existing shutdown drain. It does not close the Store, save business
// state, release the data-dir lock or stop agent runtimes. Call only before exit:
// after a timeout the worker may still be finishing I/O, and new usage is rejected.
func (s *Store) StopUsageCollection(ctx context.Context) error {
	if s.usageWriter == nil {
		return nil
	}
	return s.usageWriter.closeContext(ctx)
}
func (w *usageWriter) persist(p *usageJob) error {
	ctx, cancel := context.WithTimeout(context.Background(), usageWriteBudget)
	defer cancel()
	if p.finish {
		if p.execution {
			return w.store.finishExecutionUsage(ctx, p.record.ItemID, p.record.ExecutionID, true)
		}
		if !w.store.mu.TryLock() {
			return errUsageBusy
		}
		defer w.store.mu.Unlock()
		if w.store.db == nil {
			return ErrStoreClosed
		}
		_, err := w.store.db.db.ExecContext(ctx, `UPDATE token_usage SET data=json_set(data,'$.status','interrupted','$.partial',json('true')) WHERE source=? AND session_id=? AND turn_id=? AND json_extract(data,'$.status')='running'`, p.record.Source, p.record.SessionID, p.record.TurnID)
		return err
	}
	r := p.record
	u := &ar.TokenUsageSnapshot{Source: r.Source, SessionID: r.SessionID, TurnID: r.TurnID, Model: r.Model, Status: r.Status, Partial: r.Partial}
	if r.Observed {
		u.Total = &r.Latest
		u.Last = &r.Tokens
		u.Baseline = &r.Baseline
	}
	_, err := w.store.writeTokenUsage(ctx, r.ItemID, r.SubscriptionID, r.Subscription, r.Role, r.AgentName, u, r.At, true, r.ExecutionID)
	return err
}
func usageErrorClass(err error) string {
	switch {
	case errors.Is(err, errUsageBusy):
		return "business_busy"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, ErrStoreClosed):
		return "store_closed"
	default:
		return "write_failed"
	}
}

// Each tick writes at most eight individual transactions and yields the Store lock
// between them. No goroutine is created per event; only this owner closes done.
func (w *usageWriter) run() {
	defer close(w.done)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	log := slog.With("component", "usage", "run_ref", fmt.Sprintf("%x", time.Now().UnixNano()))
	log.Info("usage writer started", "event", "started", "capacity", usagePendingLimit, "write_budget_ms", usageWriteBudget.Milliseconds())
	var closing time.Time
	lastLog := time.Now()
	var logged UsageCollection
	var troubled bool
	lastErrorLog := make(map[string]time.Time) // Fixed error classes, never provider-controlled.
	var troubleSince time.Time
	var batchID uint64
	for {
		if closing.IsZero() {
			select {
			case <-w.stop:
				closing = time.Now().Add(time.Second)
			case <-tick.C:
			}
		} else {
			<-tick.C
		}
		for i := 0; i < 8; i++ {
			now := time.Now()
			w.mu.Lock()
			var p *usageJob
			for k, j := range w.jobs {
				if now.Sub(j.at) > usagePendingTTL {
					delete(w.jobs, k)
					w.stats.Dropped++
					w.stats.DropExpired++
					continue
				}
				if now.Before(j.retryAt) && closing.IsZero() {
					continue
				}
				if p == nil || j.at.Before(p.at) {
					p = j
				}
			}
			w.mu.Unlock()
			if p == nil {
				break
			}
			start := time.Now()
			batchID++
			err := w.persist(p)
			elapsed := time.Since(start)
			w.mu.Lock()
			current := w.jobs[p.key]
			if err == nil {
				w.stats.Committed++
				w.stats.LastSuccess = time.Now()
				if current == p {
					delete(w.jobs, p.key)
				}
			} else if errors.Is(err, errUsageBusy) {
				w.stats.Deferred++
			} else {
				w.stats.Failed++
				if current == p {
					n := *p
					n.attempts++
					n.retryAt = time.Now().Add(time.Second)
					w.jobs[p.key] = &n
				}
			}
			w.mu.Unlock()
			if err != nil {
				reason := usageErrorClass(err)
				if lastErrorLog[reason].IsZero() || time.Since(lastErrorLog[reason]) >= time.Minute {
					log.Warn("usage persistence deferred", "event", "deferred", "reason", usageErrorClass(err), "turn_ref", usageRef(p.key), "attempt", p.attempts+1, "elapsed_ms", elapsed.Milliseconds(), "batch_id", batchID)
					lastErrorLog[reason] = time.Now()
				}
				if !troubled {
					troubleSince = time.Now()
				}
				troubled = true
				if errors.Is(err, errUsageBusy) {
					break
				}
			} else {
				w.mu.Lock()
				retrying := false
				for _, job := range w.jobs {
					if job.attempts > 0 {
						retrying = true
						break
					}
				}
				w.mu.Unlock()
				if troubled && !retrying {
					stats := w.snapshot()
					log.Info("usage persistence recovered", "event", "recovered", "duration_ms", time.Since(troubleSince).Milliseconds(), "pending", stats.Pending, "dropped", stats.Dropped)
					troubled = false
				}
				if !p.finish && p.record.Status != "running" {
					log.Info("usage turn persisted", "event", "terminal_committed", "turn_ref", usageRef(p.key), "agent_type", p.record.AgentType, "agent_name", p.record.AgentName, "status", p.record.Status, "partial", p.record.Partial, "elapsed_ms", elapsed.Milliseconds(), "batch_id", batchID)
				}
			}
			if elapsed >= usageWriteBudget {
				break
			}
		}
		stats := w.snapshot()
		if (stats.Dropped > logged.Dropped && logged.Dropped == 0) || time.Since(lastLog) >= time.Minute {
			if stats != logged {
				level := slog.LevelInfo
				if stats.Dropped > logged.Dropped {
					level = slog.LevelWarn
				}
				log.Log(context.Background(), level, "usage collection summary", "event", "summary", "received", stats.Received, "coalesced", stats.Coalesced, "duplicate", stats.Duplicate, "pending", stats.Pending, "oldest_age_ms", stats.OldestAgeMS, "committed", stats.Committed, "deferred", stats.Deferred, "failed", stats.Failed, "dropped", stats.Dropped, "last_success", stats.LastSuccess, "drop_invalid", stats.DropInvalid, "drop_overflow", stats.DropOverflow, "drop_expired", stats.DropExpired, "drop_shutdown", stats.DropShutdown, "drop_conflict", stats.DropConflict)
				logged = stats
			}
			lastLog = time.Now()
		}
		if !closing.IsZero() && (stats.Pending == 0 || time.Now().After(closing)) {
			w.mu.Lock()
			remaining := len(w.jobs)
			w.stats.Dropped += uint64(remaining)
			w.stats.DropShutdown += uint64(remaining)
			clear(w.jobs)
			w.mu.Unlock()
			level := slog.LevelInfo
			if remaining > 0 {
				level = slog.LevelWarn
			}
			log.Log(context.Background(), level, "usage writer stopped", "event", "stopped", "unflushed", remaining, "dropped", stats.Dropped+uint64(remaining))
			return
		}
	}
}
