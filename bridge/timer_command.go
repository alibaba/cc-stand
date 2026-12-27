package bridge

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// TimerRequest 只允许描述任务。来源对话、Stand 和权限上限均由服务端从本轮取得。
type TimerRequest struct {
	ID              string               `json:"id,omitempty"`
	At              string               `json:"at,omitempty"`
	Cron            string               `json:"cron,omitempty"`
	IntervalSeconds int64                `json:"interval_seconds,omitempty"`
	Prompt          string               `json:"prompt,omitempty"`
	Send            string               `json:"send,omitempty"`
	Script          *dingconfig.CCScript `json:"script,omitempty"`
}

type TimerReceipt struct {
	ID             string                 `json:"id"`
	State          string                 `json:"state"`
	Prompt         string                 `json:"prompt"`
	Schedule       *dingconfig.CCSchedule `json:"schedule"`
	Boundary       *CCBoundary            `json:"boundary"`
	NextAt         *time.Time             `json:"next_at,omitempty"`
	DisabledReason string                 `json:"disabled_reason,omitempty"`
	ScriptStatus   string                 `json:"script_status,omitempty"`
}

// 这里判断本人是否真的在本次输入中发过指令。指令是否要求定时、是否要求发到群里由 Stand 理解。
func timerOwnerInput(sub dingconfig.SubscriptionConfig, item *InboxItem, turn ProxyTurnContext) bool {
	if turn.instrEnd > len(item.Instructions) || item.DeliveredInstrCount < 0 {
		return false
	}
	for i := item.DeliveredInstrCount; i < turn.instrEnd; i++ {
		inst := item.Instructions[i]
		if inst.OwnerAuthored && strings.TrimSpace(inst.Content) != "" {
			return true
		}
	}
	if item.OwnerCommand != nil && item.DeliveredMsgCount == 0 && turn.msgEnd == 1 && len(queuedOwnerInstructions(item)) != 0 {
		return true
	}
	// 「我自己」的普通消息也能交办。只认本次交付的手发触发消息，排除背景和同账号的自动回复。
	if sub.Source.Type != "user" || !isSelfConversation(sub) {
		return false
	}
	messages := item.AllMessages()
	if item.DeliveredMsgCount < 0 || turn.msgEnd > len(messages) {
		return false
	}
	for i := item.DeliveredMsgCount; i < turn.msgEnd; i++ {
		m := messages[i]
		if m.IsSelf && m.AgentSent == platformapi.AgentSentNo && strings.TrimSpace(m.Content) != "" && slices.Contains(item.TriggeredMessageIDs, m.ID) {
			return true
		}
	}
	return false
}

func timerError(status int, message string) error {
	return httpError{status: status, msg: "定时 CC：" + message}
}

func (s *Server) handleTimerCommand(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	op := strings.TrimPrefix(r.URL.Path, "/api/internal/timer/")
	var req TimerRequest
	if err := decodeMissionInternalJSON(w, r, &req); err != nil || !req.valid(op) {
		if req.Script != nil {
			return nil, timerError(http.StatusBadRequest, "脚本 CC 仅支持创建待确认规则，检查间隔为 60 到 86400 秒，发送策略见 timer --help。")
		}
		return nil, timerError(http.StatusBadRequest, "请用 timer --help 核对参数。创建时需要完整任务和一种时间。")
	}
	facts := requestFacts{server: s, request: r}
	e := s.engine
	rules, err := e.applyTimerCommand(r.Context(), op, req, facts.identity(), facts.capability())
	if err != nil {
		return nil, err
	}
	// 轮次校验已结束，释放配置读锁后才能重载和计算下次时间。
	if op == "delete" {
		e.discardCCSession(req.ID)
		e.timerChanged(req.ID)
		return map[string]string{"id": req.ID, "status": "deleted"}, nil
	}
	if op != "list" {
		e.timerChanged(rules[0].ID)
	}
	out := make([]TimerReceipt, 0, len(rules))
	for _, rule := range rules {
		choice := e.consoleCCChoice(rule)
		out = append(out, TimerReceipt{ID: rule.ID, State: rule.State, Prompt: rule.Prompt,
			Schedule: rule.When.Schedule, Boundary: rule.Boundary, NextAt: choice.NextAt,
			DisabledReason: choice.DisabledReason, ScriptStatus: choice.ScriptStatus})
	}
	if op == "list" {
		return map[string]any{"timers": out}, nil
	}
	return out[0], nil
}

// ValidSchedule 供命令和服务端共用，校验是否指定了且仅指定了一种时间。
func (r TimerRequest) ValidSchedule() bool {
	return validTimerChoice(r.At, r.Cron, r.IntervalSeconds)
}

func (r TimerRequest) valid(op string) bool {
	switch r.Send {
	case "", "off", dingconfig.SendPolicyApproval, dingconfig.SendPolicyAuto, dingconfig.SendPolicyAlways:
	default:
		return false
	}
	if r.Script != nil {
		return op == "create" && r.ID == "" && strings.TrimSpace(r.Prompt) != "" &&
			r.At == "" && r.Cron == "" && (r.IntervalSeconds == 0 || r.IntervalSeconds >= 60)
	}
	switch op {
	case "create":
		return r.ID == "" && r.ValidSchedule() && strings.TrimSpace(r.Prompt) != ""
	case "list":
		return r == (TimerRequest{})
	case "pause", "resume", "delete":
		return r.ID != "" && r == (TimerRequest{ID: r.ID})
	case "update":
		if r.At != "" || r.Cron != "" || r.IntervalSeconds != 0 {
			return r.ID != "" && r.ValidSchedule()
		}
		return r.ID != "" && (r.Prompt != "" || r.Send != "")
	}
	return false
}

func (e *Engine) applyTimerCommand(ctx context.Context, op string, req TimerRequest, key, capability string) ([]CCRule, error) {
	actor, release, err := e.leaseMissionActor(key, capability, false)
	if err != nil {
		return nil, timerError(http.StatusForbidden, "需要当前对话的有效 Proxy 轮次，请勿在执行器或轮次结束后调用。")
	}
	defer release()
	item := e.store.ItemSnapshot(actor.ItemID)
	if item == nil || item.Status != StatusProcessing || item.UserInterrupted || item.CurrentRevision() != actor.Revision ||
		item.Continuation != nil || item.SubscriptionMessage != nil || item.ChatSession != "" ||
		dispatch.ProcessingKey(item.SubscriptionID, itemLane(item)) != key {
		return nil, timerError(http.StatusForbidden, "仅接受本人本轮在群聊或单聊中的明确指令，请让本人在对话里直接交办。")
	}
	binding, found := e.ccBinding(item.CCID)
	source := binding.rule
	if item.isTimer() {
		// 定时轮次唯一可做的管理操作是恢复自己的这次业务命中。
		if op != "resume" || req.ID != item.CCID || item.ScriptHitEventID <= 0 || item.ConsoleOrigin ||
			!found || binding.broken != "" || source.Source.Kind != CCSourceScript {
			return nil, timerError(http.StatusForbidden, "只有脚本业务命中后才能恢复本条监听，不能创建或管理其他 CC。")
		}
		sub, reason := e.timerEligibilityLocked(item.SubscriptionID)
		if reason != "" || !item.sameRoundSource(sub.Source) {
			return nil, timerError(http.StatusForbidden, "当前对话已变化或调度已停用，不能恢复监听。")
		}
		stored, err := e.store.resumeScriptHit(ctx, actor.ProxyTurnContext, source)
		if errors.Is(err, errScriptChanged) {
			return nil, timerError(http.StatusConflict, "本次命中已失效或规则已变更，请在 CC 面板核对监听状态。")
		}
		return []CCRule{stored}, err
	}
	sub, ok := e.timerSubscriptionLocked(item.SubscriptionID)
	if !ok || !sub.IsEnabled() || !item.sameRoundSource(sub.Source) || e.talkOwnsSource(sub) {
		return nil, timerError(http.StatusForbidden, "当前对话不可用或已变更，请在原对话重新交办。")
	}
	if !timerOwnerInput(sub, item, actor.ProxyTurnContext) {
		return nil, timerError(http.StatusForbidden, "请由本人在控制台交办，或在「我自己」中直接发送指令。")
	}
	// 使用本轮固定的消息 CC，面板刚放宽的权限不能在旧轮次中使用。写入时再核对当前规则。
	if !found || binding.broken != "" || source.Source.Kind != CCSourceConversation || source.Source.Ref != sub.ID ||
		source.State != CCStateActive || source.StandID != item.StandID || source.Takeover == item.CCStacked || !compatibleTarget(item, source) {
		return nil, timerError(http.StatusForbidden, "这条消息 CC 已变化，请重新选择 Stand。")
	}
	if op == "list" {
		// 回执不明时可以核对同范围的脚本草稿。Agent 只看摘要，不返回源码。
		rules, err := e.store.ListCC(CCFilter{SourceRef: sub.ID, StandID: source.StandID})
		return slices.DeleteFunc(rules, func(rule CCRule) bool {
			return !rule.scheduled()
		}), err
	}

	var old, rule CCRule
	if op == "create" {
		id, err := newCCID()
		if err != nil {
			return nil, err
		}
		rule = CCRule{ID: id, StandID: source.StandID, Folder: conversationFolder(sub.Name),
			Source: CCSource{Kind: CCSourceTimer, Ref: sub.ID}, CreatedBy: "stand:" + source.StandID,
			Boundary: &CCBoundary{AllowedActions: []string{}}}
	} else {
		old, found, err = e.store.GetCC(req.ID)
		if err != nil {
			return nil, err
		}
		if !found || !old.scheduled() || old.Source.Ref != sub.ID || old.StandID != source.StandID {
			return nil, timerError(http.StatusNotFound, "只能管理当前对话交给自己的定时 CC，请用 timer list 核对 ID。")
		}
		if old.Source.Kind == CCSourceScript {
			return nil, timerError(http.StatusForbidden, "脚本 CC 只能由本人在当前对话右侧的 CC 面板里确认和管理。")
		}
		rule = old
	}
	now := time.Now()
	if op != "delete" {
		if err := req.apply(op, &rule, source); err != nil {
			return nil, err
		}
		if err := e.prepareTimerCC(&rule, old, now); err != nil {
			if errors.Is(err, ErrCCInvalid) {
				return nil, timerError(http.StatusBadRequest, strings.TrimPrefix(err.Error(), ErrCCInvalid.Error()+": "))
			}
			return nil, err
		}
	}
	stored, err := e.store.commitStandTimer(actor.ProxyTurnContext, source, old, rule, op == "delete", now)
	return []CCRule{stored}, err
}

func (r TimerRequest) apply(op string, rule *CCRule, source CCRule) error {
	switch op {
	case "pause":
		rule.State = CCStatePaused
		return nil
	case "resume":
		rule.State = CCStateActive
	}
	if r.Script != nil {
		// 本人确认检查脚本后才启用。命中后的权限与普通定时 CC 一起校验。
		rule.Source.Kind, rule.State = CCSourceScript, CCStatePaused
		rule.When.Script = r.Script
		if r.IntervalSeconds == 0 {
			r.IntervalSeconds = 60
		}
	}
	if r.ValidSchedule() {
		rule.When.Schedule = &dingconfig.CCSchedule{OnceAt: r.At, CronExpr: r.Cron, IntervalSeconds: r.IntervalSeconds}
	}
	if r.Prompt != "" {
		rule.Prompt = strings.TrimSpace(r.Prompt)
	}
	if r.Send == "off" {
		rule.Boundary = &CCBoundary{AllowedActions: []string{}}
	} else if r.Send != "" {
		rule.Boundary = &CCBoundary{AllowedActions: []string{string(ActionTypeReply)}, SendPolicy: r.Send}
	}

	// 不能利用原先在面板建好的宽权限规则，绕过本轮动作上限。
	var allowed []string
	if source.Boundary != nil {
		allowed = source.Boundary.AllowedActions
	}
	var requested []string
	if rule.Boundary != nil {
		requested = rule.Boundary.AllowedActions
	}
	if allowed != nil && requested == nil {
		return timerError(http.StatusForbidden, "这条定时 CC 未限制动作。请本人在右侧 CC 面板缩小它的动作范围，或直接在面板管理。")
	}
	for _, action := range requested {
		if !source.allows(ActionType(action)) {
			return timerError(http.StatusForbidden, "当前消息 CC 未授权此动作。请本人在「右侧 CC → 对应消息 CC → 动作」调整。仅向本人汇报时，新建可省略 --send，修改可用 --send off。")
		}
	}
	if sendPolicyRank(rule.EffectiveSendPolicy()) > sendPolicyRank(source.EffectiveSendPolicy()) {
		return timerError(http.StatusForbidden, "发送策略超出当前消息 CC 的权限。请本人在「右侧 CC → 对应消息 CC → 外发」调整。如果本人接受先审批，创建或修改时可用 --send approval。")
	}
	return nil
}

// 校验与写入共用 Store 锁，避免检查后被改派的任务又被旧 Stand 改回或删除。
func (s *Store) commitStandTimer(turn ProxyTurnContext, source, old, rule CCRule, remove bool, now time.Time) (CCRule, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return CCRule{}, err
	}
	defer unlock()
	changed := timerError(http.StatusConflict, "轮次或 CC 已变化，请核对当前要求和 timer list 后再操作。")
	item := s.state.Inbox[turn.ItemID]
	if item == nil || item.UserInterrupted || item.Status != StatusProcessing || item.CurrentRevision() != turn.Revision {
		return CCRule{}, changed
	}
	for id, expected := range map[string]CCRule{source.ID: source, rule.ID: old} {
		live, _, err := getCCTx(db.db, id)
		if err != nil {
			return CCRule{}, err
		}
		if ccVersion(live) != ccVersion(expected) {
			return CCRule{}, changed
		}
	}
	if remove {
		return CCRule{}, db.deleteCCLocked(rule.ID)
	}
	return db.putCCLocked(rule, now, nil)
}
