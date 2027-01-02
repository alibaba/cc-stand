package bridge

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/alibaba/cc-stand/agent/acpsession"
	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

const (
	controlACPInitialize   = "acp_initialize_retry"
	controlACPPrompt       = "acp_prompt_recovery"
	controlACPFinished     = "acp_retry_finished"
	maxACPPromptRecoveries = 2
	acpRecoveryDirective   = "上一轮因 Agent 内部错误中断。请根据原会话已有上下文和工具结果完成剩余工作，不重复已完成的操作。先核对已有执行结果和已提交的业务动作；不要重复审批、发送、创建待办或其他外部写入。外部写入结果不明时停止操作并说明需要核对，不要猜测成功或重新执行。"
)

func acpAgentName(agentType string) string {
	if d, ok := agentruntime.DefaultRegistry.Lookup(agentType); ok {
		return d.DisplayName
	}
	return agentType
}

func acpReason(kind string) string {
	switch kind {
	case "timeout":
		return "超时"
	case "disconnected", "closed":
		return "连接中断"
	case "system":
		return "遇到暂时性系统错误"
	case "canceled":
		return "已取消"
	case "rejected":
		return "请求被拒绝"
	default:
		return "遇到内部错误"
	}
}

func acpRecoverySpent(item *InboxItem) bool { return item != nil && item.ACPPromptRecoveryCount > 0 }

// Called with turnMu held. No I/O is performed under this ownership check.
func acpTurnCurrent(ctx context.Context, rt *agentRuntime, itemID string, epoch uint64) bool {
	return ctx.Err() == nil && !rt.interrupted && !rt.sessionTainted && rt.turnItemID == itemID && rt.turnEpoch == epoch &&
		!(rt.staleInterruptItemID == itemID && rt.staleInterruptEpoch == epoch)
}

func (e *Engine) appendACPProgress(ctx context.Context, rt *agentRuntime, itemID, role string, epoch uint64, control, content string, done bool) error {
	rec := EventRecord{At: time.Now(), Role: role, Type: agentruntime.EventType("control"), Control: control, Content: content, Done: done}
	rt.turnMu.Lock()
	if !acpTurnCurrent(ctx, rt, itemID, epoch) {
		rt.turnMu.Unlock()
		return errTurnInterrupted
	}
	written := false
	item, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		if i.UserInterrupted || i.Status == StatusSuperseded {
			return
		}
		appendEventRecord(i, rec)
		written = true
	})
	rt.turnMu.Unlock()
	if err != nil {
		return fmt.Errorf("persist ACP progress: %w", err)
	}
	if !written {
		return errTurnInterrupted
	}
	e.emitAgentEvent(item.SubscriptionID, rec)
	return nil
}

// Progress and its cancellation exist only until this Send returns. Session
// events still have exactly one reader: runAgentTurnOnce.
func (e *Engine) sendWithACPProgress(ctx context.Context, rt *agentRuntime, session agentruntime.AgentSession, itemID, role, prompt string, images []agentruntime.ImageAttachment, epoch uint64) error {
	sender, ok := session.(agentruntime.SessionProgressSender)
	if !ok {
		return session.Send(prompt, images, nil)
	}
	startupCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var progressErr error
	retried := false
	retryPhase, retryAttempt, retryLimit := "初始化", 0, 0
	err := sender.SendWithProgress(startupCtx, prompt, images, nil, func(p agentruntime.SessionStartupProgress) {
		if p.Attempt < 2 || p.MaxAttempts < 2 || p.Attempt > p.MaxAttempts {
			return
		}
		phase := "初始化"
		switch p.Phase {
		case "initialize":
		case "process_start":
			phase = "启动"
		case "process_fallback":
			phase = "直接启动"
		default:
			return
		}
		retried = true
		retryPhase, retryAttempt, retryLimit = phase, p.Attempt, p.MaxAttempts
		message := fmt.Sprintf("%s %s%s，正在重试（%d/%d）", acpAgentName(rt.agentType), phase, acpReason(p.Reason), p.Attempt, p.MaxAttempts)
		if p.Phase == "process_fallback" {
			message = fmt.Sprintf("%s 启动监管不可用，正在直接启动 Agent（%d/%d）", acpAgentName(rt.agentType), p.Attempt, p.MaxAttempts)
		}
		if progressErr == nil {
			progressErr = e.appendACPProgress(startupCtx, rt, itemID, role, epoch, controlACPInitialize, message, false)
		}
		if progressErr != nil {
			cancel()
		}
	})
	if progressErr != nil {
		return progressErr
	}
	if err == nil && retried {
		message := fmt.Sprintf("%s %s重试成功（%d/%d）", acpAgentName(rt.agentType), retryPhase, retryAttempt, retryLimit)
		if retryPhase == "直接启动" {
			message = fmt.Sprintf("%s 已直接启动，当前没有独立进程监管（%d/%d）", acpAgentName(rt.agentType), retryAttempt, retryLimit)
		}
		if progressErr := e.appendACPProgress(ctx, rt, itemID, role, epoch, controlACPFinished, message, true); progressErr != nil {
			return &acpDeliveredError{progressErr}
		}
		return nil
	}
	var requestErr *acpsession.RequestError
	if errors.As(err, &requestErr) && requestErr.Method == "initialize" {
		return fmt.Errorf("%s 初始化%s: %w", acpAgentName(rt.agentType), acpReason(requestErr.Kind), err)
	}
	return err
}

// Send has already accepted the prompt; a subsequent audit write failure must
// not be mislabeled errNotDelivered and cause the original input to be replayed.
type acpDeliveredError struct{ error }

func (e *acpDeliveredError) Unwrap() error { return e.error }

var errACPDecisionAlreadyCommitted = errors.New("ACP turn already has a durable decision")
var errACPRecoveryExhausted = errors.New("本轮 ACP 恢复额度已用尽")

func (e *Engine) claimACPPromptRecovery(ctx context.Context, rt *agentRuntime, itemID, role string, epoch uint64, code int, delay time.Duration) error {
	rec := EventRecord{At: time.Now(), Role: role, Type: agentruntime.EventType("control"), Control: controlACPPrompt}
	rt.turnMu.Lock()
	if !acpTurnCurrent(ctx, rt, itemID, epoch) {
		rt.turnMu.Unlock()
		return errTurnInterrupted
	}
	var blocked error
	item, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		switch {
		case i.UserInterrupted || i.Status == StatusSuperseded:
			blocked = errTurnInterrupted
		case actionPlanHasUnknownDelivery(i) || currentProxyRoundHasDeliveryUnknown(i):
			blocked = errors.New(implicitTurnDeliveryUnknownFailure)
		case isTerminalStatus(i.Status) || i.Status == StatusDraft:
			blocked = errACPDecisionAlreadyCommitted
		case i.ACPPromptRecoveryCount >= maxACPPromptRecoveries:
			blocked = errACPRecoveryExhausted
		default:
			i.ACPPromptRecoveryCount++
			rec.Content = fmt.Sprintf("%s 执行遇到内部错误（ACP %d），将在 %d 秒后恢复并重试（%d/%d）",
				acpAgentName(rt.agentType), code, int(delay/time.Second), i.ACPPromptRecoveryCount+1, maxACPPromptRecoveries+1)
			appendEventRecord(i, rec)
		}
	})
	rt.turnMu.Unlock()
	if err != nil {
		return fmt.Errorf("persist ACP recovery quota: %w", err)
	}
	if blocked != nil {
		return blocked
	}
	// This control has no model/tool error payload and cannot affect failure stats.
	e.emitAgentEvent(item.SubscriptionID, rec)
	return nil
}

type acpRecoveryFailure struct {
	name     string
	attempts int
	reason   string
}

func (e *acpRecoveryFailure) Error() string {
	return fmt.Sprintf("%s 执行失败（已尝试 %d/%d 次）：%s", e.name, e.attempts, maxACPPromptRecoveries+1, e.reason)
}

func acpRecoveryFailureFor(rt *agentRuntime, attempts int, err error) error {
	var existing *acpRecoveryFailure
	if errors.As(err, &existing) {
		return existing
	}
	reason := "原会话无法可靠恢复，停止自动重试"
	var requestErr *acpsession.RequestError
	if errors.As(err, &requestErr) {
		reason = acpReason(requestErr.Kind) + ": " + requestErr.Error()
	}
	if err != nil && err.Error() == implicitTurnDeliveryUnknownFailure {
		reason = implicitTurnDeliveryUnknownFailure + "：外部写入结果不明，停止自动恢复"
	}
	return &acpRecoveryFailure{name: acpAgentName(rt.agentType), attempts: attempts, reason: reason}
}

// The caller holds rt.mu for the original Turn. This continuation retains the
// same capability, epoch, input endpoints and persisted business actions.
func (e *Engine) recoverACPPrompt(ctx context.Context, sub dingconfig.SubscriptionConfig, rt *agentRuntime, old agentruntime.AgentSession, itemID, role string, epoch uint64, failure error) (agentruntime.AgentSession, error) {
	var requestErr *acpsession.RequestError
	if !errors.As(failure, &requestErr) || !acpsession.IsPromptInternalError(failure) {
		return nil, errors.New("ACP prompt failure does not qualify for recovery")
	}
	// The provider may have hidden throttling behind an internal error.
	// Stagger each continuation without guessing HTTP details or replaying input.
	delay := time.Duration(1+rand.IntN(3)) * time.Second
	if err := e.claimACPPromptRecovery(ctx, rt, itemID, role, epoch, requestErr.Code, delay); err != nil {
		return nil, err
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, errTurnInterrupted
	case <-timer.C:
	}
	sid := old.CurrentSessionID()
	if sid == "" {
		return nil, errors.New("original ACP session ID is unavailable")
	}
	session := old
	if !old.Alive() {
		if err := e.closeRuntimeSession(sub.ID, role, rt); err != nil {
			return nil, errors.New("failed ACP child could not be reaped")
		}
		rt.turnMu.Lock()
		current := acpTurnCurrent(ctx, rt, itemID, epoch)
		rt.turnMu.Unlock()
		if !current {
			return nil, errTurnInterrupted
		}
		// Never pass an empty ID or consult the generic fresh-session fallback.
		var err error
		session, err = rt.agent.StartSession(context.Background(), sid)
		if err != nil {
			return nil, err
		}
		if session == nil {
			return nil, errors.New("agent returned nil while restoring original ACP session")
		}
		rt.session = session
		rt.sessionTeardown = newRuntimeSessionTeardown(session)
	}
	if id := session.CurrentSessionID(); id != "" && id != sid {
		return nil, errors.New("agent did not retain the original ACP session")
	}
	rt.turnMu.Lock()
	if !acpTurnCurrent(ctx, rt, itemID, epoch) {
		rt.turnMu.Unlock()
		return nil, errTurnInterrupted
	}
	item := e.store.ItemSnapshot(itemID)
	if item == nil || item.UserInterrupted || item.Status == StatusSuperseded {
		rt.turnMu.Unlock()
		return nil, errTurnInterrupted
	}
	if actionPlanHasUnknownDelivery(item) || currentProxyRoundHasDeliveryUnknown(item) {
		rt.turnMu.Unlock()
		return nil, errors.New(implicitTurnDeliveryUnknownFailure)
	}
	if isTerminalStatus(item.Status) || item.Status == StatusDraft {
		rt.turnMu.Unlock()
		return nil, errACPDecisionAlreadyCommitted
	}
	rt.turnSession, rt.turnTeardown = session, rt.sessionTeardown
	rt.sendStarted = true
	rt.turnMu.Unlock()
	defer func() {
		rt.turnMu.Lock()
		if rt.turnEpoch == epoch && rt.turnItemID == itemID {
			rt.sendStarted = false
		}
		rt.turnMu.Unlock()
	}()
	prompt := acpRecoveryDirective
	if role == "proxy" {
		prompt = buildDirectiveOnlyProxyTurnInput(sub, "acp_prompt_recovery", prompt)
	}
	if err := e.sendWithACPProgress(ctx, rt, session, itemID, role, prompt, nil, epoch); err != nil {
		return nil, err
	}
	if session.CurrentSessionID() != sid {
		return nil, errors.New("agent changed the original ACP session during recovery")
	}
	if role == "proxy" {
		e.rememberProxyProcess(sub.ID, session, sub.CCID)
	}
	return session, nil
}
