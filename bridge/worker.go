package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// subWorker 管理一个订阅的消息批次与轮次状态。
//
// 职责：
//   - 滚动聚合窗：每条合法 trigger 重置计时，静默后才派发为一个轮次。
//   - proxy 轮次进行中时，合法 trigger 优先 steer，并在不支持 steer 时打断后串行重入。
//   - 一个订阅只允许一个活跃 Proxy turn；Execution 结果和后续轮次按序等待复用该 session。
type subWorker struct {
	engine *Engine
	subID  string
	// lane 是这个 worker 所在的通道（见 lane.go）；空是范围自己的通道。
	lane string

	mu                   sync.Mutex
	sub                  dingconfig.SubscriptionConfig
	pendingMsgs          []platformapi.Message
	pendingReactions     []TriggerReaction
	inflightMessages     map[string]struct{}
	inflightReactions    map[string]struct{}
	pendingReactionAdds  int
	reactionAddsDone     chan struct{}
	deferredReactionAdds []deferredTriggerReactionAdd
	pendingTriggerIDs    []string
	pendingBindings      map[string]routeBinding
	pendingInstr         []UserInstruction
	pendingExecResults   []ExecResultEvent // legacy in-process execution results; external callbacks are durable rounds
	hasTrigger           bool              // pendingMsgs 中是否有至少一条合法 trigger
	timer                *time.Timer
	timerEpoch           uint64
	aggregateUntil       time.Time       // 仅用于展示，受 mu 保护；以 timer 和 hasTrigger 为准。
	activeProxy          string          // 正在 proxy 轮次中的 round item id
	activeRevision       int64           // 当前 Proxy 已实际收到的 item revision；pending 领养不提前推进
	activeMsgEnd         int             // 当前 proxy turn 已接收的消息尾游标（含 in-flight 投递）
	activeInstrEnd       int             // 当前 proxy turn 已接收的引导尾游标
	activeExecResultEnd  int             // 当前 proxy turn 已接收的执行结果尾游标
	execItem             string          // 正在 execution 轮次中的 round item id
	running              map[string]bool // subscription 中唯一正在 ProcessRound 的 item
	waiting              []string        // 等待复用同一 Proxy session 的 round item ids
	reenter              map[string]bool // 引导触发的重入标记（execution 被打断后回到 proxy）
}

type deferredTriggerReactionAdd struct {
	sub dingconfig.SubscriptionConfig
	msg platformapi.Message
}

// workerFor 返回一份配置对应处理键上的 worker（见 lane.go）：每个处理键一个，同键串行。
func (e *Engine) workerFor(sub dingconfig.SubscriptionConfig) *subWorker {
	key := processingKey(sub)
	e.mu.Lock()
	w := e.workers[key]
	if w == nil {
		w = &subWorker{
			engine:  e,
			subID:   sub.ID,
			lane:    sub.Lane,
			running: map[string]bool{},
			reenter: map[string]bool{},
		}
		e.workers[key] = w
	}
	e.mu.Unlock()
	// Never hold Engine.mu while acquiring the subscription boundary. Stale
	// commit deliberately holds w.mu while resolving its invocation runtime;
	// the opposite order here would deadlock CAS->marker against message ingest.
	w.mu.Lock()
	w.sub = sub
	w.mu.Unlock()
	return w
}

func (w *subWorker) subscriptionSnapshot() dingconfig.SubscriptionConfig {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.sub
}

// EnqueueMessage 接收一条新到的订阅消息：写入事件收件箱，由派发器交给对话的 worker（acceptMessage）。
// 默认所有消息都进入 pending 上下文（供下一次合法 trigger 时 agent 查看），
// 但只有满足触发条件的消息才会重置批量窗口计时器、启动或 steer agent。
// trigger_scope=none 是只读订阅例外：消息只由 PollOnce 同步到本地消息仓库，
// 不进入 agent worker。
func (e *Engine) EnqueueMessage(sub dingconfig.SubscriptionConfig, msg platformapi.Message) {
	e.enqueueMessage(sub, msg, false)
}

// enqueueMessage accepts an authoritative mention signal from DWS
// list-mentions. The signal only satisfies the special {me} keyword; custom
// trigger keywords and trigger_scope still apply normally.
//
// 这是事件源一侧的入口：只把消息写入事件收件箱（见 events.go），不直接开轮次。
func (e *Engine) enqueueMessage(sub dingconfig.SubscriptionConfig, msg platformapi.Message, verifiedMention bool) {
	if err := e.submitMessage(context.Background(), sub, msg, verifiedMention); err != nil {
		slog.Error("accept inbound message event failed", "subscription", sub.ID, "message_id", msg.ID, "error", err)
	}
}

// acceptMessage 是消息事件的处理方：把一条消息放进对话 worker 的 pending 上下文，按触发条件决定
// 是否唤醒 agent，并逐条判断叠加 CC。只由派发器经 handleMessageEvent 调用。
// 返回 true 表示消息此刻留在 pending 里、还没有落到任何轮次上。
func (e *Engine) acceptMessage(sub dingconfig.SubscriptionConfig, msg platformapi.Message, verifiedMention bool) (bool, error) {
	if e.cleanupPending.Load() || !e.store.SubscriptionCleanupAllowsMessage(sub.ID, msg) || e.talkOwnsSource(sub) {
		return false, nil
	}
	isSelf, identityErr := e.classifySelfMessage(msg)
	msg.IsSelf = isSelf
	upgradeOnly := verifiedMention && e.hasSemanticCC(sub.ID) && e.store.MessageInInbox(sub.ID, msg.ID)
	// A takeover can settle the IM event as soon as it gets the message.
	// First persist all rule-only rounds, which have no separate route receipt.
	if !upgradeOnly {
		if err := e.dispatchStackedCCs(sub, msg, verifiedMention, isSelf, identityErr); err != nil {
			return false, err
		}
	}
	main, err := e.registerMessageRoutes(sub, msg, verifiedMention, identityErr, upgradeOnly)
	if err != nil || upgradeOnly {
		return false, err
	}
	if main {
		return !e.store.MessageInInbox(sub.ID, msg.ID), nil
	}
	sub = e.applyCCTakeover(sub)
	if sub.EffectiveTriggerScope() == "none" {
		return false, nil
	}
	hit := e.messageTriggers(sub, msg, verifiedMention, isSelf, identityErr)
	candidate := ccCandidate{subID: sub.ID, messageID: firstNonEmpty(msg.ID, msg.OpenMessageID), ccID: sub.CCID, takeover: true}
	action := e.ccPolicy.decide(candidate, hit)
	if action == ccIgnore {
		return false, nil
	}
	return e.queueConversationMessage(sub, msg, verifiedMention, action == ccTrigger, nil), nil
}

func (e *Engine) queueConversationMessage(sub dingconfig.SubscriptionConfig, msg platformapi.Message, verifiedMention, shouldTrigger bool, guard *routeBinding) bool {
	shouldReact := sub.Lane == "" && shouldTrigger && e.messageMatchesReactionScope(sub, msg, verifiedMention)
	if shouldReact && sub.CCID != "" {
		if t, ok := e.activeCCTakeover(sub.ID); !ok || !t.rule.allows(ActionTypeReact) {
			shouldReact = false
		}
	}
	w := e.workerFor(sub)
	w.mu.Lock()
	w.dropInvalidRoutesLocked()
	if w.hasInflightMessageLocked(msg) || w.hasInflightTriggerReactionLocked(msg) || (w.lane == "" && e.store.MessageInInbox(sub.ID, msg.ID)) {
		w.mu.Unlock()
		return false
	}
	pendingIndex := -1
	if msg.ID != "" {
		for i := range w.pendingMsgs {
			if w.pendingMsgs[i].ID == msg.ID {
				pendingIndex = i
				break
			}
		}
	}
	if pendingIndex >= 0 {
		w.pendingMsgs[pendingIndex] = mergeAttachmentDownloads(msg, w.pendingMsgs[pendingIndex])
	} else {
		w.pendingMsgs = append(w.pendingMsgs, msg)
	}
	if shouldTrigger {
		if msg.ID != "" {
			if guard != nil {
				if w.pendingBindings == nil {
					w.pendingBindings = map[string]routeBinding{}
				}
				if old, ok := w.pendingBindings[msg.ID]; ok && old.ID == guard.ID {
					w.mu.Unlock()
					return true
				}
				w.pendingBindings[msg.ID] = *guard
			}
			w.pendingTriggerIDs = appendUniqueStrings(w.pendingTriggerIDs, msg.ID)
		}
		if shouldReact && !hasPendingTriggerReaction(w.pendingReactions, msg) {
			if w.beginTriggerReactionAddLocked(msg) {
				opCtx, lifecycleCtx, finishOperation, active := e.beginTriggerReactionOperation()
				if active {
					go w.addTriggerReaction(sub, msg, opCtx, lifecycleCtx, finishOperation)
				} else {
					w.deferredReactionAdds = append(w.deferredReactionAdds, deferredTriggerReactionAdd{sub: sub, msg: msg})
				}
			}
		}
	}
	if shouldTrigger {
		w.hasTrigger = true
		w.resetTimerLocked()
	}
	w.mu.Unlock()
	if shouldTrigger && sub.CCID != "" {
		e.emit("cc_trigger_pending", map[string]string{"subscription_id": sub.ID})
	}
	return true
}

// messageTriggers 判断一条消息是否唤醒这份配置（对话本身或某条 CC）的 agent；
// trigger_scope=none 由调用方先处理。
func (e *Engine) messageTriggers(sub dingconfig.SubscriptionConfig, msg platformapi.Message, verifiedMention, isSelf bool, identityErr error) bool {
	return e.allowedTriggerSender(sub, msg, verifiedMention, isSelf, identityErr) && e.matchesTrigger(sub, msg, verifiedMention)
}
func (e *Engine) allowedTriggerSender(sub dingconfig.SubscriptionConfig, msg platformapi.Message, verifiedMention, isSelf bool, identityErr error) bool {
	shouldTrigger := true
	scope := sub.EffectiveTriggerScope()
	// DWS has already verified that this message addresses the account. A
	// missing contact identity must not suppress that explicit request. This
	// exception cannot prove that the sender is self (scope=me), and known
	// self messages continue through the normal scope check below.
	_, missingSelf := identityErr.(selfIdentityUnavailableError)
	verifiedWithoutIdentity := missingSelf && verifiedMention && scope == "others"
	if identityErr != nil && scope != "all" && !verifiedWithoutIdentity {
		shouldTrigger = false
		slog.Error("dingtalk message identity error; skip trigger",
			"subscription", sub.ID,
			"message_id", msg.ID,
			"sender", msg.Sender,
			"has_sender_user_id", msg.SenderUserID != "",
			"has_sender_open_id", msg.SenderOpenID != "",
			"error", identityErr,
		)
	} else {
		switch scope {
		case "others":
			shouldTrigger = !isSelf
		case "me":
			shouldTrigger = isSelf
		}
	}
	// An agent-sent self message is either this instance's own outbound coming back
	// or a peer instance of the same account answering. Neither is the owner asking
	// for something, so it must not wake the agent. The message still enters context
	// below — this is the existing context-vs-trigger split, not a filter on storage.
	//
	// Measured 2026-09-17 on the self-chat (production build 636c8f008, i.e. BEFORE the
	// prompt receipt-binding pass below landed): a reply sent at 22:30:07 was polled
	// back at 22:32:10 as is_self + messageAiSendFlag=DWS with the platform's rewrite
	// applied (123 chars containing "1)" came back as 142 chars starting "1." plus a
	// signature line). The echo filter's content leg missed it and its ID leg had no
	// input yet, so our own reply created a round that was stopped only by the model
	// deciding to ignore it. This rule removes the dependence on both the filter and
	// the model's judgement.
	//
	// Tense matters here, because the same commit that added this rule also added the
	// prompt binding pass: since then the ID leg CAN have input within
	// promptReceiptBindingWindow (3m) of sending, provided the receipt was queryable
	// at least one poll cycle before the echo came back (reconciliation runs after
	// ingestion within a cycle). What is still unconditionally true is why that pass
	// cannot be the only defence: RemoteMessageID is never bound at send time on this
	// platform — the DWS adapter's Deliver returns DeliveryAccepted and no message id,
	// so the send-path binding branch is dead code for DWS and the id can only come
	// from a receipt query.
	//
	// scope == "me" is the owner's explicit opt-in to self-triggering and keeps today's
	// behaviour, including the F4 residual risk (the owner sending through a third-party
	// AI tool). Identifiers and timestamps only in the log, never message content.
	if shouldTrigger && isSelf && msg.AgentSent == platformapi.AgentSentYes && scope != "me" {
		shouldTrigger = false
		slog.Info("agent-sent self message does not trigger a round",
			"subscription", sub.ID,
			"message_id", msg.ID,
			"open_message_id", msg.OpenMessageID,
			"trigger_scope", scope,
			"create_time_unix_milli", msg.CreateTimeUnixMilli)
	}
	return shouldTrigger
}

func (w *subWorker) beginTriggerReactionAddLocked(msg platformapi.Message) bool {
	key := triggerReactionStateKey(msg.ID, msg.OpenMessageID, msg.ConversationID)
	if key == "" {
		return false
	}
	if w.inflightReactions == nil {
		w.inflightReactions = make(map[string]struct{})
	}
	w.inflightReactions[key] = struct{}{}
	if w.pendingReactionAdds == 0 {
		w.reactionAddsDone = make(chan struct{})
	}
	w.pendingReactionAdds++
	return true
}

func (w *subWorker) addTriggerReaction(sub dingconfig.SubscriptionConfig, msg platformapi.Message, opCtx, lifecycleCtx context.Context, finishOperation func()) {
	var releaseReaction func()
	locked := false
	var reaction *TriggerReaction
	releaseReaction, locked = w.engine.acquireTriggerReaction(opCtx, msg)
	if locked {
		reaction = w.engine.addTriggerReaction(opCtx, sub, msg)
	} else {
		slog.Warn("add trigger reaction lock failed",
			"subscription", sub.ID,
			"message_id", msg.ID,
			"error", opCtx.Err(),
		)
	}

	key := triggerReactionStateKey(msg.ID, msg.OpenMessageID, msg.ConversationID)
	w.mu.Lock()
	delete(w.inflightReactions, key)
	if reaction != nil {
		w.pendingReactions = appendUniqueTriggerReactions(w.pendingReactions, []TriggerReaction{*reaction})
	}
	w.pendingReactionAdds--
	if w.pendingReactionAdds == 0 {
		close(w.reactionAddsDone)
		w.reactionAddsDone = nil
	}
	if lifecycleCtx.Err() == nil && w.hasTrigger {
		w.resetTimerLocked()
	}
	w.mu.Unlock()
	if locked {
		releaseReaction()
	}
	finishOperation()
}

func (w *subWorker) waitForTriggerReactionAdds(ctx context.Context) error {
	if err := w.lockAfterTriggerReactionAdds(ctx); err != nil {
		return err
	}
	w.mu.Unlock()
	return nil
}

// lockAfterTriggerReactionAdds waits until every asynchronous acknowledgement
// is accounted for and returns with w.mu still held. Callers can then snapshot
// or adopt the mailbox without a new add entering between the wait and lock.
func (w *subWorker) lockAfterTriggerReactionAdds(ctx context.Context) error {
	for {
		w.mu.Lock()
		if w.pendingReactionAdds == 0 {
			return nil
		}
		done := w.reactionAddsDone
		w.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
		}
	}
}

func hasPendingTriggerReaction(reactions []TriggerReaction, msg platformapi.Message) bool {
	key := triggerReactionStateKey(msg.ID, msg.OpenMessageID, msg.ConversationID)
	if key == "" {
		return false
	}
	for _, reaction := range reactions {
		if triggerReactionStateKey(reaction.MessageID, reaction.OpenMessageID, reaction.ConversationID) == key {
			return true
		}
	}
	return false
}

func triggerReactionStateKey(messageID, openMessageID, conversationID string) string {
	identity := openMessageID
	if identity == "" {
		identity = messageID
	}
	if identity == "" {
		return ""
	}
	return conversationID + "\x00" + identity
}

func (w *subWorker) hasInflightTriggerReactionLocked(msg platformapi.Message) bool {
	key := triggerReactionStateKey(msg.ID, msg.OpenMessageID, msg.ConversationID)
	if key == "" {
		return false
	}
	_, ok := w.inflightReactions[key]
	return ok
}

func (w *subWorker) hasInflightMessageLocked(msg platformapi.Message) bool {
	key := messageHandoffStateKey(msg)
	if key == "" {
		return false
	}
	_, ok := w.inflightMessages[key]
	return ok
}

func messageHandoffStateKey(msg platformapi.Message) string {
	if msg.ID != "" {
		return msg.ID
	}
	return msg.OpenMessageID
}

func (e *Engine) messageMatchesReactionScope(sub dingconfig.SubscriptionConfig, msg platformapi.Message, verifiedMention bool) bool {
	if sub.EffectiveReactionScope() != dingconfig.ReactionScopeMentions {
		return true
	}
	if verifiedMention {
		return true
	}
	selfInfo := e.selfInfoForPlatform(msg.Platform, msg.Profile)
	if selfInfo == nil || strings.TrimSpace(selfInfo.Name) == "" {
		return false
	}
	return strings.Contains(msg.Content, "@"+selfInfo.Name)
}

func subscriptionHasMeKeyword(sub dingconfig.SubscriptionConfig) bool {
	for _, keyword := range sub.TriggerKeywords {
		if keyword == "{me}" {
			return true
		}
	}
	return false
}

func (e *Engine) addTriggerReaction(ctx context.Context, sub dingconfig.SubscriptionConfig, msg platformapi.Message) *TriggerReaction {
	emoji := triggerReactionEmoji(sub.ReactionEmoji, e.platformReactionEmojis(sub.Platform))
	if emoji == "" {
		return nil
	}
	adapter := capabilityFor[platformapi.Reactor](e, sub.Platform)
	if adapter == nil {
		slog.Warn("add trigger reaction failed",
			"subscription", sub.ID,
			"message_id", msg.ID,
			"error", fmt.Errorf("platform %q unavailable", sub.Platform),
		)
		return nil
	}
	if err := adapter.AddEmoji(ctx, sub.Source, msg, emoji); err != nil {
		slog.Warn("add trigger reaction failed",
			"subscription", sub.ID,
			"message_id", msg.ID,
			"emoji", emoji,
			"error", err,
		)
		return nil
	}
	return &TriggerReaction{
		MessageID:      msg.ID,
		OpenMessageID:  msg.OpenMessageID,
		ConversationID: msg.ConversationID,
		Emoji:          emoji,
		AddedAt:        time.Now(),
	}
}

func triggerReactionEmoji(configured string, emojis []string) string {
	if configured != dingconfig.ReactionEmojiRandom {
		return configured
	}
	if len(emojis) == 0 {
		return ""
	}
	return emojis[rand.IntN(len(emojis))]
}

// enqueueInstruction 把引导注入 pending，等待 adoptPending 并入活跃轮次。
func (w *subWorker) enqueueInstruction(instr UserInstruction) {
	w.mu.Lock()
	w.pendingInstr = append(w.pendingInstr, instr)
	w.mu.Unlock()
}

// resetTimerLocked 重置滚动聚合窗；调用方必须持有 w.mu。
func (w *subWorker) resetTimerLocked() {
	w.scheduleWindowLocked(0)
}

func (w *subWorker) scheduleWindowLocked(minDelay time.Duration) {
	if w.timer != nil {
		w.timer.Stop()
	}
	delay := w.engine.batchWindow
	if w.lane != "" && len(w.pendingTriggerIDs) > 0 {
		if b, ok := w.pendingBindings[w.pendingTriggerIDs[len(w.pendingTriggerIDs)-1]]; ok {
			delay = max(0, time.Until(b.At.Add(delay)))
		}
	}
	w.timerEpoch++
	epoch := w.timerEpoch
	w.aggregateUntil = time.Time{}
	if w.hasTrigger && minDelay == 0 {
		w.aggregateUntil = time.Now().Add(delay)
	}
	w.timer = time.AfterFunc(max(delay, minDelay), func() {
		if w.lane != "" { // Ordered decisions already available in this batch enter the same window.
			w.engine.semantic.delivery.Lock()
			w.engine.semantic.delivery.Unlock() //nolint:staticcheck // 只为等正在进行的交付结束
		}
		w.flushEpoch(epoch)
	})
}

// flush 在聚合窗静默后把 pending 消息和执行结果派发为新轮次。
// 消息和执行结果分别创建独立的 round，避免跨 item 的消息污染。
// 每个执行结果创建独立 round，并与唯一 origin 的消息身份绑定；
// 轮次最终通过 beginRound 串行复用订阅的 Proxy session。
func (w *subWorker) flush() { w.flushEpoch(0) }
func (w *subWorker) flushEpoch(epoch uint64) {
	w.mu.Lock()
	if epoch != 0 && (w.timer == nil || epoch != w.timerEpoch) {
		w.mu.Unlock()
		return
	}
	w.dropInvalidRoutesLocked()
	if len(w.pendingMsgs) == 0 && len(w.pendingInstr) == 0 && len(w.pendingExecResults) == 0 {
		w.mu.Unlock()
		return
	}
	if w.pendingReactionAdds > 0 {
		// Polling must not wait for DWS, but the corresponding Agent round must
		// still start only after every acknowledgement attempt has completed.
		// Completion rearms the quiet window; do not spin zero-duration timers.
		w.timer = nil
		w.mu.Unlock()
		return
	}
	if len(w.running) > 0 && (w.lane != "" || !w.onlyStackedCCRunningLocked()) {
		w.timer = nil
		if (w.lane != "" && !w.canMergeRoutesLocked(w.activeProxy)) || (w.activeProxy != "" && blocksAutomaticInput(w.engine.store.ItemSnapshot(w.activeProxy))) {
			w.mu.Unlock()
			return
		}
		// Codex app-server 可把普通新消息/引导追加到同一个 active turn。
		// Execution result 永远保留为独立结果 Round，不能为了尽快投递而
		// 打断或污染当前正在处理的 conversation episode。
		activeProxy := w.activeProxy
		hasEpisodeInputs := len(w.pendingMsgs) > 0 || len(w.pendingInstr) > 0
		w.mu.Unlock()
		if !hasEpisodeInputs {
			return
		}
		if activeProxy != "" && w.steerPending(activeProxy) {
			return
		}
		if activeProxy != "" {
			// Deferred-stale observation and cancellation claim are one turnMu
			// transaction. Never fall back to a role-only interrupt after checking
			// the marker: that TOCTOU could cancel before stale_turn is audited.
			_, _ = w.engine.interruptProxyTurnForReentry(w.subID, activeProxy)
		}
		return
	}
	resumeContinued := (w.hasTrigger || len(w.pendingInstr) > 0) && (len(w.pendingMsgs) > 0 || len(w.pendingInstr) > 0)
	if resumeContinued {
		if waiting := w.engine.waitingContinuedTurn(w.subID, w.lane); waiting != nil && (w.lane == "" || w.canMergeRoutesLocked(waiting.ID)) {
			item, adopted, err := w.adoptPendingForPlanLocked(waiting.ID)
			sub := w.sub
			w.mu.Unlock()
			if err != nil {
				slog.Error("resume continued turn failed to adopt pending inputs", "subscription", w.subID, "item", waiting.ID, "error", err)
				return
			}
			if adopted {
				w.engine.emit("inbox_updated", item)
			}
			if w.beginRound(waiting.ID) {
				w.launchClaimedRound(sub, waiting.ID)
			}
			return
		}
	}
	sub := w.sub
	var msgs []platformapi.Message
	var reactions []TriggerReaction
	var triggerIDs []string
	var instr []UserInstruction
	hasTrigger := false
	if w.hasTrigger || len(w.pendingInstr) > 0 {
		msgs = w.pendingMsgs
		reactions = append([]TriggerReaction(nil), w.pendingReactions...)
		w.markInflightMessagesLocked(msgs)
		w.markInflightTriggerReactionsLocked(reactions)
		triggerIDs = w.pendingTriggerIDs
		instr = w.pendingInstr
		hasTrigger = w.hasTrigger
		w.pendingMsgs, w.pendingReactions, w.pendingTriggerIDs, w.pendingInstr = nil, nil, nil, nil
		w.hasTrigger = false
	}
	execResults := w.pendingExecResults
	w.pendingExecResults = nil
	w.timer = nil
	w.mu.Unlock()

	// Human inputs and asynchronous results are different causal events. Even
	// when their quiet windows expire together, create separate rounds and let
	// beginRound serialize them on the subscription's Proxy session.
	if len(msgs) > 0 || len(instr) > 0 {
		w.dispatchRound(sub, msgs, reactions, triggerIDs, instr, nil, hasTrigger)
	}
	for _, event := range execResults {
		input := w.resultRoundInput(event)
		w.dispatchRound(sub, nil, nil, nil, nil, &input, false)
	}
}

// onlyStackedCCRunningLocked：正在跑的都是叠加 CC 的轮次。这时对话自己的新输入不插进去、
// 也不打断它们，照常建对话自己的轮次，排在后面。
func (w *subWorker) onlyStackedCCRunningLocked() bool {
	for id := range w.running {
		if item := w.engine.store.ItemSnapshot(id); item == nil || !item.CCStacked && item.Continuation == nil {
			return false
		}
	}
	return true
}

// ResultRoundInput binds one asynchronous execution result to the exact
// origin snapshot that owns its message identities. A result round never
// borrows identity from another result that happened to finish in the same
// quiet window.
type ResultRoundInput struct {
	Event               ExecResultEvent
	Messages            []platformapi.Message
	TriggeredMessageIDs []string
	ControlOnly         bool
	ConsoleOrigin       bool
}

func (w *subWorker) resultRoundInput(event ExecResultEvent) ResultRoundInput {
	input := ResultRoundInput{Event: event}
	if event.ItemID == "" {
		return input
	}
	origin := w.engine.store.ItemSnapshot(event.ItemID)
	if origin == nil {
		return input
	}
	input.Messages = append([]platformapi.Message(nil), origin.AllMessages()...)
	input.TriggeredMessageIDs = append([]string(nil), origin.TriggeredMessageIDs...)
	input.ControlOnly = origin.ControlOnly
	input.ConsoleOrigin = origin.ConsoleOrigin
	return input
}

func executionResultRoundID(subID, execID string) string {
	sum := sha256.Sum256([]byte(subID + "\x00" + execID))
	return subID + "-exec-" + fmt.Sprintf("%x", sum[:12])
}

func executionProgressRoundID(subID, execID string, sequence int64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d", subID, execID, sequence)))
	return subID + "-progress-" + fmt.Sprintf("%x", sum[:12])
}

func (w *subWorker) newExecutionResultRound(sub dingconfig.SubscriptionConfig, input ResultRoundInput) *InboxItem {
	item := newRoundItem(sub, nil, nil)
	item.ID = executionResultRoundID(sub.ID, input.Event.ExecID)
	item.ExecResults = []ExecResultEvent{input.Event}
	item.ControlOnly = input.ControlOnly
	item.ConsoleOrigin = input.ConsoleOrigin
	// Cross-link the result round back to the round that started the execution
	// so operators can answer "did that round send anything?" from either item
	// without parsing the deterministic result-round ID.
	item.OriginItemID = strings.TrimSpace(input.Event.ItemID)
	if origin := w.engine.store.ItemSnapshot(item.OriginItemID); origin != nil {
		// 结果回到发起执行的那条 CC，不改由对话或别的 CC 处理。
		item.CCID, item.StandID, item.CCStacked = origin.CCID, origin.StandID, origin.CCStacked
		item.ChatSession = origin.ChatSession
		inheritContinuation(item, origin)
	}
	// Carry the complete origin episode identity while advancing the delivery
	// cursor to the end. The result remains anchored to the exact messages that
	// started the execution without replaying them as new user input.
	if len(input.Messages) > 0 {
		item.Message = input.Messages[0]
		item.Messages = append([]platformapi.Message(nil), input.Messages...)
		item.TriggeredMessageIDs = append([]string(nil), input.TriggeredMessageIDs...)
		item.DeliveredMsgCount = len(item.Messages)
	}
	return item
}

func (w *subWorker) activateExecutionResultRound(item *InboxItem, created bool) {
	if item == nil {
		return
	}
	durable := w.engine.store.ItemSnapshot(item.ID)
	if durable == nil {
		return
	}
	if created {
		w.engine.emit("inbox_created", durable)
	}
	if durable.Status != StatusQueued && durable.Status != StatusProcessing {
		return
	}
	if w.beginRound(durable.ID) {
		w.launchClaimedRound(w.subscriptionSnapshot(), durable.ID)
	}
}

func (w *subWorker) newExecutionProgressRound(sub dingconfig.SubscriptionConfig, event ExecutionProgressEvent, origin *InboxItem) *InboxItem {
	item := newRoundItem(sub, nil, nil)
	item.ID = executionProgressRoundID(sub.ID, event.ExecID, event.Sequence)
	item.ExecutionProgress = []ExecutionProgressEvent{event}
	item.OriginItemID = strings.TrimSpace(event.ItemID)
	if origin != nil {
		if item.OriginItemID == "" {
			item.OriginItemID = origin.ID
		}
		item.ControlOnly = origin.ControlOnly
		item.ConsoleOrigin = origin.ConsoleOrigin
		item.CCID, item.StandID, item.CCStacked = origin.CCID, origin.StandID, origin.CCStacked
		item.ChatSession = origin.ChatSession
		inheritContinuation(item, origin)
		messages := origin.AllMessages()
		if len(messages) > 0 {
			item.Message = messages[0]
			item.Messages = append([]platformapi.Message(nil), messages...)
			item.TriggeredMessageIDs = append([]string(nil), origin.TriggeredMessageIDs...)
			item.DeliveredMsgCount = len(item.Messages)
		}
	}
	return item
}

func (w *subWorker) activateExecutionProgressRound(item *InboxItem, created bool) {
	if item == nil {
		return
	}
	durable := w.engine.store.ItemSnapshot(item.ID)
	if durable == nil {
		return
	}
	if created {
		w.engine.emit("inbox_created", durable)
	}
	if durable.Status != StatusQueued && durable.Status != StatusProcessing {
		return
	}
	if !w.engine.executionProgressRoundCurrent(durable) {
		updated, err := w.engine.store.MutateItem(durable.ID, func(i *InboxItem) {
			if i.Status == StatusQueued || i.Status == StatusProcessing {
				i.Status = StatusSuperseded
				i.UpdatedAt = time.Now()
			}
		})
		if err == nil {
			w.engine.emit("inbox_updated", updated)
		}
		return
	}
	if w.beginRound(durable.ID) {
		w.launchClaimedRound(w.subscriptionSnapshot(), durable.ID)
	}
}

// dispatchRound 创建一个新 round 并启动处理 goroutine。
func (w *subWorker) dispatchRound(sub dingconfig.SubscriptionConfig, msgs []platformapi.Message, reactions []TriggerReaction, triggerIDs []string, instr []UserInstruction, result *ResultRoundInput, hasTrigger bool) {
	item := newRoundItem(sub, msgs, instr)
	item.TriggerReactions = append([]TriggerReaction(nil), reactions...)
	item.TriggeredMessageIDs = append([]string(nil), triggerIDs...)
	if result == nil {
		w.mu.Lock()
		w.bindPendingLocked(item, triggerIDs)
		w.mu.Unlock()
	}
	if result != nil {
		item = w.newExecutionResultRound(sub, *result)
	}
	created := true
	var err error
	if result != nil {
		created, err = w.engine.store.InsertItem(item)
	} else {
		err = w.engine.store.UpsertItem(item)
	}
	if err != nil {
		slog.Error("create round item failed", "subscription", sub.ID, "error", err)
		var execResults []ExecResultEvent
		if result != nil {
			execResults = []ExecResultEvent{result.Event}
		}
		w.restorePending(msgs, reactions, triggerIDs, instr, execResults, hasTrigger)
		return
	}
	if result == nil && len(reactions) > 0 {
		w.clearInflightTriggerReactions(reactions)
	}
	if result == nil && len(msgs) > 0 {
		w.clearInflightMessages(msgs)
		// 这批消息已经落到轮次上：结束它们在事件收件箱里的事件。
		w.mu.Lock()
		for _, id := range triggerIDs {
			delete(w.pendingBindings, id)
		}
		w.mu.Unlock()
		w.settleRoundInputs(msgs, item)
	}
	if result != nil {
		w.activateExecutionResultRound(item, created)
		return
	}
	w.engine.emit("inbox_created", item)
	if w.beginRound(item.ID) {
		w.launchClaimedRound(sub, item.ID)
	}
}

func (w *subWorker) markInflightTriggerReactionsLocked(reactions []TriggerReaction) {
	if len(reactions) == 0 {
		return
	}
	if w.inflightReactions == nil {
		w.inflightReactions = make(map[string]struct{}, len(reactions))
	}
	for _, reaction := range reactions {
		key := triggerReactionStateKey(reaction.MessageID, reaction.OpenMessageID, reaction.ConversationID)
		if key != "" {
			w.inflightReactions[key] = struct{}{}
		}
	}
}

func (w *subWorker) markInflightMessagesLocked(msgs []platformapi.Message) {
	if len(msgs) == 0 {
		return
	}
	if w.inflightMessages == nil {
		w.inflightMessages = make(map[string]struct{}, len(msgs))
	}
	for _, msg := range msgs {
		key := messageHandoffStateKey(msg)
		if key != "" {
			w.inflightMessages[key] = struct{}{}
		}
	}
}

func (w *subWorker) clearInflightMessages(msgs []platformapi.Message) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, msg := range msgs {
		key := messageHandoffStateKey(msg)
		if key != "" {
			delete(w.inflightMessages, key)
		}
	}
}

func (w *subWorker) clearInflightTriggerReactions(reactions []TriggerReaction) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, reaction := range reactions {
		key := triggerReactionStateKey(reaction.MessageID, reaction.OpenMessageID, reaction.ConversationID)
		if key != "" {
			delete(w.inflightReactions, key)
		}
	}
}

func (w *subWorker) launchClaimedRound(sub dingconfig.SubscriptionConfig, itemID string) {
	w.engine.roundWorkers.Add(1)
	go func() {
		defer w.engine.roundWorkers.Add(-1)
		// Panic padding (issue #696084): one faulty round must never kill the
		// whole server process. The recover persists a structured crash
		// record and marks the round failed; endRound is the exact-once claim
		// release for both the normal and the panic path.
		defer w.endRound(itemID)
		defer w.engine.recoverRoundPanic(sub.ID, itemID)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if delay := w.engine.runtimeConfigSnapshot().MessageProcessDelay; delay > 0 {
			slog.Info("message process delay", "item", itemID, "delay", delay)
			time.Sleep(delay)
		}
		if w.engine.skipRoundIfOwnerReplied(ctx, sub, itemID) {
			return
		}
		if err := w.engine.runClaimedRound(ctx, sub, w, itemID); err != nil {
			slog.Error("process round failed", "subscription", sub.ID, "item", itemID, "error", err)
		}
	}()
}

// recoverRoundPanic contains a panic from the claimed-round goroutine so a
// single faulty round cannot take down the server (issue #696084). The panic
// value and stack are emitted as a structured error log and persisted to a
// durable JSONL crash record, and the round is marked failed. The deferred
// endRound in launchClaimedRound releases the round claim afterwards.
func (e *Engine) recoverRoundPanic(subID, itemID string) {
	rec := recover()
	if rec == nil {
		return
	}
	// The recovery path must not be able to escalate the failure it is recovering
	// from. Measured 2026-08-18: a round panicked because the Store had been closed
	// under it, and this function then panicked on the same nil backend while
	// persisting that failure — the recover became a repanic and killed the process,
	// so the containment for "one faulty round must not take down the server"
	// (issue #696084) did exactly what it exists to prevent.
	//
	// The nil backend itself is fixed at the source (ErrStoreClosed, store_sqlite.go).
	// This second net stays because its justification does not depend on that one
	// bug: everything below runs while the process is already in a bad state, and any
	// future panic here would again be worse than the original.
	defer func() {
		if nested := recover(); nested != nil {
			slog.Error("round panic recovery itself panicked; the original round failure was not persisted",
				"subscription", subID,
				"item", itemID,
				"original_panic", fmt.Sprint(rec),
				"recovery_panic", fmt.Sprint(nested),
				"recovery_stack", string(debug.Stack()),
			)
		}
	}()
	stack := debug.Stack()
	slog.Error("round worker panic recovered",
		"subscription", subID,
		"item", itemID,
		"panic", fmt.Sprint(rec),
		"stack", string(stack),
	)
	e.writeRoundPanicRecord(subID, itemID, rec, stack)
	item, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		if isTerminalStatus(i.Status) {
			return
		}
		i.Status = StatusFailed
		i.Error = fmt.Sprintf("round worker panic: %v", rec)
		i.UpdatedAt = time.Now()
	})
	if err != nil {
		slog.Error("mark panicked round as failed", "subscription", subID, "item", itemID, "error", err)
		return
	}
	e.emit("inbox_updated", item)
}

type roundPanicRecord struct {
	Kind           string `json:"kind"`
	SubscriptionID string `json:"subscription_id"`
	ItemID         string `json:"item_id"`
	At             string `json:"at"`
	Panic          string `json:"panic"`
	Stack          string `json:"stack"`
}

// writeRoundPanicRecord appends one structured crash record below
// <data_dir>/logs so a recovered round panic survives process restarts.
// Best effort: logging already carries the same content.
func (e *Engine) writeRoundPanicRecord(subID, itemID string, rec any, stack []byte) {
	dataDir := e.runtimeConfigSnapshot().DataDir
	if strings.TrimSpace(dataDir) == "" {
		return
	}
	record := roundPanicRecord{
		Kind:           "round_panic",
		SubscriptionID: subID,
		ItemID:         itemID,
		At:             time.Now().Format(time.RFC3339Nano),
		Panic:          fmt.Sprint(rec),
		Stack:          string(stack),
	}
	data, err := json.Marshal(record)
	if err != nil {
		return
	}
	logDir := filepath.Join(dataDir, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		slog.Warn("create logs dir for round panic record", "dir", logDir, "error", err)
		return
	}
	path := filepath.Join(logDir, "round-panics.jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		slog.Warn("open round panic record file", "path", path, "error", err)
		return
	}
	defer f.Close()
	if _, err := f.Write(append(data, '\n')); err != nil {
		slog.Warn("write round panic record", "path", path, "error", err)
	}
}

func (w *subWorker) restorePending(msgs []platformapi.Message, reactions []TriggerReaction, triggerIDs []string, instr []UserInstruction, execResults []ExecResultEvent, hasTrigger bool) {
	w.mu.Lock()
	for _, msg := range msgs {
		key := messageHandoffStateKey(msg)
		if key != "" {
			delete(w.inflightMessages, key)
		}
	}
	for _, reaction := range reactions {
		key := triggerReactionStateKey(reaction.MessageID, reaction.OpenMessageID, reaction.ConversationID)
		if key != "" {
			delete(w.inflightReactions, key)
		}
	}
	w.pendingMsgs = append(append([]platformapi.Message(nil), msgs...), w.pendingMsgs...)
	w.pendingReactions = appendUniqueTriggerReactions(reactions, w.pendingReactions)
	w.pendingTriggerIDs = appendUniqueStrings(triggerIDs, w.pendingTriggerIDs...)
	w.pendingInstr = append(append([]UserInstruction(nil), instr...), w.pendingInstr...)
	w.pendingExecResults = append(append([]ExecResultEvent(nil), execResults...), w.pendingExecResults...)
	w.hasTrigger = w.hasTrigger || hasTrigger
	if len(w.running) == 0 && (w.hasTrigger || len(w.pendingInstr) > 0 || len(w.pendingExecResults) > 0) {
		// An expired routed window must not busy-loop on a failed DB write.
		w.scheduleWindowLocked(time.Second)
	}
	w.mu.Unlock()
}

// adoptPending 把聚合窗里的消息和引导并入指定轮次。
// 在每次 proxy 尝试前调用，保证被打断后重入时上下文完整。
// Execution result 始终留在 pending，由 flush 创建独立结果 round。
func (w *subWorker) adoptPending(itemID string) bool {
	if item := w.engine.store.ItemSnapshot(itemID); item != nil && blocksAutomaticInput(item) {
		return false
	}
	w.mu.Lock()
	if w.pendingReactionAdds > 0 {
		w.mu.Unlock()
		return false
	}
	item, adopted, err := w.adoptPendingForPlanLocked(itemID)
	w.mu.Unlock()
	if err != nil {
		slog.Error("adopt pending inputs failed", "subscription", w.subID, "item", itemID, "error", err)
		return false
	}
	if adopted {
		w.engine.emit("inbox_updated", item)
	}
	return adopted
}

func (w *subWorker) beginRound(itemID string) bool {
	w.engine.pollMu.RLock()
	defer w.engine.pollMu.RUnlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	live, configured := w.engine.subscriptionWithConfigLockHeld(w.subID)
	if !configured || !live.IsEnabled() || w.engine.talkOwnsSource(live) {
		return false
	}
	if item := w.engine.store.Item(itemID); item != nil && item.SteeredTo != "" {
		return false
	}
	if w.running[itemID] {
		return false
	}
	if len(w.running) > 0 {
		for _, waitingID := range w.waiting {
			if waitingID == itemID {
				return false
			}
		}
		w.waiting = append(w.waiting, itemID)
		return false
	}
	w.running[itemID] = true
	return true
}

func (w *subWorker) endRound(itemID string) {
	w.mu.Lock()
	delete(w.running, itemID)
	reenter := w.reenter[itemID]
	delete(w.reenter, itemID)
	if reenter {
		item := w.engine.store.Item(itemID)
		if item != nil && !isTerminalStatus(item.Status) {
			alreadyWaiting := false
			for _, waitingID := range w.waiting {
				if waitingID == itemID {
					alreadyWaiting = true
					break
				}
			}
			if !alreadyWaiting {
				// Re-enter the invalidated item before unrelated queued rounds. Its
				// newer revision has already superseded the old in-flight decision.
				w.waiting = append([]string{itemID}, w.waiting...)
			}
		}
	}
	var next string
	for len(w.running) == 0 && len(w.waiting) > 0 {
		next = w.waiting[0]
		w.waiting = w.waiting[1:]
		item := w.engine.store.Item(next)
		if item == nil || isTerminalStatus(item.Status) {
			next = ""
			continue
		}
		w.running[next] = true
	}
	sub := w.sub
	// 轮次退出时仍有未领养的 pending（如用户中断导致提前返回）：
	// 仅当 pending 中有触发消息、引导或执行结果时才重新挂表，避免非触发消息
	// 绕过 trigger_keywords 过滤被错误派发为新轮次。
	if len(w.running) == 0 && (w.hasTrigger || len(w.pendingInstr) > 0 || len(w.pendingExecResults) > 0) {
		w.resetTimerLocked()
	}
	w.mu.Unlock()
	if next != "" {
		w.launchClaimedRound(sub, next)
	}
}

func (w *subWorker) isRunning(itemID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running[itemID]
}

// sortedRunning 返回所有 running 中的 item ID（已按创建时间降序）。
// 调用方必须持有 w.mu。
func (w *subWorker) sortedRunning() []string {
	ids := make([]string, 0, len(w.running))
	for id := range w.running {
		ids = append(ids, id)
	}
	// 按创建时间降序（最新的在前）
	sort.Slice(ids, func(i, j int) bool {
		itemI := w.engine.store.Item(ids[i])
		itemJ := w.engine.store.Item(ids[j])
		if itemI == nil || itemJ == nil {
			return ids[i] > ids[j]
		}
		return itemI.CreatedAt.After(itemJ.CreatedAt)
	})
	return ids
}

func (w *subWorker) setActiveProxy(itemID string, revision int64, msgEnd, instrEnd, execResultEnd int) {
	w.mu.Lock()
	w.activeProxy = itemID
	w.activeRevision = revision
	w.activeMsgEnd = msgEnd
	w.activeInstrEnd = instrEnd
	w.activeExecResultEnd = execResultEnd
	w.mu.Unlock()
}

func (w *subWorker) clearActiveProxy(itemID string) {
	w.mu.Lock()
	if w.activeProxy == itemID {
		w.activeProxy = ""
		w.activeRevision = 0
		w.activeMsgEnd = 0
		w.activeInstrEnd = 0
		w.activeExecResultEnd = 0
	}
	w.mu.Unlock()
}

func (w *subWorker) activeDeliveryEnds(itemID string) (msgEnd, instrEnd, execResultEnd int, ok bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.activeProxy != itemID {
		return 0, 0, 0, false
	}
	return w.activeMsgEnd, w.activeInstrEnd, w.activeExecResultEnd, true
}

// steerPending 把聚合窗内的新消息/引导领养到活跃 item，并尝试追加到
// 同一个 agent turn。失败时消息已经保存在 item 中，随后 interrupt/re-enter
// 会从未推进的投递游标继续处理，不会丢失。
func (w *subWorker) steerPending(itemID string) bool {
	if item := w.engine.store.ItemSnapshot(itemID); item != nil && blocksAutomaticInput(item) {
		return false
	}
	adopted := w.adoptPending(itemID)
	if !adopted {
		item := w.engine.store.ItemSnapshot(itemID)
		if item != nil && !isTerminalStatus(item.Status) && item.ActionPlan != nil && !replaceableContinuedActionPlan(item) {
			// A terminal plan already owns this Round. Keep the mailbox intact;
			// endRound will rearm it after the old plan finishes, and flush will
			// create a fresh Round for these later inputs.
			return true
		}
	}

	w.mu.Lock()
	if w.activeProxy != itemID {
		w.mu.Unlock()
		return false
	}
	msgStart := w.activeMsgEnd
	instrStart := w.activeInstrEnd
	execResultStart := w.activeExecResultEnd
	w.mu.Unlock()

	item := w.engine.store.ItemSnapshot(itemID)
	if item == nil || item.Status != StatusProcessing {
		return false
	}
	allMessages := item.AllMessages()
	if msgStart > len(allMessages) || instrStart > len(item.Instructions) || execResultStart > len(item.ExecResults) {
		return false
	}
	if len(item.ExecResults) > execResultStart || (item.ExecutionResult != "" && !item.DeliveredExecutionResult) {
		return false
	}

	steerItem := *item
	steerItem.DeliveredMsgCount = msgStart
	steerItem.DeliveredInstrCount = instrStart
	steerItem.DeliveredExecResultCount = execResultStart
	// Keep the config read lease through the steer protocol call. This makes a
	// completed false->true config PUT a real cutover: either this old, non-Mission
	// steer finishes before PUT returns, or the new value forces interrupt/re-entry.
	w.engine.pollMu.RLock()
	liveSub, live := w.engine.subscriptionForItemLocked(item)
	if !live || !liveSub.IsEnabled() {
		w.engine.pollMu.RUnlock()
		return false
	}
	promptSub := effectivePromptSubscription(w.engine.cfg, liveSub)
	configuredMissionCapable := w.engine.cfg.CrossSubscriptionCoordinationEnabled(liveSub)

	missionContext := w.engine.missionTurnContextForSubscription(liveSub, &steerItem)
	prompt := buildIncomingUserMessageWithMission(promptSub, &steerItem, missionContext, w.engine.recentOutbound(w.subID, recentOutboundPromptLimit))
	if prompt == "" {
		w.engine.pollMu.RUnlock()
		return true
	}
	// Mission authority is revision-scoped. TurnSteerCapturer cannot expose an
	// atomic "prompt is now model-visible" callback, so updating activeRevision
	// either before or after Steer creates an authority window. Mission-capable
	// source subscriptions and any Turn carrying Mission context therefore use
	// the existing interrupt/re-enter path: the next Proxy Turn gets one fresh
	// capability, one exact revision, and one exact evidence delta.
	if configuredMissionCapable || steerItem.SubscriptionMessage != nil || !missionContext.Empty() {
		w.engine.pollMu.RUnlock()
		return false
	}

	images := imageAttachmentsFromMessages(allMessages[msgStart:])
	images = append(images, imageAttachmentsFromInstructions(item.Instructions[instrStart:])...)
	steered, deferred, err := w.engine.steerProxyTurn(w.subID, itemID, prompt, images, func() error {
		return nil
	})
	w.engine.pollMu.RUnlock()
	if err != nil {
		slog.Debug("same-turn steer failed; falling back to interrupt", "subscription", w.subID, "item", itemID, "error", err)
		return false
	}
	if deferred {
		return true
	}
	if !steered {
		return false
	}

	w.mu.Lock()
	if w.activeProxy == itemID {
		w.activeRevision = item.CurrentRevision()
		w.activeMsgEnd = len(allMessages)
		w.activeInstrEnd = len(item.Instructions)
		w.activeExecResultEnd = len(item.ExecResults)
	}
	w.mu.Unlock()
	return true
}

// claimExec 占用 execution 槽位；返回被顶掉的前一轮 item id（无则空串）。
func (w *subWorker) claimExec(itemID string) (prev string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.execItem != "" && w.execItem != itemID {
		prev = w.execItem
	}
	w.execItem = itemID
	return prev
}

func (w *subWorker) releaseExec(itemID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.execItem == itemID {
		w.execItem = ""
	}
}

// roleOf 返回 item 当前所处的轮次阶段："proxy"、"execution" 或 ""。
func (w *subWorker) roleOf(itemID string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.activeProxy == itemID {
		return "proxy"
	}
	if w.execItem == itemID {
		return "execution"
	}
	return ""
}

func (w *subWorker) markReenter(itemID string) {
	w.mu.Lock()
	w.reenter[itemID] = true
	w.mu.Unlock()
}

// markReenterIfRunning durably (within the worker lifecycle) asks endRound to
// schedule the same item again. It closes the gap where beginRound observes an
// old invocation as running and otherwise drops a fire-and-forget activation.
func (w *subWorker) markReenterIfRunning(itemID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.running[itemID] {
		return false
	}
	w.reenter[itemID] = true
	return true
}

func (w *subWorker) consumeReenter(itemID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.reenter[itemID] {
		delete(w.reenter, itemID)
		return true
	}
	return false
}

// executionBusyTask 返回其他轮次正在执行的任务描述（用于 proxy 提示）。
func (w *subWorker) executionBusyTask(itemID string) string {
	w.mu.Lock()
	busy := w.execItem
	w.mu.Unlock()
	if busy == "" || busy == itemID {
		return ""
	}
	item := w.engine.store.Item(busy)
	if item == nil || item.Decision == nil {
		return ""
	}
	return item.Decision.Task
}

func newRoundItem(sub dingconfig.SubscriptionConfig, msgs []platformapi.Message, instr []UserInstruction) *InboxItem {
	now := time.Now()
	first := platformapi.Message{}
	if len(msgs) > 0 {
		first = msgs[0]
	}
	return &InboxItem{
		ID:             sub.ID + "-r" + strconv.FormatInt(now.UnixNano(), 36) + "-" + strconv.FormatUint(rand.Uint64(), 36),
		Revision:       1,
		SubscriptionID: sub.ID,
		Subscription:   sub.Name,
		Status:         StatusQueued,
		CreatedAt:      now,
		UpdatedAt:      now,
		Message:        first,
		Messages:       msgs,
		Instructions:   instr,
		Source:         sub.Source,
		Mode:           sub.Mode,
		SendPolicy:     sub.SendPolicy,
	}
}

func appendUniqueStrings(existing []string, values ...string) []string {
	seen := make(map[string]struct{}, len(existing)+len(values))
	for _, value := range existing {
		seen[value] = struct{}{}
	}
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		existing = append(existing, value)
	}
	return existing
}
