package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/bridge/eventinbox"
	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// 事件入口（设计见 docs/event-pipeline-design.md）。
//
// 一切会开出新轮次的外部触发，都先成为事件收件箱里的一行，再由派发器交给这里的处理方：
//
//	事件源（消息平台轮询、控制台、定时、插件触发、程序自己）── submit*() ──▶ 收件箱 ──▶ 派发器 ──▶ handle*Event()
//
// 约束（scripts/check-cc-stand-boundary.sh 检查）：
//   - 开新轮次的几个函数（acceptMessage、openConsoleRound、openStandChatRound、openProactiveRound）
//     只在本文件的 handle*Event 里调用。事件源一侧只调用 submit*()，不直接启动处理。
//   - 处理方对同一事件必须可以重放：进程退出时没结束的事件，下次启动会重新交付。
//     消息靠对话已有的消息去重；其余靠轮次上记的 EventID。
//
// 不经过这里的轮次：执行结果与进度的后续轮次、对已有轮次追加引导时溢出的新轮次、跨对话消息的
// 投递、撤回与直发的记录。它们是已有轮次或已提交动作的延续，由轮次和动作那一层自己持久化并恢复。

const (
	// 事件来源：哪一类插件写入的事件。
	eventSourceStand    = "stand"    // 工作区内部委托、回传、一次性唤醒
	eventSourceIM       = "im"       // 消息平台：对话里来了消息
	eventSourceUI       = "ui"       // 控制台界面交互
	eventSourceConsole  = "console"  // 控制台、CLI、TUI 里本人的操作
	eventSourceCron     = "cron"     // 定时任务到期
	eventSourcePlugin   = "plugin"   // 插件触发器检查命中（见 trigger_scheduler.go）
	eventSourceDocument = "document" // 知识库文档变化命中（见 doc_triggers.go）
	eventSourceSystem   = "system"   // 程序自己发起（新对话的开场指令）

	// 事件类型。
	eventKindTimer         = "timer" // 定时 CC 的计划点
	eventKindCCResume      = "cc_resume"
	eventKindMessage       = "message"     // 对话里的一条消息
	eventKindInstruction   = "instruction" // 本人对某个对话下的一条指令
	eventKindUIInteraction = "interaction"
	eventKindStandChat     = "stand_chat" // 本人对某个 Stand 说的一句话
	eventKindProactive     = "proactive"  // 主动发起的一轮（手动、定时、插件触发、本人在对话里发的命令、开场指令）

	// eventReplayWindow：启动时只重新交付这段时间内接收的未结束事件，更早的记为过期。
	// 和轮询补历史的上限（profileCatchupMaxWindow）一致：停机更久之后，不再对旧事件自动开轮次。
	eventReplayWindow = 6 * time.Hour
	// eventRetention：已结束的事件保留多久（排查用），之后删除。
	eventRetention = 7 * 24 * time.Hour
)

// eventPipeline 是引擎里的事件入口：收件箱 + 派发器。按需创建，
// 直接用 &Engine{} 字面量构造的引擎（测试）也能提交事件。
type eventPipeline struct {
	once       sync.Once
	dispatcher *dispatch.Dispatcher
}

func (e *Engine) eventDispatcher() *dispatch.Dispatcher {
	e.events.once.Do(func() {
		var inbox *eventinbox.Inbox
		if e.store != nil {
			inbox = e.store.EventInbox()
		}
		d := dispatch.New(inbox)
		for _, kind := range []string{continuationDelegate, continuationResult, continuationWake} {
			d.Handle(eventSourceStand, kind, e.handleStandContinuationEvent)
		}
		d.Handle(eventSourceCron, eventKindTimer, e.handleTimerEvent)
		d.Handle(eventSourceIM, eventKindMessage, e.handleMessageEvent)
		d.Handle(eventSourceSystem, eventKindCCResume, e.handleRouteResumeEvent)
		d.Handle(eventSourceConsole, eventKindInstruction, e.handleInstructionEvent)
		d.Handle(eventSourceConsole, eventKindStandChat, e.handleStandChatEvent)
		d.Handle(eventSourceUI, eventKindUIInteraction, e.handleUIInteractionEvent)
		for _, source := range []string{eventSourceIM, eventSourceConsole, eventSourceCron, eventSourcePlugin, eventSourceDocument, eventSourceSystem} {
			d.Handle(source, eventKindProactive, e.handleProactiveEvent)
		}
		e.events.dispatcher = d
	})
	return e.events.dispatcher
}

func decodePendingContinuation(ev eventinbox.Event) (continuationPayload, error) {
	var p continuationPayload
	if json.Unmarshal(ev.Payload, &p) != nil || ev.Source != eventSourceStand {
		return p, errContinuationInvalid
	}
	link := p.Continuation
	if !strings.HasPrefix(link.ID, continuationIDPrefix) || link.ID != ev.SourceKey || link.Kind != ev.Kind || link.To.Scope != ev.Scope ||
		p.Message.ID != link.ID || p.Message.RequestHash != ev.RequestHash || p.Message.MissionID != link.MissionID ||
		p.Message.From != link.From.Scope || p.Message.To != link.To.Scope || link.Hops < 1 {
		return p, errContinuationInvalid
	}
	return p, nil
}

func (e *Engine) handleStandContinuationEvent(ctx context.Context, ev eventinbox.Event) (dispatch.Outcome, error) {
	p, err := decodePendingContinuation(ev)
	if err != nil {
		return dispatch.Outcome{}, err
	}
	item, created, err := e.openContinuationRound(ctx, ev.ID, p)
	if err != nil {
		if !permanentContinuationError(err) {
			// 接收已提交，保留原事件。响应和日志不携带底层数据库错误或正文。
			return dispatch.Outcome{}, dispatch.ErrDeferred
		}
		return dispatch.Outcome{}, err
	}
	if created {
		e.emit("inbox_created", item)
	}
	e.activateSubscriptionMessage(item.ID)
	return dispatch.Outcome{Ref: item.ID, Value: item}, nil
}

// RecoverEvents 重新交付上一个进程留下的未结束事件，并清理过期的事件行。
// 启动时调用一次，在 RecoverStaleRounds 之后、开始轮询和接受请求之前。
func (e *Engine) RecoverEvents(ctx context.Context) int {
	d := e.eventDispatcher()
	now := time.Now()
	n, err := d.Recover(ctx, now.Add(-eventReplayWindow))
	if err != nil {
		slog.Warn("event inbox: recover unfinished events", "error", err)
	}
	if inbox := d.Inbox(); inbox != nil {
		if _, _, err := inbox.Prune(now.Add(-eventRetention), time.Time{}); err != nil {
			slog.Warn("event inbox: prune finished events", "error", err)
		}
	}
	return n
}

// PruneEvents 删掉保留期之外的已结束事件，并把早于重放窗口、一直没结束的事件记为过期。
// 由 daemon 的周期任务调用。
func (e *Engine) PruneEvents(now time.Time) {
	if e.store != nil {
		if err := e.store.pruneRoutes(now); err != nil {
			slog.Warn("cc: prune stale route records")
		}
	}
	inbox := e.eventDispatcher().Inbox()
	if inbox == nil {
		return
	}
	if _, _, err := inbox.Prune(now.Add(-eventRetention), now.Add(-eventReplayWindow)); err != nil {
		slog.Warn("event inbox: prune", "error", err)
	}
}

// eventHints 是事件源随提交带给处理方的进程内提示：提交时刻的对话配置快照等。
// 它不落库；重新交付时没有提示，处理方改用当前的配置。
type eventHints struct {
	sub *dingconfig.SubscriptionConfig
}

type eventHintsKey struct{}

func withEventHints(ctx context.Context, hints eventHints) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, eventHintsKey{}, hints)
}

func eventHintsFrom(ctx context.Context) eventHints {
	hints, _ := ctx.Value(eventHintsKey{}).(eventHints)
	return hints
}

func encodeEventPayload(v any) (json.RawMessage, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode event payload: %w", err)
	}
	return data, nil
}

// eventItem 取出交付结果里的轮次。
func eventItem(outcome dispatch.Outcome) *InboxItem {
	item, _ := outcome.Value.(*InboxItem)
	return item
}

// roundForEvent 找这行事件已经开出的轮次（重新交付时用）；没有返回 nil。
func (e *Engine) roundForEvent(ev eventinbox.Event) *InboxItem {
	if ev.ID <= 0 || e.store == nil {
		return nil
	}
	return e.store.ItemForEvent(ev.ID)
}

// ───────────────────────────── 对话里的消息 ─────────────────────────────

type messageEventPayload struct {
	StreamID        int64               `json:"stream_id,omitempty"`
	BindingID       int64               `json:"binding_id,omitempty"`
	SubscriptionID  string              `json:"subscription_id"`
	Message         platformapi.Message `json:"message"`
	VerifiedMention bool                `json:"verified_mention,omitempty"`
}

// messageEventKey 是一条消息在收件箱里的来源侧标识；消息没有 id 时为空（不去重、不重放）。
// @ 验证后的重投和第一次投递是两个事件：它带着第一次没有的证据，要再判断一次触发条件。
func messageEventKey(subID string, msg platformapi.Message, verifiedMention bool) string {
	id := messageHandoffStateKey(msg)
	if id == "" {
		return ""
	}
	key := subID + "\x00" + id
	if verifiedMention {
		key += "\x00mention"
	}
	return key
}

// submitMessage 把对话里的一条消息写入事件收件箱。事件源（轮询）调用它，不直接开轮次。
func (e *Engine) submitMessage(ctx context.Context, sub dingconfig.SubscriptionConfig, msg platformapi.Message, verifiedMention bool) error {
	payload, err := encodeEventPayload(messageEventPayload{SubscriptionID: sub.ID, Message: msg, VerifiedMention: verifiedMention})
	if err != nil {
		return err
	}
	// 消息由事件源自己去重（Seen、对话的消息索引），同一条消息可能合法地再交付一次（附件补全后重投），
	// 所以用 PutAgain：收件箱只负责「接收了、还没落到轮次上」这段的持久性。
	_, err = e.eventDispatcher().Submit(withEventHints(ctx, eventHints{sub: &sub}), eventinbox.Event{
		Source:    eventSourceIM,
		Kind:      eventKindMessage,
		SourceKey: messageEventKey(sub.ID, msg, verifiedMention),
		Scope:     sub.ID,
		Actor:     firstNonEmpty(msg.SenderOpenID, msg.SenderUserID, msg.Sender),
		Payload:   payload,
	}, eventinbox.PutAgain)
	return err
}

func (e *Engine) handleMessageEvent(ctx context.Context, ev eventinbox.Event) (dispatch.Outcome, error) {
	var payload messageEventPayload
	if err := json.Unmarshal(ev.Payload, &payload); err != nil {
		return dispatch.Outcome{}, fmt.Errorf("decode message event: %w", err)
	}
	sub, ok := dingconfig.SubscriptionConfig{}, false
	if hinted := eventHintsFrom(ctx).sub; hinted != nil {
		sub, ok = *hinted, true
	} else if live, found := e.rawSubscription(payload.SubscriptionID); found && live.IsEnabled() {
		// 重新交付：按当前的对话配置处理；对话已经删除或停用时这条消息不再处理。
		sub, ok = live, true
	}
	if !ok {
		return dispatch.Outcome{Status: eventinbox.StatusDone, Ref: "dropped: conversation is gone or disabled"}, nil
	}
	if payload.StreamID != 0 {
		p, err := e.store.archiveProgress(payload.SubscriptionID)
		if err != nil {
			return dispatch.Outcome{}, err
		}
		if p.id != payload.StreamID || p.binding != payload.BindingID {
			return dispatch.Outcome{Ref: "dropped: conversation changed"}, nil
		}
	}
	var held bool
	err := retryRouteStorage(ctx, func() error {
		var err error
		held, err = e.acceptMessage(sub, payload.Message, payload.VerifiedMention)
		return err
	})
	if err != nil {
		// 消息已经记为收过，平台不会再给一次；事件留在 pending，由 retryPendingMessages 重新交付。
		return dispatch.Outcome{}, fmt.Errorf("%w: persist route handoff: %w", dispatch.ErrDeferred, err)
	}
	if held && messageHandoffStateKey(payload.Message) != "" {
		// 还在对话的聚合窗或待领养上下文里，没有落到轮次上；落上去之后由 settleMessageEvents 结束。
		return dispatch.Outcome{Status: eventinbox.StatusHeld}, nil
	}
	return dispatch.Outcome{Status: eventinbox.StatusDone}, nil
}

func (e *Engine) handleRouteResumeEvent(_ context.Context, ev eventinbox.Event) (dispatch.Outcome, error) {
	if ev.Actor != "bridge" || ev.Scope == "" {
		return dispatch.Outcome{}, fmt.Errorf("cc: invalid internal delivery")
	}
	return dispatch.Outcome{}, e.drainRoutes(ev.Scope)
}

// settleMessageEvents 在一批消息落到某个轮次上之后，结束它们在收件箱里的事件。
// 调用方不能持有 Store 的锁。结束失败只会让下次启动多重放一次，重放时按对话的消息索引去重。
func (e *Engine) settleMessageEvents(subID string, msgs []platformapi.Message, itemID string) {
	if len(msgs) == 0 || e.store == nil {
		return
	}
	inbox := e.eventDispatcher().Inbox()
	if inbox == nil {
		return
	}
	p, err := e.store.archiveProgress(subID)
	if err != nil {
		slog.Warn("lookup message stream before event settlement failed", "subscription", subID)
		return
	}
	keys := make([]string, 0, len(msgs)*4)
	for _, msg := range msgs {
		if p.binding != 0 && messageHandoffStateKey(msg) != "" {
			scope := archiveEventScope(p.binding)
			keys = append(keys, messageEventKey(scope, msg, false), messageEventKey(scope, msg, true))
		}
		if key := messageEventKey(subID, msg, false); key != "" {
			keys = append(keys, key, messageEventKey(subID, msg, true))
		}
	}
	if _, err := inbox.Settle(eventSourceIM, keys, itemID); err != nil {
		slog.Debug("event inbox: settle message events", "subscription", subID, "item", itemID, "error", err)
	}
}

// ───────────────────────────── 控制台指令 ─────────────────────────────

type instructionEventPayload struct {
	Target         *consoleTarget           `json:"target,omitempty"`
	ContextIDs     []string                 `json:"context_message_ids,omitempty"`
	ContextHash    string                   `json:"context_hash,omitempty"`
	SubscriptionID string                   `json:"subscription_id"`
	Content        string                   `json:"content"`
	Attachments    []platformapi.Attachment `json:"attachments,omitempty"`
}

// StartConsoleInstruction creates an operator control-plane round. Plain Agent
// output stays in the console; only an explicit publish request may produce a
// DingTalk Action Plan, still subject to bridge validation and send policy.
func (e *Engine) StartConsoleInstruction(ctx context.Context, subscriptionID, content string, attachments ...platformapi.Attachment) (*InboxItem, error) {
	content = strings.TrimSpace(content)
	if content == "" && len(attachments) == 0 {
		return nil, fmt.Errorf("console instruction is empty")
	}
	if _, ok := e.subscription(subscriptionID); !ok {
		return nil, fmt.Errorf("subscription %q not found", subscriptionID)
	}
	return e.submitConsoleInstruction(ctx, instructionEventPayload{SubscriptionID: subscriptionID, Content: content, Attachments: attachments})
}

func (e *Engine) submitConsoleInstruction(ctx context.Context, instruction instructionEventPayload) (*InboxItem, error) {
	subscriptionID := instruction.SubscriptionID
	payload, err := encodeEventPayload(instruction)
	if err != nil {
		return nil, err
	}
	outcome, err := e.eventDispatcher().Submit(ctx, eventinbox.Event{
		Source: eventSourceConsole, Kind: eventKindInstruction, Scope: subscriptionID, Actor: "owner", Payload: payload,
	}, eventinbox.PutOnce)
	if err != nil {
		return nil, err
	}
	return eventItem(outcome), nil
}

func (e *Engine) handleInstructionEvent(_ context.Context, ev eventinbox.Event) (dispatch.Outcome, error) {
	if item := e.roundForEvent(ev); item != nil {
		return dispatch.Outcome{Ref: item.ID, Value: item}, nil
	}
	var payload instructionEventPayload
	if err := json.Unmarshal(ev.Payload, &payload); err != nil {
		return dispatch.Outcome{}, fmt.Errorf("decode instruction event: %w", err)
	}
	sub, ok := e.subscription(payload.SubscriptionID)
	if !ok {
		return dispatch.Outcome{}, fmt.Errorf("subscription %q not found", payload.SubscriptionID)
	}
	var mark func(*InboxItem)
	if payload.Target != nil {
		if ev.Scope != payload.SubscriptionID || ev.Actor != "owner" {
			return dispatch.Outcome{}, fmt.Errorf("console target scope mismatch")
		}
		var err error
		sub, mark, err = e.prepareTargetedInstruction(payload)
		if err != nil {
			return dispatch.Outcome{}, err
		}
	}
	item, err := e.openConsoleRound(sub, payload.Content, payload.Attachments, func(item *InboxItem) {
		item.EventID = ev.ID
		if mark != nil {
			mark(item)
		}
	})
	if err != nil {
		return dispatch.Outcome{}, err
	}
	return dispatch.Outcome{Ref: item.ID, Value: item}, nil
}

// ───────────────────────────── 和 Stand 说话 ─────────────────────────────

type standChatEventPayload struct {
	StandID     string                   `json:"stand_id"`
	Content     string                   `json:"content"`
	Attachments []platformapi.Attachment `json:"attachments,omitempty"`
}

// StartStandChat 把本人说的一句话交给这个 Stand：写入事件收件箱，由派发器建一个控制台发起的轮次，
// 记到当前会话上。和控制台给对话发指令一样立即返回，处理异步进行；这个 Stand 的对话还有轮次在跑时
// 排在它后面，和别的 Stand、别的对话互不等待。
func (e *Engine) StartStandChat(standID, content string, attachments ...platformapi.Attachment) (*InboxItem, error) {
	content = strings.TrimSpace(content)
	if content == "" && len(attachments) == 0 {
		return nil, fmt.Errorf("console instruction is empty")
	}
	if _, err := e.standChatWorkspace(standID); err != nil {
		return nil, err
	}
	payload, err := encodeEventPayload(standChatEventPayload{StandID: standID, Content: content, Attachments: attachments})
	if err != nil {
		return nil, err
	}
	outcome, err := e.eventDispatcher().Submit(context.Background(), eventinbox.Event{
		Source: eventSourceConsole, Kind: eventKindStandChat, Scope: standChatScopeID(standID), Actor: "owner", Payload: payload,
	}, eventinbox.PutOnce)
	if err != nil {
		return nil, err
	}
	return eventItem(outcome), nil
}

func (e *Engine) handleStandChatEvent(_ context.Context, ev eventinbox.Event) (dispatch.Outcome, error) {
	if item := e.roundForEvent(ev); item != nil {
		return dispatch.Outcome{Ref: item.ID, Value: item}, nil
	}
	var payload standChatEventPayload
	if err := json.Unmarshal(ev.Payload, &payload); err != nil {
		return dispatch.Outcome{}, fmt.Errorf("decode stand chat event: %w", err)
	}
	item, err := e.openStandChatRound(payload.StandID, payload.Content, payload.Attachments, ev.ID, nil)
	if err != nil {
		return dispatch.Outcome{}, err
	}
	return dispatch.Outcome{Ref: item.ID, Value: item}, nil
}

func (e *Engine) handleUIInteractionEvent(_ context.Context, ev eventinbox.Event) (dispatch.Outcome, error) {
	if item := e.roundForEvent(ev); item != nil {
		return dispatch.Outcome{Ref: item.ID, Value: item}, nil
	}
	var input uiInteraction
	if err := json.Unmarshal(ev.Payload, &input); err != nil {
		return dispatch.Outcome{}, err
	}
	u, err := e.uiInstance(input.InstanceID)
	if err != nil {
		return dispatch.Outcome{}, err
	}
	if u.SubscriptionID != ev.Scope || ev.Actor == "" {
		return dispatch.Outcome{}, uiGone()
	}
	text := "A2UI · " + ev.Actor + " · " + string(ev.Payload)
	var item *InboxItem
	if u.ChatSession != "" {
		item, err = e.openStandChatRound(u.StandID, text, nil, ev.ID, &uiChatInput{u.ChatSession, ev.Actor, u.InstanceID})
	} else {
		sub, ok := e.subscription(u.SubscriptionID)
		if !ok {
			return dispatch.Outcome{}, uiGone()
		}
		var mark func(*InboxItem)
		if u.CCID != "" {
			rule, found, getErr := e.store.GetCC(u.CCID)
			if getErr != nil || !found || rule.StandID != u.StandID {
				return dispatch.Outcome{}, uiGone()
			}
			choice := e.consoleCCChoice(rule)
			target := &consoleTarget{CCID: u.CCID, StandID: u.StandID, Version: choice.Version}
			if choice.ActiveTask != nil {
				target.TaskID = choice.ActiveTask.ID
			}
			sub, mark, err = e.prepareTargetedInstruction(instructionEventPayload{
				SubscriptionID: u.SubscriptionID, Target: target, ContextHash: routingFingerprint([]string(nil)),
			})
			if err != nil {
				return dispatch.Outcome{}, err
			}
		}
		item, err = e.openConsoleRound(sub, text, nil, func(item *InboxItem) {
			item.EventID = ev.ID
			if mark != nil {
				mark(item)
			}
			markUIActor(item, ev.Actor, u.InstanceID)
		})
	}
	if err != nil {
		return dispatch.Outcome{}, err
	}
	return dispatch.Outcome{Ref: item.ID, Value: item}, nil
}

// ───────────────────────────── 主动发起 ─────────────────────────────

type proactiveEventPayload struct {
	StreamID            int64     `json:"stream_id,omitempty"`
	BindingID           int64     `json:"binding_id,omitempty"`
	SubscriptionID      string    `json:"subscription_id"`
	Content             string    `json:"content"`
	Source              string    `json:"source,omitempty"`
	ScheduleID          string    `json:"schedule_id,omitempty"`
	ScheduleDescription string    `json:"schedule_description,omitempty"`
	TriggeredAt         time.Time `json:"triggered_at,omitempty"`
	// OwnerCommand：本人在对话里发的命令（见 parseCCStandDingTalkCommand）触发的那一轮。
	OwnerCommand *OwnerCommand `json:"owner_command,omitempty"`
	// PluginTrigger：插件触发器触发的那一轮，记着是哪条 CC、哪个触发器、关于哪个实体。
	PluginTrigger *PluginTriggerSource `json:"plugin_trigger,omitempty"`
	// DocumentTrigger：知识库文档变化触发的那一轮，记着是哪条 CC、哪份文档、哪次有效修订。
	DocumentTrigger *DocumentTriggerSource `json:"document_trigger,omitempty"`
}

// DocumentTriggerSource 是知识库文档变化的一次命中：哪条 CC、哪份文档、哪一次有效正文修订。
type DocumentTriggerSource struct {
	StandID   string `json:"stand_id"`
	CCID      string `json:"cc_id"`
	Path      string `json:"path"`
	CommitSHA string `json:"commit_sha"`
	Author    string `json:"author,omitempty"`
	Summary   string `json:"summary,omitempty"`
}

// PluginTriggerSource 是插件触发器的一次命中：哪条 CC、哪个插件的哪个触发器、关于哪个实体。
// 随事件落库，处理方把它记到轮次的来源记录上。
type PluginTriggerSource struct {
	StandID        string `json:"stand_id"`
	CCID           string `json:"cc_id"`
	PluginID       string `json:"plugin_id"`
	TriggerID      string `json:"trigger_id"`
	EntityID       string `json:"entity_id"`
	EntityTitle    string `json:"entity_title,omitempty"`
	OccurrenceTime string `json:"occurrence_time"`
}

// StartProactive 显式发起一轮允许对外发送的主动处理（仍经 proxy 与发送策略）。
// 立即返回创建的轮次，处理异步进行。
func (e *Engine) StartProactive(ctx context.Context, subscriptionID, content string) (*InboxItem, error) {
	return e.StartProactiveWithOptions(ctx, subscriptionID, content, ProactiveOptions{})
}

func (e *Engine) StartProactiveWithOptions(ctx context.Context, subscriptionID, content string, opts ProactiveOptions) (*InboxItem, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return nil, fmt.Errorf("proactive content is empty")
	}
	sub, ok := e.subscription(subscriptionID)
	if !ok {
		return nil, fmt.Errorf("subscription %q not found", subscriptionID)
	}
	source := eventSourceConsole
	if opts.Source == "schedule" {
		source = eventSourceCron
	}
	return e.submitProactive(ctx, source, "", sub, content, opts)
}

// submitProactive 把一次主动发起写入事件收件箱。sourceKey 非空时同一个标识只开一轮
// （定时任务的某一次到期、对话里的某一条命令消息）。
func (e *Engine) submitProactive(ctx context.Context, source, sourceKey string, sub dingconfig.SubscriptionConfig, content string, opts ProactiveOptions) (*InboxItem, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return nil, fmt.Errorf("proactive content is empty")
	}
	payload, err := encodeEventPayload(proactiveEventPayload{
		SubscriptionID: sub.ID, Content: content, Source: opts.Source, ScheduleID: opts.ScheduleID,
		ScheduleDescription: opts.ScheduleDescription, TriggeredAt: opts.TriggeredAt, OwnerCommand: opts.ownerCommand,
	})
	if err != nil {
		return nil, err
	}
	outcome, err := e.eventDispatcher().Submit(withEventHints(ctx, eventHints{sub: &sub}), eventinbox.Event{
		Source: source, Kind: eventKindProactive, SourceKey: sourceKey, Scope: sub.ID, Actor: "owner", Payload: payload,
	}, eventinbox.PutOnce)
	if err != nil {
		return nil, err
	}
	if outcome.Duplicate {
		// 同一个标识已经开过一轮：返回那一轮。
		if item := e.store.ItemSnapshot(outcome.Ref); item != nil {
			return item, nil
		}
		return nil, fmt.Errorf("proactive event %q was already submitted", sourceKey)
	}
	return eventItem(outcome), nil
}

// timerEventPayload 定位一次到期。脚本命中的外部说明与框架判定的结果分开保存。
type timerEventPayload struct {
	ScriptResult  string    `json:"script_result,omitempty"`
	ScriptMessage string    `json:"script_message,omitempty"`
	CCID          string    `json:"cc_id"`
	DueAt         time.Time `json:"due_at"`
}

func (p timerEventPayload) expired(now time.Time) bool {
	return now.Sub(p.DueAt) > eventReplayWindow
}

func (e *Engine) submitTimerEvent(ctx context.Context, rule CCRule, due time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// 到期先入箱，规则或对话已不可用时由处理方记录跳过原因。
	ev, err := timerEvent(rule, due, "")
	if err != nil {
		return err
	}
	_, err = e.eventDispatcher().Submit(ctx, ev, eventinbox.PutOnce)
	return err
}

func timerEvent(rule CCRule, due time.Time, message string) (eventinbox.Event, error) {
	p := timerEventPayload{CCID: rule.ID, DueAt: due.UTC(), ScriptResult: scriptSummary(rule), ScriptMessage: message}
	body, err := encodeEventPayload(p)
	if err != nil {
		return eventinbox.Event{}, err
	}
	key := rule.Source.Kind + "/" + url.PathEscape(rule.ID) + "/" + p.DueAt.Format(time.RFC3339Nano)
	return eventinbox.Event{Source: eventSourceCron, Kind: eventKindTimer, SourceKey: key, Scope: rule.Source.Ref, Actor: "system", Payload: body}, nil
}

func (e *Engine) handleTimerEvent(ctx context.Context, ev eventinbox.Event) (dispatch.Outcome, error) {
	if item := e.roundForEvent(ev); item != nil {
		return dispatch.Outcome{Ref: item.ID}, nil
	}
	var p timerEventPayload
	if err := json.Unmarshal(ev.Payload, &p); err != nil || p.CCID == "" || p.DueAt.IsZero() {
		return dispatch.Outcome{}, eventinbox.ErrInvalid
	}
	// 重放窗口按入箱时间算，休眠和 Once 补跑则必须按最初的计划时刻算。
	if p.expired(time.Now()) {
		return dispatch.Outcome{Ref: "skipped:expired"}, nil
	}
	return e.openTimerRound(ctx, ev.ID, ev.Scope, p)
}

func (e *Engine) handleProactiveEvent(ctx context.Context, ev eventinbox.Event) (dispatch.Outcome, error) {
	if item := e.roundForEvent(ev); item != nil {
		return dispatch.Outcome{Ref: item.ID, Value: item}, nil
	}
	var payload proactiveEventPayload
	if err := json.Unmarshal(ev.Payload, &payload); err != nil {
		return dispatch.Outcome{}, fmt.Errorf("decode proactive event: %w", err)
	}
	opts := ProactiveOptions{
		ownerCommand: payload.OwnerCommand, Source: payload.Source, ScheduleID: payload.ScheduleID,
		ScheduleDescription: payload.ScheduleDescription, TriggeredAt: payload.TriggeredAt,
		PluginTrigger: payload.PluginTrigger, DocumentTrigger: payload.DocumentTrigger,
	}
	var sub dingconfig.SubscriptionConfig
	var ok bool
	if payload.PluginTrigger != nil {
		target, rule, dropped, err := e.pluginTriggerTarget(*payload.PluginTrigger)
		if err != nil {
			return dispatch.Outcome{}, err
		}
		if dropped != "" {
			return dispatch.Outcome{Status: eventinbox.StatusDone, Ref: eventDroppedPrefix + " " + dropped}, nil
		}
		sub, ok, opts.cc = target, true, &rule
	} else if payload.DocumentTrigger != nil {
		target, rule, dropped, err := e.documentTriggerTarget(*payload.DocumentTrigger)
		if err != nil {
			return dispatch.Outcome{}, err
		}
		if dropped != "" {
			return dispatch.Outcome{Status: eventinbox.StatusDone, Ref: eventDroppedPrefix + " " + dropped}, nil
		}
		sub, ok, opts.cc = target, true, &rule
	} else if hinted := eventHintsFrom(ctx).sub; hinted != nil {
		sub, ok = *hinted, true
	} else {
		sub, ok = e.subscription(payload.SubscriptionID)
	}
	if !ok {
		return dispatch.Outcome{}, fmt.Errorf("subscription %q not found", payload.SubscriptionID)
	}
	if payload.StreamID != 0 {
		p, err := e.store.archiveProgress(payload.SubscriptionID)
		if err != nil {
			return dispatch.Outcome{}, err
		}
		if !sub.IsEnabled() || p.id != payload.StreamID || p.binding != payload.BindingID {
			return dispatch.Outcome{Ref: "dropped: conversation changed"}, nil
		}
	}
	item, err := e.openProactiveRound(sub, payload.Content, opts, ev.ID)
	if err != nil {
		return dispatch.Outcome{}, err
	}
	return dispatch.Outcome{Ref: item.ID, Value: item}, nil
}

// pluginTriggerTarget 复核一次插件命中（可能是重放的旧事件），返回该处理它的 CC 和借用的范围配置。
// dropped 不为空表示不该再开轮次：CC 或插件已停用、改了归属，由下次检查按现在的内容重新交付。
// 状态暂时读不到时返回 dispatch.ErrDeferred，事件原样留着。
func (e *Engine) pluginTriggerTarget(pt PluginTriggerSource) (sub dingconfig.SubscriptionConfig, rule CCRule, dropped string, err error) {
	deferred := func(what string, err error) error {
		return fmt.Errorf("%w: %s: %w", dispatch.ErrDeferred, what, err)
	}
	rule, found, err := e.store.GetCC(pt.CCID)
	switch {
	case err != nil:
		return sub, rule, "", deferred("load plugin cc", err)
	case !found || rule.State != CCStateActive:
		return sub, rule, "plugin cc is gone or paused", nil
	case rule.StandID != pt.StandID || rule.Source != (CCSource{Kind: CCSourcePlugin, Ref: pt.PluginID + ":" + pt.TriggerID}):
		return sub, rule, "plugin cc changed", nil
	}
	pm := e.plugins.Load()
	if pm == nil {
		return sub, rule, "", deferred("authorize trigger", errTriggerStateUnavailable)
	}
	if _, _, _, err := pm.AuthorizeTrigger(pt.PluginID, pt.TriggerID, rule.StandID); triggerDenied(err) {
		return sub, rule, "plugin trigger is not authorized", nil
	} else if err != nil {
		return sub, rule, "", deferred("authorize trigger", err)
	}
	ws, err := e.standChatWorkspace(rule.StandID)
	if errors.Is(err, tree.ErrNotFound) {
		return sub, rule, "stand is gone", nil
	} else if err != nil {
		return sub, rule, "", deferred("load stand", err)
	}
	// Stand 对话的范围只用来借账号和平台设置；轮次归这条 CC，不用对话 CC 的边界。
	sub, ok := e.rawSubscription(standChatScopeID(rule.StandID))
	if !ok {
		return sub, rule, "", fmt.Errorf("stand chat scope for %q is unavailable", rule.StandID)
	}
	if stand, err := ws.Stand(rule.StandID); err == nil && stand.Name != "" {
		sub.Name = "插件触发 · " + stand.Name
	}
	return sub, rule, "", nil
}

// documentTriggerTarget 复核一次知识库文档变化命中（可能是重放的旧事件），确认 CC 仍启用、
// 归属未变、目标文档仍在 Stand 的资料范围内。
func (e *Engine) documentTriggerTarget(dt DocumentTriggerSource) (sub dingconfig.SubscriptionConfig, rule CCRule, dropped string, err error) {
	deferred := func(what string, err error) error {
		return fmt.Errorf("%w: %s: %w", dispatch.ErrDeferred, what, err)
	}
	rule, found, err := e.store.GetCC(dt.CCID)
	switch {
	case err != nil:
		return sub, rule, "", deferred("load document cc", err)
	case !found || rule.State != CCStateActive:
		return sub, rule, "document cc is gone or paused", nil
	case rule.StandID != dt.StandID || rule.Source != (CCSource{Kind: CCSourceDoc, Ref: dt.Path}):
		return sub, rule, "document cc changed", nil
	}
	ws, err := e.standChatWorkspace(rule.StandID)
	if errors.Is(err, tree.ErrNotFound) {
		return sub, rule, "stand is gone", nil
	} else if err != nil {
		return sub, rule, "", deferred("load stand", err)
	}
	scope, err := standKnowledgeScope(ws, e.knowledgeVersions(), rule.StandID)
	if errors.Is(err, tree.ErrNotFound) {
		return sub, rule, "stand is gone", nil
	} else if err != nil {
		return sub, rule, "", deferred("load stand knowledge scope", err)
	}
	if !scope.Has(dt.Path) {
		return sub, rule, "document is no longer in stand knowledge scope", nil
	}
	sub, ok := e.rawSubscription(standChatScopeID(rule.StandID))
	if !ok {
		return sub, rule, "", fmt.Errorf("stand chat scope for %q is unavailable", rule.StandID)
	}
	if stand, err := ws.Stand(rule.StandID); err == nil && stand.Name != "" {
		sub.Name = "文档变化 · " + stand.Name
	}
	return sub, rule, "", nil
}
