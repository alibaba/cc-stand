package bridge

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/dingconfig"
)

type consoleTarget struct {
	TaskID  string `json:"task_id,omitempty"`
	CCID    string `json:"cc_id"`
	StandID string `json:"stand_id"`
	Version string `json:"binding_version"`
}

// ccVersion 用于识别选人后已变更的 CC，权限由服务端另行校验。
func ccVersion(rule CCRule) string {
	return routingFingerprint(rule)
}

type ccChoice struct {
	CCRule
	ScriptStatus     string       `json:"script_status,omitempty"`
	ScriptDetail     string       `json:"script_detail,omitempty"`
	ScriptFailures   int          `json:"script_failures,omitempty"`
	ScriptDiagnostic string       `json:"script_diagnostic,omitempty"`
	NextAt           *time.Time   `json:"next_at,omitempty"`
	DisabledReason   string       `json:"disabled_reason,omitempty"`
	Version          string       `json:"binding_version"`
	Unavailable      bool         `json:"unavailable,omitempty"`
	ActiveTask       *consoleTask `json:"active_task,omitempty"`
}

type consoleTask struct {
	ID      string `json:"id"`
	Summary string `json:"summary"`
}

func (e *Engine) consoleCCChoice(rule CCRule) ccChoice {
	choice := ccChoice{CCRule: rule, Version: ccVersion(rule)}
	if rule.scheduled() {
		choice.NextAt, choice.DisabledReason = e.timerNextAt(rule, time.Now())
		choice.Unavailable = choice.DisabledReason != ""
		if rule.Source.Kind == CCSourceScript {
			e.scriptChoice(&choice, rule)
		}
		return choice
	}
	b, ok := e.ccBinding(rule.ID)
	choice.Unavailable = !ok || b.broken != "" || ccVersion(b.rule) != choice.Version
	if choice.Unavailable || rule.Source.Kind != CCSourceConversation {
		return choice
	}
	// 一个处理键至多有一个运行中的 Proxy。已由规则唤醒的任务也可接受本人引导；接力轮次只处理
	// 委托的事，点名交办另开一轮。
	lane := ""
	if !rule.Takeover {
		lane = dispatch.CCLane(rule.ID)
	}
	id := e.activeProxyItemIDForSubscription(dispatch.ProcessingKey(rule.Source.Ref, lane))
	if id == "" {
		return choice
	}
	item := e.store.ItemSnapshot(id)
	if item == nil || item.Continuation != nil || item.CCID != rule.ID || item.StandID != rule.StandID || item.SubscriptionID != rule.Source.Ref ||
		item.Status != StatusProcessing || !canAdoptPendingInputs(item) || !compatibleTarget(item, rule) || itemLane(item) != lane {
		return choice
	}
	summary := item.Message.Content
	if len(item.Instructions) > 0 {
		summary = item.Instructions[0].Content
	}
	choice.ActiveTask = &consoleTask{ID: id, Summary: oneLine(summary, 80)}
	return choice
}

// 定向指令第一次提交和事件重放都校验当前绑定。不可用时禁止回退到接管 Stand。
func (e *Engine) consoleBinding(subID string, t consoleTarget) (ccChoice, error) {
	if t.CCID == "" || t.StandID == "" || t.Version == "" {
		return ccChoice{}, httpError{status: http.StatusBadRequest, msg: "请选择关联的 Stand"}
	}
	sub, ok := e.rawSubscription(subID)
	if !ok || !sub.IsEnabled() || e.cleanupPending.Load() || e.talkOwnsSource(sub) {
		return ccChoice{}, httpError{status: http.StatusConflict, msg: "当前对话不可用"}
	}
	rule, found, err := e.store.GetCC(t.CCID)
	if err != nil {
		return ccChoice{}, err
	}
	if !found || rule.Source.Kind != CCSourceConversation || rule.Source.Ref != subID {
		return ccChoice{}, httpError{status: http.StatusNotFound, msg: "本对话没有这条 CC"}
	}
	choice := e.consoleCCChoice(rule)
	if choice.Unavailable || rule.State != CCStateActive || rule.StandID != t.StandID || t.Version != choice.Version {
		return ccChoice{}, httpError{status: http.StatusConflict, msg: "这条 CC 已变化或不可用，请重新选择"}
	}
	return choice, nil
}

func (e *Engine) targetedConsoleRound(ctx context.Context, subID string, input consoleSubmission) (*InboxItem, error) {
	if input.Target == nil || len(input.ContextIDs) > 5 {
		return nil, httpError{status: http.StatusBadRequest, msg: "请选择关联的 Stand，最多引用五条消息"}
	}
	t := *input.Target
	choice, err := e.consoleBinding(subID, t)
	if err != nil {
		return nil, err
	}
	if t.TaskID != "" && (choice.ActiveTask == nil || choice.ActiveTask.ID != t.TaskID) {
		return nil, httpError{status: http.StatusConflict, msg: "目标任务已变化，请重新选择"}
	}
	if choice.ActiveTask != nil {
		t.TaskID = choice.ActiveTask.ID
	}

	// 此处只冻结本次交办可见的消息 ID，重放不再按时间重新取最近消息。
	ids := input.ContextIDs
	if len(ids) == 0 {
		for _, m := range e.store.LoadMessages(subID, 0, 0, 5) {
			if m.ID != "" && strings.TrimSpace(m.Content) != "" && e.store.SubscriptionCleanupAllowsMessage(subID, m) {
				ids = append(ids, m.ID)
			}
		}
	}
	snippets, err := e.consoleSnippets(subID, ids)
	if err != nil {
		return nil, err
	}
	return e.submitConsoleInstruction(ctx, instructionEventPayload{
		SubscriptionID: subID, Content: input.Content, Attachments: input.Attachments, Target: &t,
		ContextIDs: ids, ContextHash: routingFingerprint(snippets),
	})
}

func (e *Engine) consoleSnippets(subID string, ids []string) ([]string, error) {
	messages := e.store.StoredMessages(subID, ids)
	var snippets []string
	for _, id := range ids {
		msg, found := messages[id]
		if !found || !e.store.SubscriptionCleanupAllowsMessage(subID, msg) {
			return nil, httpError{status: http.StatusNotFound, msg: "引用的消息已不可用或重复"}
		}
		snippets = append(snippets, truncatePromptRunes(sanitizePromptString(msg.Content), 800))
		delete(messages, id)
	}
	return snippets, nil
}

func (e *Engine) prepareTargetedInstruction(payload instructionEventPayload) (dingconfig.SubscriptionConfig, func(*InboxItem), error) {
	subID := payload.SubscriptionID
	t := *payload.Target
	choice, err := e.consoleBinding(subID, t)
	if err != nil {
		return dingconfig.SubscriptionConfig{}, nil, err
	}
	snippets, err := e.consoleSnippets(subID, payload.ContextIDs)
	if err != nil {
		return dingconfig.SubscriptionConfig{}, nil, err
	}
	if routingFingerprint(snippets) != payload.ContextHash {
		return dingconfig.SubscriptionConfig{}, nil, httpError{status: http.StatusConflict, msg: "引用的消息已经变化"}
	}
	base, ok := e.rawSubscription(subID)
	b, loaded := e.ccBinding(t.CCID)
	if !ok || !loaded || ccVersion(b.rule) != t.Version {
		return dingconfig.SubscriptionConfig{}, nil, httpError{status: http.StatusConflict, msg: "目标已变化，请重新选择"}
	}
	sub := deriveCCSub(base, b)
	sub.AgentRole, sub.OwnerName = dingconfig.AgentRoleStandard, ""
	return sub, func(item *InboxItem) {
		item.CCID, item.StandID, item.CCStacked = t.CCID, t.StandID, !choice.Takeover
		item.CCVersion = t.Version
		item.ConsoleTargetTaskID = t.TaskID
		item.ConsoleContext = snippets
		item.SendPolicy = choice.EffectiveSendPolicy()
	}, nil
}

func compatibleTarget(item *InboxItem, rule CCRule) bool {
	return item.CCVersion == "" || (item.CCID == rule.ID && item.SubscriptionID == rule.Source.Ref &&
		rule.Source.Kind == CCSourceConversation && item.StandID == rule.StandID && item.CCStacked != rule.Takeover &&
		rule.State == CCStateActive && item.CCVersion == ccVersion(rule))
}
