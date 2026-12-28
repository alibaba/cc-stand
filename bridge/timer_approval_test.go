package bridge

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

// 用真实定时事件建轮，替身 DWS 只记录发给合成账号的调用。
type timerApprovalFixture struct {
	*standChatFixture
	rule CCRule
	item *InboxItem
}

func newTimerApprovalFixture(t *testing.T, policy string) *timerApprovalFixture {
	t.Helper()
	f := newStandChatFixture(t, true)
	e := f.engine
	e.skipProactiveProcessingForTest = true
	e.pollMu.Lock()
	e.cfg.Subscriptions[0].SetAllowExtendedSend(true)
	e.pollMu.Unlock()
	// 与消息 CC 一样，省略动作列表。空策略场景连 boundary 也不传。
	var boundary *CCBoundary
	if policy != "" {
		boundary = &CCBoundary{SendPolicy: policy}
	} else {
		policy = dingconfig.SendPolicyApproval
	}
	due := time.Now().Truncate(time.Minute).Add(-time.Minute)
	rule, err := e.PutTimerCC(CCRule{
		ID: "send", StandID: f.stand.ID, Folder: "work", Prompt: "整理待办",
		Source: CCSource{Kind: CCSourceTimer, Ref: "sub-self"}, Boundary: boundary,
		When: CCWhen{Schedule: &dingconfig.CCSchedule{CronExpr: "* * * * *"}},
	}, "", due.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	ev := fireTimer(t, e, rule, due)
	item := f.store.ItemSnapshot(ev.Outcome)
	if !item.matchesTimer(rule) || item.SendPolicy != policy {
		t.Fatalf("missing timer round with policy %s", policy)
	}
	return &timerApprovalFixture{f, rule, item}
}

func (f *timerApprovalFixture) change(t *testing.T, change string) {
	t.Helper()
	rule := f.rule
	switch change {
	case "conversation":
		f.engine.pollMu.Lock()
		disabled := false
		f.engine.cfg.Subscriptions[0].Enabled = &disabled
		f.engine.pollMu.Unlock()
		return
	case "extended_send_off":
		f.engine.pollMu.Lock()
		f.engine.cfg.Subscriptions[0].SetAllowExtendedSend(false)
		f.engine.pollMu.Unlock()
		return
	case "recipient":
		f.engine.pollMu.Lock()
		f.engine.cfg.Subscriptions[0].Source.TargetOpenID = "another-test-recipient"
		f.engine.pollMu.Unlock()
		return
	case "schedule_off":
		f.engine.pollMu.Lock()
		f.engine.cfg.Runtime.ScheduleEnabled = false
		f.engine.pollMu.Unlock()
		return
	case "deleted":
		if err := f.store.DeleteCC(rule.ID); err != nil {
			t.Fatal(err)
		}
		return
	case "reassigned":
		other, err := f.ws.CreateStand("", "产品", "")
		if err != nil {
			t.Fatal(err)
		}
		rule.StandID = other.ID
	case "actions":
		rule.Boundary.AllowedActions = []string{}
	case "paused":
		rule.State = CCStatePaused
	case "prompt":
		rule.Prompt = "改为仅供本人查看"
	case "time":
		rule.When.Schedule = &dingconfig.CCSchedule{OnceAt: f.item.TimerDueAt.Add(time.Hour).Format(time.RFC3339)}
	case "policy":
		if rule.Boundary.SendPolicy == dingconfig.SendPolicyApproval {
			rule.Boundary.SendPolicy = dingconfig.SendPolicyAlways
		} else {
			rule.Boundary.SendPolicy = dingconfig.SendPolicyApproval
		}
	default:
		t.Fatal("unknown change", change)
	}
	mustPutCCRule(t, f.store, rule)
}

// 前置校验看到正常重载后的配置。认领窗口则模拟规则已写入、缓存尚未刷新的时刻。
func (f *timerApprovalFixture) changeBefore(t *testing.T, change, stage string) {
	t.Helper()
	if stage != "claim" {
		f.change(t, change)
		f.engine.reloadCCs()
		return
	}
	reached := false
	f.engine.beforeOutboundActionClaim = func(kind, id, _ string) {
		if kind == "action_plan" && id == f.item.ID && !reached {
			reached = true
			f.change(t, change)
		}
	}
	t.Cleanup(func() {
		if !reached {
			t.Error("expected to reach the delivery claim")
		}
	})
}

const timerTestReply = "合成汇报"

func (f *timerApprovalFixture) submit(t *testing.T) (ActionPlanResult, error) {
	t.Helper()
	return f.submitReply(t, false)
}

func (f *timerApprovalFixture) submitReply(t *testing.T, forceDraft bool) (ActionPlanResult, error) {
	t.Helper()
	return f.engine.SubmitActionPlan(t.Context(), f.item.ID, ActionPlanRequest{
		Revision: f.item.CurrentRevision(), ForceDraft: forceDraft,
		Actions: []ActionRequest{{Ref: "reply", Type: ActionTypeReply, Content: timerTestReply}},
	}, ActionPlanAuthorization{})
}

func (f *timerApprovalFixture) requireDraft(t *testing.T) string {
	t.Helper()
	out, err := f.submit(t)
	if err != nil || out.Status != "draft_created" {
		t.Fatalf("expected draft_created: result=%+v err=%v", out, err)
	}
	return f.requirePendingDraft(t)
}

func (f *timerApprovalFixture) requirePendingDraft(t *testing.T) string {
	t.Helper()
	item := f.store.ItemSnapshot(f.item.ID)
	if item.Status != StatusDraft || item.ActionPlan == nil || item.ActionPlanApproved ||
		item.SentAt != nil || len(item.ActionAttempts) != 1 || f.dwsSends(t) != 0 {
		t.Fatalf("expected unapproved draft: status=%s approved=%v sends=%d", item.Status, item.ActionPlanApproved, f.dwsSends(t))
	}
	attempt := item.ActionAttempts[0]
	if attempt.Status != ActionDeliveryPending || attempt.StartedAt != nil || attempt.SentAt != nil {
		t.Fatalf("rejected action advanced: %+v", attempt)
	}
	return item.ActionPlan.PlanID
}

func (f *timerApprovalFixture) requireApprovedSend(t *testing.T, planID string) {
	t.Helper()
	if err := f.engine.ApproveExpected(t.Context(), f.item.ID, planID); err != nil {
		t.Fatal(err)
	}
	f.requireSent(t, true)
}

func (f *timerApprovalFixture) requireSent(t *testing.T, approved bool) {
	t.Helper()
	item := f.store.ItemSnapshot(f.item.ID)
	if item.Status != StatusSent || item.ActionPlanApproved != approved || len(item.ActionAttempts) != 1 ||
		item.ActionAttempts[0].Status != ActionDeliverySent || f.dwsSends(t) != 1 {
		t.Fatalf("expected one delivery: status=%s approved=%v sends=%d", item.Status, item.ActionPlanApproved, f.dwsSends(t))
	}
	calls, err := os.ReadFile(f.dwsCalls)
	if err != nil || !strings.Contains(string(calls), timerTestReply) ||
		!strings.Contains(string(calls), "chat message send --open-dingtalk-id "+f.item.Source.TargetOpenID) {
		t.Fatalf("expected original content and recipient at fake DWS: %v", err)
	}
}

func TestTimerCCDeliveryWithoutChange(t *testing.T) {
	for _, tc := range []struct {
		name, policy          string
		forceDraft, wantDraft bool
	}{
		{"default", "", false, true},
		{"approval", dingconfig.SendPolicyApproval, false, true},
		{"approval_draft", dingconfig.SendPolicyApproval, true, true},
		{"auto", dingconfig.SendPolicyAuto, false, false},
		{"auto_draft", dingconfig.SendPolicyAuto, true, true},
		{"always", dingconfig.SendPolicyAlways, false, false},
		{"always_draft", dingconfig.SendPolicyAlways, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTimerApprovalFixture(t, tc.policy)
			out, err := f.submitReply(t, tc.forceDraft)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantDraft {
				if out.Status != "draft_created" {
					t.Fatalf("expected draft_created, got %+v", out)
				}
				f.requireApprovedSend(t, f.requirePendingDraft(t))
				return
			}
			if out.Status != "sent" {
				t.Fatalf("expected automatic delivery, got %+v", out)
			}
			f.requireSent(t, false)
		})
	}
}

func TestTimerCCApprovalAfterConversationIDLearned(t *testing.T) {
	f := newTimerApprovalFixture(t, dingconfig.SendPolicyApproval)
	planID := f.requireDraft(t)
	f.engine.pollMu.Lock()
	f.engine.cfg.Subscriptions[0].Source.ConversationID = "learned-direct-chat"
	f.engine.pollMu.Unlock()
	f.requireApprovedSend(t, planID)
}

func TestTimerCCRejectsRouteChanges(t *testing.T) {
	due := time.Now()
	original := dingconfig.SourceConfig{Type: "user", TargetOpenID: "peer"}
	for _, change := range []string{"group", "no_recipient", "recipient", "profile", "known_id", "non_timer"} {
		item := InboxItem{Source: original, TimerDueAt: &due}
		current := original
		current.ConversationID = "learned"
		switch change {
		case "group":
			item.Source.Type, current.Type = "group", "group"
		case "no_recipient":
			item.Source.TargetOpenID, current.TargetOpenID = "", ""
		case "recipient":
			current.TargetOpenID = "other"
		case "profile":
			current.Profile = "other"
		case "known_id":
			item.Source.ConversationID = "old"
		case "non_timer":
			item.TimerDueAt = nil
		}
		if item.sameRoundSource(current) {
			t.Errorf("%s: route change accepted", change)
		}
	}
}

func TestTimerCCApprovalAfterChange(t *testing.T) {
	for _, stage := range []string{"approve", "claim"} {
		for _, change := range []string{"prompt", "time", "paused", "conversation", "schedule_off", "policy", "deleted", "reassigned", "actions", "extended_send_off", "recipient"} {
			t.Run(stage+"/"+change, func(t *testing.T) {
				f := newTimerApprovalFixture(t, dingconfig.SendPolicyApproval)
				planID := f.requireDraft(t)
				f.changeBefore(t, change, stage)
				switch change {
				case "deleted", "reassigned", "actions", "extended_send_off", "recipient":
					err := f.engine.ApproveExpected(t.Context(), f.item.ID, planID)
					if err == nil || f.dwsSends(t) != 0 {
						t.Fatalf("revoked approval: err=%v sends=%d", err, f.dwsSends(t))
					}
					if f.requirePendingDraft(t) != planID {
						t.Fatal("rejected approval replaced the original draft")
					}
					if change == "extended_send_off" {
						f.engine.pollMu.Lock()
						f.engine.cfg.Subscriptions[0].SetAllowExtendedSend(true)
						f.engine.pollMu.Unlock()
						f.requireApprovedSend(t, planID)
					}
				default:
					f.requireApprovedSend(t, planID)
				}
			})
		}
	}
}

// 多步计划退回时只允许继续尚未开始的步骤，不能覆盖待核对或明确失败的状态。
func TestTimerDraftRecoveryPreservesDeliveryState(t *testing.T) {
	f := newTimerApprovalFixture(t, dingconfig.SendPolicyApproval)
	id := f.item.ID
	out, err := f.engine.SubmitActionPlan(t.Context(), id, ActionPlanRequest{
		Revision: f.item.CurrentRevision(),
		Actions: []ActionRequest{
			{Ref: "first", Type: ActionTypeReply, Content: "第一条"},
			{Ref: "second", Type: ActionTypeReply, Content: "第二条"},
		},
	}, ActionPlanAuthorization{})
	if err != nil || out.Status != "draft_created" {
		t.Fatalf("expected a two-step draft: %+v err=%v", out, err)
	}
	planID := f.store.ItemSnapshot(id).ActionPlan.PlanID
	for _, status := range []ActionDeliveryStatus{ActionDeliverySent, ActionDeliverySending, ActionDeliveryUnknown, ActionDeliveryFailed} {
		f.engine.updateItem(id, func(item *InboxItem) {
			item.Status, item.ActionPlanApproved = StatusProcessing, true
			item.ActionAttempts[0].Status = status
		})
		f.engine.restorePendingTimerDraft(id, planID)
		item := f.store.ItemSnapshot(id)
		wantDraft := status == ActionDeliverySent
		if (item.Status == StatusDraft) != wantDraft || item.ActionPlanApproved == wantDraft ||
			item.ActionAttempts[0].Status != status || item.ActionAttempts[1].Status != ActionDeliveryPending {
			t.Fatalf("previous delivery %q: status=%s approved=%v attempts=%+v", status, item.Status, item.ActionPlanApproved, item.ActionAttempts)
		}
	}
}

func TestTimerCCReportNotification(t *testing.T) {
	for _, tc := range []struct {
		name          string
		notifications dingconfig.NotificationsConfig
		want          int
	}{
		{"enabled", dingconfig.NotificationsConfig{Enabled: true, ExecutionDone: true}, 1},
		{"disabled", dingconfig.NotificationsConfig{ExecutionDone: true}, 0},
		{"execution alerts off", dingconfig.NotificationsConfig{Enabled: true}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTimerApprovalFixture(t, "")
			e := f.engine
			e.pollMu.Lock()
			e.cfg.Notifications = tc.notifications
			e.pollMu.Unlock()
			count := 0
			e.SetBroadcast(func(event string, data any) {
				if event != "browser_notification" {
					return
				}
				n := data.(map[string]string)
				if n["subscription_id"] != f.item.SubscriptionID || n["body"] != f.item.Subscription || n["tag"] != "timer-"+f.item.ID {
					t.Errorf("unexpected timer notification: %v", n)
				}
				count++
			})
			f.agent.behaviors = []stubBehavior{{respond: func(string) string { return timerTestReply }}}
			sub, _ := e.subscriptionForItem(f.item)
			if err := e.ProcessRound(t.Context(), sub, f.item.ID); err != nil {
				t.Fatal(err)
			}
			if count != tc.want {
				t.Fatalf("first report notifications = %d, want %d", count, tc.want)
			}
			e.markPendingReply(f.item.ID, timerTestReply)
			e.updateItem(f.item.ID, func(i *InboxItem) { i.Status = StatusProcessing })
			e.markPendingReply(f.item.ID, "追问结果")
			for _, origin := range []string{"", "execution"} {
				next := newRoundItem(sub, nil, nil)
				e.continueStandChat(next, f.item)
				next.Status, next.ConsoleOrigin, next.OriginItemID = StatusProcessing, origin == "", origin
				if err := e.store.UpsertItem(next); err != nil {
					t.Fatal(err)
				}
				e.markPendingReply(next.ID, "补充汇报")
			}
			if count != tc.want || f.dwsSends(t) != 0 {
				t.Fatalf("repeated or external notification: %d", count)
			}
		})
	}
}

func TestTimerReportReply(t *testing.T) {
	for _, change := range []string{"allowed", "actions", "deleted", "reassigned", "recipient"} {
		t.Run(change, func(t *testing.T) {
			f := newTimerApprovalFixture(t, dingconfig.SendPolicyApproval)
			f.engine.updateItem(f.item.ID, func(item *InboxItem) { item.Status = StatusProcessing })
			f.engine.markPendingReply(f.item.ID, "仅给本人看的原文")
			if change == "allowed" {
				path := "/api/inbox/" + f.item.ID + "/reply"
				body := `{"content":"` + timerTestReply + `"}`
				requireStandAPIStatus(t, scriptRequest(f.server, "POST", path, body, true), 403)
				requireStandAPIStatus(t, scriptRequest(f.server, "POST", path, body, false), 200)
				f.requireSent(t, true)
				return
			}
			if change == "actions" {
				f.changeBefore(t, change, "submit")
				// Agent 伪造同名 ref 也不能使用本人的权限。
				_, err := f.engine.SubmitActionPlan(t.Context(), f.item.ID, ActionPlanRequest{
					Revision: f.item.CurrentRevision(),
					Actions:  []ActionRequest{{Ref: "console-reply", Type: ActionTypeReply, Content: "未授权"}},
				}, ActionPlanAuthorization{})
				if err == nil || f.dwsSends(t) != 0 {
					t.Fatal("agent bypassed the action boundary")
				}
			} else {
				f.changeBefore(t, change, "claim")
			}
			if err := f.engine.Reply(t.Context(), f.item.ID, timerTestReply); err == nil || f.dwsSends(t) != 0 {
				t.Fatal("manual reply bypassed permissions or target validation")
			}
		})
	}
}

func TestTimerCCApprovalOfConvertedReport(t *testing.T) {
	f := newTimerApprovalFixture(t, "")
	f.engine.updateItem(f.item.ID, func(item *InboxItem) { item.Status = StatusProcessing })
	f.engine.markPendingReply(f.item.ID, timerTestReply)
	if item := f.store.ItemSnapshot(f.item.ID); item.Status != StatusPendingReply || item.ReplyDraft != timerTestReply || f.dwsSends(t) != 0 {
		t.Fatal("expected a private report before conversion")
	}
	if err := f.engine.ConvertToDraft(f.item.ID); err != nil {
		t.Fatal(err)
	}
	if item := f.store.ItemSnapshot(f.item.ID); item.Status != StatusDraft || item.ActionPlan != nil || f.dwsSends(t) != 0 {
		t.Fatal("expected a converted draft without an action plan or delivery")
	}
	f.changeBefore(t, "paused", "approve")
	f.requireApprovedSend(t, "")
}

func TestTimerCCStricterPolicyRequiresApproval(t *testing.T) {
	for _, stage := range []string{"submit", "claim"} {
		t.Run(stage, func(t *testing.T) {
			f := newTimerApprovalFixture(t, dingconfig.SendPolicyAlways)
			f.changeBefore(t, "policy", stage)
			planID := f.requireDraft(t)
			f.requireApprovedSend(t, planID)
		})
	}
}
