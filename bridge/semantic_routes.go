package bridge

import (
	"context"
	"crypto/rand"
	"log/slog"
	"net/http"
	"slices"
	"time"
)

// Only retry idempotent persistence operations. A transient write failure must
// never cause the model request or an already committed action to run again.
func retryRouteStorage(ctx context.Context, op func() error) error {
	for attempt := 0; ; attempt++ {
		err := op()
		if err == nil || attempt >= 2 {
			return err
		}
		timer := time.NewTimer((50 * time.Millisecond) << attempt)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

type routeDecision struct {
	ID           string `json:"id"`
	MessageID    string `json:"message_id"`
	MessageAt    int64  `json:"message_at"`
	At           int64  `json:"at"`
	ElapsedMS    int64  `json:"elapsed_ms"`
	Status       string `json:"status"`
	Stage        string `json:"stage"`
	RetryCount   int    `json:"retry_count"`
	ErrorKind    string `json:"error_kind,omitempty"`
	Retryable    bool   `json:"retryable"`
	RetryAfterMS int64  `json:"retry_after_ms,omitempty"`
	RoundID      string `json:"round_id,omitempty"`
}

func (r routeRecord) decision(now time.Time) routeDecision {
	d := routeDecision{ID: r.ID, MessageID: r.MessageID, MessageAt: r.MessageAt, At: r.Finished, Stage: r.Stage, RetryCount: r.RetryCount, RoundID: r.RoundID, ErrorKind: r.Error, RetryAfterMS: max(0, r.RetryAfter-now.UnixMilli())}
	switch {
	case r.Stage == "ready" && r.DeliveryFailed:
		d.Status, d.ErrorKind = "error", "delivery"
	case r.Stage == "evaluating" || r.Stage == "retry_wait":
		d.Status = "routing"
		d.At = r.Started
	case r.Error == "timeout":
		d.Status = "timeout"
	case r.Error == "unavailable":
		d.Status = "unavailable"
	case r.Error != "":
		d.Status = "error"
	case r.Hit:
		d.Status = "matched"
	default:
		d.Status = "unmatched"
	}
	d.ElapsedMS = max(0, r.Finished-r.Started)
	d.Retryable = r.Stage == "failed" && r.Error != "" && r.Error != "stale" && r.Error != "input_changed" && r.Error != "rejected" && r.Error != "delivery" && r.RoundID == "" && r.Created >= now.Add(-eventReplayWindow).UnixMilli()
	return d
}

// Earlier builds marked a missing DWS tag as stale before calling the model.
// Offer manual retry only if restoring that tag reproduces the exact snapshot.
// GET never rewrites a receipt, replays the IM event or invokes the matcher.
func (e *Engine) routeDecision(r routeRecord, now time.Time) routeDecision {
	d := r.decision(now)
	if r.Stage != "failed" || r.Error != "stale" || r.Calls != 0 || r.Hit || r.ByRule || r.Skip ||
		r.RoundID != "" || r.Created < now.Add(-eventReplayWindow).UnixMilli() {
		return d
	}
	if _, _, live := e.checkRoute(r); !live {
		return d
	}
	if _, version := e.routeProfile(); version != r.Profile {
		return d
	}
	if input := e.readRouteInput(r); input.problem == "" && input.restoredPlatform {
		d.ErrorKind = "platform_missing"
		d.Retryable = true
	}
	return d
}

// Keep in-flight decisions visible when a later, faster request finishes.
// A stale activity card must not re-submit a decision outside this view.
func (s *Store) visibleRoutes(id, version string) ([]routeRecord, error) {
	return s.routes(`cc_id=? AND json_extract(data,'$.Rule.Version')=?
 AND NOT json_extract(data,'$.Skip') AND NOT json_extract(data,'$.ByRule')
 ORDER BY (stage IN ('evaluating','retry_wait')) DESC, seq DESC LIMIT 10`, id, version)
}

func (e *Engine) routeSnapshot(choices []ccChoice) map[string][]routeDecision {
	out := map[string][]routeDecision{}
	for _, c := range choices {
		if c.When.Semantic == nil {
			continue
		}
		rows, err := e.store.visibleRoutes(c.ID, c.Version)
		if err != nil {
			continue
		}
		for i := len(rows) - 1; i >= 0; i-- {
			r := rows[i]
			d := e.routeDecision(r, time.Now())
			if d.Retryable && (c.Unavailable || c.State != CCStateActive || r.Main && e.store.MessageInInbox(r.SubID, r.MessageID)) {
				d.Retryable = false
			}
			out[c.ID] = append(out[c.ID], d)
		}
	}
	return out
}

func (e *Engine) retryRoute(ccID, id string) error {
	conflict := httpError{status: http.StatusConflict, msg: "匹配记录已更新或消息不可重试，请刷新动态"}
	binding, found := e.ccBinding(ccID)
	if !found {
		return conflict
	}
	rows, err := e.store.visibleRoutes(ccID, ccVersion(binding.rule))
	i := slices.IndexFunc(rows, func(r routeRecord) bool { return r.ID == id })
	if err != nil || i < 0 {
		return conflict
	}
	r := rows[i]
	now := time.Now()
	if !e.routeDecision(r, now).Retryable || r.RetryAfter > now.UnixMilli() {
		return conflict
	}
	sub, _, live := e.checkRoute(r)
	if !live {
		return conflict
	}
	input := e.readRouteInput(r)
	if input.problem == "input_unavailable" {
		return httpError{status: http.StatusConflict, msg: "暂时无法读取匹配消息，请稍后重试"}
	}
	if input.problem != "" {
		return conflict
	}
	m := input.message
	var identityErr error
	m.IsSelf, identityErr = e.classifySelfMessage(m)
	verified := r.Verified || e.store.VerifiedMentionSeen(r.SubID, r.MessageID)
	if hit, skip := e.classifyRoute(sub, m, verified, identityErr); hit || skip {
		return conflict
	}
	e.semantic.mu.Lock()
	running := e.semantic.parent != nil && e.semantic.parent.Err() == nil
	e.semantic.mu.Unlock()
	if !running {
		return httpError{status: 409, msg: "请先启动后台服务"}
	}
	r.ID = rand.Text()
	r.Group = rand.Text()
	r.Started = now.UnixMilli()
	r.Deadline = now.Add(semanticMatchTimeout).UnixMilli()
	r.Attempt++
	r.Calls = 0
	r.Stage = "evaluating"
	r.Error = ""
	r.Finished, r.RetryCount, r.RetryAfter = 0, 0, 0
	r.Verified = verified
	_, r.Profile = e.routeProfile()
	if err = e.store.replaceFailedRoute(id, r); err != nil {
		return conflict
	}
	e.routeChanged(r.SubID)
	e.startRoutes([]routeRecord{r})
	return nil
}

// The event inbox may already have cleared the original payload. Rebuild the
// projections by ID, keeping the original deadline and any spent retry.
func (e *Engine) recoverSemantic(ctx context.Context) func() {
	s := &e.semantic
	ctx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	s.parent = ctx
	s.unsaved = nil
	s.mu.Unlock()
	e.replayRoutes(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		nextSweep := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				if !now.Before(nextSweep) {
					e.expireOrphanRoutes(ctx, now)
					e.retryPendingMessages(ctx, now)
					nextSweep = now.Add(5 * time.Second)
				}
				e.flushRouteWrites(ctx)
			}
		}
	}()
	return func() {
		cancel()
		<-done
		// startRoutes 在 mu 里先看 ctx 再登记协程；过一次锁，之后不会再有新的，才能等。
		s.mu.Lock()
		s.mu.Unlock() //nolint:staticcheck // 只为和 startRoutes 排队
		s.wg.Wait()
	}
}

// 消息的正文、已收标记和事件一起提交，之后平台不会再给一次。暂时没能写入匹配或轮次时
// 事件留在 pending，在这里重新交付；处理方按已有的匹配记录和轮次去重。
func (e *Engine) retryPendingMessages(ctx context.Context, now time.Time) {
	d := e.eventDispatcher()
	inbox := d.Inbox()
	if inbox == nil || e.cleanupPending.Load() {
		return
	}
	ids, err := inbox.PendingIDs(eventSourceIM, now.Add(-eventReplayWindow), now.Add(-5*time.Second), 64)
	if err != nil {
		slog.Warn("cc: cannot load undelivered messages")
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		if _, err := d.DispatchStored(ctx, id); err != nil {
			slog.Warn("cc: redeliver message failed", "event_id", id)
		}
	}
}

// Cache only completed decisions. A retry uses the original attempt, stage
// and call count, never a new model request. SQLite owns recovery on restart.
type routeWrite struct {
	row  routeRecord
	from string
}

func (e *Engine) deferRouteWrites(rows []routeRecord, from string) {
	s := &e.semantic
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unsaved == nil {
		s.unsaved = make(map[string]routeWrite)
	}
	for _, r := range rows {
		s.unsaved[r.ID] = routeWrite{r, from}
	}
}

func (e *Engine) flushRouteWrites(ctx context.Context) {
	s := &e.semantic
	s.mu.Lock()
	writes := s.unsaved
	s.unsaved = nil
	s.mu.Unlock()
	if len(writes) == 0 {
		return
	}
	wake := make(map[string]routeRecord)
	for _, w := range writes {
		if ctx.Err() != nil {
			return
		}
		if err := e.store.updateRoutes([]routeRecord{w.row}, w.from); err != nil {
			e.deferRouteWrites([]routeRecord{w.row}, w.from)
			continue
		}
		wake[w.row.SubID] = w.row
	}
	for _, r := range wake {
		e.routeChanged(r.SubID)
		// A prior wake may already be settled. Only the event key changes.
		if err := e.resumeDelivery(ctx, r, rand.Text()); err != nil {
			slog.Warn("cc: deferred route handoff failed", "subscription", r.SubID)
		}
	}
}

// Only abandoned evaluations can expire here. Replaying live aggregation
// windows would reset their timers. A completed result takes precedence.
func (e *Engine) expireOrphanRoutes(ctx context.Context, now time.Time) {
	rows, err := e.store.routes(`stage IN ('evaluating','retry_wait') AND json_extract(data,'$.Deadline')<=?`, now.UnixMilli())
	if err != nil {
		slog.Warn("cc: cannot check overdue routing decisions")
		return
	}
	s := &e.semantic
	for _, r := range rows {
		if ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		_, waiting := s.unsaved[r.ID]
		active := s.running[r.Group]
		s.mu.Unlock()
		if active || waiting {
			continue
		}
		from := r.Stage
		r.fail("timeout")
		e.deferRouteWrites([]routeRecord{r}, from)
	}
}

func (e *Engine) replayRoutes(ctx context.Context) {
	rows, err := e.store.routes("stage IN ('evaluating','retry_wait','ready','aggregating') ORDER BY seq")
	if err != nil {
		slog.Warn("cc: read pending routing decisions failed")
		return
	}
	groups := map[string][]routeRecord{}
	wake := map[string]routeRecord{}
	for _, r := range rows {
		if r.Created < time.Now().Add(-eventReplayWindow).UnixMilli() {
			from := r.Stage
			r.fail("stale")
			r.Stage = "failed"
			if err := e.store.updateRoutes([]routeRecord{r}, from); err != nil {
				slog.Warn("cc: cannot expire route")
			}
			continue
		}
		switch r.Stage {
		case "evaluating", "retry_wait":
			groups[r.Group] = append(groups[r.Group], r)
		default:
			if r.Stage == "aggregating" {
				r.Stage = "ready"
				if err := e.store.updateRoutes([]routeRecord{r}, "aggregating"); err != nil {
					continue
				}
			}
			wake[r.SubID] = r
		}
	}
	for _, group := range groups {
		e.startRoutes(group)
	}
	for _, r := range wake {
		// New delivery key only. The original inference and trigger IDs stay fixed.
		if err := e.resumeDelivery(ctx, r, rand.Text()); err != nil {
			slog.Warn("cc: recover route handoff failed")
		}
	}
}
