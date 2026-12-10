package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func TestActionPlanAttachmentSendsVerifiedFileAndPersistsReceipt(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	dwsPath := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
if [ "$1 $2" = "profile list" ]; then
  echo '{"success":true,"primaryProfile":"corp-test","currentProfile":"corp-test","profiles":[{"corpId":"corp-test","status":"active"}]}'
  exit 0
fi
echo '{"success":true,"result":{"openTaskId":"task-attachment"}}'
`, callsPath)
	if err := os.WriteFile(dwsPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": dwsPath,
	})
	payload := []byte("attachment payload")
	filePath := filepath.Join(t.TempDir(), "bundle.zip")
	if err := os.WriteFile(filePath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(payload))

	item := engine.store.ItemSnapshot(itemID)
	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions: []ActionRequest{{
			Ref:       "bundle",
			Type:      ActionTypeAttachment,
			MediaType: "file",
			FilePath:  filePath,
			SHA256:    digest,
		}},
	}, ActionPlanAuthorization{})
	if err != nil || result.Status != "sent" {
		t.Fatalf("SubmitActionPlan() = %#v, %v", result, err)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "chat message send --group conversation-plan --msg-type file --file-path "+filePath) {
		t.Fatalf("attachment send missing:\n%s", data)
	}
	attempt := engine.store.ItemSnapshot(itemID).ActionAttempts[0]
	if attempt.Status != ActionDeliverySent || attempt.DeliveryUUID == "" || attempt.RemoteTaskID == "" {
		t.Fatalf("attempt = %#v", attempt)
	}
}

func TestActionPlanAttachmentChecksumMismatchStaysPending(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	filePath := filepath.Join(t.TempDir(), "bundle.zip")
	if err := os.WriteFile(filePath, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}

	item := engine.store.ItemSnapshot(itemID)
	_, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions: []ActionRequest{{
			Ref:       "bundle",
			Type:      ActionTypeAttachment,
			MediaType: "file",
			FilePath:  filePath,
			SHA256:    strings.Repeat("0", 64),
		}},
	}, ActionPlanAuthorization{})
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("SubmitActionPlan() error = %v", err)
	}
	attempt := engine.store.ItemSnapshot(itemID).ActionAttempts[0]
	if attempt.Status != ActionDeliveryPending {
		t.Fatalf("attempt = %#v, want pending", attempt)
	}
	if data, readErr := os.ReadFile(callsPath); readErr == nil && strings.Contains(string(data), "chat message send") {
		t.Fatalf("checksum mismatch reached DWS:\n%s", data)
	}
}

func newActionPlanEngineFixture(t *testing.T, sendPolicy string) (*Engine, dingconfig.SubscriptionConfig, string) {
	t.Helper()
	engine, sub, itemID := newInternalTestEngine(t, sendPolicy)
	sub.Source = dingconfig.SourceConfig{Type: "group", Target: "conversation-plan"}
	disabled := false
	sub.ReplyDisclaimer = &disabled
	engine.cfg.Subscriptions[0] = sub
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Source = sub.Source
		i.Message = platformapi.Message{
			ID: "m-a", OpenMessageID: "m-a", ConversationID: sub.Source.Target,
			Sender: "A", SenderOpenID: "open-a", Content: "上海报价是 100",
		}
		i.Messages = []platformapi.Message{
			i.Message,
			{
				ID: "m-b", OpenMessageID: "m-b", ConversationID: sub.Source.Target,
				Sender: "B", SenderOpenID: "open-b", Content: "修正一下，应该是 95",
			},
		}
		i.Revision = 1
	})
	return engine, sub, itemID
}

func TestActionPlanClaimRereadsPolicyBeforeExternalSideEffect(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	claimReached := make(chan struct{})
	claimRelease := make(chan struct{})
	var reachedOnce sync.Once
	engine.beforeOutboundActionClaim = func(kind, gotItemID, _ string) {
		if kind != "action_plan" || gotItemID != itemID {
			return
		}
		reachedOnce.Do(func() { close(claimReached) })
		<-claimRelease
	}

	item := engine.store.ItemSnapshot(itemID)
	type submitResult struct {
		result ActionPlanResult
		err    error
	}
	done := make(chan submitResult, 1)
	go func() {
		result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
			Revision: item.CurrentRevision(),
			Actions: []ActionRequest{{
				Ref: "reply", Type: ActionTypeReply, AnchorMessageID: item.Message.ID, Content: "必须按新策略审批",
			}},
		}, ActionPlanAuthorization{})
		done <- submitResult{result: result, err: err}
	}()
	<-claimReached
	if err := engine.withConfigMutation(func() error {
		engine.cfg.Subscriptions[0].SendPolicy = dingconfig.SendPolicyApproval
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	close(claimRelease)
	got := <-done
	if got.err != nil || got.result.Status != "draft_created" {
		t.Fatalf("SubmitActionPlan() = %#v, %v; want draft at current-policy claim", got.result, got.err)
	}
	stored := engine.store.ItemSnapshot(itemID)
	if stored.Status != StatusDraft || stored.ActionAttempts[0].Status != ActionDeliveryPending {
		t.Fatalf("gated action plan = %#v", stored)
	}
	if data, err := os.ReadFile(callsPath); err == nil && strings.Contains(string(data), "chat message send") {
		t.Fatalf("policy cutover allowed an external send:\n%s", data)
	}
}

func TestApproveExpectedRejectsReplacedPlan(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	callsPath := filepath.Join(t.TempDir(), "calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})
	if _, err := engine.InternalReactAtMessage(context.Background(), itemID, "m1", "赞", false); err != nil {
		t.Fatal(err)
	}
	oldPlanID := engine.store.ItemSnapshot(itemID).ActionPlan.PlanID
	if _, err := engine.InternalReply(context.Background(), itemID, "收到", false, nil); err != nil {
		t.Fatal(err)
	}
	if err := engine.ApproveExpected(context.Background(), itemID, oldPlanID); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("ApproveExpected() error = %v", err)
	}
	if data, err := os.ReadFile(callsPath); err == nil && strings.Contains(string(data), "chat message") {
		t.Fatalf("stale approval reached DWS:\n%s", data)
	}
}

func TestReplyRejectsCommittedActionPlan(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	if _, err := engine.InternalReply(context.Background(), itemID, "原方案", false, nil); err != nil {
		t.Fatal(err)
	}
	if err := engine.Reply(context.Background(), itemID, "试图覆盖"); err == nil || !strings.Contains(err.Error(), "committed action plan") {
		t.Fatalf("Reply() error = %v", err)
	}
	got := engine.store.ItemSnapshot(itemID)
	if got.ActionPlan == nil || got.ActionPlan.Actions[0].Content != "原方案" {
		t.Fatalf("committed plan changed: %#v", got.ActionPlan)
	}
}

func TestIgnoreDuringActionStopsRemainingActions(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "calls.log")
	slowBin := filepath.Join(t.TempDir(), "dws")
	releasePath := filepath.Join(t.TempDir(), "release")
	t.Cleanup(func() { _ = os.WriteFile(releasePath, []byte("release"), 0o600) })
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\nwhile [ ! -f %q ]; do sleep 0.01; done\necho '{\"success\":true,\"result\":{}}'\n", callsPath, releasePath)
	if err := os.WriteFile(slowBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": slowBin, "discover_profiles": false})
	item := engine.store.ItemSnapshot(itemID)
	done := make(chan error, 1)
	go func() {
		_, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{
			{Ref: "one", Type: ActionTypeReply, AnchorMessageID: "m1", Content: "one"},
			{Ref: "two", Type: ActionTypeReply, AnchorMessageID: "m1", Content: "two"},
		}}, ActionPlanAuthorization{})
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if data, _ := os.ReadFile(callsPath); strings.Contains(string(data), "chat message send") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first action did not reach DWS")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := engine.IgnoreContext(context.Background(), itemID); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(releasePath, []byte("release"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(callsPath)
	if strings.Count(string(data), "chat message send") != 1 {
		t.Fatalf("remaining action executed after ignore:\n%s", data)
	}
}

func TestSubmitActionPlanApprovalPersistsWholePlanWithoutDWS(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	item := engine.store.ItemSnapshot(itemID)
	request := ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions: []ActionRequest{{
			Ref:             "reply",
			Type:            ActionTypeReply,
			AnchorMessageID: item.Message.ID,
			Content:         "收到",
		}},
	}

	result, err := engine.SubmitActionPlan(context.Background(), itemID, request, ActionPlanAuthorization{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "draft_created" {
		t.Fatalf("result = %#v", result)
	}
	if data, err := os.ReadFile(callsPath); err == nil && strings.Contains(string(data), "chat message") {
		t.Fatalf("approval plan wrote DWS: %s", data)
	}
	got := engine.store.ItemSnapshot(itemID)
	if got.Status != StatusDraft || got.ActionPlan == nil || len(got.ActionAttempts) != 1 {
		t.Fatalf("item = %#v", got)
	}
}

func TestReplacePendingActionPlanReplyVersionsWholePlan(t *testing.T) {
	engine, _, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
	item := engine.store.ItemSnapshot(itemID)
	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions: []ActionRequest{
			{Ref: "ack", Type: ActionTypeReact, AnchorMessageID: item.Message.ID, Emoji: "赞"},
			{Ref: "final", Type: ActionTypeReply, DependsOn: []string{"ack"}, AnchorMessageID: item.Message.ID, Content: "原回复", ReviewBasis: "INTERNAL：原始依据"},
		},
	}, ActionPlanAuthorization{})
	if err != nil {
		t.Fatal(err)
	}
	before := engine.store.ItemSnapshot(itemID)
	if result.Status != "draft_created" {
		t.Fatalf("SubmitActionPlan() = %#v", result)
	}
	oldPlanID := before.ActionPlan.PlanID
	oldFirstHash := before.ActionAttempts[0].PayloadHash
	oldSecondHash := before.ActionAttempts[1].PayloadHash

	newPlanID, err := engine.ReplacePendingActionPlanReply(
		context.Background(), itemID, oldPlanID, before.ActionPlan.Actions[1].ActionID, "修改后的回复",
	)
	if err != nil {
		t.Fatal(err)
	}
	if newPlanID == oldPlanID {
		t.Fatalf("replacement reused old plan ID %q", oldPlanID)
	}
	got := engine.store.ItemSnapshot(itemID)
	if got.ActionPlan.PlanID != newPlanID || got.ActionPlan.SupersedesPlanID != oldPlanID {
		t.Fatalf("replacement plan = %#v", got.ActionPlan)
	}
	if got.ActionPlan.Actions[0].Emoji != "赞" ||
		got.ActionPlan.Actions[1].Content != "修改后的回复" ||
		got.ActionPlan.Actions[1].ReviewBasis != "INTERNAL：原始依据" ||
		!reflect.DeepEqual(got.ActionPlan.Actions[1].DependsOn, []string{"ack"}) {
		t.Fatalf("replacement changed unrelated payload: %#v", got.ActionPlan.Actions)
	}
	if len(got.ActionPlanHistory) != 1 ||
		got.ActionPlanHistory[0].Plan.PlanID != oldPlanID ||
		got.ActionPlanHistory[0].Plan.Actions[1].Content != "原回复" ||
		got.ActionPlanHistory[0].Plan.Actions[1].ReviewBasis != "INTERNAL：原始依据" {
		t.Fatalf("history = %#v", got.ActionPlanHistory)
	}
	if len(got.ActionAttempts) != 2 ||
		got.ActionAttempts[0].PlanID != newPlanID ||
		got.ActionAttempts[1].PlanID != newPlanID ||
		got.ActionAttempts[0].Status != ActionDeliveryPending ||
		got.ActionAttempts[1].Status != ActionDeliveryPending ||
		got.ActionAttempts[0].PayloadHash != oldFirstHash ||
		got.ActionAttempts[1].PayloadHash == oldSecondHash {
		t.Fatalf("replacement attempts = %#v", got.ActionAttempts)
	}
	if got.ReplyDraft != "修改后的回复" || got.Status != StatusDraft || got.ActionPlanApproved {
		t.Fatalf("replacement item = %#v", got)
	}
	if err := engine.ApproveExpected(context.Background(), itemID, oldPlanID); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("old plan approval error = %v", err)
	}

	restoredPlanID, err := engine.ReplacePendingActionPlanReply(
		context.Background(), itemID, newPlanID, got.ActionPlan.Actions[1].ActionID, "原回复",
	)
	if err != nil {
		t.Fatal(err)
	}
	if restoredPlanID == oldPlanID || restoredPlanID == newPlanID {
		t.Fatalf("content rollback reused an earlier plan ID: old=%q new=%q restored=%q", oldPlanID, newPlanID, restoredPlanID)
	}
}

func TestReplacePendingActionPlanReplyRejectsNonPendingOrNonReply(t *testing.T) {
	engine, _, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
	item := engine.store.ItemSnapshot(itemID)
	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions: []ActionRequest{{
			Ref: "reaction", Type: ActionTypeReact, AnchorMessageID: item.Message.ID, Emoji: "赞",
		}, {
			Ref: "reply", Type: ActionTypeReply, AnchorMessageID: item.Message.ID, Content: "收到",
		}},
	}, ActionPlanAuthorization{})
	if err != nil {
		t.Fatal(err)
	}
	got := engine.store.ItemSnapshot(itemID)
	if result.Status != "draft_created" {
		t.Fatalf("SubmitActionPlan() = %#v", result)
	}
	planID := got.ActionPlan.PlanID
	if _, err := engine.ReplacePendingActionPlanReply(context.Background(), itemID, planID, got.ActionPlan.Actions[0].ActionID, "不能编辑"); err == nil || !strings.Contains(err.Error(), "only reply") {
		t.Fatalf("non-reply edit error = %v", err)
	}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.ActionAttempts[0].Status = ActionDeliverySending
	})
	if _, err := engine.ReplacePendingActionPlanReply(context.Background(), itemID, planID, got.ActionPlan.Actions[1].ActionID, "新回复"); err == nil || !strings.Contains(err.Error(), "fully pending") {
		t.Fatalf("in-flight edit error = %v", err)
	}
}

func TestReplyDeliveryAndEchoDoNotDependOnRef(t *testing.T) {
	type observation struct {
		sentText string
		echoes   []string
	}
	observe := func(t *testing.T, ref string) observation {
		t.Helper()
		engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
		textPath := filepath.Join(t.TempDir(), "sent-text.txt")
		engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
			"dws_bin": fakeDWSBinCapturingText(t, textPath),
		})
		item := engine.store.ItemSnapshot(itemID)
		result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
			Revision: item.CurrentRevision(),
			Actions: []ActionRequest{{
				Ref:                     ref,
				Type:                    ActionTypeReply,
				AnchorMessageID:         item.Message.ID,
				MentionSenderMessageIDs: []string{item.Message.ID},
				Content:                 "相同正文",
			}},
		}, ActionPlanAuthorization{})
		if err != nil || result.Status != "sent" {
			t.Fatalf("SubmitActionPlan(%q) = %#v, %v", ref, result, err)
		}
		sentText, err := os.ReadFile(textPath)
		if err != nil {
			t.Fatal(err)
		}
		snapshot := engine.store.ItemSnapshot(itemID)
		echoes := actionPlanReplyEchoes(
			sub,
			snapshot,
			snapshot.ActionPlan,
			snapshot.ActionAttempts,
			time.Now().Add(-time.Minute),
			engine.aiDisclosureFor(sub),
		)
		return observation{sentText: string(sentText), echoes: echoes}
	}

	replyRef := observe(t, "reply")
	dependencyRef := observe(t, "customer-followup")
	if replyRef.sentText != dependencyRef.sentText {
		t.Fatalf("same reply payload changed with ref: reply=%q dependency=%q", replyRef.sentText, dependencyRef.sentText)
	}
	if strings.Join(replyRef.echoes, "\n") != strings.Join(dependencyRef.echoes, "\n") {
		t.Fatalf("same reply echo changed with ref: reply=%q dependency=%q", replyRef.echoes, dependencyRef.echoes)
	}
	if len(replyRef.echoes) != 2 || replyRef.echoes[0] != normalizeContent(replyRef.sentText) || replyRef.echoes[1] != "@A 相同正文" {
		t.Fatalf("echo does not match sent text: sent=%q echoes=%q", replyRef.sentText, replyRef.echoes)
	}
}

func TestRetryActionPlanDoesNotExecuteUnapprovedDraft(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})
	item := engine.store.ItemSnapshot(itemID)
	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions:  []ActionRequest{{Ref: "reply", Type: ActionTypeReply, AnchorMessageID: item.Message.ID, Content: "待审批"}},
	}, ActionPlanAuthorization{})
	if err != nil || result.Status != "draft_created" {
		t.Fatalf("SubmitActionPlan() = %#v, %v", result, err)
	}
	if err := engine.RetryActionPlan(context.Background(), itemID); err == nil || !strings.Contains(err.Error(), "not an authorized failed action plan") {
		t.Fatalf("RetryActionPlan() error = %v", err)
	}
	got := engine.store.ItemSnapshot(itemID)
	if got.Status != StatusDraft || got.ActionAttempts[0].Status != ActionDeliveryPending {
		t.Fatalf("draft was reopened: %#v", got)
	}
	if data, readErr := os.ReadFile(callsPath); readErr == nil && strings.Contains(string(data), "chat message") {
		t.Fatalf("unapproved retry reached DWS: %s", data)
	}
}

func TestRetryAndReconcileDoNotReopenIgnoredActionPlan(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status ActionDeliveryStatus
		act    func(*Engine, string) error
	}{
		{name: "retry", status: ActionDeliveryFailed, act: func(engine *Engine, itemID string) error {
			return engine.RetryActionPlan(context.Background(), itemID)
		}},
		{name: "reconcile", status: ActionDeliveryUnknown, act: func(engine *Engine, itemID string) error {
			return engine.ReconcileActionPlan(context.Background(), itemID, false)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, _, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
			item := engine.store.ItemSnapshot(itemID)
			plan, err := NormalizeActionPlan(itemID, item, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{{
				Ref: "reply", Type: ActionTypeReply, AnchorMessageID: item.Message.ID, Content: "不会发送",
			}}})
			if err != nil {
				t.Fatal(err)
			}
			engine.updateItem(itemID, func(i *InboxItem) {
				i.ActionPlan = plan
				i.ActionAttempts = []ActionAttempt{{PlanID: plan.PlanID, ActionID: plan.Actions[0].ActionID, Type: ActionTypeReply, Status: tc.status}}
				i.Status = StatusIgnored
			})
			if err := tc.act(engine, itemID); err == nil {
				t.Fatal("operation unexpectedly reopened ignored plan")
			}
			got := engine.store.ItemSnapshot(itemID)
			if got.Status != StatusIgnored || got.ActionAttempts[0].Status != tc.status {
				t.Fatalf("ignored plan changed: %#v", got)
			}
		})
	}
}

func TestActionPlanOwnerReplyGuardSkipsAutomaticReply(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})
	engine.store.AppendMessages(sub.ID, []platformapi.Message{{
		ID: "owner-action-plan", OpenMessageID: "owner-action-plan", Sender: "我", SenderUserID: "self-uid", SenderOpenID: "self-open",
		Content: "我已经回复", CreateTimeUnixMilli: triggerTs + 1000,
	}})
	item := engine.store.ItemSnapshot(itemID)
	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions:  []ActionRequest{{Ref: "reply", Type: ActionTypeReply, AnchorMessageID: item.Message.ID, Content: "AI 拟回复"}},
	}, ActionPlanAuthorization{})
	if err != nil || result.Status != "ignored" {
		t.Fatalf("SubmitActionPlan() = %#v, %v", result, err)
	}
	got := engine.store.ItemSnapshot(itemID)
	if got.Status != StatusIgnored || got.ActionAttempts[0].Status != ActionDeliverySkipped || got.Decision == nil || got.Decision.Reasoning != ownerReplySkipReason {
		t.Fatalf("owner-reply guard state = %#v", got)
	}
	if data, readErr := os.ReadFile(callsPath); readErr == nil && (strings.Contains(string(data), "chat message send") || strings.Contains(string(data), "chat message reply")) {
		t.Fatalf("owner-reply guard still wrote DWS: %s", data)
	}
}

func TestActionPlanOwnerReplyGuardDoesNotMutateInterruptedDraft(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	tempDir := t.TempDir()
	enteredPath := filepath.Join(tempDir, "poll-entered")
	releasePath := filepath.Join(tempDir, "poll-release")
	callsPath := filepath.Join(tempDir, "dws-calls.log")
	dwsPath := filepath.Join(tempDir, "dws")
	owner := ownerMsg("owner-after-interrupt", "我自己回了", triggerTs+1000)
	body := fmt.Sprintf(`{"success":true,"result":{"messages":[{"openMessageId":%q,"sender":%q,"senderUserId":%q,"senderOpenDingTalkId":%q,"content":%q,"timestamp":%d}]}}`,
		owner.ID, owner.Sender, owner.SenderUserID, owner.SenderOpenID, owner.Content, owner.CreateTimeUnixMilli)
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"list-direct"*)
    : > %q
    while [ ! -f %q ]; do sleep 0.01; done
    cat <<'JSON'
%s
JSON
    ;;
  *) echo '{"success":true,"result":{}}' ;;
esac
`, callsPath, enteredPath, releasePath, body)
	if err := os.WriteFile(dwsPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.WriteFile(releasePath, []byte("release"), 0o600) })
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": dwsPath, "discover_profiles": false})

	item := engine.store.ItemSnapshot(itemID)
	done := make(chan error, 1)
	go func() {
		_, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
			Revision: item.CurrentRevision(),
			Actions:  []ActionRequest{{Ref: "reply", Type: ActionTypeReply, AnchorMessageID: item.Message.ID, Content: "AI 拟回复"}},
		}, ActionPlanAuthorization{})
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(enteredPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("owner-reply poll did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := engine.InterruptItem(itemID); err != nil {
		t.Fatal(err)
	}
	interrupted := engine.store.ItemSnapshot(itemID)
	if interrupted.ActionPlan == nil || len(interrupted.ActionAttempts) != 1 {
		t.Fatalf("interrupted plan = %#v", interrupted)
	}
	planID := interrupted.ActionPlan.PlanID
	if err := os.WriteFile(releasePath, []byte("release"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("late execution error = %v, want interrupted", err)
	}

	got := engine.store.ItemSnapshot(itemID)
	if got.Status != StatusDraft || !got.UserInterrupted || got.ActionPlan == nil || got.ActionPlan.PlanID != planID ||
		got.ActionAttempts[0].Status != ActionDeliveryPending || got.ActionAttempts[0].Error != "" || got.Decision != nil {
		t.Fatalf("owner-reply guard mutated interrupted draft: %#v", got)
	}
	if data, err := os.ReadFile(callsPath); err != nil || strings.Contains(string(data), "chat message send") || strings.Contains(string(data), "chat message reply") {
		t.Fatalf("interrupted owner-reply guard wrote DWS: %q, %v", data, err)
	}
}

func TestSubmitActionPlanAdoptsPendingMessageBeforeRevisionValidation(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})
	item := engine.store.ItemSnapshot(itemID)
	w := engine.workerFor(sub)
	w.mu.Lock()
	w.pendingMsgs = append(w.pendingMsgs, platformapi.Message{ID: "m-new", OpenMessageID: "m-new", Sender: "新消息", Content: "先别发"})
	w.mu.Unlock()

	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions:  []ActionRequest{{Ref: "reply", Type: ActionTypeReply, AnchorMessageID: item.Message.ID, Content: "旧回复"}},
	}, ActionPlanAuthorization{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "plan_rejected" || result.CurrentRevision != item.CurrentRevision()+1 || len(result.CurrentMessages) == 0 || result.CurrentMessages[len(result.CurrentMessages)-1].MessageID != "m-new" || !containsActionProblem(result.Errors, "revision", "stale_revision") {
		t.Fatalf("result = %#v", result)
	}
	if got := engine.store.ItemSnapshot(itemID); got.ActionPlan != nil || got.CurrentRevision() != item.CurrentRevision()+1 {
		t.Fatalf("item = %#v", got)
	}
	if data, readErr := os.ReadFile(callsPath); readErr == nil && strings.Contains(string(data), "chat message") {
		t.Fatalf("stale plan reached DWS: %s", data)
	}
}

func TestSubmitActionPlanSendsAnchorlessOwnerInstruction(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	sub.AllowExtendedSend = true
	engine.cfg.Subscriptions[0] = sub
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Message = platformapi.Message{}
		i.Messages = nil
		i.Instructions = []UserInstruction{{At: time.Now(), Content: "主动通知开会"}}
	})
	callsPath := filepath.Join(t.TempDir(), "anchorless-action.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})
	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: 1, Actions: []ActionRequest{{
		Ref: "reply", Type: ActionTypeReply, Content: "三点开会",
	}}}, ActionPlanAuthorization{})
	if err != nil || result.Status != "sent" {
		t.Fatalf("result = %#v, %v", result, err)
	}
	data, _ := os.ReadFile(callsPath)
	if !strings.Contains(string(data), "chat message send") {
		t.Fatalf("anchorless action did not send: %s", data)
	}
}

func TestSubmitActionPlanSendsAnchorlessTargetOnlyDirectReply(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	sub.AllowExtendedSend = true
	sub.Source.Type = "user"
	sub.Source.Target = "peer-user"
	sub.Source.TargetOpenID = ""
	engine.cfg.Subscriptions[0] = sub
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Message.SenderUserID = "peer-user"
		i.Message.SenderOpenID = "peer-open"
		i.Messages = []platformapi.Message{i.Message}
	})
	callsPath := filepath.Join(t.TempDir(), "target-only-anchorless-action.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})
	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: 1, Actions: []ActionRequest{{
		Ref: "reply", Type: ActionTypeReply, Content: "收到",
	}}}, ActionPlanAuthorization{})
	if err != nil || result.Status != "sent" {
		t.Fatalf("result = %#v, %v", result, err)
	}
	data, _ := os.ReadFile(callsPath)
	if !strings.Contains(string(data), "--open-dingtalk-id peer-open") {
		t.Fatalf("anchorless target-only reply used wrong route: %s", data)
	}
}

func TestValidateActionPlanAppliesOutboundSafetyPolicyToEveryAction(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	item := engine.store.ItemSnapshot(itemID)
	sub.AllowExtendedSend = false
	plan, err := NormalizeActionPlan(itemID, item, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{
		{Ref: "todo", Type: ActionTypeTodoCreate, Title: "跟进", Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf}},
		{Ref: "reply", Type: ActionTypeReply, AnchorMessageID: item.Message.ID, AdditionalOpenIDs: []string{"outside"}, Content: "已建待办"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	validation := ValidateActionPlan(sub, item, plan)
	if validation == nil || !containsActionProblem(validation.Problems, "actions[1].additional_open_ids", "allow_extended_send_disabled") ||
		!containsActionProblem(validation.Problems, "actions[1].depends_on", "todo_confirmation_requires_dependency") {
		t.Fatalf("validation = %#v", validation)
	}
	item.ControlOnly = true
	validation = ValidateActionPlan(sub, item, plan)
	if validation == nil || !containsActionProblem(validation.Problems, "plan", "control_only_requires_manual_send") {
		t.Fatalf("control-only validation = %#v", validation)
	}
}

func TestTodoPatchExplicitNullReminderClears(t *testing.T) {
	var action ActionRequest
	if err := json.Unmarshal([]byte(`{"ref":"update","type":"todo_update","target":{"task_id":"t1"},"patch":{"reminder":null}}`), &action); err != nil {
		t.Fatal(err)
	}
	if action.Patch == nil || !action.Patch.ClearReminder || action.Patch.Reminder != nil {
		t.Fatalf("patch = %#v", action.Patch)
	}
}

func TestSupersedingPlanRequiresClosedKnownPlanAndRejectsSentReplay(t *testing.T) {
	engine, _, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	item := engine.store.ItemSnapshot(itemID)
	oldPlan, err := NormalizeActionPlan(itemID, item, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{{
		Ref: "reply", Type: ActionTypeReply, AnchorMessageID: item.Message.ID, Content: "已发送内容",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.ActionPlan = oldPlan
		i.ActionAttempts = []ActionAttempt{{PlanID: oldPlan.PlanID, ActionID: oldPlan.Actions[0].ActionID, Type: ActionTypeReply, PayloadHash: actionPayloadHash(oldPlan.Actions[0]), Status: ActionDeliverySent}}
		i.Status = StatusIgnored
	})
	replacement, err := NormalizeActionPlan("replacement", item, ActionPlanRequest{Revision: item.CurrentRevision(), SupersedesPlanID: oldPlan.PlanID, Actions: []ActionRequest{{
		Ref: "reply-again", Type: ActionTypeReply, AnchorMessageID: item.Message.ID, Content: "已发送内容",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	problems := engine.validateSupersedingPlan(replacement)
	if !containsActionProblem(problems, "actions[0]", "superseded_action_already_succeeded") {
		t.Fatalf("problems = %#v", problems)
	}
	replacement.SupersedesPlanID = "missing"
	if problems = engine.validateSupersedingPlan(replacement); !containsActionProblem(problems, "supersedes_plan_id", "unknown_plan") {
		t.Fatalf("unknown problems = %#v", problems)
	}
}

func TestExecuteActionPlanStopsWhenAnActionIsAlreadyUnknown(t *testing.T) {
	engine, _, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	item := engine.store.ItemSnapshot(itemID)
	request := ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions: []ActionRequest{
			{Ref: "first", Type: ActionTypeReply, AnchorMessageID: item.Message.ID, Content: "第一条"},
			{Ref: "second", Type: ActionTypeReply, AnchorMessageID: item.Message.ID, Content: "第二条"},
		},
	}
	plan, err := NormalizeActionPlan(itemID, item, request)
	if err != nil {
		t.Fatal(err)
	}
	_, err = engine.store.MutateItem(itemID, func(i *InboxItem) {
		i.ActionPlan = plan
		i.ActionAttempts = []ActionAttempt{
			{PlanID: plan.PlanID, ActionID: plan.Actions[0].ActionID, Type: ActionTypeReply, Status: ActionDeliveryUnknown},
			{PlanID: plan.PlanID, ActionID: plan.Actions[1].ActionID, Type: ActionTypeReply, Status: ActionDeliveryPending},
		}
		i.Status = StatusFailed
	})
	if err != nil {
		t.Fatal(err)
	}

	err = engine.ExecuteActionPlan(context.Background(), itemID)
	if err == nil || !strings.Contains(err.Error(), "unknown delivery state") {
		t.Fatalf("ExecuteActionPlan() error = %v", err)
	}
	got := engine.store.ItemSnapshot(itemID)
	if got.ActionAttempts[0].Status != ActionDeliveryUnknown || got.ActionAttempts[1].Status != ActionDeliveryPending {
		t.Fatalf("attempts = %#v", got.ActionAttempts)
	}
}

func TestReconcileActionPlanRequiresExplicitDeliveryOutcome(t *testing.T) {
	for _, tc := range []struct {
		name     string
		executed bool
		wantDWS  bool
	}{
		{name: "confirmed executed continues without duplicate write", executed: true},
		{name: "confirmed not executed retries", executed: false, wantDWS: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
			callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
			engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
				"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
			})
			item := engine.store.ItemSnapshot(itemID)
			plan, err := NormalizeActionPlan(itemID, item, ActionPlanRequest{
				Revision: item.CurrentRevision(),
				Actions:  []ActionRequest{{Ref: "reply", Type: ActionTypeReply, AnchorMessageID: item.Message.ID, Content: "收到"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			engine.updateItem(itemID, func(i *InboxItem) {
				i.ActionPlan = plan
				i.ActionAttempts = []ActionAttempt{{
					PlanID: plan.PlanID, ActionID: plan.Actions[0].ActionID, Type: ActionTypeReply, Status: ActionDeliveryUnknown,
				}}
				i.Status = StatusFailed
				i.Error = "connection closed"
			})

			if err := engine.ReconcileActionPlan(context.Background(), itemID, tc.executed); err != nil {
				t.Fatal(err)
			}
			got := engine.store.ItemSnapshot(itemID)
			if got.Status != StatusSent || got.ActionAttempts[0].Status != ActionDeliverySent {
				t.Fatalf("reconciled item = %#v", got)
			}
			data, _ := os.ReadFile(callsPath)
			wrote := strings.Contains(string(data), "chat message")
			if wrote != tc.wantDWS {
				t.Fatalf("DWS write = %v, want %v; calls: %s", wrote, tc.wantDWS, data)
			}
		})
	}
}

func TestReconcileActionPlanRejectsLiveSendingAttempt(t *testing.T) {
	engine, _, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	item := engine.store.ItemSnapshot(itemID)
	plan, err := NormalizeActionPlan(itemID, item, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{{
		Ref: "reply", Type: ActionTypeReply, AnchorMessageID: item.Message.ID, Content: "收到",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.ActionPlan = plan
		i.ActionAttempts = []ActionAttempt{{PlanID: plan.PlanID, ActionID: plan.Actions[0].ActionID, Type: ActionTypeReply, Status: ActionDeliverySending}}
		i.Status = StatusProcessing
	})

	if err := engine.ReconcileActionPlan(context.Background(), itemID, true); err == nil || !strings.Contains(err.Error(), "no unknown delivery") {
		t.Fatalf("ReconcileActionPlan() error = %v", err)
	}
	got := engine.store.ItemSnapshot(itemID)
	if got.ActionAttempts[0].Status != ActionDeliverySending {
		t.Fatalf("live claim was rewritten: %#v", got.ActionAttempts)
	}
}
