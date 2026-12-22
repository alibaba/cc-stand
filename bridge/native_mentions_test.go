package bridge

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

const nativeMentionInstruction = "请在当前群里发一条消息，确保对方收到提醒。拟发消息为「@测试成员乙 请确认材料」。用会话历史确认对方身份。不引用消息，也不创建待办。"

func TestHistoricalNativeMentions(t *testing.T) {
	for _, policy := range []string{dingconfig.SendPolicyApproval, dingconfig.SendPolicyAuto, dingconfig.SendPolicyAlways} {
		t.Run(policy, func(t *testing.T) {
			engine, sub, itemID, callsPath := newHistoricalActionFixture(t, policy)
			engine.updateItem(itemID, func(item *InboxItem) { item.Instructions[0].Content = nativeMentionInstruction })
			result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: 1, Actions: []ActionRequest{{
				Ref: "reply", Type: ActionTypeReply, Content: "请确认材料", MentionSenderMessageIDs: []string{"history-followup"},
			}}}, ActionPlanAuthorization{})
			if err != nil {
				t.Fatal(err)
			}
			if policy == dingconfig.SendPolicyApproval {
				if result.Status != "draft_created" {
					t.Fatalf("approval did not produce draft: %#v", result)
				}
				if calls, _ := os.ReadFile(callsPath); strings.Contains(string(calls), "chat message send") {
					t.Fatal("mention sent before approval")
				}
				if _, err := engine.store.db.db.Exec("DELETE FROM messages"); err != nil {
					t.Fatal(err)
				}
				if err := engine.Approve(context.Background(), itemID); err != nil {
					t.Fatal(err)
				}
			}
			calls, _ := os.ReadFile(callsPath)
			if strings.Count(string(calls), "chat message send") != 1 || !strings.Contains(string(calls), "--text <@open-history-b> 请确认材料") || !strings.Contains(string(calls), "--at-open-dingtalk-ids open-history-b") {
				t.Fatalf("missing native mention pair: %s", calls)
			}
			item := engine.store.ItemSnapshot(itemID)
			out, err := engine.replyOutbound(sub, item, item.ActionPlan.Actions[0])
			if err != nil {
				t.Fatal(err)
			}
			wire := formatOutboundContent(sub, out.Original, out.Text, out.Mentions, engine.aiDisclosureFor(sub).text)
			rendered := strings.ReplaceAll(wire, "<@open-history-b>", "@测试成员乙")
			for _, content := range []string{wire, rendered} {
				if !isOutboundEcho(content, engine.outboundEchoes(sub, dingconfig.EchoGuardWindow, true, engine.runtimeConfigSnapshot())) {
					t.Fatalf("historical mention echo was not recognized: %q", content)
				}
			}
			// DWS history may render the native token as a display name. The
			// sent attempt must still bind for delivery confirmation and recall.
			echo := platformapi.Message{ID: "native-mention-echo", OpenMessageID: "remote-mention-echo", ConversationID: sub.Source.Target,
				Profile: sub.Source.Profile, IsSelf: true, Content: rendered, CreateTimeUnixMilli: time.Now().UnixMilli()}
			if policy == dingconfig.SendPolicyApproval {
				if _, err := engine.store.AppendMessagesPersisted(sub.ID, []platformapi.Message{echo}); err != nil {
					t.Fatal(err)
				}
				if !engine.rebindFromStoredHistory(sub, itemID, item.ActionAttempts[0]) {
					t.Fatal("stored rendered mention did not confirm delivery")
				}
			} else {
				echo.Content = "请确认材料"
				engine.bindOutboundMessage(sub, echo)
				if engine.store.ItemSnapshot(itemID).ActionAttempts[0].RemoteMessageID != "" {
					t.Fatal("message without the mention matched the sent reply")
				}
				echo.Content = rendered
				engine.bindOutboundMessage(sub, echo)
			}
			if got := engine.store.ItemSnapshot(itemID).ActionAttempts[0].RemoteMessageID; got != echo.OpenMessageID {
				t.Fatalf("rendered mention was not bound: %q", got)
			}
		})
	}
}
