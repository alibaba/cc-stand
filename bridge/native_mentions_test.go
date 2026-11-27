package bridge

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"cc-stand/dingconfig"
	platformapi "cc-stand/platform"
)

const nativeMentionInstruction = "先用 history 找到测试成员乙的历史消息，然后在当前群里真实 @测试成员乙，通过 reply 或 act 发一条普通消息，正文仅为‘请确认材料’。不要引用消息，不要创建待办，也不要在正文里手写 @姓名。"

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
				if err := os.Remove(engine.store.msgPath(sub.ID)); err != nil {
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
