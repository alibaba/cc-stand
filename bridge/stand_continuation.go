package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/bridge/eventinbox"
	"github.com/alibaba/cc-stand/dingconfig"
)

const (
	continuationIDPrefix = "cont_"
	continuationDelegate = "delegate"
	continuationResult   = "result"
	continuationWake     = "wake"
	maxContinuationHops  = 8
)

var (
	errContinuationInvalid  = errors.New("invalid_continuation_request")
	errContinuationDenied   = errors.New("continuation_forbidden")
	errContinuationChanged  = errors.New("continuation_binding_changed")
	errContinuationClosed   = errors.New("continuation_already_settled")
	errContinuationDisabled = errors.New("continuation_schedule_disabled")
	errContinuationInternal = errors.New("continuation_internal_only")
)

// ContinuationRequest 只接受目标选择和正文。Agent 不能传发起者、回程地址、跳数或权限。
type ContinuationRequest struct {
	ProxySubscriptionID string `json:"proxy_subscription_id,omitempty"`
	FromCC              string `json:"from_cc,omitempty"`
	FromStand           string `json:"from_stand,omitempty"`
	StandID             string `json:"stand_id,omitempty"`
	CCID                string `json:"cc_id,omitempty"`
	Content             string `json:"content,omitempty"`
	MissionID           string `json:"mission_id,omitempty"`
	InReplyTo           string `json:"in_reply_to,omitempty"`
	RequestID           string `json:"request_id,omitempty"`
	At                  string `json:"at,omitempty"`
	After               string `json:"after,omitempty"`
	ID                  string `json:"id,omitempty"`
}

type ContinuationReceipt struct {
	ID          string            `json:"id"`
	Kind        string            `json:"kind"`
	Status      eventinbox.Status `json:"status"`
	NotBeforeMS int64             `json:"not_before_ms,omitempty"`
	Duplicate   bool              `json:"duplicate,omitempty"`
	Blocked     bool              `json:"blocked,omitempty"`
}

// continuationAddress 是一次委托实际选定的本机通道。不能在恢复时重新查找“当前接管”。
type continuationAddress struct {
	Scope   string `json:"scope"`
	CCID    string `json:"cc_id"`
	StandID string `json:"stand_id"`
	Binding string `json:"binding"`
	Route   string `json:"route"`
}

// Continuation 是委托、回传和自唤醒事件共用的接力信息。事件负责交付，
// 轮次保留执行和回程依据。ReturnID 是当前必须内部回传的请求，
// CallerReturnID 用于嵌套委托返回时恢复上一层权限。所有字段都由 bridge 生成。
type Continuation struct {
	ID              string              `json:"id"`
	Kind            string              `json:"kind"`
	From            continuationAddress `json:"from"`
	To              continuationAddress `json:"to"`
	SourceItemID    string              `json:"source_item_id,omitempty"`
	RootID          string              `json:"root_id"`
	ParentID        string              `json:"parent_id,omitempty"`
	ReturnID        string              `json:"return_id,omitempty"`
	CallerReturnID  string              `json:"caller_return_id,omitempty"`
	MissionID       string              `json:"mission_id,omitempty"`
	Hops            int                 `json:"hops"`
	Global          bool                `json:"global,omitempty"`
	NotBeforeMS     int64               `json:"not_before_ms,omitempty"`
	OriginalRequest string              `json:"original_request,omitempty"`
}

type continuationPayload struct {
	Continuation Continuation        `json:"continuation"`
	Message      SubscriptionMessage `json:"message"`
}

func (i *InboxItem) continuationInternalOnly() bool {
	return i != nil && i.Continuation != nil && i.Continuation.ReturnID != ""
}

func continuationRoundID(id string) string { return "stand-" + id }

func continuationDigest(value any) string {
	data, _ := json.Marshal(value)
	return missionDigest(string(data))
}

func continuationRuleVersion(rule CCRule) string {
	return continuationDigest(rule)
}

func continuationAddressFor(sub dingconfig.SubscriptionConfig, rule CCRule) continuationAddress {
	return continuationAddress{Scope: sub.ID, CCID: rule.ID, StandID: rule.StandID,
		Binding: continuationRuleVersion(rule), Route: missionDigest(subscriptionRoutingIdentity(sub))}
}

func (a continuationAddress) matches(rule CCRule) bool {
	if rule.State != CCStateActive || rule.ID != a.CCID || rule.StandID != a.StandID || continuationRuleVersion(rule) != a.Binding {
		return false
	}
	switch rule.Source.Kind {
	case CCSourceChat:
		return rule.Source.Ref == a.StandID && a.Scope == standChatScopeID(a.StandID) && a.CCID == standChatCCID(a.StandID)
	case CCSourceConversation:
		return rule.Source.Ref == a.Scope
	}
	return false
}

// 调用方持有 pollMu 读锁。独立对话首次需要建立其内部 CC；创建前已验证调用方。
func (e *Engine) resolveContinuationAddress(ccID, standID string, createChat bool) (continuationAddress, error) {
	if (standID == "") == (ccID == "") || e.cleanupPending.Load() {
		return continuationAddress{}, errContinuationInvalid
	}
	var rule CCRule
	var subID string
	if standID != "" {
		ws, err := e.standChatWorkspace(standID)
		if err != nil {
			return continuationAddress{}, errContinuationChanged
		}
		var found bool
		rule, found, err = e.store.GetCC(standChatCCID(standID))
		if err != nil {
			return continuationAddress{}, err
		}
		if !found {
			if !createChat {
				// 未使用过的独立对话可以查询目标和空等待列表，无须为查询创建 CC。
				return continuationAddress{StandID: standID, Scope: standChatScopeID(standID), CCID: standChatCCID(standID)}, nil
			}
			rule, err = e.ensureStandChatCC(ws, standID)
			if err != nil {
				return continuationAddress{}, err
			}
		}
		if rule.Source.Kind != CCSourceChat || rule.StandID != standID {
			return continuationAddress{}, errContinuationChanged
		}
		subID = standChatScopeID(standID)
	} else {
		stored, ok, err := e.store.GetCC(ccID)
		if err != nil {
			return continuationAddress{}, err
		}
		if !ok || stored.Source.Kind != CCSourceConversation {
			return continuationAddress{}, errContinuationChanged
		}
		rule, subID = stored, stored.Source.Ref
	}
	sub, ok := e.rawSubscriptionLocked(subID)
	if !ok || sub.ID != subID || !sub.IsEnabled() || e.talkOwnsSource(sub) {
		return continuationAddress{}, errContinuationChanged
	}
	addr := continuationAddressFor(sub, rule)
	if !addr.matches(rule) {
		return continuationAddress{}, errContinuationChanged
	}
	return addr, nil
}

func (e *Engine) continuationOrigin(r ContinuationRequest, actor missionActor, owner, createChat bool) (continuationAddress, *InboxItem, error) {
	if owner {
		addr, err := e.resolveContinuationAddress(r.FromCC, r.FromStand, createChat)
		return addr, nil, err
	}
	if r.FromCC != "" || r.FromStand != "" {
		return continuationAddress{}, nil, errContinuationDenied
	}
	item := e.store.ItemSnapshot(actor.ItemID)
	if item == nil || item.CCID == "" || item.StandID == "" || item.UserInterrupted ||
		dispatch.ProcessingKey(item.SubscriptionID, itemLane(item)) != r.ProxySubscriptionID {
		return continuationAddress{}, nil, errContinuationDenied
	}
	if item.CurrentRevision() != actor.Revision || isTerminalStatus(item.Status) ||
		item.ActionPlan != nil && !replaceableContinuedActionPlan(item) {
		return continuationAddress{}, nil, errors.New("stale_turn")
	}
	rule, found := e.ccBinding(item.CCID)
	sub, ok := e.rawSubscriptionLocked(item.SubscriptionID)
	if !found || rule.broken != "" || !ok || !sub.IsEnabled() || item.StandID != rule.rule.StandID || e.talkOwnsSource(sub) {
		return continuationAddress{}, nil, errContinuationChanged
	}
	addr := continuationAddressFor(sub, rule.rule)
	if !addr.matches(rule.rule) || (item.Continuation != nil && (item.Continuation.To != addr || item.Continuation.Hops > maxContinuationHops)) {
		return continuationAddress{}, nil, errContinuationChanged
	}
	return addr, item, nil
}

// 仅使用已存在的绑定复核，恢复路径绝不能重建已删除的委托。
func (e *Engine) liveContinuationAddress(a continuationAddress) (dingconfig.SubscriptionConfig, CCRule, error) {
	sub, ok := e.rawSubscriptionLocked(a.Scope)
	if !ok || sub.ID != a.Scope || !sub.IsEnabled() || e.cleanupPending.Load() || e.talkOwnsSource(sub) {
		return sub, CCRule{}, errContinuationChanged
	}
	rule, found, err := e.store.GetCC(a.CCID)
	if err != nil {
		return sub, rule, err
	}
	if !found || !a.matches(rule) || a.Route != missionDigest(subscriptionRoutingIdentity(sub)) {
		return sub, rule, errContinuationChanged
	}
	if _, err := e.standChatWorkspace(a.StandID); err != nil {
		return sub, rule, errContinuationChanged
	}
	return sub, rule, nil
}

func (e *Engine) continuationPolicy(link Continuation) (dingconfig.SubscriptionConfig, CCRule, error) {
	source, _, err := e.liveContinuationAddress(link.From)
	if err != nil {
		return source, CCRule{}, err
	}
	sub, rule, err := e.liveContinuationAddress(link.To)
	if err != nil {
		return sub, rule, err
	}
	facts := checkpoint.ContinuationFacts{
		LocalEndpoints: true, CrossConversation: rule.Source.Kind == CCSourceConversation && source.ID != sub.ID,
		CanCoordinate: (link.Global && source.IsGlobalAgent()) || source.EffectiveAllowCrossSubscriptionCoordination(e.cfg.Runtime),
		Reply:         link.Kind == continuationResult, Wake: link.Kind == continuationWake, ScheduleEnabled: e.cfg.Runtime.ScheduleEnabled, // 关闭定时不影响普通委托。
	}
	if link.ReturnID != "" && link.ReturnID != link.ID {
		// 受托方的等待或子委托结果仍受上游委托约束，不借原 Stand 的其他任务续跑。
		parent := e.store.ItemSnapshot(continuationRoundID(link.ReturnID))
		if parent == nil || parent.UserInterrupted || parent.Continuation == nil || parent.Continuation.Kind != continuationDelegate || parent.Continuation.To != link.To {
			return sub, rule, errContinuationChanged
		}
		if _, _, err := e.liveContinuationAddress(parent.Continuation.From); err != nil {
			return sub, rule, err
		}
	}
	switch link.Kind {
	case continuationDelegate:
		if link.To == link.From || link.ReturnID != link.ID {
			return sub, rule, errContinuationInvalid
		}
	case continuationWake:
		if link.To != link.From {
			return sub, rule, errContinuationDenied
		}
	case continuationResult:
		req := e.store.ItemSnapshot(continuationRoundID(link.ParentID))
		facts.ReplyBound = req != nil && req.Continuation != nil && req.Continuation.Kind == continuationDelegate &&
			req.Continuation.To == link.From && req.Continuation.From == link.To && req.Continuation.MissionID == link.MissionID &&
			req.Continuation.CallerReturnID == link.ReturnID && !req.UserInterrupted
	default:
		return sub, rule, errContinuationInvalid
	}
	if d := checkpoint.CheckContinuation(facts); !d.Allowed {
		if d.Rule == "continuation/schedule-disabled" {
			return sub, rule, errContinuationDisabled
		}
		return sub, rule, errContinuationDenied
	}
	return sub, rule, nil
}

func (r ContinuationRequest) validate(op string, now time.Time) (int64, string, error) {
	if r.ID != "" || len(r.RequestID) > 256 || r.RequestID != strings.TrimSpace(r.RequestID) || len(r.Content) > 64000 || strings.TrimSpace(r.Content) == "" {
		return 0, "", errContinuationInvalid
	}
	if op != continuationWake && (r.At != "" || r.After != "") || op != "send" && (r.StandID != "" || r.CCID != "") ||
		op != "reply" && r.InReplyTo != "" {
		return 0, "", errContinuationInvalid
	}
	switch op {
	case "send":
		if (r.StandID == "") == (r.CCID == "") {
			return 0, "", errContinuationInvalid
		}
	case "reply":
		if r.InReplyTo == "" || r.RequestID != "" {
			return 0, "", errContinuationInvalid
		}
	case continuationWake:
		if (r.At == "") == (r.After == "") {
			return 0, "", errContinuationInvalid
		}
		if r.At != "" {
			at, err := time.Parse(time.RFC3339, r.At)
			if err != nil || at.UnixMilli() <= 0 {
				return 0, "", errContinuationInvalid
			}
			return at.UnixMilli(), at.UTC().Format(time.RFC3339Nano), nil
		}
		delay, err := time.ParseDuration(r.After)
		if err != nil || delay < time.Second {
			return 0, "", errContinuationInvalid
		}
		return now.Add(delay).UnixMilli(), delay.String(), nil
	default:
		return 0, "", errContinuationInvalid
	}
	return 0, "", nil
}

// 所有 hop、权限和回程都从当前轮次和已接收请求推导，调用者不能指定。
func (e *Engine) buildContinuation(op string, r ContinuationRequest, actor missionActor, owner bool, now time.Time) (eventinbox.Event, continuationPayload, error) {
	var ev eventinbox.Event
	var p continuationPayload
	due, timing, err := r.validate(op, now)
	if err != nil {
		return ev, p, err
	}
	from, origin, err := e.continuationOrigin(r, actor, owner, op != "reply")
	if err != nil {
		return ev, p, err
	}
	link := Continuation{From: from, SourceItemID: actor.ItemID, NotBeforeMS: due, Hops: 1, Global: owner || actor.GlobalAuthority, MissionID: r.MissionID}
	if origin != nil && origin.Continuation != nil {
		parent := origin.Continuation
		if op != "reply" && parent.ReturnID != "" && e.continuationReturned(parent.ReturnID) {
			return ev, p, errContinuationClosed
		}
		link.Hops, link.ParentID, link.RootID = parent.Hops+1, parent.ID, parent.RootID
		link.ReturnID = parent.ReturnID
		if op == continuationWake && parent.ReturnID != "" {
			if parent.ID == parent.ReturnID && origin.SubscriptionMessage != nil {
				link.OriginalRequest = truncatePromptRunes(origin.SubscriptionMessage.Content, 2000)
			} else {
				link.OriginalRequest = parent.OriginalRequest
			}
		}
		if op == continuationWake && parent.MissionID != "" {
			if link.MissionID != "" && link.MissionID != parent.MissionID {
				return ev, p, errContinuationDenied
			}
			link.MissionID = parent.MissionID
		}
	}
	switch op {
	case "send":
		link.Kind = continuationDelegate
		link.To, err = e.resolveContinuationAddress(r.CCID, r.StandID, true)
		if err != nil {
			return ev, p, err
		}
		link.CallerReturnID = link.ReturnID
	case "reply":
		original := e.store.ItemSnapshot(continuationRoundID(r.InReplyTo))
		if original == nil || original.Continuation == nil || original.SubscriptionMessage == nil || original.Continuation.Kind != continuationDelegate {
			return ev, p, errContinuationDenied
		}
		req := original.Continuation
		link.OriginalRequest = truncatePromptRunes(original.SubscriptionMessage.Content, 2000)
		if (!owner && link.ReturnID != req.ID) || req.To != from || (r.MissionID != "" && r.MissionID != req.MissionID) {
			return ev, p, errContinuationDenied
		}
		link.Kind, link.To, link.ParentID = continuationResult, req.From, req.ID
		link.MissionID, link.ReturnID, link.RootID = req.MissionID, req.CallerReturnID, req.RootID
		link.Hops = max(link.Hops, req.Hops+1)
	case continuationWake:
		link.Kind, link.To = continuationWake, from
	}
	body := strings.TrimSpace(r.Content)
	hash := continuationDigest([]any{op, from, link.To, link.MissionID, r.InReplyTo, timing, body})
	key := strings.TrimSpace(r.RequestID)
	if key == "" {
		key = hash
	}
	link.ID = continuationIDPrefix + continuationDigest([]string{from.Scope, from.CCID, actor.ItemID, key})[:32]
	if op == "reply" {
		// 同一委托的最终回传只有一个槽位，跨重试和新唤醒轮次均相同。
		link.ID = continuationResultID(r.InReplyTo)
	}
	if op == "send" {
		link.ReturnID = link.ID
	}
	if link.RootID == "" {
		link.RootID = link.ID
	}
	target, _, err := e.continuationPolicy(link)
	if err != nil {
		return ev, p, err
	}
	source, _ := e.rawSubscriptionLocked(from.Scope)
	p.Continuation = link
	p.Message = SubscriptionMessage{
		ID: link.ID, From: from.Scope, To: link.To.Scope, Content: body, MissionID: link.MissionID,
		FromStandID: from.StandID, ToStandID: link.To.StandID,
		InReplyTo: r.InReplyTo, CreatedAt: now, RequestHash: hash,
		SourceEndpoint: missionEndpointRef(source), TargetEndpoint: missionEndpointRef(target),
	}
	data, err := encodeEventPayload(p)
	if err != nil {
		return ev, p, err
	}
	actorData, err := json.Marshal(continuationActor{Scope: from.Scope, StandID: from.StandID, CCID: from.CCID, ItemID: actor.ItemID, ToStandID: link.To.StandID, ToCCID: link.To.CCID})
	if err != nil {
		return ev, p, err
	}
	ev = eventinbox.Event{Source: eventSourceStand, Kind: link.Kind, Scope: link.To.Scope, SourceKey: link.ID,
		Actor: string(actorData), NotBeforeMS: due, Payload: data, RequestHash: hash}
	return ev, p, nil
}

func (e *Engine) continuationReturned(id string) bool {
	return e.store.ItemSnapshot(continuationRoundID(continuationResultID(id))) != nil
}

func continuationResultID(id string) string {
	return continuationIDPrefix + missionDigest(continuationResult, id)[:32]
}

// SubmitContinuation 释放来源轮次和配置读锁后才派发到目标 worker。
func (e *Engine) SubmitContinuation(ctx context.Context, op string, r ContinuationRequest, capability string, owner bool) (ContinuationReceipt, error) {
	var ev eventinbox.Event
	var created bool
	err := func() error {
		if r.StandID != "" || r.FromStand != "" {
			e.ccs.chatMu.Lock()
			defer e.ccs.chatMu.Unlock()
		}
		actor, release, err := e.leaseMissionActor(r.ProxySubscriptionID, capability, owner)
		if err != nil {
			return err
		}
		defer release()
		now := time.Now().UTC()
		event, payload, err := e.buildContinuation(op, r, actor, owner, now)
		if err != nil {
			return err
		}
		ev, created, err = e.store.acceptContinuation(ctx, event, payload, actor, now)
		return err
	}()
	if err != nil {
		return ContinuationReceipt{}, err
	}
	receipt := ContinuationReceipt{ID: ev.SourceKey, Kind: ev.Kind, Status: ev.Status, Duplicate: !created, NotBeforeMS: ev.NotBeforeMS}
	switch ev.Status {
	case eventinbox.StatusPending:
		out, err := e.eventDispatcher().DispatchStored(ctx, ev.ID)
		if err != nil && !errors.Is(err, dispatch.ErrDeferred) {
			return receipt, err
		}
		if out.Status != "" {
			receipt.Status = out.Status
		}
	case eventinbox.StatusFailed:
		return receipt, errContinuationClosed
	}
	if item := e.store.ItemSnapshot(continuationRoundID(ev.SourceKey)); item != nil && item.Continuation != nil {
		receipt.Blocked = item.Continuation.Hops > maxContinuationHops
	}
	if created {
		e.emit("continuation_changed", map[string]string{"id": ev.SourceKey})
	}
	return receipt, nil
}
