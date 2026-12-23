package bridge

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/alibaba/cc-stand/bridge/eventinbox"
)

func permanentContinuationError(err error) bool {
	switch {
	case errors.Is(err, errContinuationInvalid), errors.Is(err, errContinuationDenied), errors.Is(err, errContinuationChanged),
		errors.Is(err, errContinuationClosed), errors.Is(err, errContinuationDisabled), errors.Is(err, sql.ErrNoRows), errors.Is(err, eventinbox.ErrConflict):
		return true
	}
	switch err.Error() {
	case "mission_access_denied", "participant_endpoint_changed", "request_id_conflict":
		return true
	}
	return false
}

// 仅由 handleStandContinuationEvent 调用。先按稳定请求去重，重放不能重建
// 已经失效的 CC，也不要求原 Agent 会话仍在。
func (e *Engine) openContinuationRound(ctx context.Context, eventID int64, p continuationPayload) (*InboxItem, bool, error) {
	link := p.Continuation
	if existing := e.store.ItemSnapshot(continuationRoundID(link.ID)); existing != nil {
		if existing.SubscriptionMessage == nil || existing.SubscriptionMessage.RequestHash != p.Message.RequestHash || existing.Continuation == nil {
			return nil, false, eventinbox.ErrConflict
		}
		return existing, false, nil
	}
	if _, chat := standChatScopeStand(link.To.Scope); chat {
		e.ccs.chatMu.Lock()
		defer e.ccs.chatMu.Unlock()
	}
	e.pollMu.RLock()
	defer e.pollMu.RUnlock()
	sub, rule, err := e.continuationPolicy(link)
	if err != nil {
		return nil, false, err
	}
	item := newRoundItem(sub, nil, nil)
	item.ID, item.EventID = continuationRoundID(link.ID), eventID
	item.CCID, item.StandID, item.CCStacked = rule.ID, rule.StandID, !rule.Takeover
	item.SendPolicy = rule.EffectiveSendPolicy()
	if rule.Source.Kind == CCSourceChat {
		chat, err := e.currentStandChat(rule.StandID)
		if err != nil {
			return nil, false, err
		}
		item.ChatSession = chat.SessionID
	}
	if link.Hops > maxContinuationHops {
		item.Status = StatusDraft
		item.Error = "接力次数已达上限，已停止自动处理，请本人核对后重新交办"
	}
	item.SubscriptionMessage, item.Continuation = &p.Message, &link
	return e.store.persistSubscriptionMessage(ctx, item, "", 0, "")
}

func (e *Engine) checkContinuationRound(item *InboxItem) error {
	link := item.Continuation
	if link.Hops > maxContinuationHops || link.To.CCID != item.CCID || link.To.StandID != item.StandID || link.To.Scope != item.SubscriptionID {
		return errContinuationDenied
	}
	if link.ReturnID != "" && e.continuationReturned(link.ReturnID) {
		return errContinuationClosed
	}
	_, rule, err := e.continuationPolicy(*link)
	if err != nil {
		return err
	}
	if item.CCStacked == rule.Takeover || (rule.Source.Kind == CCSourceChat) != (item.ChatSession != "") {
		return errContinuationChanged
	}
	return nil
}

// 派生轮承接同一份权限约束，但不能再次登记原内部消息。
func inheritContinuation(next, origin *InboxItem) {
	if origin == nil || origin.Continuation == nil {
		return
	}
	continuation := *origin.Continuation
	if continuation.Kind == continuationDelegate && origin.SubscriptionMessage != nil {
		continuation.OriginalRequest = truncatePromptRunes(origin.SubscriptionMessage.Content, 2000)
	}
	next.Continuation = &continuation
	next.CCID, next.CCStacked, next.StandID = origin.CCID, origin.CCStacked, origin.StandID
	next.ChatSession = origin.ChatSession
	next.SendPolicy = origin.SendPolicy
}

// 领取延迟事件与 PollOnce 分开，避免平台轮询卡住时延误所有等待。只为 daemon
// 启动一个可取消的调度循环，SQLite 持有等待状态，不为每个等待占用 Agent。
func (e *Engine) startContinuationDelivery(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		timer := time.NewTicker(time.Second)
		defer timer.Stop()
		retry := time.NewTicker(5 * time.Second)
		defer retry.Stop()
		e.deliverContinuationWakes(ctx, time.Now())
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-timer.C:
				e.deliverContinuationWakes(ctx, now)
			case now := <-retry.C:
				e.retryPendingContinuations(ctx, now)
			}
		}
	}()
	return func() { cancel(); <-done }
}

func (e *Engine) deliverContinuationWakes(ctx context.Context, now time.Time) {
	if ctx.Err() != nil || !e.runtimeConfigSnapshot().ScheduleEnabled || e.cleanupPending.Load() {
		return
	}
	d := e.eventDispatcher()
	if d.Inbox() == nil {
		return
	}
	ids, err := d.Inbox().ReleaseDue(now, eventReplayWindow, 64)
	if err != nil {
		slog.Warn("stand: cannot claim scheduled events")
		return
	}
	e.deliverContinuationIDs(ctx, ids)
}

func (e *Engine) retryPendingContinuations(ctx context.Context, now time.Time) {
	if ctx.Err() != nil || e.cleanupPending.Load() {
		return
	}
	in := e.eventDispatcher().Inbox()
	if in == nil {
		return
	}
	ids, err := in.PendingIDs(eventSourceStand, now.Add(-eventReplayWindow), now.Add(-5*time.Second), 64)
	if err != nil {
		slog.Warn("stand: cannot load pending continuations")
		return
	}
	e.deliverContinuationIDs(ctx, ids)
}

func (e *Engine) deliverContinuationIDs(ctx context.Context, ids []int64) {
	d := e.eventDispatcher()
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		if _, err := d.DispatchStored(ctx, id); err != nil && !errors.Is(err, errContinuationClosed) {
			slog.Warn("stand: continuation delivery failed", "event_id", id)
		}
	}
	if len(ids) > 0 {
		e.emit("continuation_changed", nil)
	}
}

// 受托方只能管理该次委托的等待，同一 CC 下的其他任务互不干扰。
type continuationControl struct {
	from     continuationAddress
	actor    missionActor
	returnID string
}

func (c continuationControl) permits(link Continuation) bool {
	if c.from.CCID == "" {
		return true // 本人未指定来源
	}
	return c.from == link.From && (c.returnID == "" || c.returnID == link.ReturnID)
}

func (e *Engine) continuationSourceForControl(r ContinuationRequest, capability string, owner bool) (continuationControl, func(), error) {
	if owner && r.FromStand == "" && r.FromCC == "" {
		return continuationControl{}, func() {}, nil
	}
	actor, release, err := e.leaseMissionActor(r.ProxySubscriptionID, capability, owner)
	if err != nil {
		return continuationControl{}, nil, err
	}
	from, item, err := e.continuationOrigin(r, actor, owner, false)
	if err != nil {
		release()
		return continuationControl{}, nil, err
	}
	c := continuationControl{from: from, actor: actor}
	if item.continuationInternalOnly() {
		c.returnID = item.Continuation.ReturnID
	}
	return c, release, nil
}

func (e *Engine) CancelContinuationWake(r ContinuationRequest, capability string, owner bool) error {
	if r.ID == "" {
		return errContinuationInvalid
	}
	if err := func() error {
		control, release, err := e.continuationSourceForControl(r, capability, owner)
		if err != nil {
			return err
		}
		defer release()
		in := e.store.EventInbox()
		ev, ok, err := in.ByKey(eventSourceStand, r.ID)
		if err != nil {
			return err
		}
		if !ok || ev.Kind != continuationWake || ev.Status != eventinbox.StatusScheduled {
			return errContinuationClosed
		}
		p, err := decodePendingContinuation(ev)
		if err != nil || !control.permits(p.Continuation) {
			return errContinuationDenied
		}
		return e.store.cancelContinuationWait(ev.ID, control)
	}(); err != nil {
		return err
	}
	e.emit("continuation_changed", map[string]string{"id": r.ID})
	return nil
}
