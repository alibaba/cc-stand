package bridge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// 程序通知入口的验收夹具（批次 C ①–⑨⑪）。期望值来自
// docs/peer-handoff-epic.md 的交接契约节，不取自实现。

type programNotifyHarness struct {
	engine   *Engine
	server   *Server
	cfg      *dingconfig.Config
	sub      dingconfig.SubscriptionConfig
	argsPath string
	textPath string
}

// newProgramNotifyHarness enables ordinary proactive sending for the subscription.
func newProgramNotifyHarness(t *testing.T, sendPolicy string, mutate func(*dingconfig.Config)) *programNotifyHarness {
	t.Helper()
	engine, _, _ := newInternalTestEngine(t, sendPolicy)
	cfg := engine.cfg
	textPath := filepath.Join(t.TempDir(), "sent-text.txt")
	argsPath := filepath.Join(t.TempDir(), "dws-args.txt")
	engine.platforms[cfg.Subscriptions[0].Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinCapturingTextAndArgs(t, textPath, argsPath),
	})
	server := mustNewServer(t, filepath.Join(t.TempDir(), "state.json"), cfg, engine)
	// Keep fixture overrides after startup normalization, but serialize them
	// with Server's background configuration readers.
	if err := engine.withConfigMutation(func() error {
		cfg.Subscriptions[0].AllowExtendedSend = true
		if mutate != nil {
			mutate(cfg)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return &programNotifyHarness{
		engine: engine, server: server, cfg: cfg,
		sub: cfg.Subscriptions[0], argsPath: argsPath, textPath: textPath,
	}
}

func (h *programNotifyHarness) submit(t *testing.T, requestID, body string) ProgramNotifyOutcome {
	t.Helper()
	outcome, err := h.engine.SubmitProgramNotification(context.Background(), ProgramNotifyRequest{
		Source:         "task-intake",
		SubscriptionID: h.sub.ID,
		RequestID:      requestID,
		Body:           body,
	})
	if err != nil {
		t.Fatalf("SubmitProgramNotification(%s) 内部错误: %v", requestID, err)
	}
	return outcome
}

func (h *programNotifyHarness) sendCount(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(h.argsPath)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, "chat message send") {
			count++
		}
	}
	return count
}

// programNotifyItemCount 只数程序通知投递记录：夹具里还有引擎自带的历史轮次，
// 全量计数会把它们算进来。
func (h *programNotifyHarness) programNotifyItemCount(t *testing.T) int {
	t.Helper()
	count := 0
	for _, item := range h.engine.store.ListInboxFor(InboxReadPurposeRecovery) {
		if item.ProgramNotification != nil {
			count++
		}
	}
	return count
}

func (h *programNotifyHarness) lastSendArgs(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(h.argsPath)
	if err != nil {
		t.Fatalf("读取 DWS 调用记录失败: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	for index := len(lines) - 1; index >= 0; index-- {
		if strings.Contains(lines[index], "chat message send") {
			return lines[index]
		}
	}
	return ""
}

func programNotifyEnvelopeString(envelope ProgramNotifyEnvelope) string {
	optional := func(value *string) string {
		if value == nil {
			return "<nil>"
		}
		return *value
	}
	return "request_id=" + optional(envelope.RequestID) +
		" delivery_id=" + optional(envelope.DeliveryID) +
		" status=" + optional(envelope.Status) +
		" error_code=" + optional(envelope.ErrorCode)
}

func requireProgramNotifyStatus(t *testing.T, outcome ProgramNotifyOutcome, wantStatus string) string {
	t.Helper()
	if outcome.Envelope.DeliveryID == nil || strings.TrimSpace(*outcome.Envelope.DeliveryID) == "" {
		t.Fatalf("delivery_id 必须非空（status 非空 ⇔ delivery_id 非空 ⇔ 已受理）：%s（诊断：%s）",
			programNotifyEnvelopeString(outcome.Envelope), outcome.Diagnostics)
	}
	if outcome.Envelope.Status == nil || *outcome.Envelope.Status != wantStatus {
		t.Fatalf("status = %v, want %q（诊断：%s）", outcome.Envelope.Status, wantStatus, outcome.Diagnostics)
	}
	return *outcome.Envelope.DeliveryID
}

func requireProgramNotifyCode(t *testing.T, outcome ProgramNotifyOutcome, wantCode string) {
	t.Helper()
	if outcome.Envelope.ErrorCode == nil || *outcome.Envelope.ErrorCode != wantCode {
		t.Fatalf("error_code = %v, want %q（诊断：%s）", outcome.Envelope.ErrorCode, wantCode, outcome.Diagnostics)
	}
	if outcome.Envelope.DeliveryID != nil {
		t.Fatalf("未受理结果的 delivery_id 必须为 null，got %q", *outcome.Envelope.DeliveryID)
	}
	if outcome.Envelope.Status != nil {
		t.Fatalf("未受理结果的 status 必须为 null，got %q", *outcome.Envelope.Status)
	}
}

// ① 审批策略：受理即 pending_approval，审批前零外发；记录不是本人直发。
func TestProgramNotifyApprovalAcceptsPendingWithoutSending(t *testing.T) {
	harness := newProgramNotifyHarness(t, dingconfig.SendPolicyApproval, nil)

	outcome := harness.submit(t, "req-approval", "第一行\n第二行")
	itemID := requireProgramNotifyStatus(t, outcome, ProgramNotifyStatusPendingApprove)
	if outcome.Envelope.ErrorCode != nil {
		t.Fatalf("成功结果不得带 error_code：%v", *outcome.Envelope.ErrorCode)
	}
	item := harness.engine.store.ItemSnapshot(itemID)
	if item == nil {
		t.Fatalf("投递记录 %q 不存在", itemID)
	}
	if item.Status != StatusDraft {
		t.Fatalf("审批策略下 item.Status = %q, want %q", item.Status, StatusDraft)
	}
	if item.ActionPlanApproved {
		t.Fatal("程序通知不是本人授权，ActionPlanApproved 必须为 false")
	}
	if item.Direct {
		t.Fatal("程序通知不是本人直发，Direct 必须为 false")
	}
	if item.ProgramNotification == nil {
		t.Fatal("投递记录必须标记为程序通知")
	}
	if item.ProgramNotification.Source != "task-intake" || item.ProgramNotification.RequestID != "req-approval" {
		t.Fatalf("投递记录未保存来源与 request_id：%+v", *item.ProgramNotification)
	}
	if item.Message.Content != "第一行\n第二行" {
		t.Fatalf("正文未原样保留：%q", item.Message.Content)
	}
	if harness.sendCount(t) != 0 {
		t.Fatal("审批前必须有零外发")
	}
	if _, err := os.Stat(harness.textPath); !os.IsNotExist(err) {
		t.Fatalf("审批前不应产生任何 DWS 发送文本：%v", err)
	}
}

// ② auto/always：按既有发送策略直接投递；sent 只能来自平台投递成功。
func TestProgramNotifyAutoSendsThroughActionPlan(t *testing.T) {
	for _, policy := range []string{dingconfig.SendPolicyAuto, dingconfig.SendPolicyAlways} {
		t.Run(policy, func(t *testing.T) {
			harness := newProgramNotifyHarness(t, policy, nil)
			outcome := harness.submit(t, "req-"+policy, "通知正文")
			requireProgramNotifyStatus(t, outcome, ProgramNotifyStatusSent)
			if harness.sendCount(t) != 1 {
				t.Fatalf("DWS 发送次数 = %d, want 1", harness.sendCount(t))
			}
			text, err := os.ReadFile(harness.textPath)
			if err != nil {
				t.Fatalf("读取发送文本失败: %v", err)
			}
			if !strings.Contains(string(text), "通知正文") {
				t.Fatalf("发送文本 = %q, want 含通知正文", string(text))
			}
		})
	}
}

// TestProgramNotifyReplyIsNotSubjectToTheSameTurnDuplicateGate 回答范围 2 的问题：
// 程序通知（`subs send` 路径）会不会被 R2 同轮闸门拦下、从而让 sent 变成假话？
//
// 结论是结构上不可能，这里是可执行证据。通知轮由 newProgramNotificationItem 构造：
// 没有 origin 链（闸门最硬的那条腿）、没有触发消息、回复动作没有锚点，所以 fallback
// 里唯一可能满足的是「同会话」腿。夹具把它也满足（写死订阅会话 + 同会话已投递的
// 兄弟轮），剩下的判据只有锚点/触发交集，而两侧都取不到锚点 —— 闸门必须放行，
// 通知按平台投递成功落 sent。这与 TestSameTurnAnchorRejectsAnchorlessPair 是同一条
// 「空锚点不算同一轮」的判据，只是对象换成了通知轮。
func TestProgramNotifyReplyIsNotSubjectToTheSameTurnDuplicateGate(t *testing.T) {
	harness := newProgramNotifyHarness(t, dingconfig.SendPolicyAuto, func(cfg *dingconfig.Config) {
		// 通知轮没有对端消息可借，会话只能来自订阅自身；写死它才能让夹具真正带敌意：
		// 否则「同会话」腿靠空串自然不成立，测试就变空转了。
		cfg.Subscriptions[0].Source.ConversationID = duplicateTestConversation
	})
	sentAt := time.Now().Add(-6 * time.Second)
	sibling := newRoundItem(harness.sub, nil, nil)
	sibling.ID = harness.sub.ID + "-rdl-sibling"
	sibling.Status = StatusSent
	sibling.ActionPlan = &ActionPlan{PlanID: "plan-sibling", Actions: []Action{{
		ActionID: "action-first", ActionRequest: ActionRequest{Type: ActionTypeReply, AnchorMessageID: "m-a"},
	}}}
	sibling.ActionAttempts = []ActionAttempt{{
		PlanID: "plan-sibling", ActionID: "action-first", Type: ActionTypeReply,
		Status: ActionDeliverySent, SentAt: &sentAt, StartedAt: &sentAt,
		RemoteConversationID: duplicateTestConversation,
	}}
	if err := harness.engine.store.UpsertItem(sibling); err != nil {
		t.Fatal(err)
	}

	outcome := harness.submit(t, "req-gate", "受理结果通知")
	itemID := requireProgramNotifyStatus(t, outcome, ProgramNotifyStatusSent)
	if harness.sendCount(t) != 1 {
		t.Fatalf("DWS 发送次数 = %d, want 1：通知轮未被闸门拦下", harness.sendCount(t))
	}

	item := harness.engine.store.ItemSnapshot(itemID)
	if item == nil {
		t.Fatalf("投递记录 %q 不可读", itemID)
	}
	attempt := item.ActionAttempts[0]
	// 交接契约·通知面判据：sent 只能来自平台投递成功。这里必须能看到真正的 attempt=sent，
	// 否则上面的 status=sent 就是无依据的。
	if attempt.Status != ActionDeliverySent || attempt.SentAt == nil {
		t.Fatalf("attempt = %#v, want 平台已投递", attempt)
	}
	if attempt.DeliveryBlockedReason != "" {
		t.Fatalf("DeliveryBlockedReason = %q, want 空：通知轮不应被同轮闸门拦下", attempt.DeliveryBlockedReason)
	}
	if status, _ := programNotifyStatusFromItem(item); status != ProgramNotifyStatusSent {
		t.Fatalf("programNotifyStatusFromItem = %q, want sent：attempt=sent 时 sent 才是真话", status)
	}

	// 非空转自证：兄弟轮确实在窗口内、确实算「已外发」、会话腿确实成立 ——
	// 唯一让它落空的判据就是锚点/触发交集。
	if !deliveryCountsAsOutbound(sibling.ActionAttempts[0].Status) {
		t.Fatal("夹具兄弟轮不算已外发，测试会变空转")
	}
	if time.Since(sentAt) > duplicateOutboundWindow {
		t.Fatal("夹具兄弟轮落在窗口外，测试会变空转")
	}
	if itemConversationID(item, harness.sub) != attempt.RemoteConversationID {
		t.Fatalf("会话腿未成立：item=%q attempt=%q，测试会变空转",
			itemConversationID(item, harness.sub), attempt.RemoteConversationID)
	}
	if duplicate, ok := harness.engine.findSameTurnDeliveredReply(harness.sub, item, item.ActionPlan.Actions[0]); ok {
		t.Fatalf("闸门匹配上了通知轮：%+v —— 通知轮本该无 origin 链、无锚点、无触发交集", duplicate)
	}
}

// ③ 未受理的明确拒绝：零外发，且不因拒绝改走本人直发。
func TestProgramNotifyRejectionsKeepZeroOutbound(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*dingconfig.Config)
		// target 非空时改写本次提交的目标订阅；空表示用夹具订阅。
		target string
		want   string
	}{
		{
			name:   "目标订阅停用",
			mutate: func(cfg *dingconfig.Config) { cfg.Subscriptions[0].Enabled = boolPtr(false) },
			want:   ProgramNotifyCodeDisabled,
		},
		{
			name:   "未开启扩展发送",
			mutate: func(cfg *dingconfig.Config) { cfg.Subscriptions[0].AllowExtendedSend = false },
			want:   ProgramNotifyCodeExtendedSendDeny,
		},
		{
			name: "单聊缺少 TargetOpenID",
			mutate: func(cfg *dingconfig.Config) {
				cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "user", Target: "u1"}
			},
			want: ProgramNotifyCodeExtendedSendDeny,
		},
		{
			name: "群聊缺少 Target",
			mutate: func(cfg *dingconfig.Config) {
				cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group"}
			},
			want: ProgramNotifyCodeExtendedSendDeny,
		},
		{
			name:   "目标订阅不存在",
			target: "sub-unknown",
			want:   ProgramNotifyCodeNotFound,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			harness := newProgramNotifyHarness(t, dingconfig.SendPolicyAuto, testCase.mutate)
			target := harness.sub.ID
			if testCase.target != "" {
				target = testCase.target
			}
			outcome, err := harness.engine.SubmitProgramNotification(context.Background(), ProgramNotifyRequest{
				Source: "task-intake", SubscriptionID: target, RequestID: "req-reject", Body: "不应发出的通知",
			})
			if err != nil {
				t.Fatalf("拒绝路径不得变成内部错误: %v", err)
			}
			requireProgramNotifyCode(t, outcome, testCase.want)
			if harness.sendCount(t) != 0 {
				t.Fatalf("拒绝路径必须零外发，DWS 发送次数 = %d", harness.sendCount(t))
			}
			if _, err := os.Stat(harness.textPath); !os.IsNotExist(err) {
				t.Fatalf("拒绝路径不得产生发送文本：%v", err)
			}
		})
	}
}

// ③ 续：正文非法同样零外发。
func TestProgramNotifyInvalidBodyRejected(t *testing.T) {
	harness := newProgramNotifyHarness(t, dingconfig.SendPolicyAuto, nil)
	for name, request := range map[string]ProgramNotifyRequest{
		"空正文":   {Source: "task-intake", SubscriptionID: "sub_internal", RequestID: "req-empty", Body: "   \n  "},
		"缺来源":   {SubscriptionID: "sub_internal", RequestID: "req-nosource", Body: "正文"},
		"缺请求号":  {Source: "task-intake", SubscriptionID: "sub_internal", Body: "正文"},
		"缺目标订阅": {Source: "task-intake", RequestID: "req-notarget", Body: "正文"},
		"超长正文":  {Source: "task-intake", SubscriptionID: "sub_internal", RequestID: "req-big", Body: strings.Repeat("x", ProgramNotifyMaxBodyBytes+1)},
	} {
		t.Run(name, func(t *testing.T) {
			outcome, err := harness.engine.SubmitProgramNotification(context.Background(), request)
			if err != nil {
				t.Fatalf("非法请求不得变成内部错误: %v", err)
			}
			requireProgramNotifyCode(t, outcome, ProgramNotifyCodeInvalidRequest)
			if harness.sendCount(t) != 0 {
				t.Fatalf("非法请求必须零外发，DWS 发送次数 = %d", harness.sendCount(t))
			}
		})
	}
}

// ④ 同键同正文：连续、并发、重启后都只对应一条投递记录，且至多一次有效发送。
func TestProgramNotifyDedupKeepsOneDeliveryRecord(t *testing.T) {
	t.Run("连续重放", func(t *testing.T) {
		harness := newProgramNotifyHarness(t, dingconfig.SendPolicyAuto, nil)
		first := harness.submit(t, "req-replay", "重放正文")
		firstID := requireProgramNotifyStatus(t, first, ProgramNotifyStatusSent)
		second := harness.submit(t, "req-replay", "重放正文")
		if second.Envelope.DeliveryID == nil || *second.Envelope.DeliveryID != firstID {
			t.Fatalf("重放必须返回原投递记录：first=%s second=%v", firstID, second.Envelope.DeliveryID)
		}
		requireProgramNotifyStatus(t, second, ProgramNotifyStatusSent)
		if harness.sendCount(t) != 1 {
			t.Fatalf("重放不得再次外发，DWS 发送次数 = %d", harness.sendCount(t))
		}
	})

	t.Run("并发同键", func(t *testing.T) {
		harness := newProgramNotifyHarness(t, dingconfig.SendPolicyAuto, nil)
		const workers = 4
		ids := make([]string, workers)
		statuses := make([]string, workers)
		var wait sync.WaitGroup
		start := make(chan struct{})
		for index := 0; index < workers; index++ {
			wait.Add(1)
			go func(slot int) {
				defer wait.Done()
				<-start
				outcome, err := harness.engine.SubmitProgramNotification(context.Background(), ProgramNotifyRequest{
					Source: "task-intake", SubscriptionID: harness.sub.ID,
					RequestID: "req-concurrent", Body: "并发正文",
				})
				if err != nil {
					t.Errorf("并发提交内部错误: %v", err)
					return
				}
				if outcome.Envelope.DeliveryID == nil {
					t.Errorf("并发提交必须受理：%+v", outcome.Envelope)
					return
				}
				ids[slot] = *outcome.Envelope.DeliveryID
				if outcome.Envelope.Status != nil {
					statuses[slot] = *outcome.Envelope.Status
				}
			}(index)
		}
		close(start)
		wait.Wait()
		for index := 1; index < workers; index++ {
			if ids[index] != ids[0] || ids[0] == "" {
				t.Fatalf("并发同键必须落到同一条投递记录：%v", ids)
			}
		}
		if harness.sendCount(t) > 1 {
			t.Fatalf("并发同键至多一次有效发送，DWS 发送次数 = %d", harness.sendCount(t))
		}
		if count := harness.programNotifyItemCount(t); count != 1 {
			t.Fatalf("并发同键后投递记录数 = %d, want 1", count)
		}
	})

	t.Run("重启后重放", func(t *testing.T) {
		harness := newProgramNotifyHarness(t, dingconfig.SendPolicyAuto, nil)
		first := harness.submit(t, "req-restart", "重启正文")
		firstID := requireProgramNotifyStatus(t, first, ProgramNotifyStatusSent)
		dataDir := harness.cfg.Runtime.DataDir
		if err := harness.engine.store.Close(); err != nil {
			t.Fatalf("关闭存储失败: %v", err)
		}
		reopened, err := NewStore(dataDir)
		if err != nil {
			t.Fatalf("重开存储失败: %v", err)
		}
		t.Cleanup(func() { _ = reopened.Close() })
		reopenedEngine := NewEngine(harness.cfg, reopened)
		// 重开的引擎必须也走假 DWS：否则「没有重发」的断言会被真机调用绕过
		// （真实 dws 写不到夹具的调用记录里）。
		reopenedEngine.platforms[harness.sub.Platform] = dingtalkdws.New(map[string]any{
			"dws_bin": fakeDWSBinCapturingTextAndArgs(t, harness.textPath, harness.argsPath),
		})
		outcome, err := reopenedEngine.SubmitProgramNotification(context.Background(), ProgramNotifyRequest{
			Source: "task-intake", SubscriptionID: harness.sub.ID,
			RequestID: "req-restart", Body: "重启正文",
		})
		if err != nil {
			t.Fatalf("重启后重放内部错误: %v", err)
		}
		if outcome.Envelope.DeliveryID == nil || *outcome.Envelope.DeliveryID != firstID {
			t.Fatalf("重启后必须读回原投递记录：first=%s got=%v", firstID, outcome.Envelope.DeliveryID)
		}
		if outcome.Envelope.Status == nil || *outcome.Envelope.Status != ProgramNotifyStatusSent {
			t.Fatalf("重启后重放 status = %v, want sent（已确认送达的记录不得改写）", outcome.Envelope.Status)
		}
		if harness.sendCount(t) != 1 {
			t.Fatalf("重启后重放不得再次外发，DWS 发送次数 = %d", harness.sendCount(t))
		}
		programNotifyCount := 0
		for _, item := range reopened.ListInboxFor(InboxReadPurposeRecovery) {
			if item.ProgramNotification != nil {
				programNotifyCount++
			}
		}
		if programNotifyCount != 1 {
			t.Fatalf("重启后投递记录数 = %d, want 1", programNotifyCount)
		}
	})
}

// ⑤ 同键异正文：conflict，且不借用原记录标识。
func TestProgramNotifySameKeyDifferentBodyConflicts(t *testing.T) {
	harness := newProgramNotifyHarness(t, dingconfig.SendPolicyAuto, nil)
	first := harness.submit(t, "req-conflict", "原始正文")
	firstID := requireProgramNotifyStatus(t, first, ProgramNotifyStatusSent)

	second := harness.submit(t, "req-conflict", "被改写后的正文")
	requireProgramNotifyCode(t, second, ProgramNotifyCodeConflict)
	if second.Envelope.RequestID == nil || *second.Envelope.RequestID != "req-conflict" {
		t.Fatalf("conflict 仍应原样回显 request_id，got %v", second.Envelope.RequestID)
	}
	item := harness.engine.store.ItemSnapshot(firstID)
	if item == nil || item.Message.Content != "原始正文" {
		t.Fatalf("原记录必须保持不变：%+v", item)
	}
	if harness.sendCount(t) != 1 {
		t.Fatalf("conflict 不得外发，DWS 发送次数 = %d", harness.sendCount(t))
	}
}

// ⑥ 每个调用只落在自己的目标订阅上，不串身份/账号。
func TestProgramNotifyStaysOnItsOwnTarget(t *testing.T) {
	harness := newProgramNotifyHarness(t, dingconfig.SendPolicyAuto, func(cfg *dingconfig.Config) {
		cfg.Subscriptions = append(cfg.Subscriptions, dingconfig.SubscriptionConfig{
			ID:                "sub_second",
			Name:              "第二订阅",
			Platform:          "dingtalkdws",
			Source:            dingconfig.SourceConfig{Type: "user", Target: "u2", TargetOpenID: "open-u2"},
			Mode:              dingconfig.ModeTranslatePrivate,
			SendPolicy:        dingconfig.SendPolicyAuto,
			ProxyAgent:        "subscription_proxy",
			AllowExtendedSend: true,
		})
	})
	first := harness.submit(t, "req-first", "第一订阅通知")
	firstID := requireProgramNotifyStatus(t, first, ProgramNotifyStatusSent)
	second, err := harness.engine.SubmitProgramNotification(context.Background(), ProgramNotifyRequest{
		Source: "task-intake", SubscriptionID: "sub_second", RequestID: "req-second", Body: "第二订阅通知",
	})
	if err != nil {
		t.Fatalf("第二个订阅的通知失败: %v", err)
	}
	secondID := requireProgramNotifyStatus(t, second, ProgramNotifyStatusSent)
	if firstID == secondID {
		t.Fatal("不同订阅的通知必须各建一条投递记录")
	}
	firstItem := harness.engine.store.ItemSnapshot(firstID)
	secondItem := harness.engine.store.ItemSnapshot(secondID)
	if firstItem.SubscriptionID != harness.sub.ID || secondItem.SubscriptionID != "sub_second" {
		t.Fatalf("投递记录订阅归属错误：%q / %q", firstItem.SubscriptionID, secondItem.SubscriptionID)
	}
	data, err := os.ReadFile(harness.argsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "--open-dingtalk-id open-u1") || !strings.Contains(string(data), "--open-dingtalk-id open-u2") {
		t.Fatalf("两次发送必须各自落到自己的目标：\n%s", string(data))
	}
	if harness.sendCount(t) != 2 {
		t.Fatalf("DWS 发送次数 = %d, want 2", harness.sendCount(t))
	}
}

// ⑦ 与是否有其它 Agent 在运行无关：同一时刻本人控制面 403，程序通知仍受理。
func TestProgramNotifyIgnoresActiveProxyTurns(t *testing.T) {
	harness := newProgramNotifyHarness(t, dingconfig.SendPolicyAuto, nil)
	worker := harness.engine.workerFor(harness.sub)
	worker.mu.Lock()
	worker.activeProxy = "item-active-proxy"
	worker.mu.Unlock()
	if active := harness.engine.activeProxyItemIDs(); len(active) != 1 {
		t.Fatalf("前置条件：需要一条活动 Proxy 轮次，got %v", active)
	}

	manual := httptest.NewRequest(http.MethodPost, "/api/subscriptions/"+harness.sub.ID+"/send",
		strings.NewReader(`{"content":"本人直发"}`))
	manual.RemoteAddr = "127.0.0.1:34567"
	manualRecorder := httptest.NewRecorder()
	harness.server.Handler().ServeHTTP(manualRecorder, manual)
	if manualRecorder.Code != http.StatusForbidden {
		t.Fatalf("活动 Agent 期间本人控制面应 403（对照），got %d", manualRecorder.Code)
	}

	body, err := json.Marshal(ProgramNotifyRequest{
		Source: "task-intake", SubscriptionID: harness.sub.ID, RequestID: "req-active-proxy", Body: "活动轮次期间的通知",
	})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/internal/program-notify", strings.NewReader(string(body)))
	request.RemoteAddr = "127.0.0.1:34568"
	recorder := httptest.NewRecorder()
	harness.server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("程序通知不得依赖是否有 Agent 在运行：status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var reply ProgramNotifyReply
	if err := json.Unmarshal(recorder.Body.Bytes(), &reply); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	requireProgramNotifyStatus(t, ProgramNotifyOutcome{Envelope: reply.ProgramNotifyEnvelope}, ProgramNotifyStatusSent)
	if harness.sendCount(t) != 1 {
		t.Fatalf("DWS 发送次数 = %d, want 1", harness.sendCount(t))
	}
}

// ⑧ 程序通知轮次不是本人回复，不占用/关闭无关轮次；平台回显不产生新任务。
func TestProgramNotifyStaysOutOfUnrelatedRounds(t *testing.T) {
	harness := newProgramNotifyHarness(t, dingconfig.SendPolicyAuto, nil)

	// 无关轮次：同一订阅里一条正常对话轮次（带对端触发消息），它在旧实现里
	// 最容易被「程序通知 = 本人已回复」这类误判牵连。
	peer := testMessage("m-peer", "在对吗")
	peer.IsSelf = false
	peer.SenderOpenID = "open-peer"
	unrelated := newRoundItem(harness.sub, []platformapi.Message{peer}, nil)
	unrelated.Status = StatusQueued
	if err := harness.engine.store.UpsertItem(unrelated); err != nil {
		t.Fatalf("写入无关轮次失败: %v", err)
	}
	before := harness.engine.store.ItemSnapshot(unrelated.ID)

	outcome := harness.submit(t, "req-isolation", "程序通知正文")
	itemID := requireProgramNotifyStatus(t, outcome, ProgramNotifyStatusSent)

	after := harness.engine.store.ItemSnapshot(unrelated.ID)
	if after.Status != before.Status || after.Revision != before.Revision {
		t.Fatalf("无关轮次被程序通知改动：status %q→%q revision %d→%d",
			before.Status, after.Status, before.Revision, after.Revision)
	}
	if after.ActionPlan != nil || after.Decision != nil {
		t.Fatalf("无关轮次不得被程序通知占用或关闭：plan=%v decision=%v", after.ActionPlan, after.Decision)
	}
	if after.SentAt != nil {
		t.Fatal("无关轮次不应发生任何发送")
	}

	// 程序通知自己也不得被读成「本人已回复」：它没有对端触发边界。
	if harness.engine.ownerRepliedSinceTrigger(context.Background(), harness.sub, harness.engine.store.ItemSnapshot(itemID)) {
		t.Fatal("程序通知轮次被误判为本人回复")
	}
	notification := harness.engine.store.ItemSnapshot(itemID)
	if notification.Decision != nil && notification.Decision.Reasoning == ownerReplySkipReason {
		t.Fatalf("程序通知不得注入 owner-reply 跳过：%+v", notification.Decision)
	}

	// 平台把这条通知回显回来时，既有回显过滤必须认领它（零新任务）。回显内容
	// 取实际交给 DWS 的发送文本：指纹对齐的是真实出站文本，不是调用方正文。
	sentText, err := os.ReadFile(harness.textPath)
	if err != nil {
		t.Fatalf("读取实际发送文本失败: %v", err)
	}
	echo := platformapi.Message{
		ID:                  "open-echo-notify",
		OpenMessageID:       "open-echo-notify",
		IsSelf:              true,
		Content:             string(sentText),
		AgentSent:           platformapi.AgentSentYes,
		CreateTime:          "2026-09-21 12:00:00",
		CreateTimeUnixMilli: time.Now().UnixMilli(),
	}
	filter := harness.engine.outboundEchoFilterFor(harness.sub, dingconfig.EchoGuardWindow, true, harness.cfg.Runtime)
	if leg := filter.matchLeg(echo); leg == outboundEchoLegNone {
		t.Fatalf("平台回显未被认领，会作为新任务重新入站：content=%q contents=%v", echo.Content, filter.contents)
	}
	if isOutboundEcho("与通知无关的陌生消息", filter.contents) {
		t.Fatal("回显判据过宽：无关内容也被当成出站回显")
	}
}

// ⑪ 送达结果不可确认：投递记录保留给既有发送恢复流程，返回 unknown 且不重发。
func TestProgramNotifyUnknownResultStaysUnconfirmed(t *testing.T) {
	harness := newProgramNotifyHarness(t, dingconfig.SendPolicyAuto, nil)
	first := harness.submit(t, "req-unknown", "结果不明的通知")
	itemID := requireProgramNotifyStatus(t, first, ProgramNotifyStatusSent)

	// 模拟「发出去了但结果不可确认」：进程重启后既有恢复流程会把在途尝试
	// 标成 unknown，这正是交接契约·通知面 unknown 的判据来源。
	harness.engine.updateItem(itemID, func(item *InboxItem) {
		item.Status = StatusProcessing
		for index := range item.ActionAttempts {
			item.ActionAttempts[index].Status = ActionDeliveryUnknown
			item.ActionAttempts[index].Error = "daemon restarted while action delivery was in progress"
		}
	})

	replay := harness.submit(t, "req-unknown", "结果不明的通知")
	requireProgramNotifyStatus(t, replay, ProgramNotifyStatusUnknown)
	requireProgramNotifyCodeAcceptedShape(t, replay, ProgramNotifyCodeUnknownResult)
	if replay.Envelope.RequestID == nil || *replay.Envelope.RequestID != "req-unknown" {
		t.Fatalf("request_id = %v, want req-unknown", replay.Envelope.RequestID)
	}
	if harness.sendCount(t) != 1 {
		t.Fatalf("不可确认记录不得重发，DWS 发送次数 = %d, want 1", harness.sendCount(t))
	}
	if count := harness.programNotifyItemCount(t); count != 1 {
		t.Fatalf("投递记录数 = %d, want 1（记录必须保留给恢复流程）", count)
	}
	item := harness.engine.store.ItemSnapshot(itemID)
	if item == nil || item.ProgramNotification == nil {
		t.Fatal("不可确认记录必须保留程序通知标记")
	}
}

// requireProgramNotifyCodeAcceptedShape 校验「已受理但结果不可确认」的形状：
// delivery_id/status 均非空，error_code 为给定码。
func requireProgramNotifyCodeAcceptedShape(t *testing.T, outcome ProgramNotifyOutcome, wantCode string) {
	t.Helper()
	if outcome.Envelope.DeliveryID == nil || outcome.Envelope.Status == nil {
		t.Fatalf("已受理形状必须同时有 delivery_id 与 status：%+v", outcome.Envelope)
	}
	if outcome.Envelope.ErrorCode == nil || *outcome.Envelope.ErrorCode != wantCode {
		t.Fatalf("error_code = %v, want %q（诊断：%s）", outcome.Envelope.ErrorCode, wantCode, outcome.Diagnostics)
	}
}

// 去重查找先于订阅校验（交接契约·去重与目标语义：同键同正文去重命中 ⇒ 返回
// 原投递记录当前状态）。停用订阅或关闭主动发送只阻止新的受理，不改写已存在记录的
// 返回形态。
func TestProgramNotifyRevocationKeepsExistingDeliveryRecord(t *testing.T) {
	keepsRecord := func(t *testing.T, harness *programNotifyHarness, revoke func()) {
		t.Helper()
		first := harness.submit(t, "req-revoke", "已受理正文")
		firstID := requireProgramNotifyStatus(t, first, ProgramNotifyStatusSent)

		// 首次受理之后才撤权/关开关：这不改变已存在记录的返回形态。
		if err := harness.engine.withConfigMutation(func() error {
			revoke()
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		replay := harness.submit(t, "req-revoke", "已受理正文")
		if replay.Envelope.DeliveryID == nil || *replay.Envelope.DeliveryID != firstID {
			t.Fatalf("撤权后重放必须返回原投递记录：first=%s got=%s",
				firstID, programNotifyEnvelopeString(replay.Envelope))
		}
		requireProgramNotifyStatus(t, replay, ProgramNotifyStatusSent)
		if replay.Envelope.ErrorCode != nil {
			t.Fatalf("重放不得带 error_code，got %q", *replay.Envelope.ErrorCode)
		}
		if harness.sendCount(t) != 1 {
			t.Fatalf("撤权后重放不得再次外发，DWS 发送次数 = %d", harness.sendCount(t))
		}
		if count := harness.programNotifyItemCount(t); count != 1 {
			t.Fatalf("撤权后重放不得新建投递记录：count = %d, want 1", count)
		}
	}

	t.Run("发送后停用订阅", func(t *testing.T) {
		harness := newProgramNotifyHarness(t, dingconfig.SendPolicyAuto, nil)
		keepsRecord(t, harness, func() { harness.cfg.Subscriptions[0].Enabled = boolPtr(false) })
	})

	t.Run("发送后关闭主动发送", func(t *testing.T) {
		harness := newProgramNotifyHarness(t, dingconfig.SendPolicyAuto, nil)
		keepsRecord(t, harness, func() { harness.cfg.Subscriptions[0].AllowExtendedSend = false })
	})

	t.Run("停用订阅后新键仍被拒绝", func(t *testing.T) {
		harness := newProgramNotifyHarness(t, dingconfig.SendPolicyAuto, nil)
		if err := harness.engine.withConfigMutation(func() error {
			harness.cfg.Subscriptions[0].Enabled = boolPtr(false)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		outcome := harness.submit(t, "req-fresh-key", "新正文")
		requireProgramNotifyCode(t, outcome, ProgramNotifyCodeDisabled)
		if outcome.Envelope.RequestID == nil || *outcome.Envelope.RequestID != "req-fresh-key" {
			t.Fatalf("request_id = %v, want req-fresh-key", outcome.Envelope.RequestID)
		}
		if harness.sendCount(t) != 0 {
			t.Fatalf("未受理不得外发，DWS 发送次数 = %d", harness.sendCount(t))
		}
	})
}

// 先解析再鉴权（交接契约·通知面：仅 invalid_request 允许 request_id 为 null）。
// 非本机来源被拒时仍须原样回显 request_id，且不产生任何外发。
func TestProgramNotifyNonLocalCallerStillEchoesRequestID(t *testing.T) {
	harness := newProgramNotifyHarness(t, dingconfig.SendPolicyAuto, nil)
	body, err := json.Marshal(ProgramNotifyRequest{
		Source: "task-intake", SubscriptionID: harness.sub.ID, RequestID: "req-remote", Body: "远端调用",
	})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/internal/program-notify", strings.NewReader(string(body)))
	request.RemoteAddr = "203.0.113.7:5000"
	recorder := httptest.NewRecorder()
	harness.server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("未受理也要给出机器结果，status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var reply ProgramNotifyReply
	if err := json.Unmarshal(recorder.Body.Bytes(), &reply); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	requireProgramNotifyCode(t, ProgramNotifyOutcome{Envelope: reply.ProgramNotifyEnvelope}, ProgramNotifyCodeNotAuthorized)
	if reply.ProgramNotifyEnvelope.RequestID == nil || *reply.ProgramNotifyEnvelope.RequestID != "req-remote" {
		t.Fatalf("not_authorized 必须原样回显 request_id，got %v", reply.ProgramNotifyEnvelope.RequestID)
	}
	if harness.sendCount(t) != 0 {
		t.Fatalf("被拒调用不得外发，DWS 发送次数 = %d", harness.sendCount(t))
	}
}

// 与本机来源边界无关的对照：同一条通知从本机发起仍受理，证明上一条断言不是
// 「所有请求都被拒」的假绿。
func TestProgramNotifyLocalCallerUnchangedByRemoteGate(t *testing.T) {
	harness := newProgramNotifyHarness(t, dingconfig.SendPolicyAuto, nil)
	outcome := harness.submit(t, "req-local", "本机正文")
	requireProgramNotifyStatus(t, outcome, ProgramNotifyStatusSent)
}

func TestProgramNotifyRechecksSubscriptionBeforeDelivery(t *testing.T) {
	for _, gate := range []string{"disabled", "extended-send-off"} {
		for _, phase := range []string{"first-send", "approval", "retry"} {
			t.Run(gate+"/"+phase, func(t *testing.T) {
				policy := dingconfig.SendPolicyApproval
				if phase == "first-send" {
					policy = dingconfig.SendPolicyAuto
				}
				h := newProgramNotifyHarness(t, policy, nil)
				disable := func() {
					if err := h.engine.withConfigMutation(func() error {
						if gate == "disabled" {
							h.cfg.Subscriptions[0].Enabled = boolPtr(false)
						} else {
							h.cfg.Subscriptions[0].SetAllowExtendedSend(false)
						}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				}
				if phase == "first-send" {
					h.engine.beforeOutboundActionClaim = func(_, _, _ string) { disable() }
					outcome, _ := h.engine.SubmitProgramNotification(context.Background(), ProgramNotifyRequest{
						Source: "task-intake", SubscriptionID: h.sub.ID, RequestID: "req-before-send", Body: "尚未发送",
					})
					if outcome.Envelope.Status != nil && *outcome.Envelope.Status == ProgramNotifyStatusSent {
						t.Fatal("disabled subscription was sent")
					}
				} else {
					id := requireProgramNotifyStatus(t, h.submit(t, "req-before-send", "尚未发送"), ProgramNotifyStatusPendingApprove)
					if phase == "retry" {
						// Reconstruct a confirmed failed, previously approved attempt.
						h.engine.updateItem(id, func(item *InboxItem) {
							item.Status = StatusFailed
							item.ActionPlanApproved = true
							item.ActionAttempts[0].Status = ActionDeliveryFailed
						})
					}
					disable()
					var err error
					if phase == "approval" {
						err = h.engine.ApproveExpected(context.Background(), id, h.engine.store.ItemSnapshot(id).ActionPlan.PlanID)
					} else {
						err = h.engine.RetryActionPlan(context.Background(), id)
					}
					if err == nil {
						t.Fatal("disabled subscription was not rejected")
					}
				}
				if h.sendCount(t) != 0 {
					t.Fatal("subscription disabled before delivery but DWS was called")
				}
			})
		}
	}
}

// 受理时冻结的是订阅 ID，不是解析后的会话目标：去重键与投递记录只保存
// subscription_id，投递和重试都按当前配置重新解析目标（RetryActionPlan 走
// e.subscription(item.SubscriptionID)）。所以订阅改绑之后，操作员显式重试旧记录
// 会发往新会话。这是 docs/peer-handoff-epic.md「发送状态消息」写明的有意语义，
// 这里把它钉住：将来若有人把会话地址快照进投递记录（或反过来把去重键换成会话
// 地址），这条用例会红，改动必须是有意识的。
func TestProgramNotifyRetryAfterRebindFollowsCurrentSubscriptionTarget(t *testing.T) {
	h := newProgramNotifyHarness(t, dingconfig.SendPolicyApproval, nil)

	itemID := requireProgramNotifyStatus(t, h.submit(t, "req-rebind", "改绑前受理的通知"), ProgramNotifyStatusPendingApprove)
	if h.sendCount(t) != 0 {
		t.Fatal("审批前必须零外发")
	}
	record, found, err := h.engine.store.LookupProgramNotification("task-intake", h.sub.ID, "req-rebind")
	if err != nil || !found {
		t.Fatalf("去重记录不可读：found=%v err=%v", found, err)
	}
	if record.ItemID != itemID || record.SubscriptionID != h.sub.ID {
		t.Fatalf("受理时冻结的必须是订阅 ID：%+v", record)
	}

	// 把这条待审批记录变成「已确认失败且已批准」，等价于操作员在控制台看到失败
	// 后点重试；随后把订阅改绑到另一个单聊对端。
	h.engine.updateItem(itemID, func(item *InboxItem) {
		item.Status = StatusFailed
		item.ActionPlanApproved = true
		item.ActionAttempts[0].Status = ActionDeliveryFailed
	})
	if err := h.engine.withConfigMutation(func() error {
		h.cfg.Subscriptions[0].Source.Target = "u9"
		h.cfg.Subscriptions[0].Source.TargetOpenID = "open-u9"
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := h.engine.RetryActionPlan(context.Background(), itemID); err != nil {
		t.Fatalf("改绑后显式重试必须被受理：%v", err)
	}
	if h.sendCount(t) != 1 {
		t.Fatalf("DWS 发送次数 = %d, want 1", h.sendCount(t))
	}
	args := h.lastSendArgs(t)
	if !strings.Contains(args, "--open-dingtalk-id open-u9") {
		t.Fatalf("重试必须按当前配置解析到新会话：%q", args)
	}
	if strings.Contains(args, "open-u1") {
		t.Fatalf("重试不得发往受理时的旧会话：%q", args)
	}

	// 改绑不动去重键：同一 (source, subscription_id, request_id) 仍指向同一条记录，
	// 不会因为在旧键上「找不到会话」而另建一条通知。
	after, found, err := h.engine.store.LookupProgramNotification("task-intake", h.sub.ID, "req-rebind")
	if err != nil || !found {
		t.Fatalf("改绑后去重记录不可读：found=%v err=%v", found, err)
	}
	if after.ItemID != itemID {
		t.Fatalf("去重记录被改绑换掉了：%q → %q", itemID, after.ItemID)
	}
}
