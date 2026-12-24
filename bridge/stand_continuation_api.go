package bridge

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/bridge/eventinbox"
)

// 结算后只保留审计定位信息和摘要指纹，不在事件表另存正文或权限凭证。
type continuationActor struct {
	Scope     string `json:"scope"`
	StandID   string `json:"stand_id"`
	CCID      string `json:"cc_id"`
	ItemID    string `json:"item_id,omitempty"`
	ToStandID string `json:"to_stand_id"`
	ToCCID    string `json:"to_cc_id"`
}

type continuationActivity struct {
	ContinuationReceipt
	FromScope     string      `json:"from_scope"`
	FromStand     string      `json:"from_stand"`
	FromCC        string      `json:"from_cc"`
	ToScope       string      `json:"to_scope"`
	ToStand       string      `json:"to_stand"`
	ToCC          string      `json:"to_cc"`
	Title         string      `json:"title,omitempty"`
	UpdatedAt     time.Time   `json:"updated_at"`
	RoundStatus   InboxStatus `json:"round_status,omitempty"`
	ParentID      string      `json:"parent_id,omitempty"`
	MissionID     string      `json:"mission_id,omitempty"`
	Returned      bool        `json:"returned,omitempty"`
	BlockedItemID string      `json:"blocked_item_id,omitempty"`
	Reason        string      `json:"reason,omitempty"`
}

func (e *Engine) continuationActivities(control continuationControl, recent int) ([]continuationActivity, error) {
	events, err := e.store.EventInbox().ForSource(eventSourceStand, recent)
	if err != nil {
		return nil, err
	}
	entries := make([]continuationActivity, 0, len(events))
	for _, ev := range events {
		var actor continuationActor
		if json.Unmarshal([]byte(ev.Actor), &actor) != nil {
			continue
		}
		entry := continuationActivity{
			ContinuationReceipt: ContinuationReceipt{ID: ev.SourceKey, Kind: ev.Kind, Status: ev.Status, NotBeforeMS: ev.NotBeforeMS},
			FromScope:           actor.Scope, FromStand: actor.StandID, FromCC: actor.CCID,
			ToScope: ev.Scope, ToStand: actor.ToStandID, ToCC: actor.ToCCID, UpdatedAt: ev.UpdatedAt,
		}
		if ev.Status == eventinbox.StatusScheduled || ev.Status == eventinbox.StatusPending {
			p, err := decodePendingContinuation(ev)
			if err != nil || !control.permits(p.Continuation) {
				continue
			}
			entry.Title, entry.MissionID, entry.ParentID = oneLine(p.Message.Content, 180), p.Continuation.MissionID, p.Continuation.ParentID
		} else if ev.Status == eventinbox.StatusDone {
			item := e.store.ItemSnapshot(ev.Outcome)
			if item == nil || item.Continuation == nil || item.SubscriptionMessage == nil {
				continue
			}
			entry.Title = oneLine(item.SubscriptionMessage.Content, 180)
			entry.MissionID, entry.ParentID = item.Continuation.MissionID, item.Continuation.ParentID
			entry.Blocked = item.Status == StatusDraft && item.ActionPlan == nil && item.Error != ""
			if entry.Blocked {
				entry.BlockedItemID = item.ID
				if item.Continuation.Hops <= maxContinuationHops {
					entry.Reason = "接力已停止，请核对原通道和当前权限"
				}
			}
			entry.RoundStatus, entry.UpdatedAt = item.Status, item.UpdatedAt
			if ev.Kind == continuationDelegate {
				entry.Returned = e.continuationReturned(ev.SourceKey)
			}
		}
		if ev.Status == eventinbox.StatusFailed {
			switch ev.Error {
			case "expired before it was processed":
				entry.Reason = "已超过恢复窗口"
			case errContinuationChanged.Error():
				entry.Reason = "原通道已停用或变更"
			case errContinuationClosed.Error():
				entry.Reason = "对应的委托已回传或结束"
			default:
				entry.Reason = "接力未交付，请核对目标和权限"
			}
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

type continuationTarget struct {
	StandID      string `json:"stand_id"`
	Name         string `json:"name"`
	CCID         string `json:"cc_id,omitempty"`
	Conversation string `json:"conversation,omitempty"`
	Folder       string `json:"folder,omitempty"`
}

// 只列本机可寻址的 Stand 和可用 CC，不向 Agent 暴露其他对话的正文、规则、工作区路径或凭证。
func (e *Engine) continuationTargets(r ContinuationRequest, capability string, owner bool) ([]continuationTarget, error) {
	ws := e.ccWorkspace()
	if ws == nil {
		return nil, errContinuationChanged
	}
	stands, err := ws.Stands()
	if err != nil {
		return nil, err
	}
	rules, err := e.store.ListCC(CCFilter{SourceKind: CCSourceConversation})
	if err != nil {
		return nil, err
	}
	actor, release, err := e.leaseMissionActor(r.ProxySubscriptionID, capability, owner)
	if err != nil {
		return nil, err
	}
	defer release()
	var from continuationAddress
	if !owner || r.FromCC != "" || r.FromStand != "" {
		from, _, err = e.continuationOrigin(r, actor, owner, false)
		if err != nil {
			return nil, err
		}
	}
	source, _ := e.rawSubscriptionLocked(from.Scope)
	canCross := source.EffectiveAllowCrossSubscriptionCoordination(e.cfg.Runtime) || source.IsGlobalAgent() && (owner || actor.GlobalAuthority)
	names := make(map[string]string)
	targets := []continuationTarget{}
	for _, stand := range stands {
		names[stand.ID] = stand.Name
		if standChatCCID(stand.ID) != from.CCID {
			targets = append(targets, continuationTarget{StandID: stand.ID, Name: stand.Name})
		}
	}
	for _, rule := range rules {
		if rule.State != CCStateActive || rule.ID == from.CCID || names[rule.StandID] == "" ||
			from.Scope != "" && rule.Source.Ref != from.Scope && !canCross {
			continue
		}
		sub, ok := e.rawSubscriptionLocked(rule.Source.Ref)
		if !ok || !sub.IsEnabled() || e.talkOwnsSource(sub) {
			continue
		}
		targets = append(targets, continuationTarget{StandID: rule.StandID, Name: names[rule.StandID],
			CCID: rule.ID, Conversation: sub.Name, Folder: rule.Folder})
	}
	return targets, nil
}

func continuationAPIError(err error) error {
	switch {
	case errors.Is(err, eventinbox.ErrConflict):
		return httpError{status: http.StatusConflict, msg: "request_id_conflict"}
	case errors.Is(err, errContinuationChanged), errors.Is(err, errContinuationClosed), errors.Is(err, errContinuationDisabled):
		return httpError{status: http.StatusConflict, msg: err.Error()}
	case errors.Is(err, errContinuationInvalid):
		return httpError{status: http.StatusBadRequest, msg: errContinuationInvalid.Error()}
	case errors.Is(err, errContinuationDenied):
		return httpError{status: http.StatusForbidden, msg: errContinuationDenied.Error()}
	default:
		return missionAPIError(err)
	}
}

func (s *Server) handleContinuationCommand(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	var req ContinuationRequest
	if err := decodeMissionInternalJSON(w, r, &req); err != nil {
		return nil, continuationAPIError(errContinuationInvalid)
	}
	capability := strings.TrimSpace(r.Header.Get(ProxyTurnCapabilityHeader))
	identity := strings.TrimSpace(r.Header.Get(ProxySubscriptionHeader))
	owner := capability == "" && identity == ""
	if owner {
		if err := requireLocalOwnerControl(r, s.ownerControlToken); err != nil {
			return nil, err
		}
		if req.ProxySubscriptionID != "" {
			return nil, continuationAPIError(errContinuationDenied)
		}
	} else if identity == "" || capability == "" || req.ProxySubscriptionID != identity || req.FromCC != "" || req.FromStand != "" {
		return nil, continuationAPIError(errContinuationDenied)
	}
	op := strings.TrimPrefix(r.URL.Path, "/api/internal/continuation/")
	switch op {
	case "targets":
		list, err := s.engine.continuationTargets(req, capability, owner)
		if err != nil {
			return nil, continuationAPIError(err)
		}
		return map[string]any{"targets": list}, nil
	case "pending":
		control, release, err := s.engine.continuationSourceForControl(req, capability, owner)
		if err != nil {
			return nil, continuationAPIError(err)
		}
		defer release()
		list, err := s.engine.continuationActivities(control, 0)
		if err != nil {
			return nil, continuationAPIError(err)
		}
		return map[string]any{"entries": list}, nil
	case "cancel":
		if err := s.engine.CancelContinuationWake(req, capability, owner); err != nil {
			return nil, continuationAPIError(err)
		}
		return map[string]any{"id": req.ID, "status": eventinbox.StatusCancelled}, nil
	case "send", "reply", "wake":
		receipt, err := s.engine.SubmitContinuation(r.Context(), op, req, capability, owner)
		if err != nil {
			return nil, continuationAPIError(err)
		}
		return receipt, nil
	default:
		return nil, httpError{status: http.StatusNotFound, msg: "接力操作不存在"}
	}
}

// 控制台只读活动或取消尚未领取的等待。不能在这里伪造 Proxy 委托。
func (s *Server) handleContinuationActivity(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.checkManagement(r, checkpoint.OpContinuationManage); err != nil {
		return nil, err
	}
	if r.URL.Path == "/api/continuations" && r.Method == http.MethodGet {
		list, err := s.engine.continuationActivities(continuationControl{}, 100)
		if err != nil {
			return nil, continuationAPIError(err)
		}
		return map[string]any{"entries": list}, nil
	}
	id, rest := splitAPIPath(r.URL.Path, "/api/continuations/")
	if id == "" || rest != "cancel" || r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	if err := s.engine.CancelContinuationWake(ContinuationRequest{ID: id}, "", true); err != nil {
		return nil, continuationAPIError(err)
	}
	return map[string]any{"id": id, "status": eventinbox.StatusCancelled}, nil
}
