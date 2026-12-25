package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/bridge/eventinbox"
	"github.com/alibaba/cc-stand/bridge/heartbeat"
)

// 插件 CC 和调度内核（bridge/heartbeat）之间的衔接，设计见 docs/plugin-heartbeat-design.md：
//
//	有效的插件 CC ──对账──▶ 调度条目 ──到期──▶ 来源 Check ──命中──▶ 复核 ──▶ 事件收件箱 ──▶ 记「已触发」
//
// 条目和检查状态只在内存里，重启后按当前的 CC 和授权重新生成。复核 CC 和写入事件在同一个事务里，
// 检查期间改过的 CC 不会受理旧结果。命中先入箱、后记「已触发」：中间退出由收件箱的唯一键兜底。

const (
	// triggerReconcileInterval：没有收到变更通知时，多久重新核对一次条目。
	triggerReconcileInterval = time.Minute
	// maxTriggerBackoff：连续失败后最多间隔几个周期。
	maxTriggerBackoff = 8
	// maxConcurrentScripts：同时执行的脚本检查数。
	maxConcurrentScripts = 4
	// maxHitsPerCheck：每条 CC 每次检查最多受理几条命中，超出的留到下次。
	maxHitsPerCheck = 10
	// maxHitAttempts：同一条命中连同首次最多交付几次。
	maxHitAttempts = 3
	// maxHitErrorRunes 限制状态里交付错误的长度。
	maxHitErrorRunes = 200
	// triggerStopTimeout：停止时最多等对账多久；插件授权或状态库卡住时不能拖住退出。
	triggerStopTimeout = 5 * time.Second

	triggerHeartbeatOwner = "plugin"

	// eventDroppedPrefix：处理方没有开轮次就结束事件时，结果以它开头（见 events.go 的处理方）。
	eventDroppedPrefix = "dropped:"
)

// errHitStale：检查之后 CC 变了，或者已经停止，命中不再受理。
var errHitStale = errors.New("trigger hit is stale")

// errTriggerStateUnavailable：读不到 CC 或插件状态，不能当成「没有」或「没授权」。
var errTriggerStateUnavailable = errors.New("读取 CC 或插件状态失败")

// triggerScheduler 让插件来源的 CC 按时检查，并受理命中。用 newTriggerScheduler 创建，
// 一个只能 Run 一次；daemon 重启时新建。
type triggerScheduler struct {
	engine    *Engine
	plugins   *PluginManager
	bind      BindTrigger
	heartbeat *heartbeat.Scheduler
	refresh   chan struct{}
	// stopTimeout 是 triggerStopTimeout，测试里会改短。
	stopTimeout time.Duration

	mu sync.Mutex
	// known 是最近一次对账看到的有效 CC，Status 按它列。
	known []activeTrigger
	hits  map[string]hitState
}

// activeTrigger 是一条有效的插件 CC 和它的检查方式。
type activeTrigger struct {
	rule                CCRule
	pluginID, triggerID string
	// fingerprint 在检查前算好：来源拿到的参数和 rule 共用底层数据，改了也不影响比较。
	fingerprint string
	binding     TriggerBinding
	// problem 不为空时不检查，原因显示在状态里。
	problem string
}

// key 是它所在的调度条目。
func (a activeTrigger) key() string {
	if a.binding.PerCC {
		return a.pluginID + "/" + a.rule.ID
	}
	return a.pluginID
}

// hitState 是一条 CC 的命中受理情况。
type hitState struct {
	// updatedAt 是记这些数时 CC 的版本；CC 改过就重新计数。
	updatedAt int64
	// attempts 是还没交付成功的命中，按去重键。来源暂时不报告也留着，免得忽有忽无时重新计数。
	attempts        map[string]hitAttempt
	pending, failed int
	lastError       string
}

type hitAttempt struct {
	count     int
	lastError string
	failedAt  time.Time
	seen      time.Time // 来源最近一次报告它的时间
	// reported：最近一次完整的检查，或之后的部分检查里有它。没有就不显示，但次数留着。
	reported bool
}

// checkScope 限定要读哪些 CC；空字段不限。
type checkScope struct{ pluginID, ccID string }

// newTriggerScheduler 使用 Engine 当前的调度内核，要在 startHeartbeat 之后调用。
func newTriggerScheduler(e *Engine, pm *PluginManager, bind BindTrigger) *triggerScheduler {
	return &triggerScheduler{
		engine: e, plugins: pm, bind: bind,
		heartbeat: e.heartbeat.Load(),
		refresh:   make(chan struct{}, 1), stopTimeout: triggerStopTimeout,
		hits: map[string]hitState{},
	}
}

// Run 登记并维护插件的条目，阻塞到 ctx 结束；计时和等待在途的检查由 Engine 的内核负责。
// 停止时马上撤销自己的条目，再最多等对账 stopTimeout；之后才返回的检查和对账不再生效。
func (t *triggerScheduler) Run(ctx context.Context) {
	if ctx.Err() != nil {
		return // 启动时已经停止：取到的可能是下一次运行的内核，不能撤销那里的条目
	}
	reconciling := make(chan struct{})
	go func() { defer close(reconciling); t.reconcileLoop(ctx) }()
	<-ctx.Done()
	t.withdraw() // 先撤销再等对账：内核可能还在为别的来源运行，等的时候不能继续检查
	timer := time.NewTimer(t.stopTimeout)
	defer timer.Stop()
	select {
	case <-reconciling:
	case <-timer.C:
		slog.Warn("trigger scheduler stopped while a reconcile has not returned")
	}
}

// withdraw 撤销自己的全部条目，在 ctx 取消之后调用。
func (t *triggerScheduler) withdraw() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.known = nil
	t.heartbeat.Sync(triggerHeartbeatOwner, nil)
}

func (t *triggerScheduler) reconcileLoop(ctx context.Context) {
	ticker := time.NewTicker(triggerReconcileInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := t.reconcile(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("reconcile trigger checks failed; keeping the previous ones", "error", err)
		}
		select {
		case <-ctx.Done():
		case <-t.refresh:
		case <-ticker.C:
		}
	}
}

// Refresh 通知重新核对条目；CC、插件或授权变化后调用。立即返回，多次调用会合并。
func (t *triggerScheduler) Refresh() {
	select {
	case t.refresh <- struct{}{}:
	default:
	}
}

// Status 返回每条有效的插件 CC 的检查状态。
func (t *triggerScheduler) Status() []TriggerStatus {
	entries := map[string]heartbeat.Status{}
	for _, st := range t.heartbeat.Status() {
		if st.Owner == triggerHeartbeatOwner {
			entries[st.Key] = st
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]TriggerStatus, 0, len(t.known))
	for _, a := range t.known {
		if a.problem != "" {
			out = append(out, TriggerStatus{CCID: a.rule.ID, LastError: a.problem})
			continue
		}
		st, hits := entries[a.key()], t.hits[a.rule.ID]
		out = append(out, TriggerStatus{
			CCID: a.rule.ID, CheckingFrom: st.StartedAt, LastSuccess: st.LastSuccess, NextCheck: st.NextDue,
			LastError: st.LastError, BackingOff: st.BackingOff,
			PendingHits: hits.pending, FailedHits: hits.failed, LastHitError: hits.lastError,
		})
	}
	return out
}

// ───────────────────────────── 对账 ─────────────────────────────

// reconcile 按当前有效的插件 CC 重新提交全部条目。读取失败时返回错误，保留上次的条目。
// 已经停止时什么也不改：停止不等卡住的对账，它之后才返回。
func (t *triggerScheduler) reconcile(ctx context.Context) error {
	active, err := t.resolve(ctx, checkScope{})
	if err != nil {
		return err
	}
	var keys []string
	groups := map[string][]activeTrigger{}
	for _, a := range active {
		if a.problem != "" {
			continue
		}
		key := a.key()
		if groups[key] == nil {
			keys = append(keys, key)
		}
		groups[key] = append(groups[key], a)
	}
	entries := make([]heartbeat.Entry, 0, len(keys))
	for _, key := range keys {
		first := groups[key][0]
		scope := checkScope{pluginID: first.pluginID}
		if first.binding.PerCC {
			scope.ccID = first.rule.ID
		}
		var rev strings.Builder
		for _, a := range groups[key] {
			fmt.Fprintf(&rev, "%s %s\n", a.rule.ID, a.fingerprint)
		}
		entries = append(entries, heartbeat.Entry{
			Key: key, Rev: rev.String(), Schedule: heartbeat.Every(first.binding.Interval), RunAtStart: true,
			MaxBackoff: maxTriggerBackoff, Group: first.binding.Group,
			Run: func(ctx context.Context, _ time.Time) error { return t.check(ctx, key, scope) },
		})
	}

	// 登记和停止时的撤销用同一把锁：撤销之前 ctx 已经取消，所以撤销之后不会再登记。
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	t.known = active
	alive := map[string]bool{}
	for _, a := range active {
		alive[a.rule.ID] = true
	}
	maps.DeleteFunc(t.hits, func(ccID string, _ hitState) bool { return !alive[ccID] })
	t.heartbeat.Sync(triggerHeartbeatOwner, entries)
	return nil
}

// resolve 读取范围内启用、已授权的插件 CC 和它们的检查方式。
// 停用、待重审、没授权的不在结果里；状态读不到，或者 ctx 已经取消时返回错误。
func (t *triggerScheduler) resolve(ctx context.Context, scope checkScope) ([]activeTrigger, error) {
	rules, err := t.pluginCCs(scope.ccID)
	if err != nil {
		return nil, fmt.Errorf("load plugin ccs: %w", err)
	}
	type bound struct {
		binding TriggerBinding
		problem string
	}
	bindings := map[string]bound{} // 同一个触发器只问一次
	shared := map[string]TriggerBinding{}
	conflicts := map[string]bool{}
	var out []activeTrigger
	for _, rule := range rules {
		pluginID, triggerID, ok := strings.Cut(rule.Source.Ref, ":")
		if !ok || rule.State != CCStateActive || (scope.pluginID != "" && pluginID != scope.pluginID) {
			continue
		}
		manifest, _, trigger, err := t.plugins.AuthorizeTrigger(pluginID, triggerID, rule.StandID)
		if triggerDenied(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("authorize trigger %s: %w", rule.Source.Ref, err)
		}
		b, asked := bindings[rule.Source.Ref]
		if !asked {
			if b.binding, ok = t.bind(manifest, trigger); !ok {
				b.problem = "这个触发器没有可用的检查方式"
			} else {
				b.problem = b.binding.problem()
			}
			if b.problem == "" && !b.binding.PerCC {
				if first, seen := shared[pluginID]; !seen {
					shared[pluginID] = b.binding
				} else if !first.sameAs(b.binding) {
					conflicts[pluginID] = true
				}
			}
			bindings[rule.Source.Ref] = b
		}
		out = append(out, activeTrigger{rule: rule, pluginID: pluginID, triggerID: triggerID, fingerprint: triggerFingerprint(rule), binding: b.binding, problem: b.problem})
	}
	for i := range out {
		if a := &out[i]; a.problem == "" && !a.binding.PerCC && conflicts[a.pluginID] {
			a.problem = "同一插件合并检查的触发器，检查方式不一致"
		}
	}
	return out, ctx.Err()
}

// pluginCCs 列出插件来源的 CC；ccID 不为空时只读那一条，单独检查的脚本不用每次都读全部。
func (t *triggerScheduler) pluginCCs(ccID string) ([]CCRule, error) {
	if ccID == "" {
		return t.engine.store.ListCC(CCFilter{SourceKind: CCSourcePlugin})
	}
	rule, found, err := t.engine.store.GetCC(ccID)
	if err != nil || !found || rule.Source.Kind != CCSourcePlugin {
		return nil, err
	}
	return []CCRule{rule}, nil
}

// triggerDenied：明确不能触发（停用、没授权、触发器不存在），而不是状态读不到。
func triggerDenied(err error) bool {
	return errors.Is(err, ErrPluginDisabled) || errors.Is(err, ErrPluginStandDenied) || errors.Is(err, ErrPluginPermissionDenied) ||
		errors.Is(err, ErrPluginNotFound) || errors.Is(err, ErrPluginInvalid)
}

// triggerFingerprint 是决定「检查什么、命中后交给谁」的那几项。检查前后不同，旧结果就不能用；
// 交办说明、边界这些开轮次时才读，改了不影响已经检查出来的结果。
func triggerFingerprint(rule CCRule) string {
	data, err := json.Marshal([]any{rule.Source, rule.When, rule.StandID})
	if err != nil {
		return fmt.Sprintf("%+v", rule)
	}
	return string(data)
}

// ───────────────────────────── 检查 ─────────────────────────────

// check 执行一个条目的一次检查并受理命中。ctx 在条目被撤销或调度停止时取消；检查的时限在这里加，
// 超时之后才撤销也看得出来。返回的错误只含可以给用户看的说明。
func (t *triggerScheduler) check(ctx context.Context, key string, scope checkScope) error {
	active, err := t.resolve(ctx, scope)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		slog.Warn("load ccs for trigger check failed", "check", key, "error", err)
		return errTriggerStateUnavailable
	}
	active = slices.DeleteFunc(active, func(a activeTrigger) bool { return a.problem != "" || a.key() != key })
	if len(active) == 0 {
		return nil
	}
	watches := make([]TriggerWatch, 0, len(active))
	for _, a := range active {
		watches = append(watches, TriggerWatch{
			CCID: a.rule.ID, CreatedAt: time.UnixMilli(a.rule.CreatedAt),
			PluginID: a.pluginID, TriggerID: a.triggerID, Params: a.rule.When.PluginParams,
		})
	}
	binding := active[0].binding
	checkCtx, cancel := context.WithTimeout(ctx, binding.Timeout)
	hits, checkErr := binding.Source.Check(checkCtx, time.Now(), watches)
	if checkErr == nil {
		// 超过时限才返回的仍算超时，即使来源没有报错；已经返回的命中照常受理。
		checkErr = checkCtx.Err()
	}
	cancel()
	if err := ctx.Err(); err != nil {
		return err // 已经停止或条目被撤销：结果作废
	}

	byCC := map[string][]TriggerHit{}
	for _, h := range hits {
		byCC[h.CCID] = append(byCC[h.CCID], h)
	}
	for _, a := range active {
		t.acceptHits(ctx, a, byCC[a.rule.ID], checkErr == nil)
		delete(byCC, a.rule.ID)
	}
	for ccID, unknown := range byCC {
		slog.Warn("trigger source returned hits for a cc it was not asked about", "check", key, "cc_id", ccID, "hits", len(unknown))
	}
	if checkErr != nil {
		message := publicTriggerError(checkErr)
		slog.Warn("trigger check failed", "check", key, "error", message)
		return errors.New(message)
	}
	return nil
}

// ───────────────────────────── 受理命中 ─────────────────────────────

// acceptHits 逐条受理一条 CC 的命中。complete 为假表示检查只完成了一部分，没出现的命中不代表已经消失。
func (t *triggerScheduler) acceptHits(ctx context.Context, a activeTrigger, hits []TriggerHit, complete bool) {
	if !complete && len(hits) == 0 {
		return
	}
	ccID := a.rule.ID
	t.mu.Lock()
	prev := t.hits[ccID]
	t.mu.Unlock()
	now := time.Now()
	next := hitState{updatedAt: a.rule.UpdatedAt, attempts: map[string]hitAttempt{}}
	if prev.updatedAt == a.rule.UpdatedAt {
		maps.Copy(next.attempts, prev.attempts)
	}
	seen := map[string]bool{}
	accepted, hitError := 0, ""
	for _, h := range hits {
		h.EntityID, h.Occurrence = strings.TrimSpace(h.EntityID), strings.TrimSpace(h.Occurrence)
		if h.EntityID == "" {
			slog.Warn("trigger hit has no entity id; dropped", "cc_id", ccID, "source", a.rule.Source.Ref)
			continue
		}
		key := triggerDedupKey(ccID, a.rule.Source.Ref, h.EntityID, h.Occurrence)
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
		fired, err := t.engine.store.HasPluginTriggerFired(key)
		if err != nil {
			slog.Warn("read plugin trigger runs failed", "cc_id", ccID, "error", err)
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
		result, err := t.acceptHit(ctx, a, h, key)
		switch result {
		case hitStale:
			// CC 在检查期间变了，或者调度已经停止：这批结果作废，由下次检查按新的配置来。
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
			slog.Warn("accept trigger hit failed", "cc_id", ccID, "source", a.rule.Source.Ref, "attempt", attempt.count, "error", err)
		}
	}
	next.settle(prev, now, complete, seen, hitError)
	t.mu.Lock()
	t.hits[ccID] = next
	t.mu.Unlock()
}

// settle 在受理完一次检查的命中后，算出要给用户看的数字和原因。
func (h *hitState) settle(prev hitState, now time.Time, complete bool, seen map[string]bool, hitError string) {
	var latest hitAttempt
	for key, attempt := range h.attempts {
		if now.Sub(attempt.seen) > eventRetention {
			delete(h.attempts, key) // 事件行也只留这么久
			continue
		}
		if complete && !seen[key] {
			attempt.reported = false
			h.attempts[key] = attempt
		}
		if !attempt.reported {
			continue
		}
		if attempt.count >= maxHitAttempts {
			h.failed++
		}
		if attempt.failedAt.After(latest.failedAt) {
			latest = attempt
		}
	}
	if !complete && prev.updatedAt == h.updatedAt {
		// 只检查了一部分：没看到的不代表没有了。
		h.pending = max(h.pending, prev.pending)
		h.lastError = prev.lastError
	}
	if reason := firstNonEmpty(hitError, latest.lastError); reason != "" {
		h.lastError = reason
	}
}

type hitResult int

const (
	hitDelivered hitResult = iota // 已经交给处理方，并记了「已触发」
	hitWaiting                    // 事件还没有结果，或者遇到暂时性故障，下次检查再看，不计次数
	hitStale                      // CC 变了、撤了授权或已经停止，不受理
	hitNotStored                  // 没能入箱，下次检查重试，不计次数
	hitFailed                     // 入箱了，处理方报错
)

// acceptHit 复核授权和 CC 后把一条命中写入事件收件箱并交付，按事件的状态决定记不记「已触发」。
func (t *triggerScheduler) acceptHit(ctx context.Context, a activeTrigger, h TriggerHit, key string) (hitResult, error) {
	rule := a.rule
	// 授权要读插件目录和状态库，不能放进下面的事务；CC 在写入事件的事务里复核。
	if _, _, _, err := t.plugins.AuthorizeTrigger(a.pluginID, a.triggerID, rule.StandID); triggerDenied(err) {
		return hitStale, nil
	} else if err != nil {
		return hitNotStored, fmt.Errorf("authorize trigger: %w", err)
	}

	scope := standChatScopeID(rule.StandID)
	payload, err := encodeEventPayload(proactiveEventPayload{
		SubscriptionID: scope, Source: "plugin",
		// 正文只有外部内容；本人的要求在 CC 的 Prompt 里，不和它拼在一起。
		Content: firstNonEmpty(strings.TrimSpace(h.Context), strings.TrimSpace(h.Title), h.EntityID),
		PluginTrigger: &PluginTriggerSource{
			StandID: rule.StandID, CCID: rule.ID, PluginID: a.pluginID, TriggerID: a.triggerID,
			EntityID: h.EntityID, EntityTitle: strings.TrimSpace(h.Title), OccurrenceTime: h.Occurrence,
		},
	})
	if err != nil {
		return hitNotStored, err
	}
	status, outcome, err := t.deliver(ctx, a, eventinbox.Event{
		Source: eventSourcePlugin, Kind: eventKindProactive, SourceKey: key, Scope: scope, Actor: "plugin", Payload: payload,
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
		// 交付的那一刻插件或 CC 不可用，没有开轮次：不能记「已触发」，否则恢复之后也不会再处理。
		return hitFailed, fmt.Errorf("没有开始处理：%s", strings.TrimSpace(strings.TrimPrefix(outcome, eventDroppedPrefix)))
	}
	if _, err := t.engine.store.MarkPluginTriggerFired(key, rule.ID, a.pluginID, a.triggerID, h.EntityID, h.Occurrence, time.Now()); err != nil {
		// 没记上时，下次检查会看到事件已经是 done，再补记。
		return hitWaiting, fmt.Errorf("record plugin trigger run: %w", err)
	}
	return hitDelivered, nil
}

// deliver 把命中写入事件收件箱并交给处理方，返回事件的状态和结果。
// 出错时状态为空表示没能写入；没有错误而状态为空，表示别处（启动重放）正在交付它。
func (t *triggerScheduler) deliver(ctx context.Context, a activeTrigger, ev eventinbox.Event) (eventinbox.Status, string, error) {
	store, dispatcher := t.engine.store, t.engine.eventDispatcher()
	inbox := dispatcher.Inbox()
	if inbox == nil {
		return "", "", errors.New("event inbox is unavailable")
	}
	stored, created, err := store.putTriggerEvent(ctx, inbox, a, ev, false)
	if err != nil {
		return "", "", err
	}
	// 已经入箱的事件要交付完：停止调度不应该让处理方半途取消。
	dispatchCtx := context.WithoutCancel(ctx)
	if created {
		outcome, err := dispatcher.DispatchStored(dispatchCtx, stored.ID)
		return triggerDelivery(outcome, err)
	}
	if triggerEventSettled(stored) {
		return stored.Status, stored.Outcome, nil
	}

	// 这次命中以前写过事件，但没交付成功。先占住那一行再换成现在的内容，不和启动重放交错。
	var updateErr error
	opened := ""
	outcome, err := dispatcher.DispatchUpdated(dispatchCtx, stored.ID, func() error {
		if item := t.engine.roundForEvent(stored); item != nil {
			opened = item.ID // 轮次已经开出，只是没来得及记结果：保持原来的归属和内容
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

func triggerDelivery(outcome dispatch.Outcome, err error) (eventinbox.Status, string, error) {
	if errors.Is(err, dispatch.ErrDeferred) {
		return eventinbox.StatusPending, "", err // 暂时性故障，事件原样留着
	}
	if err != nil {
		return eventinbox.StatusFailed, "", err
	}
	return outcome.Status, outcome.Ref, nil
}

// triggerEventSettled：事件已经有结果，不用再交付。被处理方丢弃的不算：没有开过轮次。
func triggerEventSettled(ev eventinbox.Event) bool {
	return ev.Status == eventinbox.StatusDone && !strings.HasPrefix(ev.Outcome, eventDroppedPrefix)
}

// triggerDedupKey 标识一次命中。外部标识里可能有分隔符，转义后不同的命中不会撞在一起。
func triggerDedupKey(parts ...string) string {
	escaped := make([]string, len(parts))
	for i, part := range parts {
		escaped[i] = strings.NewReplacer(`\`, `\\`, `|`, `\|`).Replace(part)
	}
	return strings.Join(escaped, "|")
}

// putTriggerEvent 在同一个事务里确认 CC 仍然有效、检查的内容没变，并写入事件。
// CC 停用、删除、改过检查内容，或者 ctx 已经取消时返回 errHitStale，什么也不写。
// 已经有这一行时原样返回（created 为假）；replace 为真则把还没有结果的那一行换成现在的内容，
// 事件 id 不变，调用方要先占住它。
func (s *Store) putTriggerEvent(ctx context.Context, inbox *eventinbox.Inbox, a activeTrigger, ev eventinbox.Event, replace bool) (stored eventinbox.Event, created bool, err error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return eventinbox.Event{}, false, err
	}
	defer unlock()
	tx, err := db.beginTx()
	if err != nil {
		return eventinbox.Event{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	current, found, err := getCCTx(tx, a.rule.ID)
	if err != nil {
		return eventinbox.Event{}, false, err
	}
	if !found || current.State != CCStateActive || triggerFingerprint(current) != a.fingerprint {
		return eventinbox.Event{}, false, errHitStale
	}
	// 事务很短，用不会取消的 ctx 执行，是否已经停止在提交前统一看。
	txCtx := context.WithoutCancel(ctx)
	stored, created, err = inbox.PutTx(txCtx, tx, ev, eventinbox.PutOnce)
	if err == nil && replace && !created && !triggerEventSettled(stored) {
		stored, _, err = inbox.PutTx(txCtx, tx, ev, eventinbox.PutAgain)
	}
	if err != nil {
		return eventinbox.Event{}, false, fmt.Errorf("store trigger event: %w", err)
	}
	if ctx.Err() != nil {
		return eventinbox.Event{}, false, errHitStale
	}
	if err := tx.Commit(); err != nil {
		return eventinbox.Event{}, false, fmt.Errorf("store trigger event: %w", err)
	}
	return stored, created, nil
}
