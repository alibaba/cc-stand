package bridge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/bridge/eventinbox"
)

func (e *Engine) currentUI(u *UISurface) bool {
	if u.ChatSession != "" {
		chat, ok, err := e.store.GetStandChat(u.StandID)
		if err != nil || !ok || chat.SessionID != u.ChatSession || u.SubscriptionID != standChatScopeID(u.StandID) {
			return false
		}
		_, err = e.standChatWorkspace(u.StandID)
		return err == nil
	}
	if _, chat := standChatScopeStand(u.SubscriptionID); chat {
		return false
	}
	sub, ok := e.subscription(u.SubscriptionID)
	if !ok || !sub.IsEnabled() {
		return false
	}
	if u.CCID == "" {
		return sub.CCID == ""
	}
	b, ok := e.ccBinding(u.CCID)
	return ok && b.broken == "" && b.rule.State == CCStateActive && b.rule.StandID == u.StandID &&
		b.rule.Source.Ref == u.SubscriptionID && b.rule.Source.Kind == CCSourceConversation
}

func (e *Engine) uiInstance(id string) (*UISurface, error) {
	return e.uiView(id, "")
}

func (e *Engine) uiView(id, participant string) (*UISurface, error) {
	if id == "" {
		return nil, uiInvalid("缺少 instance_id")
	}
	list, err := e.store.uiSurfaces("", id, participant)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 || !e.currentUI(&list[0]) {
		return nil, uiGone()
	}
	return &list[0], nil
}

// 本人使用管理检查点。Proxy 只能在当前处理通道内读取和发布界面，
// 渲染器回传的轮次只可更新触发它的实例。
func (s *Server) uiCaller(r *http.Request, op checkpoint.Operation) (*InboxItem, error) {
	f := requestFacts{server: s, request: r}
	if !f.TurnCapability() && !f.AgentIdentity() {
		return nil, s.checkManagement(r, op)
	}
	if op == checkpoint.OpUIAction || !f.TurnCapability() || !f.AgentIdentity() {
		return nil, httpError{status: 403, msg: "需要本人操作或有效轮次"}
	}
	e := s.engine
	turn := e.activeProxyContextForSubscription(f.identity())
	if turn.ItemID == "" || turn.Revision < 1 || !e.proxyTurnCapabilityMatches(f.identity(), turn.ItemID, f.capability()) {
		return nil, httpError{status: 403, msg: "轮次已结束"}
	}
	item := e.store.ItemSnapshot(turn.ItemID)
	if item == nil || item.SubscriptionID != proxyBindingScope(f.identity()) || item.CurrentRevision() != turn.Revision ||
		item.UserInterrupted || item.Status != StatusProcessing || item.continuationInternalOnly() || item.scriptAlert() ||
		item.ControlOnly && item.UIActor == "" {
		return nil, httpError{status: 403, msg: "当前轮次不能操作控制台界面"}
	}
	return item, nil
}

func uiInTurn(u *UISurface, item *InboxItem) bool {
	return item == nil || u.SubscriptionID == item.SubscriptionID && u.CCID == item.CCID &&
		u.StandID == item.StandID && u.ChatSession == item.ChatSession &&
		(item.UIActor == "" || item.UIInstanceID == u.InstanceID)
}

func (s *Server) handleUISurfaces(w http.ResponseWriter, r *http.Request) (any, error) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	item, err := s.uiCaller(r, checkpoint.OpUIRead)
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	scope, instance := q.Get("subscription_id"), q.Get("instance_id")
	if id := q.Get("stand_id"); id != "" {
		scope = standChatScopeID(id)
	}
	participant := "owner"
	if item != nil {
		participant = ""
		if scope != "" && scope != item.SubscriptionID {
			return nil, httpError{status: 403, msg: "只能读取当前轮次的界面"}
		}
		scope = item.SubscriptionID
	}
	if scope == "" && instance == "" {
		return nil, uiInvalid("请指定 stand_id、subscription_id 或 instance_id")
	}
	list, err := s.engine.store.uiSurfaces(scope, instance, participant)
	if err != nil {
		return nil, err
	}
	visible := []UISurface{}
	for _, u := range list {
		if uiInTurn(&u, item) && s.engine.currentUI(&u) && (scope == "" || u.SubscriptionID == scope) {
			visible = append(visible, u)
		}
	}
	return map[string]any{"surfaces": visible}, nil
}

func (e *Engine) uiCreateScope(req UIEmitRequest, item *InboxItem) (UISurface, error) {
	if item != nil {
		return UISurface{SubscriptionID: item.SubscriptionID, StandID: item.StandID, CCID: item.CCID,
			ChatSession: item.ChatSession, ItemID: item.ID}, nil
	}
	if (req.StandID == "") == (req.SubscriptionID == "") {
		return UISurface{}, uiInvalid("请指定一个 Stand 或订阅")
	}
	if req.StandID != "" {
		chat, err := e.StandChat(req.StandID)
		if err != nil {
			return UISurface{}, uiGone()
		}
		return UISurface{SubscriptionID: standChatScopeID(req.StandID), StandID: req.StandID,
			CCID: standChatCCID(req.StandID), ChatSession: chat.SessionID}, nil
	}
	sub, ok := e.subscription(req.SubscriptionID)
	if !ok || !sub.IsEnabled() {
		return UISurface{}, uiGone()
	}
	scope := UISurface{SubscriptionID: sub.ID, CCID: sub.CCID}
	if b, ok := e.ccBinding(sub.CCID); ok {
		scope.StandID = b.rule.StandID
	}
	return scope, nil
}

func (s *Server) handleUIEmit(_ http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	item, err := s.uiCaller(r, checkpoint.OpUIEmit)
	if err != nil {
		return nil, err
	}
	var req UIEmitRequest
	if err := decodeStrictInternalJSON(r, &req); err != nil {
		return nil, uiInvalid("无效的界面请求")
	}
	kind, body, err := parseUIMessage(req.Message, false)
	if err != nil {
		return nil, err
	}
	caller := "owner"
	if item != nil {
		caller = item.ID
		if req.StandID != "" || req.SubscriptionID != "" {
			return nil, httpError{status: 403, msg: "轮次不能另选界面归属"}
		}
		if item.UIActor != "" && (req.InstanceID != item.UIInstanceID || kind == "createSurface" || kind == "deleteSurface") {
			return nil, httpError{status: 403, msg: "当前轮次只能更新原界面"}
		}
	}
	var u UISurface
	id := uiString(body, "surfaceId")
	if kind == "createSurface" {
		if req.InstanceID != "" || req.Version != 0 || strings.TrimSpace(id) == "" || strings.TrimSpace(req.Summary) == "" {
			return nil, uiInvalid("创建界面需要 surfaceId 和 summary，由服务端分配 instance_id 和 version")
		}
		u, err = s.engine.uiCreateScope(req, item)
		if err != nil {
			return nil, err
		}
		if !s.engine.currentUI(&u) {
			return nil, uiGone()
		}
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return nil, err
		}
		u.InstanceID, u.SurfaceID = hex.EncodeToString(nonce[:]), id
		u.SubmitActions = req.SubmitActions
	} else {
		if req.SubmitActions != nil {
			return nil, uiInvalid("只能在创建界面时指定 submit_actions")
		}
		if req.InstanceID == "" || req.Version < 1 {
			return nil, uiInvalid("更新或删除界面需要 instance_id 和 version")
		}
		if kind == "deleteSurface" {
			// 删除后不再有对话快照，以原实例和调用者查找删除回执。
			caller += ":delete:" + req.InstanceID
		}
		current, err := s.engine.uiInstance(req.InstanceID)
		if err == uiGone() && kind == "deleteSurface" && req.OperationID != "" {
			return s.engine.store.uiDeleteReceipt(caller, req, id)
		}
		if err != nil {
			return nil, err
		}
		if !uiInTurn(current, item) {
			return nil, httpError{status: 403, msg: "只能更新当前轮次的界面"}
		}
		if id != "" && current.SurfaceID != id || req.StandID != "" && current.StandID != req.StandID ||
			req.SubscriptionID != "" && current.SubscriptionID != req.SubscriptionID {
			return nil, uiConflict()
		}
		u = *current
	}
	if strings.TrimSpace(req.Summary) != "" {
		u.Summary = req.Summary
	}
	// 旧版本只允许取回原操作回执。已完成的函数调用不能再按当前快照校验。
	if req.Version == u.Version {
		if err := u.apply(kind, body, req.Message); err != nil {
			return nil, err
		}
	}
	if kind != "deleteSurface" {
		caller += ":" + u.SubscriptionID + ":" + u.CCID + ":" + u.ChatSession
	}
	if item != nil {
		f := requestFacts{server: s, request: r}
		unlock, _, committed, ok := s.engine.lockMissionTurnCapability(f.identity(), item.ID, f.capability())
		if !ok || committed != "" {
			unlock()
			return nil, httpError{status: 403, msg: "轮次已结束，无法发布界面"}
		}
		defer unlock()
	}
	receipt, err := s.engine.store.commitUI(&u, caller, req.OperationID, req.Version, item, nil)
	if err != nil {
		return nil, err
	}
	s.Broadcast("ui_changed", receipt)
	return receipt, nil
}

func (s *Server) handleUIAction(_ http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	if _, err := s.uiCaller(r, checkpoint.OpUIAction); err != nil {
		return nil, err
	}
	var req UIActionRequest
	if err := decodeStrictInternalJSON(r, &req); err != nil {
		return nil, uiInvalid("无效的界面请求")
	}
	return s.applyUIAction(req, nil, "owner")
}

func (s *Server) applyUIAction(req UIActionRequest, invite *uiInvitation, participant string) (any, error) {
	if strings.TrimSpace(req.OperationID) == "" || req.Version < 1 {
		return nil, uiInvalid("操作需要 operation_id 和 version")
	}
	u, err := s.engine.uiInstance(req.InstanceID)
	if err != nil {
		return nil, err
	}
	actor := "owner"
	var action uiAction
	if len(u.SubmitActions) > 0 {
		if participant == "" {
			return nil, uiInvalid("提交表单需要本机参与者标识")
		}
		action.participant = participant
	}
	kind, body, err := parseUIMessage(req.Message, true)
	if err != nil {
		return nil, err
	}
	if target := uiString(body, "surfaceId"); target != "" && target != u.SurfaceID {
		return nil, uiConflict()
	}
	visible := u
	if invite != nil {
		if kind != "action" || invite.instanceID != req.InstanceID {
			return nil, uiInvalid("邀请只允许操作原卡片")
		}
		visible, err = invite.view(u)
		if err != nil {
			return nil, err
		}
		if req.Version == u.Version {
			if err := validatePublicUIInput(visible, req.DataModel); err != nil {
				return nil, err
			}
		}
		actor, action.guestID = "guest:"+invite.guestID, invite.guestID
		// 来客只传操作选择和获准填写的值。事件中不包含卡片的内部上下文。
		req.Message, err = json.Marshal(uiObject{"version": "1.0", "action": uiObject{
			"surfaceId": u.SurfaceID, "name": uiString(body, "name"), "sourceComponentId": uiString(body, "sourceComponentId"),
		}})
		if err != nil {
			return nil, err
		}
	}
	create, err := visible.createBody()
	if err != nil {
		return nil, err
	}
	if kind == "action" {
		action.formAction = action.participant != ""
		// 旧版本的按钮可能已经消失。commitUI 只会返回原回执或版本冲突，
		// 只有基于当前版本的新操作才按这份组件声明校验并提交。
		if req.Version == u.Version {
			if err := validateUIAction(body, create); err != nil {
				return nil, err
			}
		}
	} else {
		actor = "renderer"
		switch kind {
		case "callAgentFunction":
			if slices.Contains(u.PendingCalls, uiString(body, "functionCallId")) && req.Version == u.Version {
				return nil, uiConflict()
			}
			call, _ := body["callFunction"].(uiObject)
			if uiString(call, "@call") != "askStand" {
				return nil, uiInvalid("UNKNOWN_FUNCTION")
			}
			args, _ := call["args"].(uiObject)
			if uiString(args, "question") == "" || uiString(body, "surfaceId") == "" {
				return nil, uiInvalid("INVALID_FUNCTION_CALL")
			}
			// 新一批页面调用开始时，上一批已交付的函数结果不再用于恢复。
			if len(u.PendingCalls) == 0 {
				keep := u.Messages[:1]
				for _, raw := range u.Messages[1:] {
					if k, _, _ := parseUIMessage(raw, false); k != "agentFunctionResponse" {
						keep = append(keep, raw)
					}
				}
				u.Messages = keep
			}
			u.PendingCalls = append(u.PendingCalls, uiString(body, "functionCallId"))
		case "rendererFunctionResponse":
			found := false
			for i, raw := range u.Messages[1:] {
				k, pending, _ := parseUIMessage(raw, false)
				if k == "callRendererFunction" && pending["functionCallId"] == body["functionCallId"] {
					u.Messages = append(u.Messages[:i+1], u.Messages[i+2:]...)
					found = true
					break
				}
			}
			if !found && req.Version == u.Version {
				return nil, uiConflict()
			}
		}
	}
	input := uiInteraction{InstanceID: u.InstanceID, Message: req.Message}
	if create["sendDataModel"] == true {
		input.DataModel = create["dataModel"]
		if kind == "action" && len(req.DataModel) > 0 {
			input.DataModel = req.DataModel
			create["dataModel"] = req.DataModel
			if invite == nil && action.participant == "" {
				if err := u.setBody(create); err != nil {
					return nil, err
				}
			}
		}
		if kind == "action" && slices.Contains(u.SubmitActions, uiString(body, "name")) {
			if len(req.DataModel) == 0 || string(req.DataModel) == "null" {
				return nil, uiInvalid("提交表单需要 data_model")
			}
			var snapshot UISurface
			if err := snapshot.setBody(create); err != nil {
				return nil, err
			}
			action.submission = &UISubmission{
				Version: u.Version, Summary: u.Summary, Action: uiString(body, "name"),
				SourceComponentID: uiString(body, "sourceComponentId"),
				SubmittedAt:       time.Now().UTC(), Messages: snapshot.Messages,
			}
		}
	}
	payload, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	action.event = eventinbox.Event{Source: eventSourceUI, Kind: eventKindUIInteraction, Scope: u.SubscriptionID, Actor: actor, Payload: payload}
	receipt, err := s.engine.store.commitUI(u, u.InstanceID+":"+actor, req.OperationID, req.Version, nil, &action)
	if err != nil {
		return nil, err
	}
	if action.replay {
		return receipt, nil
	}
	s.Broadcast("ui_changed", receipt)
	out, err := s.engine.eventDispatcher().DispatchStored(context.Background(), receipt.EventID)
	if action.submission != nil {
		// 回执只承诺已收件。轮次的处理结果独立于表单的终态。
		if err != nil {
			slog.Warn("ui: 表单已收件，未能派发", "event", receipt.EventID)
		}
		return receipt, nil
	}
	if err != nil {
		return nil, err
	}
	receipt.ItemID = out.Ref
	return receipt, nil
}

type uiInteraction struct {
	InstanceID string          `json:"instance_id"`
	Message    json.RawMessage `json:"message"`
	DataModel  any             `json:"data_model,omitempty"`
}

func markUIActor(item *InboxItem, actor, instanceID string) {
	item.UIInstanceID = instanceID
	if actor == "owner" {
		return
	}
	item.UIActor = actor
	item.ControlOnly, item.ConsoleOrigin = true, false
	item.Instructions[0].OwnerAuthored = false
}
