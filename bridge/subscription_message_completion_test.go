package bridge

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func completedInternalRequest(t *testing.T, policy string, actions int) (*Engine, SubscriptionMessage, string, string) {
	t.Helper()
	e, a, b, _, origin := newMissionFlowTestEngine(t)
	e.cfg.Subscriptions[1].SendPolicy = policy
	e.cfg.Subscriptions[1].SetAllowExtendedSend(true)
	e.platforms[b.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, filepath.Join(t.TempDir(), "calls")), "discover_profiles": false})
	capA := installMissionTestTurn(t, e, a.ID, origin)
	m := sendRecordMessage(t, e, a.ID, capA, b.ID, "", "请通知联系人并反馈实际结果")
	item := internalItem(t, e, m.ID)
	capB := installMissionTestTurn(t, e, b.ID, item.ID)
	req := ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{{Ref: "reply", Type: ActionTypeReply, Content: "这是合成测试通知。"}}}
	if actions == 2 {
		req.Actions = append(req.Actions, ActionRequest{Ref: "second", Type: ActionTypeReply, Content: "这是第二条合成测试通知。"})
	}
	result, err := e.SubmitActionPlan(context.Background(), item.ID, req, ActionPlanAuthorization{DeferStaleInterrupt: true, TurnCapability: capB})
	want := "sent"
	if policy == dingconfig.SendPolicyApproval {
		want = "draft_created"
	}
	if err != nil || result.Status != want {
		t.Fatalf("submit: result=%+v err=%v", result, err)
	}
	return e, m, capB, item.ID
}

func completionReply(m SubscriptionMessage) SubscriptionMessageRequest {
	return SubscriptionMessageRequest{ProxySubscriptionID: m.To, To: m.From, InReplyTo: m.ID, MissionID: m.MissionID, Content: "按实际工具回执反馈结果"}
}

func TestSubscriptionMessageFinalActionThenReport(t *testing.T) {
	for _, policy := range []string{dingconfig.SendPolicyAuto, dingconfig.SendPolicyAlways, dingconfig.SendPolicyApproval} {
		for _, actions := range []int{1, 2} {
			t.Run(policy+string(rune('0'+actions)), func(t *testing.T) {
				e, m, capB, itemID := completedInternalRequest(t, policy, actions)
				before := e.store.ItemSnapshot(itemID)
				reply, err := e.SendSubscriptionMessage(context.Background(), completionReply(m), capB, false)
				if err != nil {
					t.Fatalf("final action lost its report: %v", err)
				}
				again, err := e.SendSubscriptionMessage(context.Background(), completionReply(m), capB, false)
				if err != nil || again.ID != reply.ID {
					t.Fatalf("report replay: %s %v", again.ID, err)
				}
				after := e.store.ItemSnapshot(itemID)
				if after.Status != before.Status || after.ActionPlan.PlanHash != before.ActionPlan.PlanHash || len(after.ActionAttempts) != actions || len(e.store.ListInbox()) != 3 {
					t.Fatal("report altered delivery or duplicated work")
				}
				bad := completionReply(m)
				bad.InReplyTo = ""
				if _, err := e.SendSubscriptionMessage(context.Background(), bad, capB, false); err == nil {
					t.Fatal("final action opened unrelated coordination")
				}
				goal := "不能在提交后新建事项"
				if _, err := e.MissionRecordCommand(context.Background(), "start", MissionRecordRequest{ProxySubscriptionID: m.To, Goal: &goal}, capB, false); err == nil {
					t.Fatal("final action opened new Mission")
				}
			})
		}
	}
}

func TestSubscriptionMessageFinalReportFences(t *testing.T) {
	for _, kind := range []string{"revision", "interrupt", "ignore", "superseded", "plan_replaced", "expired", "new_turn", "ended", "route", "disabled"} {
		t.Run(kind, func(t *testing.T) {
			e, m, capB, itemID := completedInternalRequest(t, dingconfig.SendPolicyApproval, 1)
			switch kind {
			case "revision":
				e.updateItem(itemID, func(i *InboxItem) { i.Revision++ })
			case "interrupt":
				e.updateItem(itemID, func(i *InboxItem) { i.UserInterrupted = true })
			case "ignore":
				e.updateItem(itemID, func(i *InboxItem) { i.Status = StatusIgnored })
			case "superseded":
				e.updateItem(itemID, func(i *InboxItem) { i.Status = StatusSuperseded })
			case "plan_replaced":
				e.updateItem(itemID, func(i *InboxItem) { i.ActionPlan.PlanHash = "manual-replacement" })
			case "expired":
				capB = "old-invocation"
			case "new_turn":
				capB = installMissionTestTurn(t, e, m.To, itemID)
			case "ended":
				e.runtimes[sessionKey(m.To, "proxy")].endTurn(func() {})
			case "route":
				e.cfg.Subscriptions[0].Source.Profile = "another-org"
			case "disabled":
				off := false
				e.cfg.Subscriptions[1].Enabled = &off
			}
			if _, err := e.SendSubscriptionMessage(context.Background(), completionReply(m), capB, false); err == nil {
				t.Fatal("invalid completion report accepted")
			}
			if len(e.store.ListInbox()) != 2 {
				t.Fatal("rejected report left work")
			}
		})
	}
}

func TestSubscriptionMessagePassiveRepliesIgnoreInitiationSwitch(t *testing.T) {
	for _, withMission := range []bool{false, true} {
		t.Run(map[bool]string{false: "simple", true: "mission"}[withMission], func(t *testing.T) {
			e, a, b, c, origin := newMissionFlowTestEngine(t)
			off := false
			e.cfg.Subscriptions[1].AllowCrossSubscriptionCoordination = &off
			capA := installMissionTestTurn(t, e, a.ID, origin)
			mission := ""
			if withMission {
				mission = startRecord(t, e, a.ID, capA).ID
			}
			m := sendRecordMessage(t, e, a.ID, capA, b.ID, mission, "请核对")
			if err := e.subscriptionMessagePolicy(internalItem(t, e, m.ID)); err != nil {
				t.Fatal(err)
			}
			capB := installMissionTestTurn(t, e, b.ID, internalItem(t, e, m.ID).ID)
			e.cfg.Subscriptions[0].AllowCrossSubscriptionCoordination = &off
			req := completionReply(m)
			if withMission {
				req.InReplyTo = ""
			}
			reply, err := e.SendSubscriptionMessage(context.Background(), req, capB, false)
			if err != nil {
				t.Fatalf("passive reply: %v", err)
			}
			if err := e.subscriptionMessagePolicy(internalItem(t, e, reply.ID)); err != nil {
				t.Fatal(err)
			}
			req.To = c.ID
			req.InReplyTo = ""
			if _, err := e.SendSubscriptionMessage(context.Background(), req, capB, false); err == nil {
				t.Fatal("passive reply granted third-party initiation")
			}
		})
	}
}
