package bridge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// 批次 E4：平台标识回填。期望值来自「发送返回体里实际有什么」，不来自内部消息 id。
func TestProgramNotifyAuditRefWhenPlatformReturnsMessageID(t *testing.T) {
	harness := newProgramNotifyHarness(t, dingconfig.SendPolicyAuto, nil)
	installProgramNotifyAuditDWS(t, harness, `{"success":true,"result":{"openTaskId":"task-audit-1","openMessageId":"msg-audit-platform-1","openConversationId":"cid-audit-platform-1"}}`)

	const body = "程序通知审计探针-带平台消息id"
	outcome := harness.submit(t, "req-audit-id", body)
	deliveryID := requireProgramNotifyStatus(t, outcome, ProgramNotifyStatusSent)
	if outcome.Envelope.ErrorCode != nil {
		t.Fatalf("成功信封不得带 error_code：%s", programNotifyEnvelopeString(outcome.Envelope))
	}

	item := harness.engine.store.ItemSnapshot(deliveryID)
	if item == nil || len(item.ActionAttempts) != 1 {
		t.Fatalf("投递记录不可读：%+v", item)
	}
	attempt := item.ActionAttempts[0]
	if item.Message.OpenMessageID != "msg-audit-platform-1" || item.Messages[0].OpenMessageID != "msg-audit-platform-1" {
		t.Fatalf("message.open_message_id = %q, want platform id", item.Message.OpenMessageID)
	}
	if item.Message.ConversationID != "cid-audit-platform-1" {
		t.Fatalf("message.conversation_id = %q, want platform conversation", item.Message.ConversationID)
	}
	if attempt.RemoteMessageID != "msg-audit-platform-1" || attempt.PlatformAuditRef != "msg-audit-platform-1" || attempt.PlatformAuditRefKind != platformAuditKindOpenMessage {
		t.Fatalf("attempt audit = ref %q kind %q remote %q", attempt.PlatformAuditRef, attempt.PlatformAuditRefKind, attempt.RemoteMessageID)
	}
	if item.Message.ID == item.Message.OpenMessageID || strings.HasPrefix(item.Message.OpenMessageID, programNotifyMessageIDPrefix) {
		t.Fatalf("内部消息 id 被当成平台消息 id：id=%q open=%q", item.Message.ID, item.Message.OpenMessageID)
	}
	if item.ID != deliveryID {
		t.Fatalf("delivery_id changed: %s", item.ID)
	}

	replay := harness.submit(t, "req-audit-id", body)
	if got := requireProgramNotifyStatus(t, replay, ProgramNotifyStatusSent); got != deliveryID {
		t.Fatalf("replay delivery_id = %s, want %s", got, deliveryID)
	}
	if harness.sendCount(t) != 1 {
		t.Fatalf("回填不得改变去重，发送次数 = %d", harness.sendCount(t))
	}
}

func TestProgramNotifyAuditRefWhenPlatformOmitsMessageID(t *testing.T) {
	harness := newProgramNotifyHarness(t, dingconfig.SendPolicyAuto, func(cfg *dingconfig.Config) {
		cfg.Subscriptions[0].Source.ConversationID = "cid-known-dest"
	})
	installProgramNotifyAuditDWS(t, harness, `{"success":true,"result":{"openTaskId":"task-audit-only"}}`)

	outcome := harness.submit(t, "req-audit-task", "程序通知审计探针-只有任务id")
	deliveryID := requireProgramNotifyStatus(t, outcome, ProgramNotifyStatusSent)
	item := harness.engine.store.ItemSnapshot(deliveryID)
	if item == nil || len(item.ActionAttempts) != 1 {
		t.Fatalf("投递记录不可读：%+v", item)
	}
	attempt := item.ActionAttempts[0]
	if item.Message.OpenMessageID != "" || attempt.RemoteMessageID != "" {
		t.Fatalf("缺少平台消息 id 时不得伪造：message=%q remote=%q", item.Message.OpenMessageID, attempt.RemoteMessageID)
	}
	if item.Message.ID == "" || !strings.HasPrefix(item.Message.ID, programNotifyMessageIDPrefix) {
		t.Fatalf("内部消息 id 被替换：%q", item.Message.ID)
	}
	if attempt.PlatformAuditRef != "task-audit-only" || attempt.PlatformAuditRefKind != platformAuditKindOpenTask {
		t.Fatalf("最强可得标识应为平台任务 id，got ref %q kind %q", attempt.PlatformAuditRef, attempt.PlatformAuditRefKind)
	}
	if attempt.PlatformAuditRef == item.Message.ID || attempt.PlatformAuditRef == attempt.DeliveryUUID {
		t.Fatal("任务 id 路径记成了内部 id 或请求 uuid")
	}
	if item.Message.ConversationID != "cid-known-dest" {
		t.Fatalf("message.conversation_id = %q, want known destination", item.Message.ConversationID)
	}
	if attempt.RemoteTaskID != "task-audit-only" {
		t.Fatalf("remote_task_id = %q", attempt.RemoteTaskID)
	}

	empty := newProgramNotifyHarness(t, dingconfig.SendPolicyAuto, nil)
	installProgramNotifyAuditDWS(t, empty, `{"success":true,"result":{}}`)
	emptyOutcome := empty.submit(t, "req-audit-uuid", "程序通知审计探针-无平台标识")
	emptyID := requireProgramNotifyStatus(t, emptyOutcome, ProgramNotifyStatusSent)
	emptyItem := empty.engine.store.ItemSnapshot(emptyID)
	if emptyItem == nil || len(emptyItem.ActionAttempts) != 1 {
		t.Fatalf("空返回投递记录不可读：%+v", emptyItem)
	}
	emptyAttempt := emptyItem.ActionAttempts[0]
	if emptyItem.Message.OpenMessageID != "" || emptyAttempt.RemoteMessageID != "" || emptyAttempt.RemoteTaskID != "" {
		t.Fatalf("空返回不得伪造平台 id：message=%q remote=%q task=%q", emptyItem.Message.OpenMessageID, emptyAttempt.RemoteMessageID, emptyAttempt.RemoteTaskID)
	}
	if emptyAttempt.DeliveryUUID == "" || emptyAttempt.PlatformAuditRef != emptyAttempt.DeliveryUUID || emptyAttempt.PlatformAuditRefKind != platformAuditKindDeliveryUUID {
		t.Fatalf("没有平台标识时应记下发送请求 uuid：ref %q kind %q uuid %q", emptyAttempt.PlatformAuditRef, emptyAttempt.PlatformAuditRefKind, emptyAttempt.DeliveryUUID)
	}
	if emptyAttempt.PlatformAuditRef == emptyItem.Message.ID {
		t.Fatal("发送请求 uuid 被写成了内部消息 id")
	}
}

func installProgramNotifyAuditDWS(t *testing.T, harness *programNotifyHarness, sendJSON string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dws")
	argsPath := filepath.Join(t.TempDir(), "dws-args.txt")
	script := "#!/bin/sh\n" +
		"if [ \"$1 $2\" = \"profile list\" ]; then\n" +
		"  echo '{\"success\":true,\"primaryProfile\":\"corp-test\",\"currentProfile\":\"corp-test\",\"profiles\":[{\"corpId\":\"corp-test\",\"status\":\"active\"}]}'\n" +
		"  exit 0\n" +
		"fi\n" +
		"printf '%s\\n' \"$*\" >> " + quoteShell(argsPath) + "\n" +
		"echo " + quoteShell(sendJSON) + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	harness.argsPath = argsPath
	harness.engine.platforms[harness.sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": path})
}

func quoteShell(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
