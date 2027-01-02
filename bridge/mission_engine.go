package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/mission"
	"github.com/alibaba/cc-stand/dingconfig"
)

func (e *Engine) lockMissionTurnCapability(subscriptionID, itemID, capability string) (unlock func(), globalAuthority bool, finalPlanHash string, ok bool) {
	if strings.TrimSpace(capability) == "" {
		return func() {}, false, "", false
	}
	rtKey := e.proxyRuntimeKey(subscriptionID, itemID)
	e.mu.Lock()
	runtime := e.runtimes[rtKey]
	e.mu.Unlock()
	if runtime == nil {
		return func() {}, false, "", false
	}
	runtime.turnMu.Lock()
	if runtime.turnCancel == nil || runtime.interrupted || runtime.turnItemID != itemID || runtime.turnCapability != capability {
		runtime.turnMu.Unlock()
		return func() {}, false, "", false
	}
	return runtime.turnMu.Unlock, runtime.turnGlobalAuthority, runtime.turnFinalPlanHash, true
}

type missionActor struct {
	ProxyTurnContext
	GlobalAuthority bool
	FinalPlanHash   string
}

// Called after the Store commit lock is released; the inverse lock order would
// deadlock with a message lease (runtime -> Store). Manual writes cannot grant it.
func (e *Engine) rememberFinalPlanForReport(subID, itemID, capability, planHash string) {
	rtKey := e.proxyRuntimeKey(subID, itemID)
	e.mu.Lock()
	rt := e.runtimes[rtKey]
	e.mu.Unlock()
	if rt == nil || capability == "" {
		return
	}
	rt.turnMu.Lock()
	defer rt.turnMu.Unlock()
	if rt.turnCancel != nil && !rt.interrupted && rt.turnItemID == itemID && rt.turnCapability == capability {
		rt.turnFinalPlanHash = planHash
	}
}

func missionEndpointRef(sub dingconfig.SubscriptionConfig) string {
	return missionDigest(
		"dws-endpoint-v1",
		strings.TrimSpace(sub.Platform),
		strings.TrimSpace(sub.Source.Profile),
		strings.TrimSpace(sub.Source.Type),
		strings.TrimSpace(sub.Source.Target),
		strings.TrimSpace(sub.Source.TargetOpenID),
	)
}

func missionSourceTypeSupported(sourceType string) bool {
	switch strings.TrimSpace(sourceType) {
	case "user", "group":
		return true
	default:
		return false
	}
}

func missionDigest(parts ...string) string {
	hash := sha256.New()
	for _, part := range parts {
		_, _ = hash.Write([]byte(part))
		_, _ = hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// leaseMissionActor pins current configuration and Turn authority through the
// Store commit. Owner control is authorized by the HTTP layer, never by a body
// field supplied by an Agent.
func (e *Engine) leaseMissionActor(subID, capability string, owner bool) (missionActor, func(), error) {
	e.pollMu.RLock()
	if owner {
		return missionActor{}, e.pollMu.RUnlock, nil
	}
	turn, err := e.resolveProxyTurnContextWithConfigLockHeld(subID)
	if err != nil {
		e.pollMu.RUnlock()
		return missionActor{}, nil, err
	}
	// 检查异常只向本人报告，不能借用订阅的协调权限把任务交给其他执行者。
	if e.store.Item(turn.ItemID).scriptAlert() {
		e.pollMu.RUnlock()
		return missionActor{}, nil, errors.New("turn_context_forbidden")
	}
	unlock, globalAuthority, finalPlanHash, ok := e.lockMissionTurnCapability(subID, turn.ItemID, capability)
	if !ok {
		e.pollMu.RUnlock()
		return missionActor{}, nil, errors.New("stale_turn")
	}
	return missionActor{ProxyTurnContext: turn, GlobalAuthority: globalAuthority, FinalPlanHash: finalPlanHash}, func() { unlock(); e.pollMu.RUnlock() }, nil
}

func (e *Engine) missionRecordAccess(r *MissionRecord, subID string, owner bool) bool {
	if owner {
		return true
	}
	sub, ok := e.subscriptionWithConfigLockHeld(subID)
	return ok && sub.IsEnabled() && containsMissionString(r.Participants, subID) && r.Endpoints[subID] == missionEndpointRef(sub)
}

func (e *Engine) MissionRecordCommand(ctx context.Context, operation string, req MissionRecordRequest, capability string, owner bool) (any, error) {
	// Agent 带来的是 Proxy 会话的绑定值（处理键）：用它定位活动轮次，之后按对话记账。
	turn, release, err := e.leaseMissionActor(req.ProxySubscriptionID, capability, owner)
	if err != nil {
		return nil, err
	}
	defer release()
	req.ProxySubscriptionID = proxyBindingScope(req.ProxySubscriptionID)
	reader := missionReader{owner: owner, subID: req.ProxySubscriptionID, item: e.store.ItemSnapshot(turn.ItemID)}
	// 写错地方的内容要说出来，不能收下又丢掉。
	if req.Brief != nil && operation != "update" ||
		(req.Text != "" || req.MessageID != "" || req.WaitFor != nil) && operation != "note" && operation != "expect" {
		return nil, errors.New("field does not belong to this command")
	}
	switch operation {
	case "start":
		source, ok := e.subscriptionWithConfigLockHeld(req.ProxySubscriptionID)
		if !ok || !source.IsEnabled() {
			return nil, errors.New("source_subscription_unavailable")
		}
		if req.Goal == nil || strings.TrimSpace(*req.Goal) == "" {
			return nil, errors.New("goal is required")
		}
		goal, background := strings.TrimSpace(*req.Goal), ""
		if req.Context != nil {
			background = *req.Context
		}
		if len(goal)+len(background) > 64000 {
			return nil, errors.New("mission content is too large")
		}
		payloadHash := missionDigest(goal, background)
		if req.SourceMessageID != "" {
			payloadHash = missionDigest(goal, background, req.SourceMessageID)
		}
		key := req.RequestID
		if key == "" {
			key = payloadHash
		}
		now := time.Now().UTC()
		r := &MissionRecord{ID: "mission_" + missionDigest(source.ID, turn.ItemID, key)[:32], OriginSubscriptionID: source.ID, OriginItemID: turn.ItemID, Participants: []string{source.ID}, Endpoints: map[string]string{source.ID: missionEndpointRef(source)}, Goal: goal, Context: background, RequestHash: payloadHash, CreatedAt: now, UpdatedAt: now}
		r.OriginGlobalAuthority = source.IsGlobalAgent() && (owner || turn.GlobalAuthority)
		if reader.item != nil {
			for _, m := range reader.item.AllMessages() {
				if m.ID != "" {
					r.SourceMessageIDs = append(r.SourceMessageIDs, m.ID)
				}
			}
		}
		if err := fillMissionOrigin(r, reader.item, req.SourceMessageID); err != nil {
			return nil, err
		}
		r, err = e.store.createMissionRecord(ctx, r, turn.Revision)
		if err != nil {
			return nil, err
		}
		view, err := e.missionView(ctx, reader, *r, true)
		if err != nil {
			return nil, err
		}
		view.SameSource, err = e.store.missionsFromMessage(ctx, r)
		return view, err
	case "list", "active":
		if req.Scope != "" && req.Scope != "originated" && req.Scope != "received" && req.Scope != "participating" {
			return nil, errors.New("invalid mission scope")
		}
		page, err := e.store.MissionRecords(ctx, req.ProxySubscriptionID, req.Scope, req.IncludeArchived, req.Offset, req.Limit)
		if err != nil {
			return nil, err
		}
		visible := MissionRecordViewPage{Records: []MissionRecordView{}, NextOffset: page.NextOffset}
		for _, r := range page.Records {
			if !e.missionRecordAccess(&r, req.ProxySubscriptionID, owner) {
				continue
			}
			view, err := e.missionView(ctx, reader, r, false)
			if err != nil {
				return nil, err
			}
			visible.Records = append(visible.Records, view)
		}
		return visible, nil
	case "show", "update", "archive", "reopen", "note", "expect", "drop":
		r, err := e.store.MissionRecord(ctx, req.ID)
		if err != nil {
			return nil, err
		}
		if !e.missionRecordAccess(r, req.ProxySubscriptionID, owner) {
			return nil, errors.New("mission_access_denied")
		}
		if operation == "show" {
			messages, next, err := e.store.subscriptionMessages(ctx, r.ID, "", req.Offset, req.Limit)
			if err != nil {
				return nil, err
			}
			for i := range messages {
				messages[i] = publicSubscriptionMessage(messages[i])
			}
			detail := MissionRecordDetail{Messages: messages, NextOffset: next}
			if detail.Record, err = e.missionView(ctx, reader, *r, true); err != nil {
				return nil, err
			}
			if detail.Ledger, detail.LedgerMore, err = e.missionLedgerView(ctx, reader, *r); err != nil {
				return nil, err
			}
			return detail, nil
		}
		for _, v := range []*string{req.Goal, req.Context, req.Progress} {
			if v != nil && len(*v) > 64000 {
				return nil, errors.New("mission content is too large")
			}
		}
		if req.Reason != "" && (operation != "archive" || req.Reason != mission.ReasonDone && req.Reason != mission.ReasonCancelled) {
			return nil, errors.New("invalid archive reason")
		}
		writer := missionWriter{subID: req.ProxySubscriptionID, itemID: turn.ItemID, revision: turn.Revision, owner: owner}
		var result *MissionCommandResult
		updated, err := e.store.mutateMission(ctx, writer, req.ID, func(c *missionChange) (err error) {
			result, err = c.apply(operation, req)
			return err
		})
		if err != nil {
			return nil, err
		}
		if result != nil {
			result.MissionID = req.ID
			return *result, nil
		}
		return e.missionView(ctx, reader, *updated, true)
	default:
		return nil, errors.New("unknown mission operation")
	}
}

func (e *Engine) SendSubscriptionMessage(ctx context.Context, req SubscriptionMessageRequest, capability string, owner bool) (SubscriptionMessage, error) {
	var result *InboxItem
	var created bool
	err := func() error {
		turn, release, err := e.leaseMissionActor(req.ProxySubscriptionID, capability, owner)
		if err != nil {
			return err
		}
		defer release()
		if !owner && e.store.ItemSnapshot(turn.ItemID).continuationInternalOnly() {
			return errContinuationInternal
		}
		if strings.HasPrefix(req.InReplyTo, continuationIDPrefix) {
			return errContinuationDenied
		}
		req.ProxySubscriptionID = proxyBindingScope(req.ProxySubscriptionID)
		source, sourceOK := e.subscriptionWithConfigLockHeld(req.ProxySubscriptionID)
		target, targetOK := e.subscriptionWithConfigLockHeld(req.To)
		if !sourceOK || !source.IsEnabled() || !targetOK || !target.IsEnabled() {
			return errors.New("subscription_unavailable")
		}
		if !missionSourceTypeSupported(source.Source.Type) || !missionSourceTypeSupported(target.Source.Type) || source.ID == target.ID {
			return errors.New("invalid_target_subscription")
		}
		req.Content = strings.TrimSpace(req.Content)
		if req.Content == "" || len(req.Content) > 64000 {
			return errors.New("message content must contain 1 to 64000 bytes")
		}
		hash := missionDigest(req.To, req.Content, req.MissionID, req.InReplyTo)
		key := req.RequestID
		if key == "" {
			key = hash
		}
		id := "sm_" + missionDigest(source.ID, turn.ItemID, key)[:32]
		message := &SubscriptionMessage{ID: id, From: source.ID, To: target.ID, Content: req.Content, MissionID: req.MissionID, InReplyTo: req.InReplyTo, CreatedAt: time.Now().UTC(), SourceEndpoint: missionEndpointRef(source), TargetEndpoint: missionEndpointRef(target), RequestHash: hash}
		message.SenderGlobalAuthority = source.IsGlobalAgent() && (owner || turn.GlobalAuthority)
		allowed, err := e.subscriptionMessageAuthorized(ctx, message, source, target)
		if err != nil {
			return err
		}
		if !allowed {
			return errors.New("cross_subscription_messages_disabled")
		}
		item := newRoundItem(target, nil, nil)
		item.ID = target.ID + "-internal-" + id
		item.SubscriptionMessage = message
		if err := e.bindMissionOrigin(ctx, item); err != nil {
			return err
		}
		result, created, err = e.store.persistSubscriptionMessage(ctx, item, turn.ItemID, turn.Revision, turn.FinalPlanHash)
		return err
	}()
	if err != nil {
		return SubscriptionMessage{}, err
	}
	if created {
		e.emit("inbox_created", result)
	}
	e.activateSubscriptionMessage(result.ID)
	message := publicSubscriptionMessage(*result.SubscriptionMessage)
	message.Status = result.Status
	return message, nil
}

// bindMissionOrigin 把带着事项寄回来源对话的内部消息交给来源 CC：别的 CC 写不了这件事。来源 CC 就是接管 CC 的，
// 本来就归它；现在用不了，或者不是对话 CC 的（定时、插件、Stand 对话），照旧由范围自己那条通道处理。
func (e *Engine) bindMissionOrigin(ctx context.Context, item *InboxItem) error {
	m := item.SubscriptionMessage
	if m.MissionID == "" {
		return nil
	}
	record, err := e.store.MissionRecord(ctx, m.MissionID)
	if err != nil || record.OriginCCID == "" || record.OriginSubscriptionID != m.To {
		return err
	}
	rule, found, err := e.store.GetCC(record.OriginCCID)
	if err != nil {
		return err
	}
	b, _ := e.ccBinding(rule.ID)
	if found && rule.State == CCStateActive && b.broken == "" && !rule.Takeover &&
		rule.Source.Kind == CCSourceConversation && rule.Source.Ref == m.To {
		item.bindTriggeredCC(&rule)
	}
	return nil
}

// subscriptionMessageAuthorized runs under pollMu's config read lease, both at
// acceptance and before execution/action claim. Persisted role facts distinguish
// administrator requests from unrelated messages sent before a role promotion.
func (e *Engine) subscriptionMessageAuthorized(ctx context.Context, m *SubscriptionMessage, source, target dingconfig.SubscriptionConfig) (bool, error) {
	var previous *SubscriptionMessage
	if m.InReplyTo != "" {
		messages, _, err := e.store.subscriptionMessages(ctx, "", m.InReplyTo, 0, 1)
		if err != nil {
			return false, err
		}
		if len(messages) != 1 {
			return false, errors.New("reply_message_not_found")
		}
		previous = &messages[0]
		if previous.To != m.From || previous.From != m.To || previous.MissionID != m.MissionID ||
			previous.SourceEndpoint != m.TargetEndpoint || previous.TargetEndpoint != m.SourceEndpoint {
			return false, errors.New("reply_message_scope_mismatch")
		}
	}
	// Receiving and replying are independent of either initiation switch.
	if previous != nil {
		return true, nil
	}
	if m.SenderGlobalAuthority && source.IsGlobalAgent() {
		return true, nil
	}
	// A live role promotion cannot grant an older standard Turn new authority.
	if source.EffectiveAllowCrossSubscriptionCoordination(e.cfg.Runtime) {
		return true, nil
	}
	if m.MissionID == "" {
		return false, nil
	}
	record, err := e.store.MissionRecord(ctx, m.MissionID)
	if err != nil {
		return false, err
	}
	return record.OriginSubscriptionID == target.ID &&
		containsMissionString(record.Participants, source.ID) &&
		record.Endpoints[source.ID] == m.SourceEndpoint && record.Endpoints[target.ID] == m.TargetEndpoint, nil
}

// Called with the config read lease held, including at the action claim.
func (e *Engine) subscriptionMessagePolicy(item *InboxItem) error {
	if item.Continuation != nil {
		return e.checkContinuationRound(item)
	}
	m := item.SubscriptionMessage
	if m == nil {
		return nil
	}
	source, sok := e.subscriptionWithConfigLockHeld(m.From)
	target, tok := e.subscriptionWithConfigLockHeld(m.To)
	if !sok || !tok || !source.IsEnabled() || !target.IsEnabled() {
		return errors.New("订阅已停用，内部消息保持未执行")
	}
	if missionEndpointRef(source) != m.SourceEndpoint || missionEndpointRef(target) != m.TargetEndpoint {
		return errors.New("订阅路由已变更，请重新发起请求")
	}
	allowed, err := e.subscriptionMessageAuthorized(context.Background(), m, source, target)
	if err != nil {
		return err
	}
	if !allowed {
		return errors.New("跨订阅消息能力已关闭")
	}
	return nil
}

func (e *Engine) activateSubscriptionMessage(itemID string) {
	item := e.store.ItemSnapshot(itemID)
	if item == nil || item.SubscriptionMessage == nil || item.Status != StatusQueued || item.UserInterrupted || item.ActionPlan != nil {
		return
	}
	if e.skipProactiveProcessingForTest {
		return
	}
	sub, ok := e.subscriptionForItem(item)
	if !ok {
		return
	}
	w := e.workerFor(sub)
	if w.beginRound(itemID) {
		w.launchClaimedRound(sub, itemID)
	}
}

func (e *Engine) activateRecoveredSubscriptionMessages() {
	for _, i := range e.store.ListInboxFor(InboxReadPurposeRecovery) {
		e.activateSubscriptionMessage(i.ID)
	}
}

func (e *Engine) missionTurnContext(subID string, item *InboxItem) MissionTurnContext {
	sub, ok := e.subscription(subID)
	if !ok {
		return MissionTurnContext{}
	}
	return e.missionTurnContextForSubscription(sub, item)
}

func (e *Engine) missionTurnContextForSubscription(sub dingconfig.SubscriptionConfig, item *InboxItem) MissionTurnContext {
	result := MissionTurnContext{}
	if item.scriptAlert() {
		return result
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	page, err := e.store.MissionRecords(ctx, sub.ID, "", false, 0, 8)
	if err != nil {
		result.Truncated = true
		return result
	}
	records := page.Records
	var currentID string
	if item != nil && item.Continuation != nil {
		currentID = item.Continuation.MissionID
	} else if item != nil && item.SubscriptionMessage != nil {
		currentID = item.SubscriptionMessage.MissionID
	}
	if currentID != "" {
		current, err := e.store.MissionRecord(ctx, currentID)
		if err == nil {
			records = append([]MissionRecord{*current}, records...)
		}
	}
	seen := map[string]bool{}
	reader := missionReader{subID: sub.ID, item: item}
	for _, stored := range records {
		r := MissionRecordView{MissionRecord: stored}
		if seen[r.ID] || !containsMissionString(r.Participants, sub.ID) || r.Endpoints[sub.ID] != missionEndpointRef(sub) {
			continue
		}
		seen[r.ID] = true
		if r, err = e.missionView(ctx, reader, stored, false); err != nil {
			// 归属读不出来就不带这件事，免得 Agent 当成自己能改的。
			result.Truncated = true
			continue
		}
		if len(r.Participants) > 16 {
			r.Participants = r.Participants[:16]
			result.Truncated = true
		}
		if len(r.SourceMessageIDs) > 8 {
			r.SourceMessageIDs = r.SourceMessageIDs[:8]
			result.Truncated = true
		}
		fields := []*string{&r.Goal, &r.Context, &r.Progress}
		if r.Requester != nil {
			fields = append(fields, &r.Requester.Text)
		}
		if r.Work != nil && r.Work.Feedback != nil {
			fields = append(fields, &r.Work.Feedback.Message.Text)
		}
		for _, v := range fields {
			if len([]rune(*v)) > 1200 {
				*v = truncatePromptRunes(*v, 1200)
				result.Truncated = true
			}
		}
		if r.Work != nil {
			if len(r.Work.Waiting) > 8 {
				r.Work.Waiting = r.Work.Waiting[:8]
				result.Truncated = true
			}
		}
		result.Records = append(result.Records, r)
	}
	result.Truncated = result.Truncated || page.NextOffset != nil
	return result
}
