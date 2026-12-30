package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	pathpkg "path"
	"strings"
	"sync"
	"time"

	"github.com/alibaba/cc-stand/bridge/eventinbox"
	"github.com/alibaba/cc-stand/bridge/heartbeat"
	"github.com/alibaba/cc-stand/bridge/tree"
)

// 知识库文档变化触发 CC（#38），设计见 docs/knowledge-base-design.md 第 6 节：
//
//   - 与插件共用 Engine 的调度内核（bridge/heartbeat），独立 owner="document"，整组 Sync 为单个条目 "documents"。
//   - 实现 TriggerSource 契约：Watch.PluginID 为空、TriggerID 为 "changed"、Params 带 path 与 baseline_commit。
//   - 去重键为 CC ID | document:changed | path | commit_sha，复用 plugin_trigger_runs 与事件收件箱事务复核。
//   - 不调用插件授权，改为复核 CC 启用、文档有效且仍在 Stand 资料范围内。
//   - 事件以 source="document" 提交，不冒用 plugin/proactive；沿用 #82 每条 CC 独立通道。
//   - 应用内保存、版本恢复或修改建议入库后调用 Wake 提前检查，静默期内连续保存合并为最新有效修订。

const (
	docTriggerHeartbeatOwner = "document"
	docTriggerEntryKey       = "documents"
	docTriggerSourceRef      = "document:changed"
	docTriggerID             = "changed"

	docTriggerDefaultInterval = 30 * time.Second
	docTriggerDefaultQuiet    = 10 * time.Second
	docTriggerDefaultTimeout  = 20 * time.Second
	docTriggerMaxDiffRunes    = 6000
)

// standKnowledgeScope 计算一个 Stand 当前能查的知识文档范围；Engine 与 Server 共用这一份判定。
func standKnowledgeScope(ws tree.Workspace, versions *tree.Versions, standID string) (tree.DocScope, error) {
	if ws == nil {
		return tree.DocScope{}, errCCWorkspaceUnavailable
	}
	if versions == nil {
		return tree.DocScope{}, tree.ErrVersions
	}
	stands, err := ws.Stands()
	if err != nil {
		return tree.DocScope{}, err
	}
	refs, err := ws.Knowledge(standID)
	if err != nil {
		return tree.DocScope{}, err
	}
	shared, err := ws.SharedKnowledge()
	if err != nil {
		return tree.DocScope{}, err
	}
	return versions.StandDocs(stands, standID, append(refs, shared...))
}

// documentTriggerSource 实现 TriggerSource，按单篇文档的有效正文修订检测命中。
type documentTriggerSource struct {
	versions  *tree.Versions
	quiet     time.Duration
	onQuiet   func() // 有文档处于静默期时通知调度器在静默期后补一次 Wake
	revisions map[string]tree.DocRevision
}

func (s *documentTriggerSource) Check(ctx context.Context, now time.Time, watches []TriggerWatch) ([]TriggerHit, error) {
	if s.versions == nil {
		return nil, &TriggerError{Message: "版本功能暂不可用", Err: tree.ErrVersions}
	}
	// 同一份文档可能同时被多个 Stand 监听，本轮检查缓存每份文档的修订结果。
	type cachedRev struct {
		rev tree.DocRevision
		err error
	}
	cache := make(map[string]cachedRev, len(watches))
	if s.revisions == nil {
		s.revisions = make(map[string]tree.DocRevision, len(watches))
	}
	var hits []TriggerHit
	var firstErr error
	hasQuiet := false

	for _, w := range watches {
		if err := ctx.Err(); err != nil {
			return hits, err
		}
		docPath, _ := w.Params["path"].(string)
		docPath = strings.TrimSpace(docPath)
		if docPath == "" {
			continue
		}
		res, ok := cache[docPath]
		if !ok {
			res.rev, res.err = s.versions.DocContentRevision(docPath, now, s.quiet)
			cache[docPath] = res
		}
		if res.err != nil {
			if firstErr == nil {
				firstErr = res.err
			}
			continue
		}
		rev := res.rev
		if rev.QuietWait {
			hasQuiet = true
			continue
		}
		if !rev.Exists || rev.Commit == "" {
			continue
		}
		baseline, _ := w.Params["baseline_commit"].(string)
		if baseline != "" && rev.Commit == baseline {
			continue
		}
		// 创建时间前的旧修订不算命中；因 Git 提交时间为秒级精度，按秒截断并结合 baseline_commit 防止同秒漏检。
		if !w.CreatedAt.IsZero() && rev.CommittedAt.Before(w.CreatedAt.Truncate(time.Second)) {
			continue
		}
		s.revisions[docPath+"\x00"+rev.Commit] = rev
		hits = append(hits, TriggerHit{
			CCID:       w.CCID,
			EntityID:   docPath,
			Occurrence: rev.Commit,
			Title:      pathpkg.Base(docPath),
			Context:    formatDocumentTriggerContext(docPath, rev),
		})
	}
	if hasQuiet && s.onQuiet != nil {
		s.onQuiet()
	}
	return hits, firstErr
}

func formatDocumentTriggerContext(docPath string, rev tree.DocRevision) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "知识库文档已更新：%s\n", docPath)
	fmt.Fprintf(&sb, "有效修订：%s", rev.Commit)
	if !rev.CommittedAt.IsZero() {
		fmt.Fprintf(&sb, "（%s）", rev.CommittedAt.Local().Format("2006-01-02 15:04:05"))
	}
	sb.WriteString("\n")
	if rev.Author != "" {
		fmt.Fprintf(&sb, "改动来源：%s\n", rev.Author)
	}
	if summary := strings.TrimSpace(rev.Summary); summary != "" {
		fmt.Fprintf(&sb, "改动摘要：%s\n", summary)
	}
	if diff := strings.TrimSpace(rev.Diff); diff != "" {
		sb.WriteString("\n本次正文变更（Diff）：\n```diff\n")
		sb.WriteString(truncateRunes(diff, docTriggerMaxDiffRunes))
		sb.WriteString("\n```\n")
	}
	return sb.String()
}

// docTriggerScheduler 负责文档变化 CC 的对账、检查与命中受理，挂载在 Engine 的统一心跳调度内核上。
type docTriggerScheduler struct {
	engine      *Engine
	versions    *tree.Versions
	heartbeat   *heartbeat.Scheduler
	refresh     chan struct{}
	interval    time.Duration
	quiet       time.Duration
	timeout     time.Duration
	stopTimeout time.Duration

	mu        sync.Mutex
	stopped   bool
	wakeTimer *time.Timer
	known     []activeDocTrigger
	hits      map[string]hitState
}

type activeDocTrigger struct {
	rule        CCRule
	fingerprint string
	problem     string
}

func newDocTriggerScheduler(e *Engine, versions *tree.Versions) *docTriggerScheduler {
	return &docTriggerScheduler{
		engine:      e,
		versions:    versions,
		heartbeat:   e.heartbeat.Load(),
		refresh:     make(chan struct{}, 1),
		interval:    docTriggerDefaultInterval,
		quiet:       docTriggerDefaultQuiet,
		timeout:     docTriggerDefaultTimeout,
		stopTimeout: triggerStopTimeout,
		hits:        map[string]hitState{},
	}
}

func (d *docTriggerScheduler) Run(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	reconciling := make(chan struct{})
	go func() { defer close(reconciling); d.reconcileLoop(ctx) }()
	<-ctx.Done()
	d.withdraw()
	timer := time.NewTimer(d.stopTimeout)
	defer timer.Stop()
	select {
	case <-reconciling:
	case <-timer.C:
		slog.Warn("document trigger scheduler stopped while a reconcile has not returned")
	}
}

func (d *docTriggerScheduler) withdraw() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopped = true
	if d.wakeTimer != nil {
		d.wakeTimer.Stop()
		d.wakeTimer = nil
	}
	d.known = nil
	if d.heartbeat != nil {
		d.heartbeat.Sync(docTriggerHeartbeatOwner, nil)
	}
}

func (d *docTriggerScheduler) reconcileLoop(ctx context.Context) {
	ticker := time.NewTicker(triggerReconcileInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := d.reconcile(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("reconcile document trigger checks failed; keeping the previous ones", "error", err)
		}
		select {
		case <-ctx.Done():
		case <-d.refresh:
		case <-ticker.C:
		}
	}
}

// Refresh 通知重新核对文档 CC 条目；CC 或资料绑定变化后调用。
func (d *docTriggerScheduler) Refresh() {
	select {
	case d.refresh <- struct{}{}:
	default:
	}
}

// Wake 在应用内保存、恢复或修改建议入库后调用，静默期满后提前触发一次检查。
func (d *docTriggerScheduler) Wake() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopped || d.heartbeat == nil {
		return
	}
	if d.quiet <= 0 {
		d.heartbeat.Wake(docTriggerHeartbeatOwner, docTriggerEntryKey)
		return
	}
	// 连续保存重置防抖定时器，静默窗口结束后立即唤醒检查一次。
	delay := d.quiet + 150*time.Millisecond
	if d.wakeTimer != nil {
		d.wakeTimer.Stop()
	}
	d.wakeTimer = time.AfterFunc(delay, func() {
		d.mu.Lock()
		stopped, h := d.stopped, d.heartbeat
		d.mu.Unlock()
		if !stopped && h != nil {
			h.Wake(docTriggerHeartbeatOwner, docTriggerEntryKey)
		}
	})
}

// Status 返回每条启用的文档 CC 的检查状态。
func (d *docTriggerScheduler) Status() []TriggerStatus {
	var entry heartbeat.Status
	if d.heartbeat != nil {
		entry = d.heartbeat.StatusFor(docTriggerHeartbeatOwner, docTriggerEntryKey)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]TriggerStatus, 0, len(d.known))
	for _, a := range d.known {
		if a.problem != "" {
			out = append(out, TriggerStatus{CCID: a.rule.ID, LastError: a.problem})
			continue
		}
		hits := d.hits[a.rule.ID]
		out = append(out, TriggerStatus{
			CCID: a.rule.ID, CheckingFrom: entry.StartedAt, LastSuccess: entry.LastSuccess, NextCheck: entry.NextDue,
			LastError: entry.LastError, BackingOff: entry.BackingOff,
			PendingHits: hits.pending, FailedHits: hits.failed, LastHitError: hits.lastError,
		})
	}
	return out
}

func (d *docTriggerScheduler) reconcile(ctx context.Context) error {
	active, err := d.resolve(ctx)
	if err != nil {
		return err
	}
	var entries []heartbeat.Entry
	var rev strings.Builder
	runnable := 0
	for _, a := range active {
		if a.problem != "" {
			continue
		}
		runnable++
		fmt.Fprintf(&rev, "%s %s\n", a.rule.ID, a.fingerprint)
	}
	if runnable > 0 {
		entries = []heartbeat.Entry{{
			Key: docTriggerEntryKey, Rev: rev.String(),
			Schedule: heartbeat.Every(d.interval), RunAtStart: true,
			MaxBackoff: maxTriggerBackoff,
			Run:        func(ctx context.Context, _ time.Time) error { return d.check(ctx) },
		}}
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	d.known = active
	alive := map[string]bool{}
	for _, a := range active {
		alive[a.rule.ID] = true
	}
	maps.DeleteFunc(d.hits, func(ccID string, _ hitState) bool { return !alive[ccID] })
	if d.heartbeat != nil {
		d.heartbeat.Sync(docTriggerHeartbeatOwner, entries)
	}
	return nil
}

func (d *docTriggerScheduler) resolve(ctx context.Context) ([]activeDocTrigger, error) {
	rules, err := d.engine.store.ListCC(CCFilter{SourceKind: CCSourceDoc})
	if err != nil {
		return nil, fmt.Errorf("load document ccs: %w", err)
	}
	ws := d.engine.ccWorkspace()
	scopes := map[string]tree.DocScope{}
	var out []activeDocTrigger
	for _, rule := range rules {
		if rule.State != CCStateActive {
			continue
		}
		problem := ""
		switch {
		case d.versions == nil:
			problem = "版本功能暂不可用"
		case ws == nil:
			problem = "工作区不可用"
		default:
			scope, ok := scopes[rule.StandID]
			if !ok {
				var scopeErr error
				scope, scopeErr = standKnowledgeScope(ws, d.versions, rule.StandID)
				if errors.Is(scopeErr, tree.ErrNotFound) {
					problem = "对应的 Stand 已不存在"
				} else if scopeErr != nil {
					return nil, fmt.Errorf("load stand knowledge scope %s: %w", rule.StandID, scopeErr)
				} else {
					scopes[rule.StandID] = scope
				}
			}
			if problem == "" && !scope.Has(rule.Source.Ref) {
				problem = "文档已不在该 Stand 的资料范围内"
			}
		}
		out = append(out, activeDocTrigger{rule: rule, fingerprint: triggerFingerprint(rule), problem: problem})
	}
	return out, ctx.Err()
}

func (d *docTriggerScheduler) check(ctx context.Context) error {
	active, err := d.resolve(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		slog.Warn("load document ccs for trigger check failed", "error", err)
		return errTriggerStateUnavailable
	}
	var watches []TriggerWatch
	for _, a := range active {
		if a.problem != "" {
			continue
		}
		params := map[string]any{"path": a.rule.Source.Ref}
		if a.rule.When.PluginParams != nil {
			if base, ok := a.rule.When.PluginParams["baseline_commit"].(string); ok && base != "" {
				params["baseline_commit"] = base
			}
		}
		watches = append(watches, TriggerWatch{
			CCID: a.rule.ID, CreatedAt: time.UnixMilli(a.rule.CreatedAt),
			PluginID: "", TriggerID: docTriggerID, Params: params,
		})
	}
	if len(watches) == 0 {
		return nil
	}
	src := &documentTriggerSource{
		versions:  d.versions,
		quiet:     d.quiet,
		onQuiet:   d.Wake,
		revisions: make(map[string]tree.DocRevision, len(watches)),
	}
	checkCtx, cancel := context.WithTimeout(ctx, d.timeout)
	hits, checkErr := src.Check(checkCtx, time.Now(), watches)
	if checkErr == nil {
		checkErr = checkCtx.Err()
	}
	cancel()
	if err := ctx.Err(); err != nil {
		return err
	}

	byCC := map[string][]TriggerHit{}
	for _, h := range hits {
		byCC[h.CCID] = append(byCC[h.CCID], h)
	}
	for _, a := range active {
		if a.problem != "" {
			continue
		}
		d.acceptHits(ctx, a, byCC[a.rule.ID], src.revisions, checkErr == nil)
		delete(byCC, a.rule.ID)
	}
	if checkErr != nil {
		message := publicTriggerError(checkErr)
		slog.Warn("document trigger check failed", "error", message)
		return errors.New(message)
	}
	return nil
}

func (d *docTriggerScheduler) acceptHits(ctx context.Context, a activeDocTrigger, hits []TriggerHit, revisions map[string]tree.DocRevision, complete bool) {
	if !complete && len(hits) == 0 {
		return
	}
	ccID := a.rule.ID
	d.mu.Lock()
	prev := d.hits[ccID]
	d.mu.Unlock()
	now := time.Now()
	next := hitState{updatedAt: a.rule.UpdatedAt, attempts: map[string]hitAttempt{}}
	if prev.updatedAt == a.rule.UpdatedAt {
		maps.Copy(next.attempts, prev.attempts)
	}
	seen := map[string]bool{}
	accepted, hitError := 0, ""
	for _, h := range hits {
		h.EntityID, h.Occurrence = strings.TrimSpace(h.EntityID), strings.TrimSpace(h.Occurrence)
		if h.EntityID == "" || h.Occurrence == "" {
			continue
		}
		key := triggerDedupKey(ccID, docTriggerSourceRef, h.EntityID, h.Occurrence)
		if seen[key] {
			continue
		}
		seen[key] = true
		attempt, tried := next.attempts[key]
		if tried {
			attempt.seen, attempt.reported = now, true
			next.attempts[key] = attempt
		}
		if attempt.count >= maxHitAttempts {
			continue
		}
		fired, err := d.engine.store.HasPluginTriggerFired(key)
		if err != nil {
			slog.Warn("read document trigger runs failed", "cc_id", ccID, "error", err)
			hitError = "读取触发记录失败"
			continue
		}
		if fired {
			delete(next.attempts, key)
			continue
		}
		if accepted >= maxHitsPerCheck {
			next.pending++
			continue
		}
		accepted++
		result, err := d.acceptHit(ctx, a, h, key, revisions)
		switch result {
		case hitStale:
			return
		case hitDelivered:
			delete(next.attempts, key)
		case hitNotStored:
			hitError = "写入事件收件箱失败"
		case hitFailed:
			hitError = truncateRunes(err.Error(), maxHitErrorRunes)
			attempt = hitAttempt{count: attempt.count + 1, lastError: hitError, failedAt: time.Now(), seen: now, reported: true}
			next.attempts[key] = attempt
		case hitWaiting:
		}
		if err != nil {
			slog.Warn("accept document trigger hit failed", "cc_id", ccID, "path", h.EntityID, "attempt", attempt.count, "error", err)
		}
	}
	next.settle(prev, now, complete, seen, hitError)
	d.mu.Lock()
	d.hits[ccID] = next
	d.mu.Unlock()
}

func (d *docTriggerScheduler) acceptHit(ctx context.Context, a activeDocTrigger, h TriggerHit, key string, revisions map[string]tree.DocRevision) (hitResult, error) {
	rule := a.rule
	// 再次授权：确认目标文档仍在 Stand 的资料范围内（不调用插件授权）。
	scope, err := standKnowledgeScope(d.engine.ccWorkspace(), d.versions, rule.StandID)
	if errors.Is(err, tree.ErrNotFound) {
		return hitStale, nil
	} else if err != nil {
		return hitNotStored, fmt.Errorf("authorize document trigger: %w", err)
	}
	if !scope.Has(rule.Source.Ref) {
		return hitStale, nil
	}

	var author, summary string
	if rev, ok := revisions[rule.Source.Ref+"\x00"+h.Occurrence]; ok {
		author, summary = string(rev.Author), rev.Summary
	} else if ver, _, _, err := d.versions.Show(rule.Source.Ref, h.Occurrence); err == nil {
		author, summary = string(ver.Author), ver.Summary
	}

	scopeID := standChatScopeID(rule.StandID)
	payload, err := encodeEventPayload(proactiveEventPayload{
		SubscriptionID: scopeID,
		Source:         eventSourceDocument,
		Content:        firstNonEmpty(strings.TrimSpace(h.Context), strings.TrimSpace(h.Title), h.EntityID),
		DocumentTrigger: &DocumentTriggerSource{
			StandID:   rule.StandID,
			CCID:      rule.ID,
			Path:      rule.Source.Ref,
			CommitSHA: h.Occurrence,
			Author:    author,
			Summary:   summary,
		},
	})
	if err != nil {
		return hitNotStored, err
	}
	status, outcome, err := d.deliver(ctx, activeTrigger{rule: rule, fingerprint: a.fingerprint}, eventinbox.Event{
		Source: eventSourceDocument, Kind: eventKindProactive, SourceKey: key, Scope: scopeID, Actor: eventSourceDocument, Payload: payload,
	})
	switch {
	case errors.Is(err, errHitStale):
		return hitStale, nil
	case err != nil && status == "":
		return hitNotStored, err
	case status == eventinbox.StatusPending:
		return hitWaiting, err
	case err != nil:
		return hitFailed, err
	case status != eventinbox.StatusDone:
		return hitWaiting, nil
	case strings.HasPrefix(outcome, eventDroppedPrefix):
		return hitFailed, fmt.Errorf("没有开始处理：%s", strings.TrimSpace(strings.TrimPrefix(outcome, eventDroppedPrefix)))
	}
	if _, err := d.engine.store.MarkPluginTriggerFired(key, rule.ID, docTriggerHeartbeatOwner, docTriggerID, h.EntityID, h.Occurrence, time.Now()); err != nil {
		return hitWaiting, fmt.Errorf("record document trigger run: %w", err)
	}
	return hitDelivered, nil
}

func (d *docTriggerScheduler) deliver(ctx context.Context, a activeTrigger, ev eventinbox.Event) (eventinbox.Status, string, error) {
	store, dispatcher := d.engine.store, d.engine.eventDispatcher()
	inbox := dispatcher.Inbox()
	if inbox == nil {
		return "", "", errors.New("event inbox is unavailable")
	}
	stored, created, err := store.putTriggerEvent(ctx, inbox, a, ev, false)
	if err != nil {
		return "", "", err
	}
	dispatchCtx := context.WithoutCancel(ctx)
	if created {
		outcome, err := dispatcher.DispatchStored(dispatchCtx, stored.ID)
		return triggerDelivery(outcome, err)
	}
	if triggerEventSettled(stored) {
		return stored.Status, stored.Outcome, nil
	}
	var updateErr error
	opened := ""
	outcome, err := dispatcher.DispatchUpdated(dispatchCtx, stored.ID, func() error {
		if item := d.engine.roundForEvent(stored); item != nil {
			opened = item.ID
			return nil
		}
		_, _, updateErr = store.putTriggerEvent(ctx, inbox, a, ev, true)
		return updateErr
	})
	switch {
	case updateErr != nil:
		return "", "", updateErr
	case err == nil && opened != "":
		return eventinbox.StatusDone, opened, nil
	}
	return triggerDelivery(outcome, err)
}

// ───────────────────────────── daemon 接入 ─────────────────────────────

// startDocumentTriggers 开始按时检查文档变化 CC，返回的函数等它退出。
// 要在 startHeartbeat 之后、持有 daemonMu 时调用。
func (s *Server) startDocumentTriggers(ctx context.Context) (wait func()) {
	d := newDocTriggerScheduler(s.engine, s.versions)
	s.docTriggers.Store(d)
	done := make(chan struct{})
	go func() { defer close(done); d.Run(ctx) }()
	return func() {
		<-done
		s.docTriggers.CompareAndSwap(d, nil)
	}
}

func (s *Server) refreshDocumentTriggers() {
	if d := s.docTriggers.Load(); d != nil {
		d.Refresh()
	}
}

func (s *Server) wakeDocumentTriggers() {
	if d := s.docTriggers.Load(); d != nil {
		d.Wake()
	}
}
