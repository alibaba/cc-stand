package bridge

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func (item *InboxItem) isTimer() bool {
	return item != nil && item.TimerDueAt != nil
}

// 单聊可能在轮次创建后才从轮询中补全会话 ID。仅定时轮次允许这项补全，收件人和账号必须不变。
func (item *InboxItem) sameRoundSource(current dingconfig.SourceConfig) bool {
	original := item.Source
	if item.isTimer() && original.Type == "user" && strings.TrimSpace(original.TargetOpenID) != "" &&
		original.ConversationID == "" && strings.TrimSpace(current.ConversationID) != "" {
		original.ConversationID = current.ConversationID
	}
	return original == current
}

// 规则暂停只停止新触发。旧轮次仍须属于同一个平台对话、同一个 Stand。
func (item *InboxItem) sameTimerTarget(rule CCRule) bool {
	return item.isTimer() && item.CCStacked && item.CCID == rule.ID && item.StandID == rule.StandID &&
		rule.scheduled() && rule.Source.Ref == item.SubscriptionID && !rule.Takeover
}

func (item *InboxItem) matchesTimer(rule CCRule) bool {
	return item.sameTimerTarget(rule) && rule.State == CCStateActive
}

func (item *InboxItem) timerFollowup() bool {
	if !item.isTimer() {
		return false
	}
	// 未开始的定时任务即使提前收到引导，也必须按新触发复核。
	followup := len(item.Instructions) > 0 && (item.Status == StatusPendingReply || item.DeliveredMsgCount > 0 || item.ConsoleOrigin)
	return followup || len(item.ExecResults) != 0 || len(item.ExecutionProgress) != 0 || item.ExecutionResult != ""
}

// 草稿或已发送后的本人追问会另开控制台轮次，没有原定时消息。
// 执行回传也能继承 ConsoleOrigin，不能凭这个标记把旧执行当成本人新指令。
func (item *InboxItem) timerOwnerFollowup() bool {
	return item.isTimer() && item.ConsoleOrigin && item.OriginItemID == "" && len(queuedOwnerInstructions(item)) > 0
}

// 提醒可以开轮，但不能借用恢复后另一次命中的权限。
func (item *InboxItem) scriptAlert() bool {
	return item != nil && item.ScriptResult != "" && item.ScriptHitEventID == 0
}

func (rule CCRule) allowsRoundActions(item *InboxItem) bool {
	return rule.Source.Kind != CCSourceScript || (item != nil && rule.ScriptRun != nil &&
		item.ScriptHitEventID > 0 && item.ScriptHitEventID == rule.ScriptRun.EventID)
}

// 提交计划和认领投递都须核对同一条 CC。检查异常时只能由本人确认一条回复，
// 恢复监听或再次命中后，旧提醒不能借用新事件的权限。
func (rule CCRule) checkRoundAction(item *InboxItem, action ActionType, manualSingle bool) error {
	if !rule.allows(action) {
		if rule.scheduled() {
			return fmt.Errorf("定时 CC 不允许动作 %q", action)
		}
		return fmt.Errorf("cc %s does not allow action %q", rule.ID, action)
	}
	if rule.allowsRoundActions(item) {
		return nil
	}
	if manualSingle && action == ActionTypeReply && item.scriptAlert() && item.EventID > 0 &&
		rule.ScriptRun != nil && rule.ScriptRun.EventID == item.EventID && !rule.scriptHit() {
		return nil
	}
	if item.scriptAlert() {
		return fmt.Errorf("脚本检查异常仅支持本人回复当前提醒")
	}
	return fmt.Errorf("本次脚本命中已失效")
}

func (item *InboxItem) timerTaskCurrent(rule CCRule) bool {
	if !item.matchesTimer(rule) {
		return false
	}
	if item.timerOwnerFollowup() {
		return true
	}
	// 执行回传自身不是由收件箱事件开轮，复核时沿用最初的业务命中。
	eventID := item.EventID
	if item.ScriptHitEventID != 0 {
		eventID = item.ScriptHitEventID
	}
	return rule.acceptsTimerResult(eventID, *item.TimerDueAt, item.ScriptResult) &&
		strings.HasPrefix(item.Message.ID, "proactive-timer-") && item.Message.Content == rule.Prompt
}

// 调用方持有 Store.mu。提交和认领动作前读取同一份最新规则，不信任运行中的会话快照。
// fn 可能首次写入动作计划或将其标记为本人已批准，必须校验变更后的候选轮次。
func (s *Store) mutateTimerActionLocked(item *InboxItem, policy *string, fn func(*InboxItem)) error {
	if s.db == nil {
		return ErrStoreClosed
	}
	rule, found, err := getCCTx(s.db.db, item.CCID)
	if err != nil {
		return err
	}
	if !found || !item.sameTimerTarget(rule) {
		return fmt.Errorf("定时 CC 已删除或改派，无法继续外发")
	}
	if policy != nil {
		*policy = rule.EffectiveSendPolicy()
	}
	// 本人发送提醒时预检失败会留下未批准的草稿。允许编辑已有草稿，
	// 但不能据此创建计划或把任何动作从 pending 推进到 sending。
	editingAlert := item.scriptAlert() && item.Status == StatusDraft && !item.ActionPlanApproved &&
		item.ActionPlan != nil && actionAttemptsAllPending(item.ActionAttempts)
	fn(item)
	// 草稿的生成和编辑不产生外发。只有自动认领投递时才要求原任务仍然有效。
	if !item.ActionPlanApproved && actionPlanHasSendingDelivery(item) && !item.timerTaskCurrent(rule) {
		return fmt.Errorf("定时 CC 已变更或暂停，无法自动外发")
	}
	if plan := item.ActionPlan; plan != nil {
		pendingEdit := editingAlert && item.Status == StatusDraft && actionAttemptsAllPending(item.ActionAttempts)
		manualSingle := len(plan.Actions) == 1 && (item.ActionPlanApproved || pendingEdit)
		for _, action := range plan.Actions {
			if err := rule.checkRoundAction(item, action.Type, manualSingle); err != nil {
				return err
			}
		}
	}
	return nil
}

// 只撤销同一计划中尚未投递的批准。已投递的记录不变，发送中、结果未知或失败的动作走原有恢复流程。
func (e *Engine) restorePendingTimerDraft(itemID, planID string) {
	e.updateItem(itemID, func(i *InboxItem) {
		if i.Status != StatusProcessing || i.UserInterrupted || i.ActionPlan == nil || i.ActionPlan.PlanID != planID ||
			actionPlanHasUnknownDelivery(i) || actionPlanHasDefiniteFailure(i) {
			return
		}
		for _, attempt := range i.ActionAttempts {
			if attempt.Status == ActionDeliveryPending {
				i.Status, i.ActionPlanApproved = StatusDraft, false
				i.Error, i.UpdatedAt = "定时 CC 动作未发出，请检查当前权限和平台状态", time.Now()
				return
			}
		}
	})
}

// 只接受仍在当前计划上的时刻。改了要求或执行者不影响尚未开轮的计划点。
func timerIncludesDue(rule CCRule, due time.Time) bool {
	schedule, err := timerSchedule(rule)
	return err == nil && schedule.Next(due.Add(-time.Nanosecond)).Equal(due)
}

func (e *Engine) timerSubscription(scope string) (dingconfig.SubscriptionConfig, bool) {
	e.pollMu.RLock()
	defer e.pollMu.RUnlock()
	sub, reason := e.timerEligibilityLocked(scope)
	return sub, reason == ""
}

func (e *Engine) timerEligibilityLocked(scope string) (dingconfig.SubscriptionConfig, string) {
	sub, ok := e.timerSubscriptionLocked(scope)
	if !ok || !sub.IsEnabled() || !e.cfg.Runtime.ScheduleEnabled || e.cleanupPending.Load() {
		return sub, "skipped:disabled"
	}
	if e.talkOwnsSource(sub) {
		return sub, "skipped:talk"
	}
	return sub, ""
}

// 首次开轮和插件动作检查当前配置。追问和执行回传不代表一次新的到期。
func (e *Engine) timerRoundValid(item *InboxItem, rule CCRule) bool {
	if !item.timerTaskCurrent(rule) || (rule.EffectiveSendPolicy() != item.SendPolicy && !item.timerOwnerFollowup()) {
		return false
	}
	sub, ok := e.timerSubscription(item.SubscriptionID)
	return ok && item.sameRoundSource(sub.Source)
}

// 本人恢复时会清除停止结果。旧事件不能唤起恢复后的监测，也不能当成普通定时任务。
// 脚本首次登记即检查，用已提交的事件 ID 复核。普通定时任务按计划时刻复核。
func (rule CCRule) acceptsTimerResult(eventID int64, due time.Time, summary string) bool {
	if rule.Source.Kind == CCSourceTimer {
		return summary == "" && timerIncludesDue(rule, due)
	}
	return rule.Source.Kind == CCSourceScript && rule.ScriptRun != nil && eventID > 0 &&
		rule.ScriptRun.EventID == eventID && summary != ""
}

// openTimerRound 是 cron/timer 的唯一开轮入口。只用事件定位规则和计划点，
// 执行者、交办内容和动作边界全部来自这次读到的同一条 CC。
func (e *Engine) openTimerRound(ctx context.Context, eventID int64, scope string, p timerEventPayload) (dispatch.Outcome, error) {
	rule, found, err := e.store.GetCC(p.CCID)
	if err != nil {
		return dispatch.Outcome{}, err
	}
	if !found || !rule.acceptsTimerResult(eventID, p.DueAt, p.ScriptResult) || rule.Source.Ref != scope ||
		rule.State != CCStateActive || rule.Takeover {
		return dispatch.Outcome{Ref: "skipped:rule"}, nil
	}
	e.pollMu.RLock()
	base, reason := e.timerEligibilityLocked(scope)
	e.pollMu.RUnlock()
	if reason != "" {
		return dispatch.Outcome{Ref: reason}, nil
	}
	ws := e.ccWorkspace()
	if ws == nil {
		return dispatch.Outcome{Ref: "skipped:workspace"}, nil
	}
	b := resolveCC(ccTreeView(ws), rule)
	if b.broken != "" {
		return dispatch.Outcome{Ref: "skipped:stand"}, nil
	}
	sub := deriveCCSub(base, b)
	sender := "定时 CC"
	if rule.Source.Kind == CCSourceScript {
		sender = "脚本 CC"
	}
	msgID := fmt.Sprintf("proactive-timer-%d", eventID)
	item := newRoundItem(sub, []platformapi.Message{{
		ID: msgID, OpenMessageID: msgID, Sender: sender, Content: rule.Prompt,
		CreateTime: p.DueAt.Local().Format("2006-01-02 15:04:05"),
	}}, nil)
	item.EventID, item.TimerDueAt = eventID, &p.DueAt
	item.ScriptResult = scriptSummary(rule)
	if rule.scriptHit() {
		item.ScriptHitEventID = eventID
		item.ScriptMessage = p.ScriptMessage
	}
	item.bindTriggeredCC(&rule)
	sub.Lane = itemLane(item)
	w := e.workerFor(sub)
	start, accepted, err := w.claimTimerRound(ctx, item)
	if err != nil {
		return dispatch.Outcome{}, err
	}
	if !accepted {
		return dispatch.Outcome{Ref: "skipped:busy"}, nil
	}
	e.emit("inbox_created", item)
	if start {
		if e.skipProactiveProcessingForTest {
			w.endRound(item.ID)
		} else {
			w.launchClaimedRound(sub, item.ID)
		}
	}
	return dispatch.Outcome{Ref: item.ID}, nil
}

// 脚本一旦停止，业务结果和异常提醒都只入箱一次。恢复后上一轮可能还在收尾，下一条结果要排队。
// 其余计划点仍忙时跳过，异步执行即使已让出 worker 也算忙。
func (w *subWorker) claimTimerRound(ctx context.Context, item *InboxItem) (start, accepted bool, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.engine.store
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return false, false, dispatch.ErrDeferred
	}
	if item.ScriptResult == "" {
		if len(w.running) != 0 || len(w.waiting) != 0 || w.execItem != "" {
			return false, false, nil
		}
		for _, prev := range s.state.Inbox {
			if prev != nil && prev.CCID == item.CCID && (prev.Status == StatusQueued || prev.Status == StatusProcessing ||
				prev.AsyncExec || len(prev.ActiveExecIDs) != 0) {
				return false, false, nil
			}
		}
	}
	inserted, err := s.insertItemLocked(item)
	if err != nil || !inserted {
		return false, false, err
	}
	return w.beginRoundLocked(item.ID), true, nil
}
