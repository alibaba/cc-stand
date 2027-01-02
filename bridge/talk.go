package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

const talkMaxBodyBytes = 64 * 1024

type TalkError struct {
	Code    string
	Message string
}

func (e *TalkError) Error() string         { return e.Code + ": " + e.Message }
func talkError(code, message string) error { return &TalkError{Code: code, Message: message} }

type TalkStartRequest struct {
	TargetOpenID string     `json:"target_open_id"`
	Profile      string     `json:"profile"`
	RequestID    string     `json:"request_id"`
	Body         string     `json:"body"`
	Origin       TalkOrigin `json:"origin"`
	TTLSeconds   int64      `json:"ttl_seconds"`
}
type TalkSendRequest struct {
	RequestID string     `json:"request_id"`
	Body      string     `json:"body"`
	Origin    TalkOrigin `json:"origin"`
}
type TalkCloseRequest struct {
	RequestID string     `json:"request_id"`
	After     string     `json:"after"`
	Reason    string     `json:"reason"`
	Origin    TalkOrigin `json:"origin"`
}
type TalkStatus struct {
	TalkID            string             `json:"talk_id"`
	EventID           string             `json:"event_id"`
	ListenStatus      string             `json:"listen_status"`
	SendStatus        string             `json:"send_status"`
	OriginStatus      string             `json:"origin_status"`
	AppDeliveryStatus string             `json:"app_delivery_status,omitempty"`
	AppQueueID        string             `json:"app_queue_id,omitempty"`
	Origin            TalkOrigin         `json:"origin"`
	Target            platformapi.Source `json:"target"`
	SendPolicy        string             `json:"send_policy"`
	DaemonRunning     *bool              `json:"daemon_running,omitempty"`
	PendingCount      int                `json:"pending_count"`
	BlockedReason     string             `json:"blocked_reason,omitempty"`
	ExpiresAt         time.Time          `json:"expires_at"`
}

func talkHash(values ...string) string {
	b, _ := json.Marshal(values)
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
func normalizeTalkOrigin(origin TalkOrigin) (TalkOrigin, error) {
	origin.AgentType = strings.TrimSpace(origin.AgentType)
	origin.SessionID = strings.TrimSpace(origin.SessionID)
	if origin.AgentType != "codex" || origin.SessionID == "" || strings.TrimSpace(origin.WorkDir) == "" {
		return origin, talkError("invalid_origin", "需要 Codex Desktop 原聊天的 session 和工作目录")
	}
	abs, err := filepath.Abs(origin.WorkDir)
	if err != nil {
		return origin, talkError("invalid_origin", "无法解析来源工作目录")
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return origin, talkError("invalid_origin", "来源工作目录不存在")
	}
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return origin, talkError("invalid_origin", "来源工作目录不是目录")
	}
	origin.WorkDir = abs
	return origin, nil
}
func validateTalkMessage(requestID, body string) error {
	if strings.TrimSpace(requestID) == "" || len(requestID) > 256 {
		return talkError("invalid_request", "需要长度不超过 256 字节的稳定 request-id")
	}
	if strings.TrimSpace(body) == "" || len(body) > talkMaxBodyBytes {
		return talkError("invalid_request", "正文不能为空且不能超过 64 KiB")
	}
	return nil
}

// talkMessenger only constructs an adapter. Provider IO stays outside pollMu.
func (e *Engine) talkMessenger(origin TalkOrigin) (agentruntime.Agent, agentruntime.AppSessionMessenger, error) {
	if e.store.ProxyProviderSessionIDs()[origin.SessionID] || e.proxyProviderSessionIDs()[origin.AgentType+"\x00"+origin.SessionID] {
		return nil, nil, talkError("not_authorized", "cc-stand Proxy 不能作为原 App 聊天绑定")
	}
	cfg := e.Config()
	// The App owns model/settings. Inherit only its explicit account home and
	// CLI selection (including CLI arguments), never bridge prompts, model,
	// provider settings or environment. All Codex roles must agree on these
	// options; a missing override alongside an explicit one is ambiguous too.
	opts := map[string]any{"work_dir": origin.WorkDir}
	var inherited map[string]any
	for name, candidate := range cfg.Agents {
		if candidate.Type != origin.AgentType || cfg.RouterOnly(name) {
			continue
		}
		selected := map[string]any{}
		for _, key := range []string{"codex_home", "cli_path"} {
			if value, ok := candidate.Options[key]; ok {
				selected[key] = value
			}
		}
		if inherited != nil {
			a, _ := json.Marshal(inherited)
			b, _ := json.Marshal(selected)
			if string(a) != string(b) {
				return nil, nil, talkError("invalid_origin", "多个 Codex 配置的账号目录或 CLI 不同，无法确定原 App")
			}
		}
		inherited = selected
	}
	for key, value := range inherited {
		opts[key] = value
	}
	agent, err := e.agents().Create(origin.AgentType, opts)
	if err != nil {
		return nil, nil, talkError("origin_unavailable", "原 App 适配器不可用")
	}
	messenger, ok := agent.(agentruntime.AppSessionMessenger)
	if !ok {
		_ = agent.Stop()
		return nil, nil, talkError("unsupported_origin", "该 Agent 不支持原 App 聊天回流")
	}
	return agent, messenger, nil
}

func (e *Engine) StartTalk(ctx context.Context, req TalkStartRequest) (TalkStatus, error) {
	if err := validateTalkMessage(req.RequestID, req.Body); err != nil {
		return TalkStatus{}, err
	}
	origin, err := normalizeTalkOrigin(req.Origin)
	if err != nil {
		return TalkStatus{}, err
	}
	req.Origin = origin
	req.TargetOpenID, req.Profile, req.RequestID = strings.TrimSpace(req.TargetOpenID), strings.TrimSpace(req.Profile), strings.TrimSpace(req.RequestID)
	if req.TargetOpenID == "" || req.Profile == "" || strings.Contains(req.Profile, ",") {
		return TalkStatus{}, talkError("invalid_target", "需要唯一联系人 OpenID 和明确的组织 profile")
	}
	if req.TTLSeconds == 0 {
		req.TTLSeconds = 24 * 60 * 60
	}
	if req.TTLSeconds < 60 || req.TTLSeconds > 7*24*60*60 {
		return TalkStatus{}, talkError("invalid_request", "监听租期应在 1 分钟至 7 天之间")
	}
	id := "talk_" + talkHash(origin.AgentType, origin.SessionID, origin.WorkDir, req.RequestID)[:32]
	fingerprint := talkHash(req.TargetOpenID, req.Profile, req.Body, fmt.Sprint(req.TTLSeconds))
	if existing := e.store.Talk(id); existing != nil {
		if existing.Fingerprint != fingerprint {
			return TalkStatus{}, talkError("conflict", "同一发起请求的目标、正文或租期不同")
		}
		return e.TalkStatus(ctx, id)
	}
	agent, messenger, err := e.talkMessenger(origin)
	if err != nil {
		return TalkStatus{}, err
	}
	defer agent.Stop()
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	app, err := messenger.InspectAppSession(probeCtx, origin.SessionID)
	cancel()
	if err != nil || (app.State != "idle" && app.State != "busy") {
		return TalkStatus{}, talkError("origin_unavailable", "无法确认原 App 聊天及其工作目录，请保持聊天打开")
	}
	adapter := e.platformFor("dingtalkdws")
	if adapter == nil {
		return TalkStatus{}, talkError("platform_unavailable", "钉钉消息平台不可用")
	}
	source := platformapi.Source{Type: "user", TargetOpenID: req.TargetOpenID, Target: req.TargetOpenID, Profile: req.Profile}
	if dws := e.dwsAdapterFor("dingtalkdws"); dws != nil {
		// Resolve aliases once. All leases must share the same account identity.
		if _, err := dws.ActiveProfileSelectors(ctx); err != nil {
			return TalkStatus{}, talkError("platform_unavailable", "无法确认钉钉组织")
		}
		source.Profile = dws.CachedProfileTag(source.Profile)
	}
	accountKey, identityErr := talkPlatformAccount(ctx, adapter, source.Profile)
	if identityErr != nil {
		return TalkStatus{}, identityErr
	}
	if err := e.pollCycleMu.LockContext(ctx); err != nil {
		return TalkStatus{}, err
	}
	locked := true
	defer func() {
		if locked {
			e.pollCycleMu.Unlock()
		}
	}()
	if existing := e.store.Talk(id); existing != nil {
		if existing.Fingerprint != fingerprint {
			return TalkStatus{}, talkError("conflict", "同一发起请求的参数不同")
		}
		return e.TalkStatus(ctx, id)
	}
	sub := dingconfig.SubscriptionConfig{ID: id, Name: "临时对话", Platform: "dingtalkdws", Source: source, Mode: "agent", SendPolicy: dingconfig.SendPolicyApproval, AllowExtendedSend: true}
	historyID, policyID := id, ""
	e.pollMu.RLock()
	for _, candidate := range e.cfg.Subscriptions {
		if !e.talkSourcesEqual(candidate, sub) {
			continue
		}
		if policyID != "" {
			e.pollMu.RUnlock()
			return TalkStatus{}, talkError("route_conflict", "该联系人匹配多个长期订阅")
		}
		if !candidate.IsEnabled() || !candidate.AllowExtendedSend || candidate.EffectiveTriggerScope() == "none" {
			e.pollMu.RUnlock()
			return TalkStatus{}, talkError("not_authorized", "已有订阅已停用、只读或禁止主动发送")
		}
		historyID, policyID, sub.SendPolicy = candidate.ID, candidate.ID, candidate.SendPolicy
	}
	e.pollMu.RUnlock()
	// Prove the initial read boundary before creating any outbound intent.
	now := time.Now()
	seen := map[string]bool{}
	var initial []platformapi.Message
	readCtx, readCancel := context.WithTimeout(ctx, 15*time.Second)
	result, readErr := adapter.Read(readCtx, platformapi.ReadRequest{Source: source, From: now.Add(-time.Minute), Through: now}, func(page platformapi.ReadPage) error {
		if len(initial)+len(page.Messages) > 1000 {
			return fmt.Errorf("initial history too large")
		}
		for _, msg := range page.Messages {
			if msg.ID != "" {
				seen[msg.ID] = true
				msg.Platform = sub.Platform
				initial = append(initial, msg)
			}
		}
		return nil
	})
	readCancel()
	if readErr != nil || !result.Complete {
		return TalkStatus{}, talkError("platform_unavailable", "未能确认单聊读取起点，未发送消息")
	}
	for _, msg := range initial {
		if msg.ConversationID == "" {
			continue
		}
		if source.ConversationID != "" && source.ConversationID != msg.ConversationID {
			return TalkStatus{}, talkError("invalid_target", "单聊历史的会话身份不一致")
		}
		source.ConversationID = msg.ConversationID
	}
	sub.Source = source
	if _, err := e.store.PersistMessages(historyID, initial, 0); err != nil {
		return TalkStatus{}, err
	}
	talk := &TalkRecord{ID: id, RequestID: req.RequestID, Fingerprint: fingerprint, State: "opening", EventID: "event_" + programNotifyToken(), Generation: 1, Origin: origin, OriginStatus: app.State, Subscription: sub, PolicySubscriptionID: policyID, HistorySubscriptionID: historyID, CreatedAt: now, ExpiresAt: now.Add(time.Duration(req.TTLSeconds) * time.Second), ScanCursor: now.UnixMilli(), SeenMessageIDs: seen, SendRequests: map[string]TalkSendRecord{}, CloseRequests: map[string]TalkCloseRecord{}}
	talk.AccountKey = accountKey
	item := newTalkItem(talk, req.RequestID, req.Body)
	talk.StartItemID = item.ID
	talk.SendRequests[req.RequestID] = TalkSendRecord{RequestID: req.RequestID, BodyHash: talkHash(req.Body), ItemID: item.ID}
	// pollMu -> mailbox -> Store is the same admission order as plan commit.
	e.pollMu.Lock()
	if _, valid := e.talkActionOwnerLocked(talk); !valid {
		e.pollMu.Unlock()
		return TalkStatus{}, talkError("not_authorized", "读取起点期间目标配置或监听权限已变化")
	}
	var worker *subWorker
	if policyID != "" {
		e.mu.Lock()
		worker = e.workers[policyID]
		e.mu.Unlock()
		if worker != nil {
			worker.mu.Lock()
		}
	}
	conflict := e.talkSourceHasOpenWork(sub, policyID, worker)
	var created bool
	if !conflict {
		created, err = e.store.CreateTalk(talk, item)
	}
	if worker != nil {
		worker.mu.Unlock()
	}
	e.pollMu.Unlock()
	if conflict {
		return TalkStatus{}, talkError("route_conflict", "该单聊已有任务、草稿或未决发送，请先处理")
	}
	if err != nil {
		return TalkStatus{}, talkError("route_conflict", "该联系人已有临时对话，或绑定无法保存")
	}
	e.pollCycleMu.Unlock()
	locked = false
	if created {
		e.emit("inbox_created", item)
		if err := e.submitTalkItem(ctx, item.ID); err != nil {
			return TalkStatus{}, err
		}
	}
	return e.TalkStatus(ctx, id)
}

func newTalkItem(talk *TalkRecord, requestID, body string) *InboxItem {
	item := newProgramNotificationItem(talk.Subscription, "talk", requestID, body, talkHash(body))
	item.ID = "talkmsg_" + talkHash(talk.ID, requestID)[:32]
	item.TalkID = talk.ID
	item.TalkGeneration = talk.Generation
	return item
}
func (e *Engine) submitTalkItem(ctx context.Context, id string) error {
	item := e.store.ItemSnapshot(id)
	if item == nil {
		return talkError("not_found", "发送记录不存在")
	}
	if item.ActionPlan != nil || isTerminalStatus(item.Status) {
		return nil
	}
	result, err := e.SubmitActionPlan(ctx, id, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{{Ref: "talk-message", Type: ActionTypeReply, Content: item.Message.Content}}}, ActionPlanAuthorization{IndependentItem: true})
	if err != nil {
		return err
	}
	if result.Status == "plan_rejected" {
		return e.failProgramNotificationItem(id, result.Errors)
	}
	return nil
}
func (e *Engine) SendTalk(ctx context.Context, id string, req TalkSendRequest) (TalkStatus, error) {
	if err := validateTalkMessage(req.RequestID, req.Body); err != nil {
		return TalkStatus{}, err
	}
	origin, err := normalizeTalkOrigin(req.Origin)
	if err != nil {
		return TalkStatus{}, err
	}
	e.pollMu.Lock()
	talk := e.store.Talk(id)
	if talk == nil {
		e.pollMu.Unlock()
		return TalkStatus{}, talkError("not_found", "临时对话不存在")
	}
	if talk.Origin != origin {
		e.pollMu.Unlock()
		return TalkStatus{}, talkError("not_authorized", "发送来源不是原 App 聊天")
	}
	if old, ok := talk.SendRequests[req.RequestID]; ok {
		e.pollMu.Unlock()
		if old.BodyHash != talkHash(req.Body) {
			return TalkStatus{}, talkError("conflict", "同一请求的正文不同")
		}
		return e.TalkStatus(ctx, id)
	}
	if !talk.Active() || !time.Now().Before(talk.ExpiresAt) {
		e.pollMu.Unlock()
		return TalkStatus{}, talkError("closed", "临时监听已结束")
	}
	if _, ok := e.talkActionOwnerLocked(talk); !ok {
		e.pollMu.Unlock()
		return TalkStatus{}, talkError("not_authorized", "目标路由或发送权限已变化")
	}
	if err := e.requireTalkFirstSendAccepted(talk); err != nil {
		e.pollMu.Unlock()
		return TalkStatus{}, err
	}
	item := newTalkItem(talk, req.RequestID, req.Body)
	_, err = e.store.MutateTalk(id, func(t *TalkRecord) error {
		if t.SendRequests == nil {
			t.SendRequests = map[string]TalkSendRecord{}
		}
		t.SendRequests[req.RequestID] = TalkSendRecord{RequestID: req.RequestID, BodyHash: talkHash(req.Body), ItemID: item.ID}
		return nil
	}, item)
	e.pollMu.Unlock()
	if err != nil {
		return TalkStatus{}, err
	}
	e.emit("inbox_created", item)
	if err := e.submitTalkItem(ctx, item.ID); err != nil {
		return TalkStatus{}, err
	}
	return e.TalkStatus(ctx, id)
}

func (e *Engine) requireTalkFirstSendAccepted(talk *TalkRecord) error {
	if talk != nil {
		state := talkItemSendStatus(e.store.ItemSnapshot(talk.StartItemID))
		if state == "accepted" || state == "confirmed" {
			return nil
		}
	}
	return talkError("first_send_pending", "首条消息尚未确认发送，请先处理首发审批或发送结果")
}

// Old bindings may already contain follow-up drafts created before the first
// send succeeded. Approval and the delivery claim must fence those records too,
// without changing the receipt-only reconciliation path for past writes.
func (e *Engine) checkTalkSendOrder(item *InboxItem) error {
	if item == nil || item.TalkID == "" {
		return nil
	}
	talk := e.store.Talk(item.TalkID)
	if talk == nil {
		return talkError("not_found", "临时对话不存在")
	}
	if item.ID == talk.StartItemID {
		return nil
	}
	return e.requireTalkFirstSendAccepted(talk)
}

func (e *Engine) TalkStatus(_ context.Context, id string) (TalkStatus, error) {
	t := e.store.Talk(id)
	if t == nil {
		return TalkStatus{}, talkError("not_found", "临时对话不存在")
	}
	status := TalkStatus{TalkID: t.ID, EventID: t.EventID, ListenStatus: t.State, SendStatus: "accepted", OriginStatus: t.OriginStatus, Origin: t.Origin, PendingCount: len(t.Pending), BlockedReason: t.BlockedReason, ExpiresAt: t.ExpiresAt}
	if t.Delivery != nil {
		status.AppDeliveryStatus = t.Delivery.State
		status.AppQueueID = t.Delivery.QueueID
	}
	if t.State == "closed" {
		// Older closed records may retain an active-stage diagnostic. Keep the
		// persisted audit record, but do not imply that a closed lease will retry.
		status.BlockedReason = ""
	}
	status.Target = t.Subscription.Source
	status.SendPolicy = t.Subscription.SendPolicy
	if e.talkDaemonReady != nil {
		ready := e.talkDaemonReady()
		status.DaemonRunning = &ready
	}
	e.pollMu.RLock()
	if owner, ok := e.talkActionOwnerLocked(t); ok {
		status.SendPolicy = owner.SendPolicy
	}
	e.pollMu.RUnlock()
	rank := map[string]int{"confirmed": 0, "accepted": 1, "failed": 2, "pending_approval": 3, "accepted_pending": 4, "unknown": 5}
	for _, req := range t.SendRequests {
		item := e.store.ItemSnapshot(req.ItemID)
		state := talkItemSendStatus(item)
		if rank[state] > rank[status.SendStatus] {
			status.SendStatus = state
		}
	}
	return status, nil
}
func (e *Engine) ListTalks(ctx context.Context) ([]TalkStatus, error) {
	out := make([]TalkStatus, 0)
	for _, t := range e.store.Talks() {
		s, err := e.TalkStatus(ctx, t.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}
func talkItemSendStatus(item *InboxItem) string {
	if item == nil {
		return "unknown"
	}
	for _, attempt := range item.ActionAttempts {
		if attempt.Status == ActionDeliveryUnknown || attempt.Status == ActionDeliverySending || attempt.DeliveryUncertain {
			return "unknown"
		}
	}
	if item.Status == StatusSent {
		return "accepted"
	}
	if item.Status == StatusIgnored || item.Status == StatusFailed {
		return "failed"
	}
	if item.Status == StatusDraft {
		return "pending_approval"
	}
	return "accepted_pending"
}

func (e *Engine) CloseTalk(ctx context.Context, id string, req TalkCloseRequest) (TalkStatus, error) {
	if strings.TrimSpace(req.RequestID) == "" || len(req.RequestID) > 256 || req.After == "" || req.Reason != "completed" {
		return TalkStatus{}, talkError("invalid_request", "关闭需要 request-id、after 事件和 reason=completed")
	}
	origin, err := normalizeTalkOrigin(req.Origin)
	if err != nil {
		return TalkStatus{}, err
	}
	fingerprint := talkHash(req.After, req.Reason, origin.AgentType, origin.SessionID, origin.WorkDir)
	// The native Queue can start a turn before the daemon's next poll. The
	// original caller may prove that exact event through read-only lookup; its
	// supplied watermark alone never grants delivery or completion authority.
	before := e.store.Talk(id)
	if before == nil {
		return TalkStatus{}, talkError("not_found", "临时对话不存在")
	}
	if before.Origin != origin {
		return TalkStatus{}, talkError("not_authorized", "关闭来源不是原 App 聊天")
	}
	if talkDeliveryUnresolved(before.Delivery) && req.After == before.Delivery.EventID {
		if err := e.deliverTalkMessages(ctx, before); err != nil && ctx.Err() != nil {
			return TalkStatus{}, ctx.Err()
		}
	}
	if err := e.talkDispatchMu.LockContext(ctx); err != nil {
		return TalkStatus{}, err
	}
	defer e.talkDispatchMu.Unlock()
	e.pollMu.Lock()
	t := e.store.Talk(id)
	if t == nil {
		e.pollMu.Unlock()
		return TalkStatus{}, talkError("not_found", "临时对话不存在")
	}
	if t.Origin != origin {
		e.pollMu.Unlock()
		return TalkStatus{}, talkError("not_authorized", "关闭来源不是原 App 聊天")
	}
	if old, ok := t.CloseRequests[req.RequestID]; ok {
		e.pollMu.Unlock()
		if old.Fingerprint != fingerprint {
			return TalkStatus{}, talkError("conflict", "同一关闭请求的参数不同")
		}
		if old.Status != "closed" {
			return TalkStatus{}, talkError(old.Status, "原关闭请求未获准，请处理新进展后使用新请求 ID")
		}
		return e.TalkStatus(ctx, id)
	}
	code := "closed"
	if req.After != t.EventID {
		code = "stale_close"
	} else if len(t.Pending) > 0 {
		code = "pending_messages"
	} else if t.State == "opening" && len(t.Buffered) > 0 && talkItemSendStatus(e.store.ItemSnapshot(t.StartItemID)) == "failed" {
		code = "pending_messages"
	} else if talkDeliveryUnresolved(t.Delivery) {
		code = "unresolved_delivery"
	} else {
		for _, send := range t.SendRequests {
			state := talkItemSendStatus(e.store.ItemSnapshot(send.ItemID))
			if state != "accepted" && state != "confirmed" && state != "failed" {
				code = "unresolved_send"
				break
			}
		}
	}
	_, err = e.store.MutateTalk(id, func(next *TalkRecord) error {
		if next.CloseRequests == nil {
			next.CloseRequests = map[string]TalkCloseRecord{}
		}
		next.CloseRequests[req.RequestID] = TalkCloseRecord{Fingerprint: fingerprint, Status: code}
		if code == "closed" && next.Active() {
			next.State = "closed"
			next.Generation++
			next.BlockedReason = ""
		}
		return nil
	})
	e.pollMu.Unlock()
	if err != nil {
		return TalkStatus{}, err
	}
	if code != "closed" {
		return TalkStatus{}, talkError(code, "仍有新消息或未决发送，监听保持开启")
	}
	return e.TalkStatus(ctx, id)
}

func (e *Engine) talkSourcesEqual(a, b dingconfig.SubscriptionConfig) bool {
	pa, pb := a.Platform, b.Platform
	if pa == "" {
		pa = "dingtalkdws"
	}
	if pb == "" {
		pb = "dingtalkdws"
	}
	if pa != pb || a.Source.Type != b.Source.Type {
		return false
	}
	profileA, profileB := a.Source.Profile, b.Source.Profile
	if adapter := e.dwsAdapterFor(pa); adapter != nil {
		profileA = adapter.CachedProfileTag(profileA)
		profileB = adapter.CachedProfileTag(profileB)
	}
	if profileA != profileB {
		return false
	}
	peerA, peerB := a.Source.TargetOpenID, b.Source.TargetOpenID
	if peerA != "" && peerB != "" {
		return peerA == peerB
	}
	if a.Source.ConversationID != "" && a.Source.ConversationID == b.Source.ConversationID {
		return true
	}
	if peerA == "" {
		peerA = a.Source.Target
	}
	if peerB == "" {
		peerB = b.Source.Target
	}
	return peerA != "" && peerA == peerB
}

// Called under pollMu. No network IO or public config mutation is performed.
func (e *Engine) talkActionOwnerLocked(t *TalkRecord) (dingconfig.SubscriptionConfig, bool) {
	if t == nil || !t.Active() || !time.Now().Before(t.ExpiresAt) {
		return dingconfig.SubscriptionConfig{}, false
	}
	if e.talkDaemonReady != nil && !e.talkDaemonReady() {
		return dingconfig.SubscriptionConfig{}, false
	}
	sub := t.Subscription
	for _, candidate := range e.cfg.Subscriptions {
		if e.talkSourcesEqual(candidate, sub) && candidate.ID != t.PolicySubscriptionID {
			return sub, false
		}
	}
	if t.PolicySubscriptionID != "" {
		live, ok := e.subscriptionWithConfigLockHeld(t.PolicySubscriptionID)
		if !ok || !e.talkSourcesEqual(live, sub) || !live.IsEnabled() || !live.AllowExtendedSend || live.EffectiveTriggerScope() == "none" {
			return sub, false
		}
		sub.SendPolicy = live.SendPolicy
	}
	return sub, true
}

func talkPlatformIdentity(ctx context.Context, adapter platformapi.Transport, profile string) (*platformapi.SelfInfo, error) {
	reader, ok := adapter.(platformapi.IdentityReader)
	if !ok {
		return nil, talkError("platform_unavailable", "消息平台不能核实当前本人账号")
	}
	identityCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	info, err := reader.Identity(identityCtx, profile)
	if err != nil || !info.HasIdentity() {
		return nil, talkError("platform_unavailable", "无法核实当前钉钉账号，未产生新外发")
	}
	return info, nil
}

func talkPlatformAccount(ctx context.Context, adapter platformapi.Transport, profile string) (string, error) {
	info, err := talkPlatformIdentity(ctx, adapter, profile)
	if err != nil {
		return "", err
	}
	if userID := info.ComparableUserID(); userID != "" {
		return "v1:uid:" + talkHash(userID), nil
	}
	return "v1:oid:" + talkHash(strings.TrimSpace(info.OpenID)), nil
}

// Check the proof type frozen at admission. Optional OpenID supplementation
// cannot invalidate an authoritative UserID; losing that UserID cannot weaken
// the original proof to OpenID. Unversioned composite keys fail closed because
// their original identity components cannot be safely recovered.
func talkAccountProven(info *platformapi.SelfInfo, key string) bool {
	if !info.HasIdentity() {
		return false
	}
	if strings.HasPrefix(key, "v1:uid:") {
		userID := info.ComparableUserID()
		return userID != "" && key == "v1:uid:"+talkHash(userID)
	}
	if strings.HasPrefix(key, "v1:oid:") {
		openID := strings.TrimSpace(info.OpenID)
		return openID != "" && key == "v1:oid:"+talkHash(openID)
	}
	return false
}
func (e *Engine) checkTalkAccount(ctx context.Context, item *InboxItem) error {
	if item == nil || item.TalkID == "" {
		return nil
	}
	t := e.store.Talk(item.TalkID)
	if t == nil {
		return talkError("not_found", "临时对话不存在")
	}
	info, err := talkPlatformIdentity(ctx, e.platformFor(t.Subscription.Platform), t.Subscription.Source.Profile)
	if err != nil {
		return err
	}
	if !talkAccountProven(info, t.AccountKey) {
		e.setTalkBlocked(t.ID, talkBlockedAccountChanged)
		return talkError("not_authorized", "钉钉本人账号与发起时不同")
	}
	return e.clearTalkBlocked(t.ID, t.Generation, talkBlockedAccount, talkBlockedAccountChanged)
}
func (e *Engine) actionPlanOwner(item *InboxItem) (dingconfig.SubscriptionConfig, bool) {
	e.pollMu.RLock()
	defer e.pollMu.RUnlock()
	return e.actionPlanOwnerLocked(item)
}
func (e *Engine) actionPlanOwnerLocked(item *InboxItem) (dingconfig.SubscriptionConfig, bool) {
	if item == nil {
		return dingconfig.SubscriptionConfig{}, false
	}
	if item.TalkID != "" {
		t := e.store.Talk(item.TalkID)
		if t == nil || t.Generation != item.TalkGeneration || t.Subscription.ID != item.SubscriptionID {
			return dingconfig.SubscriptionConfig{}, false
		}
		return e.talkActionOwnerLocked(t)
	}
	sub, ok := e.subscriptionForItemLocked(item)
	// 暂停触发不撤销本人批准已有草稿的能力，但不能把旧草稿投递到另一个账号或会话。
	if item.isTimer() && !item.sameRoundSource(sub.Source) {
		return sub, false
	}
	if ok && e.talkOwnsSource(sub) {
		return sub, false
	}
	return sub, ok
}
func (e *Engine) talkOwnsSource(sub dingconfig.SubscriptionConfig) bool {
	for _, t := range e.store.Talks() {
		if !e.talkSourcesEqual(t.Subscription, sub) {
			continue
		}
		if t.Active() {
			return true
		}
		// Expiry stops new App triggers, but it cannot make an ambiguous
		// external write disappear or grant a second automatic writer.
		for _, request := range t.SendRequests {
			if item := e.store.ItemSnapshot(request.ItemID); item != nil && actionPlanHasUnknownDelivery(item) {
				return true
			}
		}
	}
	return false
}
func (e *Engine) talkSourceHasOpenWork(sub dingconfig.SubscriptionConfig, policyID string, w *subWorker) bool {
	if e.talkOwnsSource(sub) {
		return true
	}
	for _, old := range e.store.Talks() {
		if old.Active() || !e.talkSourcesEqual(old.Subscription, sub) {
			continue
		}
		for _, request := range old.SendRequests {
			if item := e.store.ItemSnapshot(request.ItemID); item != nil && actionPlanHasUnknownDelivery(item) {
				return true
			}
		}
	}
	if w != nil && (len(w.pendingMsgs) > 0 || len(w.pendingInstr) > 0 || len(w.pendingExecResults) > 0 || w.pendingReactionAdds > 0 || len(w.deferredReactionAdds) > 0 || len(w.running) > 0 || len(w.waiting) > 0 || w.activeProxy != "" || w.execItem != "") {
		return true
	}
	if policyID == "" {
		return false
	}
	for _, item := range e.store.ListInboxForSubscription(policyID) {
		if talkItemHoldsRoute(item) {
			return true
		}
	}
	// Registry preparation precedes the Inbox active-exec commit. A crash in
	// between must not let another owner take the source before reconciliation.
	e.executionRegistryMu.Lock()
	defer e.executionRegistryMu.Unlock()
	if _, err := os.ReadDir(filepath.Join(e.cfg.Runtime.DataDir, "execution-workspaces")); err != nil && !os.IsNotExist(err) {
		return true
	}
	for _, workspace := range executionWorkspacesFrom(e.cfg) {
		registry, err := loadExecutionRegistry(workspace)
		if err != nil {
			return true
		}
		for _, record := range registry.Sessions {
			if record == nil {
				continue
			}
			owner := record.LastUsedSubscriptionID
			if owner == "" {
				owner = record.OriginSubscriptionID
			}
			if record.Status == "running" && owner == policyID {
				return true
			}
			for _, run := range record.Runs {
				if run.Status == "running" && (run.SubscriptionID == policyID || (run.SubscriptionID == "" && owner == policyID)) {
					return true
				}
			}
		}
	}
	return false
}

func talkItemHoldsRoute(item *InboxItem) bool {
	if item == nil {
		return false
	}
	if item.AsyncExec || len(item.ActiveExecIDs) > 0 || talkAttemptsHoldRoute(item.ActionAttempts, isTerminalStatus(item.Status)) {
		return true
	}
	for _, history := range item.ActionPlanHistory {
		if talkAttemptsHoldRoute(history.Attempts, true) {
			return true
		}
	}
	switch item.Status {
	case StatusPendingReply, StatusFailed:
		return item.ActionPlan != nil || len(item.ActionAttempts) > 0
	case StatusSent, StatusIgnored, StatusSuperseded:
		return false
	default: // Queued/processing/draft and unknown future states fail closed.
		return true
	}
}

func talkAttemptsHoldRoute(attempts []ActionAttempt, terminal bool) bool {
	for _, attempt := range attempts {
		if attempt.DeliveryUncertain || attempt.RecallStatus == ActionDeliveryRecalling || attempt.RecallStatus == ActionDeliveryUnknown {
			return true
		}
		switch attempt.Status {
		case ActionDeliveryPending:
			// Legacy ignored/superseded records retain unclaimed attempts.
			// Terminal outcome bars claim, so these are history, not a writer.
			if !terminal {
				return true
			}
		case ActionDeliverySent, ActionDeliveryRecalled, ActionDeliverySkipped, ActionDeliveryFailed, ActionDeliveryPartialFailed:
		default:
			return true
		}
		if attempt.Todo != nil {
			for _, step := range []TodoActionSubstep{attempt.Todo.Create, attempt.Todo.BackgroundComment, attempt.Todo.Reminder} {
				switch step.Status {
				case ActionSubstepPending:
					if !terminal {
						return true
					}
				case "", ActionSubstepSent, ActionSubstepSkipped, ActionSubstepFailed:
				default:
					return true
				}
			}
		}
	}
	return false
}
