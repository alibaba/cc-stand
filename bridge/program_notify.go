package bridge

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// Program notifications contain caller-authored text for a subscription. The
// local API reuses subscription permissions, approval and Action Plan delivery;
// it never asks an Agent to rewrite the text or grants manual-send authority.
const (
	ProgramNotifyStatusAccepted       = "accepted"
	ProgramNotifyStatusPendingApprove = "pending_approval"
	ProgramNotifyStatusSent           = "sent"
	ProgramNotifyStatusFailed         = "failed"
	ProgramNotifyStatusUnknown        = "unknown"

	ProgramNotifyCodeNotFound         = "not_found"
	ProgramNotifyCodeDisabled         = "disabled"
	ProgramNotifyCodeNotAuthorized    = "not_authorized"
	ProgramNotifyCodeExtendedSendDeny = "extended_send_denied"
	ProgramNotifyCodeConflict         = "conflict"
	ProgramNotifyCodeInvalidRequest   = "invalid_request"
	ProgramNotifyCodeUnknownResult    = "unknown_result"
	programNotifyItemIDPrefix         = "notify-"
	programNotifyMessageIDPrefix      = "proactive-notify-"
	programNotifyReplyRef             = "program-notify"
	// ProgramNotifyMaxBodyBytes 是通知正文上限；CLI 与入口共用同一判据，
	// 避免两侧对「多大算非法」有不同答案。
	ProgramNotifyMaxBodyBytes          = 64000
	programNotifyOriginalIdempotency   = "idempotency_conflict"
	programNotifyOriginalExtendProacti = "allow_extended_send_disabled_for_proactive"
	programNotifyOriginalDirectTarget  = "direct_reply_target_unavailable"
	programNotifyOriginalGroupTarget   = "group_target_unavailable"
)

// ProgramNotifyRequest 是一次程序通知调用。Source 是来源标签（不是身份凭证），Body 是调用方原始正文。
type ProgramNotifyRequest struct {
	Source         string `json:"source"`
	SubscriptionID string `json:"subscription_id"`
	RequestID      string `json:"request_id"`
	Body           string `json:"body"`
}

// ProgramNotifyEnvelope 是交接契约·通知面规定的线上形状：键序固定为
// request_id, delivery_id, status, error_code；前三个恒在（可为 null），
// error_code 只作为第四键在非成功时出现。字段顺序即键序，不得调整。
type ProgramNotifyEnvelope struct {
	RequestID  *string `json:"request_id"`
	DeliveryID *string `json:"delivery_id"`
	Status     *string `json:"status"`
	ErrorCode  *string `json:"error_code,omitempty"`
}

// ProgramNotifyOutcome 是入口的内部裁决结果：冻结信封 + 人类可读诊断。
// 诊断只写 stderr，绝不进入 stdout 的机器结果。
type ProgramNotifyOutcome struct {
	Envelope ProgramNotifyEnvelope
	// Diagnostics 面向 stderr：未受理时说明原侧原因（D2-a 映射证据），
	// 受理后失败时说明投递记录位置。
	Diagnostics string
}

func programNotifyString(value string) *string {
	v := value
	return &v
}

// programNotifyNotAccepted 构造「未受理」形状：delivery_id/status 均为 null，
// error_code 为六码之一，request_id 原样回显（invalid_request 允许为 null）。
func programNotifyNotAccepted(requestID, code, diagnostics string) ProgramNotifyOutcome {
	outcome := ProgramNotifyOutcome{
		Envelope: ProgramNotifyEnvelope{
			DeliveryID: nil,
			Status:     nil,
			ErrorCode:  programNotifyString(code),
		},
		Diagnostics: diagnostics,
	}
	if requestID != "" {
		outcome.Envelope.RequestID = programNotifyString(requestID)
	}
	return outcome
}

// programNotifyInvalidRequest 是 invalid_request 的构造口：唯一允许
// request_id 为 null 的未受理码。
func programNotifyInvalidRequest(requestID, diagnostics string) ProgramNotifyOutcome {
	return programNotifyNotAccepted(requestID, ProgramNotifyCodeInvalidRequest, diagnostics)
}

// programNotifyToken 生成投递记录与消息 ID 的随机后缀。ID 不是安全凭证，
// 平台 RNG 短暂不可用时退回时间戳，keep 住「非空且唯一」这一条不变量。
func programNotifyToken() string {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err == nil {
		return hex.EncodeToString(raw[:])
	}
	return fmt.Sprintf("fallback-%d", time.Now().UnixNano())
}

// programNotifyBodyHash 摘要调用方原始正文。交接契约·去重与目标语义的判据是
// 「同键、同正文」，摘要必须只覆盖调用方给出的字节，不包含平台包装。
func programNotifyBodyHash(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// SubmitProgramNotification validates input, replays an existing dedup record,
// then checks the subscription before atomically recording and delivering a new
// notification. Source is a descriptive namespace, not a caller credential.
//
// 受理时冻结的是订阅 ID，不是解析后的会话目标：去重键
// (source, subscription_id, request_id) 与投递记录都只存 ID，target / openId /
// profile 每次投递时按当前配置重新解析（Engine.subscription → ExecuteActionPlan，
// 操作员显式重试走 RetryActionPlan，同样是按 ID 现解析）。所以订阅改绑之后，
// 对旧记录的一次显式重试会发往新会话——这是有意语义，不是缺陷：通知跟随订阅
// 这个逻辑目标，而不是快照一个可能已经作废的会话地址。需要锁定原会话时不要改绑
// 该订阅，或改绑后不再重试旧记录（docs/peer-handoff-epic.md「发送状态消息」）。
func (e *Engine) SubmitProgramNotification(ctx context.Context, req ProgramNotifyRequest) (ProgramNotifyOutcome, error) {
	source := strings.TrimSpace(req.Source)
	subscriptionID := strings.TrimSpace(req.SubscriptionID)
	requestID := strings.TrimSpace(req.RequestID)
	if source == "" {
		return programNotifyInvalidRequest(requestID, "缺少 --source"), nil
	}
	if requestID == "" {
		return programNotifyInvalidRequest("", "缺少 --request-id"), nil
	}
	if subscriptionID == "" {
		return programNotifyInvalidRequest(requestID, "缺少目标订阅 ID"), nil
	}
	if strings.TrimSpace(req.Body) == "" {
		return programNotifyInvalidRequest(requestID, "通知正文为空"), nil
	}
	if len(req.Body) > ProgramNotifyMaxBodyBytes {
		return programNotifyInvalidRequest(requestID, fmt.Sprintf("通知正文超过 %d 字节", ProgramNotifyMaxBodyBytes)), nil
	}

	// A replay reads the original result even if the subscription is now disabled.
	bodyHash := programNotifyBodyHash(req.Body)
	existing, found, err := e.store.LookupProgramNotification(source, subscriptionID, requestID)
	if err != nil {
		return ProgramNotifyOutcome{}, fmt.Errorf("program notify dedup lookup: %w", err)
	}
	if found {
		return e.replayProgramNotification(existing, bodyHash)
	}

	sub, found := e.subscription(subscriptionID)
	if !found {
		return programNotifyNotAccepted(requestID, ProgramNotifyCodeNotFound,
			fmt.Sprintf("订阅 %q 不存在或未保存在存储中", subscriptionID)), nil
	}
	if !sub.IsEnabled() {
		return programNotifyNotAccepted(requestID, ProgramNotifyCodeDisabled,
			fmt.Sprintf("订阅 %q 已停用", subscriptionID)), nil
	}
	if !sub.AllowExtendedSend {
		return programNotifyNotAccepted(requestID, ProgramNotifyCodeExtendedSendDeny,
			"订阅未开启扩展发送（allow_extended_send=false），程序通知属于主动发送；"+
				"原侧判据 "+programNotifyOriginalExtendProacti), nil
	}
	if reason := programNotifyTargetUnavailable(sub); reason != "" {
		return programNotifyNotAccepted(requestID, ProgramNotifyCodeExtendedSendDeny,
			"目标订阅当前无法寻址（原侧判据 "+reason+"）"), nil
	}

	item := newProgramNotificationItem(sub, source, requestID, req.Body, bodyHash)
	created, err := e.store.CreateProgramNotificationItem(item)
	if err != nil {
		return ProgramNotifyOutcome{}, fmt.Errorf("program notify record: %w", err)
	}
	if !created {
		// 并发下另一个请求先落盘了同一去重键：读它的记录，按重放处理。
		record, found, err := e.store.LookupProgramNotification(source, subscriptionID, requestID)
		if err != nil {
			return ProgramNotifyOutcome{}, fmt.Errorf("program notify dedup lookup: %w", err)
		}
		if !found {
			return ProgramNotifyOutcome{}, fmt.Errorf("program notify record %q disappeared after conflict", item.ID)
		}
		return e.replayProgramNotification(record, bodyHash)
	}
	e.emit("inbox_created", item)

	return e.deliverProgramNotification(ctx, item.ID, requestID)
}

// replayProgramNotification 处理去重键命中：同正文返回原记录当前状态，
// 异正文按 conflict 拒绝。两条路径都不新建消息、不改投目标（重放读的是原记录
// 自己的 item，不会按当前订阅配置另起一轮）。
func (e *Engine) replayProgramNotification(record ProgramNotificationRecord, bodyHash string) (ProgramNotifyOutcome, error) {
	if record.BodyHash != bodyHash {
		return programNotifyNotAccepted(record.RequestID, ProgramNotifyCodeConflict,
			"相同去重键、不同正文；原记录 "+record.ItemID+" 保持不变（原侧判据 "+programNotifyOriginalIdempotency+"）"), nil
	}
	item := e.store.ItemSnapshot(record.ItemID)
	if item == nil {
		// 记录仍在，但投递明细已被归档逐出内存也无法复水：状态不可确认，
		// 保留原记录让既有恢复流程处理，按 unknown 返回。
		return programNotifyFromRecord(record, ProgramNotifyStatusUnknown, ProgramNotifyCodeUnknownResult,
			"原投递记录 "+record.ItemID+" 当前不可读；保留原记录等待恢复流程"), nil
	}
	status, code := programNotifyStatusFromItem(item)
	diagnostics := "重放：返回原投递记录 " + item.ID + " 的当前状态"
	if code != "" {
		diagnostics += "（" + code + "）"
	}
	return programNotifyFromRecord(record, status, code, diagnostics), nil
}

// deliverProgramNotification 把已受理的通知交给既有 Action Plan 流程。
// 计划落盘后由 ExecuteActionPlan 按订阅发送策略决定是转审批还是直接发送。
//
// 目标不在受理时快照：这里只传 itemID，Action Plan 投递与后续重试都按
// item.SubscriptionID 从当前配置重新解析会话（见 SubmitProgramNotification 的
// 冻结语义说明），因此订阅改绑后重试会发往新会话。
func (e *Engine) deliverProgramNotification(ctx context.Context, itemID, requestID string) (ProgramNotifyOutcome, error) {
	item := e.store.ItemSnapshot(itemID)
	if item == nil {
		return ProgramNotifyOutcome{}, fmt.Errorf("program notify item %q disappeared after creation", itemID)
	}
	// HumanAuthorized=false：程序通知不是本人授权，审批策略照常生效。
	// IndependentItem=true：通知轮次自成一轮，不接管订阅 worker 的待处理输入，
	// 也不占用或关闭任何无关对话轮次。
	result, err := e.SubmitActionPlan(ctx, itemID, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions: []ActionRequest{{
			Ref:     programNotifyReplyRef,
			Type:    ActionTypeReply,
			Content: item.Message.Content,
		}},
	}, ActionPlanAuthorization{IndependentItem: true})
	if err != nil {
		return ProgramNotifyOutcome{}, fmt.Errorf("program notify action plan: %w", err)
	}
	if result.Status == "plan_rejected" {
		// 计划被校验拒绝：记录已建立但确定不会送达。按交接契约·通知面的 failed 语义
		// （已确认未送达，细分原因走投递记录与 stderr）终结该记录，不新造错误码。
		if err := e.failProgramNotificationItem(itemID, result.Errors); err != nil {
			return ProgramNotifyOutcome{}, err
		}
	}
	updated := e.store.ItemSnapshot(itemID)
	if updated == nil {
		return ProgramNotifyOutcome{}, fmt.Errorf("program notify item %q disappeared after delivery", itemID)
	}
	status, code := programNotifyStatusFromItem(updated)
	diagnostics := "投递记录 " + itemID + "（原始结果 " + result.Status + "）"
	return programNotifyFromRecord(ProgramNotificationRecord{RequestID: requestID, ItemID: itemID}, status, code, diagnostics), nil
}

// failProgramNotificationItem 把被拒绝的计划落成终态失败记录，使重放读到
// 确定的 failed 而不是永远停在 in-flight。原侧判据（D2-a：通知面错误码是
// 独立枚举，原侧同义词必须显式映射并记录）随记录落盘，供运维对账。
func (e *Engine) failProgramNotificationItem(itemID string, problems []ActionPlanProblem) error {
	reason := programNotifyPlanRejectionReason(problems)
	originalCode := programNotifyOriginalCode(problems)
	_, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		if i.ActionPlan != nil || isTerminalStatus(i.Status) || i.UserInterrupted {
			return
		}
		i.Status = StatusFailed
		i.Error = reason
		if i.ProgramNotification != nil && originalCode != "" {
			i.ProgramNotification.OriginalErrorCode = originalCode
		}
		i.UpdatedAt = time.Now()
	})
	if err != nil {
		return fmt.Errorf("program notify mark rejected: %w", err)
	}
	return nil
}

// programNotifyOriginalCode 从计划校验问题里取第一条可识别的原侧判据。
func programNotifyOriginalCode(problems []ActionPlanProblem) string {
	known := map[string]struct{}{
		programNotifyOriginalExtendProacti:  {},
		programNotifyOriginalDirectTarget:   {},
		programNotifyOriginalGroupTarget:    {},
		"group_reply_target_unavailable":    {},
		"control_only_requires_manual_send": {},
		"subscription_disabled":             {},
		"raw_mention_placeholder_forbidden": {},
	}
	for _, problem := range problems {
		reason := strings.TrimSpace(problem.Reason)
		if _, ok := known[reason]; ok {
			return reason
		}
	}
	return ""
}

func programNotifyPlanRejectionReason(problems []ActionPlanProblem) string {
	if len(problems) == 0 {
		return "程序通知未能通过发送校验，未送达"
	}
	reasons := make([]string, 0, len(problems))
	for _, problem := range problems {
		if strings.TrimSpace(problem.Reason) == "" {
			continue
		}
		reasons = append(reasons, problem.Path+": "+problem.Reason)
	}
	if len(reasons) == 0 {
		return "程序通知未能通过发送校验，未送达"
	}
	return "程序通知未能通过发送校验，未送达（" + strings.Join(reasons, "; ") + "）"
}

// programNotifyFromRecord 组装已受理形状：delivery_id 非空 ⇔ status 非空 ⇔ 已受理。
func programNotifyFromRecord(record ProgramNotificationRecord, status, code, diagnostics string) ProgramNotifyOutcome {
	outcome := ProgramNotifyOutcome{
		Envelope: ProgramNotifyEnvelope{
			RequestID:  programNotifyString(record.RequestID),
			DeliveryID: programNotifyString(record.ItemID),
			Status:     programNotifyString(status),
		},
		Diagnostics: diagnostics,
	}
	if code != "" {
		outcome.Envelope.ErrorCode = programNotifyString(code)
	}
	return outcome
}

// programNotifyStatusFromItem 把投递记录映射到通知面状态。复用
// existingActionPlanResult 的实际状态判据（尝试级 unknown/sending/uncertain →
// 不可确认，failed/partial_failed → 确定未送达，草稿未批准 → 待审批），
// 只做词汇转换，不引入第二套判据：
//
//	accepted ⇄ 记录已建立且仍在途      pending_approval ⇄ draft_created
//	sent     ⇄ sent                   failed ⇄ failed / ignored（确定不会送达）
//	unknown  ⇄ reconcile_required     unknown_result ⇄ indeterminate
//
// 「已保存但未送达」不是 sent：只有平台投递成功（attempt=sent）才映射 sent。
func programNotifyStatusFromItem(item *InboxItem) (string, string) {
	if item == nil {
		return ProgramNotifyStatusUnknown, ProgramNotifyCodeUnknownResult
	}
	switch existingActionPlanResult(item).Status {
	case "sent":
		return ProgramNotifyStatusSent, ""
	case "draft_created":
		return ProgramNotifyStatusPendingApprove, ""
	case "failed", "ignored":
		// ignored 表示本轮被明确放弃、不会再送出；对调用方而言与 failed
		// 同为「确定未送达」，区别只在投递记录里。
		return ProgramNotifyStatusFailed, ""
	case "reconcile_required":
		return ProgramNotifyStatusUnknown, ProgramNotifyCodeUnknownResult
	default:
		return ProgramNotifyStatusAccepted, ""
	}
}

// programNotifyTargetUnavailable 复算 Action Plan 校验里与目标寻址有关的判据，
// 使「目标不可达」在受理前就零外发地拒绝，而不是先建记录再失败。
// 返回空串表示目标当前可寻址。
func programNotifyTargetUnavailable(sub dingconfig.SubscriptionConfig) string {
	switch sub.Source.Type {
	case "group":
		if strings.TrimSpace(sub.Source.Target) == "" {
			return programNotifyOriginalGroupTarget
		}
	case "user":
		if strings.TrimSpace(sub.Source.TargetOpenID) == "" {
			// 通知轮次没有对端来消息可借，单聊目标只能是订阅自身的
			// TargetOpenID；缺失即无法寻址。
			return programNotifyOriginalDirectTarget
		}
	}
	return ""
}

// newProgramNotificationItem 构造通知轮次：一条自身消息承载待投递正文，
// 消息 ID 带主动前缀，使既有校验（主动发送需要扩展发送开关）继续生效。
// Direct 保持 false —— 它不是本人直发；HumanAuthorized 由提交时的
// 授权结构（ActionPlanAuthorization）决定，同样不取自本轮。
func newProgramNotificationItem(sub dingconfig.SubscriptionConfig, source, requestID, body, bodyHash string) *InboxItem {
	now := time.Now()
	msg := platformapi.Message{
		Platform:      sub.Platform,
		Profile:       sub.Source.Profile,
		ID:            programNotifyMessageIDPrefix + programNotifyToken(),
		OpenMessageID: "",
		Sender:        "程序通知（" + source + "）",
		IsSelf:        true,
		Content:       body,
		CreateTime:    now.Format("2006-01-02 15:04:05"),
	}
	return &InboxItem{
		ID:             programNotifyItemIDPrefix + programNotifyToken(),
		Revision:       1,
		SubscriptionID: sub.ID,
		Subscription:   sub.Name,
		Status:         StatusProcessing,
		CreatedAt:      now,
		UpdatedAt:      now,
		Message:        msg,
		Messages:       []platformapi.Message{msg},
		Source:         sub.Source,
		Mode:           sub.Mode,
		SendPolicy:     sub.SendPolicy,
		ProgramNotification: &ProgramNotificationInfo{
			Source:    source,
			RequestID: requestID,
			BodyHash:  bodyHash,
		},
	}
}
