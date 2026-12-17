package bridge

import (
	"context"
	"fmt"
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

func newContinuedTurnTestEngine(t *testing.T) (*Engine, dingconfig.SubscriptionConfig, string, string) {
	t.Helper()
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	return engine, sub, itemID, callsPath
}

func sentMessageCount(t *testing.T, callsPath string) int {
	t.Helper()
	data, err := os.ReadFile(callsPath)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	return strings.Count(string(data), "chat message send")
}

func TestDirectTurnMultipleContinuationRepliesThenFinalReply(t *testing.T) {
	engine, _, itemID, callsPath := newContinuedTurnTestEngine(t)
	ctx := context.Background()

	status, err := engine.InternalTurnReply(ctx, itemID, "我看下", false, false, nil, false, "", true)
	if err != nil || status != "sent" {
		t.Fatalf("first continuation = %q, %v", status, err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusProcessing || !continuedReplyPlan(item) || len(item.ActionPlanHistory) != 0 {
		t.Fatalf("first continuation item = %#v", item)
	}

	status, err = engine.InternalTurnReply(ctx, itemID, "我看下", false, false, nil, false, "", true)
	if err != nil || status != "sent" {
		t.Fatalf("replayed continuation = %q, %v", status, err)
	}
	if got := sentMessageCount(t, callsPath); got != 1 {
		t.Fatalf("send count after replay = %d, want 1", got)
	}

	status, err = engine.InternalTurnReply(ctx, itemID, "还在确认", false, false, nil, false, "", true)
	if err != nil || status != "sent" {
		t.Fatalf("second continuation = %q, %v", status, err)
	}
	item = engine.store.ItemSnapshot(itemID)
	if item.Status != StatusProcessing || !continuedReplyPlan(item) || len(item.ActionPlanHistory) != 1 {
		t.Fatalf("second continuation item = %#v", item)
	}

	status, err = engine.InternalTurnReply(ctx, itemID, "已经处理好了", false, false, nil, false, "", false)
	if err != nil || status != "sent" {
		t.Fatalf("final reply = %q, %v", status, err)
	}
	item = engine.store.ItemSnapshot(itemID)
	if item.Status != StatusSent || item.ActionPlan == nil || item.ActionPlan.ContinueTurn || len(item.ActionPlanHistory) != 2 {
		t.Fatalf("final item = %#v", item)
	}
	if got := sentMessageCount(t, callsPath); got != 3 {
		t.Fatalf("final send count = %d, want 3", got)
	}
}

func TestDirectTurnOrdinaryReplyClosesFurtherReplies(t *testing.T) {
	engine, _, itemID, callsPath := newContinuedTurnTestEngine(t)
	ctx := context.Background()

	status, err := engine.InternalTurnReply(ctx, itemID, "我先确认", false, false, nil, false, "", false)
	if err != nil || status != "sent" {
		t.Fatalf("first ordinary reply = %q, %v", status, err)
	}
	status, err = engine.InternalTurnReply(ctx, itemID, "已经确认好了", false, false, nil, false, "", false)
	if err != nil || status != "already_sent" {
		t.Fatalf("second ordinary reply = %q, %v", status, err)
	}
	if got := sentMessageCount(t, callsPath); got != 1 {
		t.Fatalf("send count = %d, want only the first reply", got)
	}
}

func TestActionPlanRequestContinuationThenFinalAct(t *testing.T) {
	engine, _, itemID, callsPath := newContinuedTurnTestEngine(t)

	continued, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
		Revision:     1,
		ContinueTurn: true,
		Actions:      []ActionRequest{{Ref: "progress", Type: ActionTypeReply, Content: "我先确认"}},
	}, ActionPlanAuthorization{ReplaceContinuedPlan: true})
	if err != nil || continued.Status != "sent" {
		t.Fatalf("continued act = %#v, %v", continued, err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusProcessing || item.ActionPlan == nil || !item.ActionPlan.ContinueTurn ||
		len(item.ActionAttempts) != 1 || item.ActionAttempts[0].Status != ActionDeliverySent || len(item.ActionPlanHistory) != 0 {
		t.Fatalf("continued act state = %#v", item)
	}

	final, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
		Revision: 1,
		Actions:  []ActionRequest{{Ref: "final", Type: ActionTypeReply, Content: "最终结论"}},
	}, ActionPlanAuthorization{ReplaceContinuedPlan: true})
	if err != nil || final.Status != "sent" {
		t.Fatalf("final act = %#v, %v", final, err)
	}
	item = engine.store.ItemSnapshot(itemID)
	if item.Status != StatusSent || item.ActionPlan == nil || item.ActionPlan.ContinueTurn ||
		len(item.ActionPlanHistory) != 1 || item.ActionPlanHistory[0].Plan == nil || !item.ActionPlanHistory[0].Plan.ContinueTurn {
		t.Fatalf("final act state = %#v", item)
	}
	if got := sentMessageCount(t, callsPath); got != 2 {
		t.Fatalf("act continuation send count = %d, want 2", got)
	}
}

func TestActionPlanContinuationReplaysLegacyReplyContinue(t *testing.T) {
	engine, _, itemID, callsPath := newContinuedTurnTestEngine(t)
	if status, err := engine.InternalTurnReply(context.Background(), itemID, "我先确认", false, false, nil, false, "", true); err != nil || status != "sent" {
		t.Fatalf("reply --continue = %q, %v", status, err)
	}
	legacyPlanID := engine.store.ItemSnapshot(itemID).ActionPlan.PlanID

	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
		Revision: 1, ContinueTurn: true,
		Actions: []ActionRequest{{Ref: "reply", Type: ActionTypeReply, Content: "我先确认"}},
	}, ActionPlanAuthorization{ReplaceContinuedPlan: true})
	if err != nil || result.Status != "sent" {
		t.Fatalf("act continuation replay = %#v, %v", result, err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.ActionPlan == nil || item.ActionPlan.PlanID != legacyPlanID || !item.ActionPlan.ContinueTurn || len(item.ActionPlanHistory) != 0 {
		t.Fatalf("act continuation did not reuse reply --continue plan: %#v", item)
	}
	if got := sentMessageCount(t, callsPath); got != 1 {
		t.Fatalf("continuation alias replay sent %d messages", got)
	}
}

func TestActionPlanRequestContinuationRejectsUnsafeCombinationsWithoutSideEffects(t *testing.T) {
	tests := []struct {
		name        string
		policy      string
		forceDraft  bool
		controlOnly bool
		actions     []ActionRequest
		wantError   string
	}{
		{
			name: "multiple actions", policy: dingconfig.SendPolicyAuto,
			actions: []ActionRequest{
				{Ref: "first", Type: ActionTypeReply, Content: "第一条"},
				{Ref: "second", Type: ActionTypeReply, Content: "第二条"},
			},
			wantError: "requires exactly one reply action",
		},
		{
			name: "non reply", policy: dingconfig.SendPolicyAuto,
			actions:   []ActionRequest{{Ref: "reaction", Type: ActionTypeReact, AnchorMessageID: "m-a", Emoji: "赞"}},
			wantError: "requires exactly one reply action",
		},
		{
			name: "force draft", policy: dingconfig.SendPolicyAuto, forceDraft: true,
			actions:   []ActionRequest{{Ref: "progress", Type: ActionTypeReply, Content: "进度"}},
			wantError: "cannot force a draft",
		},
		{
			name: "approval", policy: dingconfig.SendPolicyApproval,
			actions:   []ActionRequest{{Ref: "progress", Type: ActionTypeReply, Content: "进度"}},
			wantError: "requires an auto or always non-control Proxy subscription",
		},
		{
			name: "control only", policy: dingconfig.SendPolicyAuto, controlOnly: true,
			actions:   []ActionRequest{{Ref: "progress", Type: ActionTypeReply, Content: "进度"}},
			wantError: "requires an auto or always non-control Proxy subscription",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			engine, sub, itemID := newActionPlanEngineFixture(t, test.policy)
			callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
			engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})
			if test.controlOnly {
				engine.updateItem(itemID, func(item *InboxItem) { item.ControlOnly = true })
			}

			_, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
				Revision: 1, ForceDraft: test.forceDraft, ContinueTurn: true, Actions: test.actions,
			}, ActionPlanAuthorization{ReplaceContinuedPlan: true})
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("continued act error = %v, want %q", err, test.wantError)
			}
			item := engine.store.ItemSnapshot(itemID)
			if item.Status != StatusQueued || item.ActionPlan != nil || len(item.ActionAttempts) != 0 || len(item.ActionPlanHistory) != 0 {
				t.Fatalf("rejected continuation changed state: %#v", item)
			}
			if got := sentMessageCount(t, callsPath); got != 0 {
				t.Fatalf("rejected continuation sent %d messages", got)
			}
		})
	}
}

func TestDirectTurnArchivedContinuationReplayDoesNotResend(t *testing.T) {
	engine, _, itemID, callsPath := newContinuedTurnTestEngine(t)
	ctx := context.Background()
	if _, err := engine.InternalTurnReply(ctx, itemID, "进度 A", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.InternalTurnReply(ctx, itemID, "进度 B", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}
	status, err := engine.InternalTurnReply(ctx, itemID, "进度 A", false, false, nil, false, "", true)
	if err != nil || status != "sent" {
		t.Fatalf("archived replay = %q, %v", status, err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusProcessing || !continuedReplyPlan(item) || len(item.ActionPlanHistory) != 1 || item.ActionPlan.Actions[0].Content != "进度 B" {
		t.Fatalf("item after archived replay = %#v", item)
	}
	if got := sentMessageCount(t, callsPath); got != 2 {
		t.Fatalf("send count = %d, want A and B exactly once", got)
	}
}

func TestDirectTurnArchivedContinuationReplayRejectsNewerRevision(t *testing.T) {
	engine, _, itemID, callsPath := newContinuedTurnTestEngine(t)
	if _, err := engine.InternalTurnReplyAtRevision(context.Background(), itemID, "进度 A", false, false, nil, false, "", true, 1, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.InternalTurnReplyAtRevision(context.Background(), itemID, "进度 B", false, false, nil, false, "", true, 1, ""); err != nil {
		t.Fatal(err)
	}
	engine.updateItem(itemID, func(item *InboxItem) {
		item.Revision = 2
		item.Messages = append(item.Messages, testMessage("m2", "补充条件"))
	})
	status, err := engine.InternalTurnReplyAtRevision(context.Background(), itemID, "进度 A", false, false, nil, false, "", true, 1, "")
	if err == nil || !strings.Contains(err.Error(), "stale_revision") || status != "" {
		t.Fatalf("historical replay after revision advance = %q, %v", status, err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.CurrentRevision() != 2 || item.ActionPlan.Actions[0].Content != "进度 B" || len(item.ActionPlanHistory) != 1 {
		t.Fatalf("newer round state changed by historical replay: %#v", item)
	}
	if got := sentMessageCount(t, callsPath); got != 2 {
		t.Fatalf("send count = %d, want A and B exactly once", got)
	}
}

func TestDirectTurnArchivedContinuationReplayReturnsSentWhileCurrentDraft(t *testing.T) {
	engine, _, itemID, callsPath := newContinuedTurnTestEngine(t)
	if _, err := engine.InternalTurnReply(context.Background(), itemID, "进度 A", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}
	if status, err := engine.InternalTurnReply(context.Background(), itemID, "待审批最终结果", true, false, nil, false, "", false); err != nil || status != "draft_created" {
		t.Fatalf("final draft = %q, %v", status, err)
	}
	status, err := engine.InternalTurnReply(context.Background(), itemID, "进度 A", false, false, nil, false, "", true)
	if err != nil || status != "sent" {
		t.Fatalf("historical replay while draft = %q, %v", status, err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusDraft || item.ActionPlan.Actions[0].Content != "待审批最终结果" || len(item.ActionPlanHistory) != 1 {
		t.Fatalf("current draft changed by historical replay: %#v", item)
	}
	if got := sentMessageCount(t, callsPath); got != 1 {
		t.Fatalf("send count = %d, want only progress reply", got)
	}
}

func TestDirectTurnReactionThenContinuationReplyStaysOpen(t *testing.T) {
	engine, _, itemID, callsPath := newContinuedTurnTestEngine(t)
	if status, err := engine.InternalReactAtMessage(context.Background(), itemID, "m1", "赞", false); err != nil || status != "reacted" {
		t.Fatalf("reaction = %q, %v", status, err)
	}
	if status, err := engine.InternalTurnReply(context.Background(), itemID, "我看下", false, false, nil, false, "", true); err != nil || status != "sent" {
		t.Fatalf("continuation = %q, %v", status, err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusProcessing || !continuedReplyPlan(item) || len(item.ActionPlanHistory) != 1 {
		t.Fatalf("reaction then continuation item = %#v", item)
	}
	if status, err := engine.InternalTurnReply(context.Background(), itemID, "处理好了", false, false, nil, false, "", false); err != nil || status != "sent" {
		t.Fatalf("final reply = %q, %v", status, err)
	}
	item = engine.store.ItemSnapshot(itemID)
	if item.Status != StatusSent || item.ActionPlan == nil || item.ActionPlan.ContinueTurn || len(item.ActionPlanHistory) != 2 {
		t.Fatalf("final item = %#v", item)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), "chat message add-emoji") != 1 || sentMessageCount(t, callsPath) != 2 {
		t.Fatalf("unexpected DWS calls:\n%s", data)
	}
}

func TestDirectTurnInterruptedRejectsLateTerminalCommands(t *testing.T) {
	for _, terminal := range []string{"same_reply", "final_reply", "act", "ignore"} {
		terminal := terminal
		t.Run(terminal, func(t *testing.T) {
			engine, _, itemID, callsPath := newContinuedTurnTestEngine(t)
			if _, err := engine.InternalTurnReplyAtRevision(context.Background(), itemID, "先看下", false, false, nil, false, "", true, 1, ""); err != nil {
				t.Fatal(err)
			}
			before := engine.store.ItemSnapshot(itemID)
			planID := before.ActionPlan.PlanID
			if err := engine.InterruptItem(itemID); err != nil {
				t.Fatal(err)
			}

			switch terminal {
			case "same_reply":
				_, _ = engine.InternalTurnReplyAtRevision(context.Background(), itemID, "先看下", false, false, nil, false, "", false, 1, "")
			case "final_reply":
				_, _ = engine.InternalTurnReplyAtRevision(context.Background(), itemID, "处理好了", false, false, nil, false, "", false, 1, "")
			case "act":
				_, _ = engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: 1, Actions: []ActionRequest{{Ref: "final", Type: ActionTypeReply, Content: "处理好了"}}}, ActionPlanAuthorization{ReplaceContinuedPlan: true})
			case "ignore":
				_ = engine.InternalTurnIgnoreContext(context.Background(), itemID, "无需更多动作", 1)
			}

			item := engine.store.ItemSnapshot(itemID)
			if item.Status != StatusDraft || !item.UserInterrupted || item.ActionPlan == nil || item.ActionPlan.PlanID != planID || len(item.ActionPlanHistory) != 0 {
				t.Fatalf("interrupted item changed after %s: %#v", terminal, item)
			}
			if got := sentMessageCount(t, callsPath); got != 1 {
				t.Fatalf("send count after %s = %d, want only continuation", terminal, got)
			}
		})
	}
}

func TestDirectTurnInterruptedRejectsLateIgnoreWithoutContinuation(t *testing.T) {
	engine, _, itemID, _ := newContinuedTurnTestEngine(t)
	if err := engine.InterruptItem(itemID); err != nil {
		t.Fatal(err)
	}
	if err := engine.InternalTurnIgnoreContext(context.Background(), itemID, "迟到忽略", 1); err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("late ignore error = %v, want interrupted", err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusDraft || !item.UserInterrupted || item.Decision != nil {
		t.Fatalf("interrupted item changed by late ignore: %#v", item)
	}
}

func TestDirectTurnInterruptedRejectsExplicitLateIgnore(t *testing.T) {
	engine, _, itemID, _ := newContinuedTurnTestEngine(t)
	if err := engine.InterruptItem(itemID); err != nil {
		t.Fatal(err)
	}
	if err := engine.InternalIgnore(itemID, "显式迟到忽略"); err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("explicit late ignore error = %v, want interrupted", err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusDraft || !item.UserInterrupted || item.Decision != nil {
		t.Fatalf("interrupted item changed by explicit late ignore: %#v", item)
	}
}

func TestDirectTurnPlanReplacementDoesNotLetOldExecutorFinalizeNewPlan(t *testing.T) {
	engine, sub, itemID, callsPath := newContinuedTurnTestEngine(t)
	secondSendEntered := filepath.Join(t.TempDir(), "second-send-entered")
	secondSendRelease := filepath.Join(t.TempDir(), "second-send-release")
	t.Cleanup(func() { _ = os.WriteFile(secondSendRelease, []byte("release"), 0o600) })
	scriptPath := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"chat message send"*)
    count=0
    if [ -f %q ]; then count=$(wc -l < %q); fi
    printf '%%s\n' "$*" >> %q
    if [ "$count" -ge 1 ]; then
      : > %q
      while [ ! -f %q ]; do sleep 0.01; done
    fi
    ;;
esac
echo '{"success":true,"result":{}}'
`, callsPath, callsPath, callsPath, secondSendEntered, secondSendRelease)
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": scriptPath, "discover_profiles": false})

	firstFinalizeEntered := make(chan struct{})
	firstFinalizeRelease := make(chan struct{})
	var hookMu sync.Mutex
	blockedPlanID := ""
	engine.actionPlanBeforeFinalize = func(_, planID string) {
		hookMu.Lock()
		if blockedPlanID != "" {
			hookMu.Unlock()
			return
		}
		blockedPlanID = planID
		close(firstFinalizeEntered)
		hookMu.Unlock()
		<-firstFinalizeRelease
	}

	firstDone := make(chan error, 1)
	go func() {
		_, err := engine.InternalTurnReply(context.Background(), itemID, "进度", false, false, nil, false, "", true)
		firstDone <- err
	}()
	select {
	case <-firstFinalizeEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("first plan did not reach finalization hook")
	}

	secondDone := make(chan error, 1)
	go func() {
		_, err := engine.InternalTurnReply(context.Background(), itemID, "最终结果", false, false, nil, false, "", false)
		secondDone <- err
	}()
	waitFor(t, 5*time.Second, func() bool {
		_, err := os.Stat(secondSendEntered)
		return err == nil
	}, "replacement plan to enter its DWS send")
	close(firstFinalizeRelease)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}

	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusProcessing || item.ActionPlan == nil || item.ActionPlan.Actions[0].Content != "最终结果" || item.ActionAttempts[0].Status != ActionDeliverySending {
		t.Fatalf("old executor finalized replacement plan: %#v", item)
	}
	if err := os.WriteFile(secondSendRelease, []byte("release"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-secondDone; err != nil {
		t.Fatal(err)
	}
	item = engine.store.ItemSnapshot(itemID)
	if item.Status != StatusSent || item.ActionAttempts[0].Status != ActionDeliverySent {
		t.Fatalf("replacement plan did not finalize itself: %#v", item)
	}
	if got := sentMessageCount(t, callsPath); got != 2 {
		t.Fatalf("send count = %d, want exactly two replies", got)
	}
}

func TestDirectTurnInterruptAtFinalizePreservesDraft(t *testing.T) {
	engine, _, itemID, callsPath := newContinuedTurnTestEngine(t)
	finalizeEntered := make(chan struct{})
	finalizeRelease := make(chan struct{})
	engine.actionPlanBeforeFinalize = func(_, _ string) {
		close(finalizeEntered)
		<-finalizeRelease
	}
	done := make(chan error, 1)
	go func() {
		_, err := engine.InternalTurnReply(context.Background(), itemID, "进度", false, false, nil, false, "", true)
		done <- err
	}()
	select {
	case <-finalizeEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("continuation did not reach finalize hook")
	}
	if err := engine.InterruptItem(itemID); err != nil {
		t.Fatal(err)
	}
	close(finalizeRelease)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusDraft || !item.UserInterrupted || item.ActionPlan == nil || !item.ActionPlan.ContinueTurn || item.ActionAttempts[0].Status != ActionDeliverySent {
		t.Fatalf("finalize overwrote interrupted draft: %#v", item)
	}
	if got := sentMessageCount(t, callsPath); got != 1 {
		t.Fatalf("send count = %d, want one delivered continuation", got)
	}
}

func TestDirectTurnIdenticalFinalReplyOnlyClosesRound(t *testing.T) {
	engine, _, itemID, callsPath := newContinuedTurnTestEngine(t)
	ctx := context.Background()

	if _, err := engine.InternalTurnReply(ctx, itemID, "我看下", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}
	status, err := engine.InternalTurnReply(ctx, itemID, "我看下", false, false, nil, false, "", false)
	if err != nil || status != "sent" {
		t.Fatalf("final reply = %q, %v", status, err)
	}
	if got := sentMessageCount(t, callsPath); got != 1 {
		t.Fatalf("send count = %d, want 1", got)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusSent || item.ActionPlan == nil || !item.ActionPlan.ContinueTurn {
		t.Fatalf("closed item = %#v", item)
	}
}

func TestDirectTurnIdenticalFinalPlanClosesContinuationWithoutReplacement(t *testing.T) {
	engine, _, itemID, callsPath := newContinuedTurnTestEngine(t)
	request := ActionPlanRequest{Revision: 1, ContinueTurn: true, Actions: []ActionRequest{{Ref: "same", Type: ActionTypeReply, Content: "同一正文"}}}
	if result, err := engine.SubmitActionPlan(context.Background(), itemID, request, ActionPlanAuthorization{}); err != nil || result.Status != "sent" {
		t.Fatalf("continuation plan = %#v, %v", result, err)
	}
	continued := engine.store.ItemSnapshot(itemID).ActionPlan
	request.ContinueTurn = false
	if result, err := engine.SubmitActionPlan(context.Background(), itemID, request, ActionPlanAuthorization{ReplaceContinuedPlan: true}); err != nil || result.Status != "sent" {
		t.Fatalf("final plan = %#v, %v", result, err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusSent || item.ActionPlan == nil || continued == nil || item.ActionPlan.PlanID != continued.PlanID ||
		item.ActionPlan.PlanHash != continued.PlanHash || !item.ActionPlan.ContinueTurn || !actionAttemptsAllSent(item.ActionAttempts) || len(item.ActionPlanHistory) != 0 {
		t.Fatalf("identical final plan did not close continuation in place: continued=%#v final=%#v item=%#v", continued, item.ActionPlan, item)
	}
	if got := sentMessageCount(t, callsPath); got != 1 {
		t.Fatalf("send count = %d, want only the continuation", got)
	}
}

func TestDirectTurnCloseRejectsReplacedContinuationPlan(t *testing.T) {
	engine, sub, itemID, callsPath := newContinuedTurnTestEngine(t)
	if _, err := engine.InternalTurnReply(context.Background(), itemID, "进度 A", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}
	oldPlanID := engine.store.ItemSnapshot(itemID).ActionPlan.PlanID
	if _, err := engine.InternalTurnReply(context.Background(), itemID, "进度 B", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}
	if err := engine.closeContinuedTurn(context.Background(), sub, itemID, "", 1, oldPlanID); err == nil || !strings.Contains(err.Error(), "stale_plan") {
		t.Fatalf("close error = %v, want stale_plan", err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusProcessing || !continuedReplyPlan(item) || item.ActionPlan.Actions[0].Content != "进度 B" {
		t.Fatalf("replacement continuation was closed: %#v", item)
	}
	if got := sentMessageCount(t, callsPath); got != 2 {
		t.Fatalf("send count = %d, want two progress replies", got)
	}
}

func TestDirectTurnContinuationThenFinalActionPlan(t *testing.T) {
	engine, _, itemID, callsPath := newContinuedTurnTestEngine(t)
	ctx := context.Background()
	if _, err := engine.InternalTurnReply(ctx, itemID, "先看下", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}
	item := engine.store.ItemSnapshot(itemID)
	result, err := engine.SubmitActionPlan(ctx, itemID, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions:  []ActionRequest{{Ref: "final", Type: ActionTypeReply, Content: "确认好了"}},
	}, ActionPlanAuthorization{ReplaceContinuedPlan: true})
	if err != nil || result.Status != "sent" {
		t.Fatalf("final act = %#v, %v", result, err)
	}
	item = engine.store.ItemSnapshot(itemID)
	if item.Status != StatusSent || item.ActionPlan == nil || item.ActionPlan.ContinueTurn || len(item.ActionPlanHistory) != 1 {
		t.Fatalf("final act item = %#v", item)
	}
	if got := sentMessageCount(t, callsPath); got != 2 {
		t.Fatalf("send count = %d, want 2", got)
	}
}

func TestDirectTurnContinuationThenIgnoreClosesSent(t *testing.T) {
	engine, _, itemID, callsPath := newContinuedTurnTestEngine(t)
	if _, err := engine.InternalTurnReply(context.Background(), itemID, "先看下", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}
	if err := engine.InternalIgnore(itemID, "无需更多动作"); err != nil {
		t.Fatal(err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusSent || item.Decision == nil || item.Decision.Action != "ignore" || item.Decision.Reasoning != "无需更多动作" {
		t.Fatalf("ignored continuation item = %#v", item)
	}
	if got := sentMessageCount(t, callsPath); got != 1 {
		t.Fatalf("send count = %d, want 1", got)
	}
}

func TestDirectTurnContinuationRecoveryKeepsProcessing(t *testing.T) {
	engine, _, itemID, _ := newContinuedTurnTestEngine(t)
	if _, err := engine.InternalTurnReply(context.Background(), itemID, "先看下", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}
	if got := engine.RecoverStaleRounds(context.Background()); got != 1 {
		t.Fatalf("recovered rounds = %d, want 1", got)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusProcessing || !continuedReplyPlan(item) {
		t.Fatalf("recovered item = %#v", item)
	}
}

func TestDirectTurnContinuationOnlyAgentExitKeepsProcessing(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "NO_REPLY" }}}}
	engine, sub := newRoundTestEngine(t, agent)
	sub.SendPolicy = dingconfig.SendPolicyAuto
	engine.cfg.Subscriptions[0] = sub

	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "你好")}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.InternalTurnReply(context.Background(), item.ID, "先看下", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}

	if err := engine.ProcessRound(context.Background(), sub, item.ID); err != nil {
		t.Fatal(err)
	}
	got := engine.store.ItemSnapshot(item.ID)
	if got.Status != StatusProcessing || !continuedReplyPlan(got) {
		t.Fatalf("continuation-only agent exit item = %#v", got)
	}
	if got.DeliveredMsgCount != 1 {
		t.Fatalf("delivered message count = %d, want 1", got.DeliveredMsgCount)
	}
	if sends := sentMessageCount(t, callsPath); sends != 1 {
		t.Fatalf("send count = %d, want 1", sends)
	}
}

func TestDirectTurnContinuationUnknownDeliveryBlocksReplacement(t *testing.T) {
	engine, _, itemID, callsPath := newContinuedTurnTestEngine(t)
	if _, err := engine.InternalTurnReply(context.Background(), itemID, "先看下", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.ActionAttempts[0].Status = ActionDeliveryUnknown
	})
	if _, err := engine.InternalTurnReply(context.Background(), itemID, "最后结果", false, false, nil, false, "", false); err == nil {
		t.Fatal("final reply unexpectedly replaced an unknown delivery")
	}
	if got := sentMessageCount(t, callsPath); got != 1 {
		t.Fatalf("send count = %d, want 1", got)
	}
}

func TestDirectTurnContinuationReplayReportsNonRetryableDeliveryState(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status ActionDeliveryStatus
		want   string
	}{
		{name: "sending", status: ActionDeliverySending, want: "reconcile_required"},
		{name: "unknown", status: ActionDeliveryUnknown, want: "reconcile_required"},
		{name: "failed", status: ActionDeliveryFailed, want: "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, _, itemID, callsPath := newContinuedTurnTestEngine(t)
			if _, err := engine.InternalTurnReply(context.Background(), itemID, "先看下", false, false, nil, false, "", true); err != nil {
				t.Fatal(err)
			}
			item := engine.store.ItemSnapshot(itemID)
			request := ActionPlanRequest{Revision: item.CurrentRevision(), ContinueTurn: true, Actions: []ActionRequest{item.ActionPlan.Actions[0].ActionRequest}}
			engine.updateItem(itemID, func(i *InboxItem) {
				i.ActionAttempts[0].Status = tc.status
			})

			result, err := engine.SubmitActionPlan(context.Background(), itemID, request, ActionPlanAuthorization{ReplaceContinuedPlan: true})
			if err != nil || result.Status != tc.want {
				t.Fatalf("replay result = %#v, %v; want %q", result, err, tc.want)
			}
			if got := sentMessageCount(t, callsPath); got != 1 {
				t.Fatalf("send count after replay = %d, want original send only", got)
			}
		})
	}
}

func TestDirectTurnPendingMessageMakesFinalPlanStaleWithoutSend(t *testing.T) {
	engine, sub, itemID, callsPath := newContinuedTurnTestEngine(t)
	if _, err := engine.InternalTurnReply(context.Background(), itemID, "先看下", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}
	w := engine.workerFor(sub)
	w.mu.Lock()
	w.pendingMsgs = append(w.pendingMsgs, testMessage("m-race", "补充条件"))
	w.pendingTriggerIDs = append(w.pendingTriggerIDs, "m-race")
	w.hasTrigger = true
	w.mu.Unlock()

	if _, err := engine.InternalTurnReply(context.Background(), itemID, "最终结果", false, false, nil, false, "", false); err == nil || !strings.Contains(err.Error(), "stale_revision") {
		t.Fatalf("final reply error = %v, want stale_revision", err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.CurrentRevision() != 2 || len(item.AllMessages()) != 2 || !continuedReplyPlan(item) {
		t.Fatalf("stale final item = %#v", item)
	}
	if !continuedTurnHasUndeliveredInputs(item) {
		t.Fatalf("adopted stale trigger is not scheduled for the next proxy turn: %#v", item)
	}
	if got := sentMessageCount(t, callsPath); got != 1 {
		t.Fatalf("send count = %d, want 1", got)
	}
}

func TestDirectTurnFinalPlanInFlightLeavesLaterTriggerForNewRound(t *testing.T) {
	engine, sub, itemID, _ := newContinuedTurnTestEngine(t)
	item := engine.store.ItemSnapshot(itemID)
	plan, err := NormalizeActionPlan(itemID, item, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{{
		Ref: "final", Type: ActionTypeReply, Content: "最终结果",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Status = StatusProcessing
		i.ActionPlan = plan
		i.ActionAttempts = []ActionAttempt{{PlanID: plan.PlanID, ActionID: plan.Actions[0].ActionID, Type: ActionTypeReply, Status: ActionDeliverySending}}
	})
	w := engine.workerFor(sub)
	w.mu.Lock()
	w.running[itemID] = true
	w.activeProxy = itemID
	w.pendingMsgs = append(w.pendingMsgs, testMessage("m-after-final", "新的请求"))
	w.pendingTriggerIDs = append(w.pendingTriggerIDs, "m-after-final")
	w.hasTrigger = true
	w.mu.Unlock()

	w.flush()
	old := engine.store.ItemSnapshot(itemID)
	w.mu.Lock()
	pendingCount := len(w.pendingMsgs)
	w.mu.Unlock()
	if len(old.AllMessages()) != 1 || pendingCount != 1 {
		t.Fatalf("later trigger was adopted by in-flight final plan: old=%#v pending=%d", old, pendingCount)
	}

	engine.updateItem(itemID, func(i *InboxItem) {
		i.Status = StatusSent
		i.ActionAttempts[0].Status = ActionDeliverySent
	})
	w.mu.Lock()
	delete(w.running, itemID)
	w.activeProxy = ""
	w.mu.Unlock()
	w.flush()

	var next *InboxItem
	for _, candidate := range engine.store.ListInbox() {
		if candidate.ID != itemID && len(candidate.AllMessages()) == 1 && candidate.AllMessages()[0].ID == "m-after-final" {
			next = candidate
			break
		}
	}
	if next == nil {
		t.Fatal("later trigger did not open a new Round after final plan completed")
	}
}

func TestDirectTurnOwnerReplyGuardStillHonorsImplicitRevision(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	if _, err := engine.InternalTurnReplyAtRevision(context.Background(), itemID, "先看下", false, false, nil, false, "", true, 1, ""); err != nil {
		t.Fatal(err)
	}
	engine.store.AppendMessages(sub.ID, []platformapi.Message{ownerMsg("owner-after-progress", "我自己处理了", triggerTs+1000)})
	w := engine.workerFor(sub)
	w.mu.Lock()
	w.pendingMsgs = append(w.pendingMsgs, peerMsg("peer-new", triggerTs+2000))
	w.pendingTriggerIDs = append(w.pendingTriggerIDs, "peer-new")
	w.hasTrigger = true
	w.mu.Unlock()

	if _, err := engine.InternalTurnReplyAtRevision(context.Background(), itemID, "最终结果", false, false, nil, false, "", false, 1, ""); err == nil || !strings.Contains(err.Error(), "stale_revision") {
		t.Fatalf("final reply error = %v, want stale_revision", err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusProcessing || item.CurrentRevision() != 2 || !continuedReplyPlan(item) || item.Decision != nil {
		t.Fatalf("stale owner-guard item = %#v", item)
	}
	if got := sentMessageCount(t, callsPath); got != 1 {
		t.Fatalf("send count = %d, want only the continuation", got)
	}
}

func TestDirectTurnOwnerReplyAfterContinuationClosesAsSent(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	if _, err := engine.InternalTurnReply(context.Background(), itemID, "先看下", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}
	engine.store.AppendMessages(sub.ID, []platformapi.Message{ownerMsg("owner-after-progress", "我自己处理了", triggerTs+1000)})

	status, err := engine.InternalTurnReply(context.Background(), itemID, "最终结果", false, false, nil, false, "", false)
	if err != nil || status != "skipped_owner_replied" {
		t.Fatalf("final reply = %q, %v", status, err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusSent || item.SentAt == nil || item.Decision == nil || item.Decision.Reasoning != ownerReplySkipReason ||
		item.ActionPlan == nil || item.ActionPlan.ContinueTurn || len(item.ActionAttempts) != 1 || item.ActionAttempts[0].Status != ActionDeliverySkipped ||
		len(item.ActionPlanHistory) != 1 || item.ActionPlanHistory[0].Plan == nil || !item.ActionPlanHistory[0].Plan.ContinueTurn ||
		!actionAttemptsAllSent(item.ActionPlanHistory[0].Attempts) {
		t.Fatalf("owner-guard terminal item = %#v", item)
	}
	if got := sentMessageCount(t, callsPath); got != 1 {
		t.Fatalf("send count = %d, want only the continuation", got)
	}
}

func TestDirectTurnOwnerReplyPreservesSentFinalTodo(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": todoSuccessDWS(t, callsPath), "discover_profiles": false,
	})
	if _, err := engine.InternalTurnReply(context.Background(), itemID, "先看下", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}
	engine.store.AppendMessages(sub.ID, []platformapi.Message{ownerMsg("owner-after-todo-progress", "我已经回复", triggerTs+1000)})
	item := engine.store.ItemSnapshot(itemID)
	request := ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{
		{Ref: "todo", Type: ActionTypeTodoCreate, Title: "跟进", Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf}},
		{Ref: "reply", Type: ActionTypeReply, DependsOn: []string{"todo"}, Content: "已经建好"},
	}}
	authorization := ActionPlanAuthorization{ReplaceContinuedPlan: true}
	result, err := engine.SubmitActionPlan(context.Background(), itemID, request, authorization)
	if err != nil || result.Status != "skipped_owner_replied" {
		t.Fatalf("SubmitActionPlan() = %#v, %v", result, err)
	}
	got := engine.store.ItemSnapshot(itemID)
	if got.Status != StatusSent || len(got.ActionAttempts) != 2 || got.ActionAttempts[0].Status != ActionDeliverySent ||
		got.ActionAttempts[0].ResourceID != "task-123" || got.ActionAttempts[1].Status != ActionDeliverySkipped ||
		len(got.ActionPlanHistory) != 1 || !actionAttemptsAllSent(got.ActionPlanHistory[0].Attempts) {
		t.Fatalf("owner-guard todo state = %#v", got)
	}
	if replay, replayErr := engine.SubmitActionPlan(context.Background(), itemID, request, authorization); replayErr != nil || replay.Status != "already_sent" {
		t.Fatalf("replay = %#v, %v", replay, replayErr)
	}
	data, _ := os.ReadFile(callsPath)
	if strings.Count(string(data), "todo task create") != 1 {
		t.Fatalf("todo was replayed: %s", data)
	}
}

func TestDirectTurnOwnerReplyExecutesTrailingAction(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": todoSuccessDWS(t, callsPath), "discover_profiles": false,
	})
	engine.store.AppendMessages(sub.ID, []platformapi.Message{ownerMsg("owner-before-trailing", "我已经回复", triggerTs+1000)})
	item := engine.store.ItemSnapshot(itemID)
	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{
		{Ref: "reply", Type: ActionTypeReply, Content: "不用发送"},
		{Ref: "react", Type: ActionTypeReact, AnchorMessageID: item.Message.ID, Emoji: "赞"},
	}}, ActionPlanAuthorization{})
	if err != nil || result.Status != "skipped_owner_replied" {
		t.Fatalf("SubmitActionPlan() = %#v, %v", result, err)
	}
	got := engine.store.ItemSnapshot(itemID)
	if got.Status != StatusSent || len(got.ActionAttempts) != 2 || got.ActionAttempts[0].Status != ActionDeliverySkipped ||
		got.ActionAttempts[1].Status != ActionDeliverySent {
		t.Fatalf("trailing action state = %#v", got)
	}
	data, _ := os.ReadFile(callsPath)
	if strings.Count(string(data), "chat message add-emoji") != 1 || strings.Contains(string(data), "chat message send") {
		t.Fatalf("unexpected trailing plan calls: %s", data)
	}
}

func TestDirectTurnStartupRecoveryUsesIndependentContextForTrailingAction(t *testing.T) {
	engine, sub, itemID, _ := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": todoSuccessDWS(t, callsPath), "discover_profiles": false,
	})
	item := engine.store.ItemSnapshot(itemID)
	plan, err := NormalizeActionPlan(itemID, item, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{
		{Ref: "reply", Type: ActionTypeReply, Content: "已由本人回复"},
		{Ref: "react", Type: ActionTypeReact, AnchorMessageID: item.Message.ID, Emoji: "赞"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.ActionPlan = plan
		i.ActionAttempts = []ActionAttempt{
			{PlanID: plan.PlanID, ActionID: plan.Actions[0].ActionID, Type: ActionTypeReply, PayloadHash: actionPayloadHash(plan.Actions[0]), Status: ActionDeliverySkipped},
			{PlanID: plan.PlanID, ActionID: plan.Actions[1].ActionID, Type: ActionTypeReact, PayloadHash: actionPayloadHash(plan.Actions[1]), Status: ActionDeliveryPending},
		}
		i.Decision = &Decision{Action: "ignore", Reasoning: ownerReplySkipReason}
		i.Status = StatusProcessing
	})
	// NewServer supplies a short batch context for cleanup. Recovery writes use
	// their own budget, so an exhausted batch context must not poison this send.
	batchCtx, cancelBatch := context.WithCancel(context.Background())
	cancelBatch()
	if recovered := engine.RecoverStaleRounds(batchCtx); recovered < 1 {
		t.Fatalf("recovered rounds = %d, want at least 1", recovered)
	}
	got := engine.store.ItemSnapshot(itemID)
	if got.Status != StatusSent || got.ActionAttempts[0].Status != ActionDeliverySkipped || got.ActionAttempts[1].Status != ActionDeliverySent {
		t.Fatalf("recovered trailing action state = %#v", got)
	}
	data, _ := os.ReadFile(callsPath)
	if strings.Count(string(data), "chat message add-emoji") != 1 || strings.Contains(string(data), "chat message send") {
		t.Fatalf("unexpected recovery calls: %s", data)
	}
}

func TestDirectTurnStartupRecoveryFinalizesAllSkippedOwnerReplyPlan(t *testing.T) {
	engine, sub, itemID, _ := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": todoSuccessDWS(t, callsPath), "discover_profiles": false,
	})
	item := engine.store.ItemSnapshot(itemID)
	plan, err := NormalizeActionPlan(itemID, item, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{
		{Ref: "reply", Type: ActionTypeReply, Content: "已由本人回复"},
		{Ref: "react", Type: ActionTypeReact, DependsOn: []string{"reply"}, AnchorMessageID: item.Message.ID, Emoji: "赞"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.ActionPlan = plan
		i.ActionAttempts = []ActionAttempt{
			{PlanID: plan.PlanID, ActionID: plan.Actions[0].ActionID, Type: ActionTypeReply, PayloadHash: actionPayloadHash(plan.Actions[0]), Status: ActionDeliverySkipped, Error: ownerReplySkipReason},
			{PlanID: plan.PlanID, ActionID: plan.Actions[1].ActionID, Type: ActionTypeReact, PayloadHash: actionPayloadHash(plan.Actions[1]), Status: ActionDeliverySkipped, Error: "dependency was skipped"},
		}
		i.Decision = &Decision{Action: "ignore", Reasoning: ownerReplySkipReason}
		i.Status = StatusProcessing
	})

	if recovered := engine.RecoverStaleRounds(context.Background()); recovered < 1 {
		t.Fatalf("recovered rounds = %d, want at least 1", recovered)
	}
	got := engine.store.ItemSnapshot(itemID)
	if got.Status != StatusIgnored || got.Error != "" || got.SentAt != nil {
		t.Fatalf("all-skipped recovery state = %#v", got)
	}
	data, _ := os.ReadFile(callsPath)
	if strings.Contains(string(data), "chat message add-emoji") || strings.Contains(string(data), "chat message send") {
		t.Fatalf("all-skipped plan reached DWS: %s", data)
	}
}

func TestDirectTurnOwnerReplySkipsDependentTrailingActionBeforeClaim(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": todoSuccessDWS(t, callsPath), "discover_profiles": false,
	})
	engine.store.AppendMessages(sub.ID, []platformapi.Message{ownerMsg("owner-before-dependent", "我已经回复", triggerTs+1000)})
	item := engine.store.ItemSnapshot(itemID)
	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{
		{Ref: "reply", Type: ActionTypeReply, Content: "不用发送"},
		{Ref: "react", Type: ActionTypeReact, DependsOn: []string{"reply"}, AnchorMessageID: item.Message.ID, Emoji: "赞"},
	}}, ActionPlanAuthorization{})
	if err != nil || result.Status != "ignored" {
		t.Fatalf("SubmitActionPlan() = %#v, %v", result, err)
	}
	got := engine.store.ItemSnapshot(itemID)
	if got.Status != StatusIgnored || len(got.ActionAttempts) != 2 || got.ActionAttempts[0].Status != ActionDeliverySkipped ||
		got.ActionAttempts[1].Status != ActionDeliverySkipped || !strings.Contains(got.ActionAttempts[1].Error, "dependency") {
		t.Fatalf("dependent skipped action state = %#v", got)
	}
	data, _ := os.ReadFile(callsPath)
	if strings.Contains(string(data), "chat message add-emoji") || strings.Contains(string(data), "chat message send") {
		t.Fatalf("dependent skipped action reached DWS: %s", data)
	}
}

func TestDirectTurnFinalActRejectsPreviouslySentContinuation(t *testing.T) {
	engine, sub, itemID, _ := newContinuedTurnTestEngine(t)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": todoSuccessDWS(t, callsPath), "discover_profiles": false,
	})
	if _, err := engine.InternalTurnReply(context.Background(), itemID, "我看下", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}
	item := engine.store.ItemSnapshot(itemID)
	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{
		{Ref: "todo", Type: ActionTypeTodoCreate, Title: "不应创建", Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf}},
		{Ref: "duplicate-progress", Type: ActionTypeReply, DependsOn: []string{"todo"}, Content: "我看下"},
	}}, ActionPlanAuthorization{ReplaceContinuedPlan: true})
	if err != nil || result.Status != "plan_rejected" || !containsActionProblem(result.Errors, "actions[1]", "historical_action_already_succeeded") {
		t.Fatalf("SubmitActionPlan() = %#v, %v", result, err)
	}
	if got := engine.store.ItemSnapshot(itemID); !continuedReplyPlan(got) || len(got.ActionPlanHistory) != 0 {
		t.Fatalf("rejected final act changed continuation: %#v", got)
	}
	data, _ := os.ReadFile(callsPath)
	if strings.Count(string(data), "chat message send") != 1 || strings.Contains(string(data), "todo task create") {
		t.Fatalf("rejected final act caused side effects: %s", data)
	}
}

func TestContinuedTurnFlushDoesNotTakePollLockUnderWorkerLock(t *testing.T) {
	engine, sub, itemID, _ := newContinuedTurnTestEngine(t)
	if _, err := engine.InternalTurnReply(context.Background(), itemID, "先看下", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}
	w := engine.workerFor(sub)
	w.mu.Lock()
	w.pendingMsgs = append(w.pendingMsgs, testMessage("m-lock-order", "补充"))
	w.pendingTriggerIDs = append(w.pendingTriggerIDs, "m-lock-order")
	w.hasTrigger = true
	w.mu.Unlock()

	mailboxReleased := make(chan bool, 1)
	engine.SetBroadcast(func(event string, payload any) {
		item, ok := payload.(*InboxItem)
		if event != "inbox_updated" || !ok || item.ID != itemID {
			return
		}
		for _, msg := range item.Messages {
			if msg.ID != "m-lock-order" {
				continue
			}
			// Observe the completed adoption before beginRound takes pollMu.
			// Queue admission may wait on pollMu, but must release the mailbox
			// first so a config writer can acquire it in the documented order.
			released := w.mu.TryLock()
			if released {
				w.mu.Unlock()
			}
			select {
			case mailboxReleased <- released:
			default:
			}
			return
		}
	})
	engine.pollMu.Lock()
	pollLocked := true
	defer func() {
		if pollLocked {
			engine.pollMu.Unlock()
		}
	}()
	done := make(chan struct{})
	go func() {
		w.flush()
		close(done)
	}()
	select {
	case released := <-mailboxReleased:
		if !released {
			t.Fatal("continued-turn adoption emitted while holding the worker mailbox")
		}
	case <-time.After(time.Second):
		t.Fatal("flush blocked on pollMu while holding the worker mailbox")
	}
	engine.pollMu.Unlock()
	pollLocked = false
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("flush did not resume after pollMu was released")
	}
}

func TestInstructionDuringFinalPlanDeliveryStartsNewRound(t *testing.T) {
	engine, sub, itemID, _ := newContinuedTurnTestEngine(t)
	item := engine.store.ItemSnapshot(itemID)
	plan, err := NormalizeActionPlan(itemID, item, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{{
		Ref: "final", Type: ActionTypeReply, Content: "最终结果",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Status = StatusProcessing
		i.ActionPlan = plan
		i.ActionAttempts = []ActionAttempt{{PlanID: plan.PlanID, ActionID: plan.Actions[0].ActionID, Type: ActionTypeReply, Status: ActionDeliverySending}}
	})
	w := engine.workerFor(sub)
	w.mu.Lock()
	w.running[itemID] = true
	w.activeProxy = itemID
	w.mu.Unlock()

	if err := engine.AddInstruction(context.Background(), itemID, "新的人工要求"); err != nil {
		t.Fatal(err)
	}
	old := engine.store.ItemSnapshot(itemID)
	if len(old.Instructions) != 0 {
		t.Fatalf("instruction was appended to the committed final plan: %#v", old)
	}
	var next *InboxItem
	for _, candidate := range engine.store.ListInbox() {
		if candidate.ID != itemID && len(candidate.Instructions) == 1 && candidate.Instructions[0].Content == "新的人工要求" {
			next = candidate
			break
		}
	}
	if next == nil {
		t.Fatal("instruction did not create a new Round during final plan delivery")
	}
}

func TestDirectTurnFinalDraftAfterContinuationKeepsApproval(t *testing.T) {
	engine, _, itemID, callsPath := newContinuedTurnTestEngine(t)
	if _, err := engine.InternalTurnReply(context.Background(), itemID, "先看下", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}
	status, err := engine.InternalTurnReply(context.Background(), itemID, "最终结果", true, false, nil, false, "", false)
	if err != nil || status != "draft_created" {
		t.Fatalf("final draft = %q, %v", status, err)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusDraft || item.ActionPlan == nil || !item.ActionPlan.ForceDraft || item.ActionPlan.ContinueTurn || len(item.ActionPlanHistory) != 1 {
		t.Fatalf("final draft item = %#v", item)
	}
	if got := sentMessageCount(t, callsPath); got != 1 {
		t.Fatalf("send count = %d, want only the continuation", got)
	}
}

func TestDirectTurnPlainReplyDoesNotAutoQuoteOrAnchor(t *testing.T) {
	engine, _, itemID, callsPath := newContinuedTurnTestEngine(t)
	engine.updateItem(itemID, func(item *InboxItem) {
		for index := 2; index <= 7; index++ {
			item.Messages = append(item.Messages, testMessage(fmt.Sprintf("m%d", index), "补充"))
		}
	})
	status, err := engine.InternalTurnReply(context.Background(), itemID, "普通回复", false, false, nil, false, "", false)
	if err != nil || status != "sent" {
		t.Fatalf("plain reply = %q, %v", status, err)
	}
	item := engine.store.ItemSnapshot(itemID)
	action := item.ActionPlan.Actions[0]
	if action.Quote || action.AnchorMessageID != "" || item.ReplyQuote {
		t.Fatalf("implicit plain reply unexpectedly anchored or quoted: %#v", action)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "chat message reply") || !strings.Contains(string(data), "chat message send") {
		t.Fatalf("implicit plain reply command = %s", data)
	}
}

func TestDirectTurnContinuationEchoSurvivesRestart(t *testing.T) {
	engine, sub, itemID, triggerTs := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	engine.cfg.Runtime.ReplyDisclaimer = false
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	if _, err := engine.InternalTurnReply(context.Background(), itemID, "先看下", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}
	if got := engine.RecoverStaleRounds(context.Background()); got < 1 {
		t.Fatalf("recovered rounds = %d, want at least the continued round", got)
	}
	engine.echoMu.Lock()
	engine.recentSends = nil
	engine.echoMu.Unlock()
	engine.store.AppendMessages(sub.ID, []platformapi.Message{ownerMsg("continuation-echo", "先看下", triggerTs+1000)})

	status, err := engine.InternalTurnReply(context.Background(), itemID, "最终结果", false, false, nil, false, "", false)
	if err != nil || status != "sent" {
		t.Fatalf("final reply after restart echo = %q, %v", status, err)
	}
	if got := sentMessageCount(t, callsPath); got != 2 {
		t.Fatalf("send count = %d, want continuation and final reply", got)
	}
}

func ageContinuationBeyondRecentEchoWindow(t *testing.T, engine *Engine, itemID, remoteMessageID string) int64 {
	t.Helper()
	sentAt := beyondEchoGuardWindow(time.Now())
	triggerAt := sentAt.Add(-time.Minute).UnixMilli()
	if _, err := engine.store.MutateItem(itemID, func(item *InboxItem) {
		item.Message.CreateTimeUnixMilli = triggerAt
		item.Messages[0].CreateTimeUnixMilli = triggerAt
		attempt := &item.ActionAttempts[0]
		attempt.StartedAt = &sentAt
		attempt.SentAt = &sentAt
		attempt.RemoteMessageID = remoteMessageID
	}); err != nil {
		t.Fatal(err)
	}
	return sentAt.UnixMilli()
}

func TestDirectTurnContinuationEchoBeyondRecentWindowIsNotOwnerReply(t *testing.T) {
	engine, sub, itemID, _ := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	engine.cfg.Runtime.ReplyDisclaimer = false
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	if _, err := engine.InternalTurnReply(context.Background(), itemID, "先看下", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}
	echoAt := ageContinuationBeyondRecentEchoWindow(t, engine, itemID, "")
	engine.echoMu.Lock()
	engine.recentSends = nil
	engine.echoMu.Unlock()
	if echoes := engine.outboundEchoes(sub, dingconfig.EchoGuardWindow, true, engine.runtimeConfigSnapshot()); isOutboundEcho("先看下", echoes) {
		t.Fatal("ordinary polling echo window unexpectedly included the old continuation")
	}
	engine.store.AppendMessages(sub.ID, []platformapi.Message{ownerMsg("continuation-old-echo", "先看下", echoAt)})

	status, err := engine.InternalTurnReply(context.Background(), itemID, "最终结果", false, false, nil, false, "", false)
	if err != nil || status != "sent" {
		t.Fatalf("final reply after old continuation echo = %q, %v", status, err)
	}
	if got := sentMessageCount(t, callsPath); got != 2 {
		t.Fatalf("send count = %d, want continuation and final reply", got)
	}
}

func TestDirectTurnContinuationEchoBeyondRecentWindowSurvivesStoreRestart(t *testing.T) {
	engine, sub, itemID, _ := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	engine.cfg.Runtime.ReplyDisclaimer = false
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	if _, err := engine.InternalTurnReply(context.Background(), itemID, "先看下", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}
	echoAt := ageContinuationBeyondRecentEchoWindow(t, engine, itemID, "continuation-restart-echo")
	persisted := engine.store.ItemSnapshot(itemID).ActionAttempts[0]
	if persisted.DeliveryUUID == "" || persisted.OutboundContentHash == "" || persisted.RemoteMessageID == "" {
		t.Fatalf("continuation delivery identity was not persisted: %#v", persisted)
	}

	cfg := *engine.cfg
	dataDir := cfg.Runtime.DataDir
	drainEngine(engine)
	if err := engine.store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	restarted := NewEngine(&cfg, reopened)
	restarted.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	t.Cleanup(func() {
		drainEngine(restarted)
		_ = reopened.Close()
	})
	if recovered := restarted.RecoverStaleRounds(context.Background()); recovered < 1 {
		t.Fatalf("recovered rounds = %d, want at least the continued round", recovered)
	}
	remoteEcho := ownerMsg("continuation-restart-echo", "DWS history rendered content", echoAt)
	if outboundContentHash(remoteEcho.Content) == persisted.OutboundContentHash {
		t.Fatal("restart fixture must exercise the persisted remote message ID, not the content hash")
	}
	restarted.store.AppendMessages(sub.ID, []platformapi.Message{remoteEcho})

	status, err := restarted.InternalTurnReply(context.Background(), itemID, "最终结果", false, false, nil, false, "", false)
	if err != nil || status != "sent" {
		t.Fatalf("final reply after durable continuation echo = %q, %v", status, err)
	}
	if got := sentMessageCount(t, callsPath); got != 2 {
		t.Fatalf("send count = %d, want continuation and final reply", got)
	}
}

func TestDirectTurnManualOwnerReplyAfterOldContinuationStillSkips(t *testing.T) {
	engine, sub, itemID, _ := newOwnerReplyTestEngine(t, dingconfig.SendPolicyAuto)
	engine.cfg.Runtime.ReplyDisclaimer = false
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	if _, err := engine.InternalTurnReply(context.Background(), itemID, "先看下", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}
	echoAt := ageContinuationBeyondRecentEchoWindow(t, engine, itemID, "")
	engine.echoMu.Lock()
	engine.recentSends = nil
	engine.echoMu.Unlock()
	engine.store.AppendMessages(sub.ID, []platformapi.Message{
		ownerMsg("continuation-old-echo", "先看下", echoAt),
		ownerMsg("manual-owner-reply", "我已经自己处理了", time.Now().UnixMilli()),
	})

	status, err := engine.InternalTurnReply(context.Background(), itemID, "不应发送的最终结果", false, false, nil, false, "", false)
	if err != nil || status != "skipped_owner_replied" {
		t.Fatalf("final reply after manual owner reply = %q, %v", status, err)
	}
	if got := sentMessageCount(t, callsPath); got != 1 {
		t.Fatalf("send count = %d, want only the continuation", got)
	}
}

func TestDirectTurnPendingMessageMakesCloseOnlyTerminalsStale(t *testing.T) {
	for _, terminal := range []string{"same_reply", "ignore"} {
		terminal := terminal
		t.Run(terminal, func(t *testing.T) {
			engine, sub, itemID, callsPath := newContinuedTurnTestEngine(t)
			if _, err := engine.InternalTurnReply(context.Background(), itemID, "先看下", false, false, nil, false, "", true); err != nil {
				t.Fatal(err)
			}
			w := engine.workerFor(sub)
			w.mu.Lock()
			w.pendingMsgs = append(w.pendingMsgs, testMessage("m-race-close", "补充条件"))
			w.pendingTriggerIDs = append(w.pendingTriggerIDs, "m-race-close")
			w.hasTrigger = true
			w.mu.Unlock()

			var err error
			switch terminal {
			case "same_reply":
				_, err = engine.InternalTurnReplyAtRevision(context.Background(), itemID, "先看下", false, false, nil, false, "", false, 1, "")
			case "ignore":
				err = engine.InternalTurnIgnoreContext(context.Background(), itemID, "无需更多动作", 1)
			}
			if err == nil || !strings.Contains(err.Error(), "stale_revision") {
				t.Fatalf("close-only terminal error = %v, want stale_revision", err)
			}
			item := engine.store.ItemSnapshot(itemID)
			if item.Status != StatusProcessing || item.CurrentRevision() != 2 || len(item.AllMessages()) != 2 || !continuedReplyPlan(item) {
				t.Fatalf("stale close item = %#v", item)
			}
			if got := sentMessageCount(t, callsPath); got != 1 {
				t.Fatalf("send count = %d, want 1", got)
			}
		})
	}
}

func TestResolveProxyTurnContextScope(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	installTestProxyTurnCapability(t, engine, sub.ID, itemID)
	w := engine.workerFor(sub)
	w.setActiveProxy(itemID, 1, 1, 0, 0)
	defer w.clearActiveProxy(itemID)
	engine.updateItem(itemID, func(i *InboxItem) { i.Revision = 2 })

	got, err := engine.ResolveProxyTurnContext(sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ItemID != itemID || got.Revision != 1 {
		t.Fatalf("context = %#v", got)
	}

	approval, approvalSub, approvalItemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	installTestProxyTurnCapability(t, approval, approvalSub.ID, approvalItemID)
	approvalWorker := approval.workerFor(approvalSub)
	approvalWorker.setActiveProxy(approvalItemID, 1, 1, 0, 0)
	defer approvalWorker.clearActiveProxy(approvalItemID)
	if got, err := approval.ResolveProxyTurnContext(approvalSub.ID); err != nil || got.ItemID != approvalItemID {
		t.Fatalf("approval implicit context = %#v, %v", got, err)
	}
	group, groupSub, groupItemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	installTestProxyTurnCapability(t, group, groupSub.ID, groupItemID)
	group.cfg.Subscriptions[0].Source = dingconfig.SourceConfig{Type: "group", Target: "cid-group"}
	group.updateItem(groupItemID, func(i *InboxItem) { i.Source = group.cfg.Subscriptions[0].Source })
	groupSub = group.cfg.Subscriptions[0]
	groupWorker := group.workerFor(groupSub)
	groupWorker.setActiveProxy(groupItemID, 1, 1, 0, 0)
	defer groupWorker.clearActiveProxy(groupItemID)
	if got, err := group.ResolveProxyTurnContext(groupSub.ID); err != nil || got.ItemID != groupItemID {
		t.Fatalf("group implicit context = %#v, %v", got, err)
	}
	if _, err := engine.ResolveProxyTurnContext(""); err == nil {
		t.Fatal("empty proxy context unexpectedly resolved")
	}
}

func installTestProxyTurnCapability(t *testing.T, engine *Engine, subID, itemID string) {
	t.Helper()
	rt := &agentRuntime{subID: subID, role: "proxy"}
	_, cancel := rt.beginTurn(context.Background(), itemID)
	key := testProxyRuntimeKey(t, engine, subID, itemID)
	engine.mu.Lock()
	engine.runtimes[key] = rt
	engine.mu.Unlock()
	t.Cleanup(func() {
		rt.endTurn(cancel)
		engine.mu.Lock()
		delete(engine.runtimes, key)
		engine.mu.Unlock()
	})
}

func TestApprovalActionReplyAllowsAnchorlessTurnReply(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	item := engine.store.ItemSnapshot(itemID)
	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions:  []ActionRequest{{Ref: "reply", Type: ActionTypeReply, Content: "审批回复"}},
	}, ActionPlanAuthorization{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "draft_created" || len(result.Errors) != 0 {
		t.Fatalf("approval anchorless action result = %#v", result)
	}
}

func TestReplyContinueRejectsUnsupportedScopes(t *testing.T) {
	ctx := context.Background()
	approval, _, approvalItemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	if _, err := approval.InternalTurnReply(ctx, approvalItemID, "进度", false, false, nil, false, "", true); err == nil {
		t.Fatal("approval continuation unexpectedly accepted")
	}
	auto, _, autoItemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	if _, err := auto.InternalTurnReply(ctx, autoItemID, "进度", true, false, nil, false, "", true); err == nil {
		t.Fatal("draft continuation unexpectedly accepted")
	}
	if _, err := auto.InternalTurnReply(ctx, autoItemID, "引用", false, false, nil, true, "", false); err == nil {
		t.Fatal("implicit quoted reply without message_id unexpectedly accepted")
	}
	auto.updateItem(autoItemID, func(i *InboxItem) { i.ControlOnly = true })
	if _, err := auto.InternalTurnReply(ctx, autoItemID, "进度", false, false, nil, false, "", true); err == nil {
		t.Fatal("control-only continuation unexpectedly accepted")
	}
}

func TestDirectTurnNextMessageResumesSameRound(t *testing.T) {
	engine, sub, itemID, _ := newContinuedTurnTestEngine(t)
	engine.SetBatchWindow(5 * time.Millisecond)
	if _, err := engine.InternalTurnReply(context.Background(), itemID, "先看下", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}

	engine.EnqueueMessage(sub, testMessage("m2", "再补充一点"))
	waitFor(t, 2*time.Second, func() bool {
		item := engine.store.ItemSnapshot(itemID)
		return item != nil && len(item.AllMessages()) == 2
	}, "next direct message to join continued round")

	items := engine.store.ListInbox()
	if len(items) != 1 || items[0].ID != itemID {
		t.Fatalf("inbox items = %#v, want only continued round %q", items, itemID)
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.CurrentRevision() != 2 {
		t.Fatalf("revision = %d, want 2", item.CurrentRevision())
	}
}

func TestGroupWaitingContinuationOnlyMatchingTriggerResumesSameRound(t *testing.T) {
	for _, policy := range []string{dingconfig.SendPolicyAuto, dingconfig.SendPolicyAlways} {
		policy := policy
		t.Run(policy, func(t *testing.T) {
			var engine *Engine
			var sub dingconfig.SubscriptionConfig
			agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string {
				turn, err := engine.ResolveProxyTurnContext(sub.ID)
				if err == nil {
					err = engine.InternalTurnIgnoreContext(context.Background(), turn.ItemID, "补充已处理", turn.Revision)
				}
				if err != nil {
					return "unexpected resume error: " + err.Error()
				}
				return "ignored"
			}}}}
			engine, sub = newRoundTestEngine(t, agent)
			sub.Source = dingconfig.SourceConfig{Type: "group", Target: "stable-group"}
			sub.SendPolicy = policy
			sub.TriggerScope = "all"
			sub.TriggerKeywords = []string{"@mobai"}
			engine.cfg.Subscriptions[0] = sub
			item := newRoundItem(sub, []platformapi.Message{{
				ID: "group-trigger", OpenMessageID: "group-trigger", ConversationID: "stable-group",
				Sender: "成员甲", SenderOpenID: "open-a", Content: "@mobai 帮忙确认",
			}}, nil)
			if err := engine.store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
			callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
			engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, callsPath)})
			if _, err := engine.InternalTurnReply(context.Background(), item.ID, "我先确认", false, false, nil, false, "", true); err != nil {
				t.Fatal(err)
			}

			engine.EnqueueMessage(sub, platformapi.Message{
				ID: "group-followup", OpenMessageID: "group-followup", ConversationID: "stable-group",
				Sender: "成员乙", SenderOpenID: "open-b", Content: "这里还有一个补充条件",
			})
			time.Sleep(4 * engine.batchWindow)
			got := engine.store.ItemSnapshot(item.ID)
			if agent.promptCount() != 0 || got == nil || got.Status != StatusProcessing ||
				got.CurrentRevision() != 1 || len(got.AllMessages()) != 1 {
				t.Fatalf("non-trigger unexpectedly resumed group continuation: agent_prompts=%d item=%#v", agent.promptCount(), got)
			}

			engine.EnqueueMessage(sub, platformapi.Message{
				ID: "group-resume", OpenMessageID: "group-resume", ConversationID: "stable-group",
				Sender: "成员丙", SenderOpenID: "open-c", Content: "@mobai 继续确认",
			})
			waitFor(t, 2*time.Second, func() bool {
				got := engine.store.ItemSnapshot(item.ID)
				return agent.promptCount() == 1 && got != nil && got.Status == StatusSent &&
					got.CurrentRevision() == 3 && len(got.AllMessages()) == 3 &&
					got.Decision != nil && got.Decision.Action == "ignore" && len(got.Events) > 0
			}, "matching trigger to resume waiting group continuation")

			got = engine.store.ItemSnapshot(item.ID)
			if got.CurrentRevision() != 3 || len(got.AllMessages()) != 3 || got.Decision == nil || got.Decision.Action != "ignore" || len(got.Events) == 0 {
				t.Fatalf("resumed group continuation = %#v", got)
			}
			items := engine.store.ListInbox()
			if len(items) != 1 || items[0].ID != item.ID {
				t.Fatalf("group continuation created another round: %#v", items)
			}
			if calls := sentMessageCount(t, callsPath); calls != 1 {
				t.Fatalf("group continuation DWS sends = %d, want exactly the continuation", calls)
			}
		})
	}
}

func TestDirectTurnOnlyMatchingTriggerResumesWaitingRound(t *testing.T) {
	engine, sub, itemID, _ := newContinuedTurnTestEngine(t)
	sub.TriggerKeywords = []string{"@mobai"}
	engine.cfg.Subscriptions[0] = sub
	if _, err := engine.InternalTurnReply(context.Background(), itemID, "先看下", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}

	engine.EnqueueMessage(sub, testMessage("m2", "这条只是补充，不应单独唤醒"))
	time.Sleep(4 * engine.batchWindow)
	item := engine.store.ItemSnapshot(itemID)
	if len(item.AllMessages()) != 1 || item.Status != StatusProcessing {
		t.Fatalf("non-trigger unexpectedly resumed waiting round: %#v", item)
	}

	engine.EnqueueMessage(sub, testMessage("m3", "@mobai 继续看下"))
	waitFor(t, 5*time.Second, func() bool {
		item := engine.store.ItemSnapshot(itemID)
		return item != nil && len(item.AllMessages()) == 3 && item.DeliveredMsgCount == 3
	}, "matching trigger to resume waiting direct round")
	items := engine.store.ListInbox()
	if len(items) != 1 || items[0].ID != itemID {
		t.Fatalf("inbox items = %#v, want only continued round %q", items, itemID)
	}
}

func TestDirectTurnInstructionResumesSameRound(t *testing.T) {
	engine, _, itemID, _ := newContinuedTurnTestEngine(t)
	if _, err := engine.InternalTurnReply(context.Background(), itemID, "先看下", false, false, nil, false, "", true); err != nil {
		t.Fatal(err)
	}
	if err := engine.AddInstruction(context.Background(), itemID, "再核对一下边界条件"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		item := engine.store.ItemSnapshot(itemID)
		return item != nil && len(item.Instructions) == 1 && item.DeliveredInstrCount == 1
	}, "instruction to resume continued round")
	items := engine.store.ListInbox()
	if len(items) != 1 || items[0].ID != itemID {
		t.Fatalf("inbox items = %#v, want only continued round %q", items, itemID)
	}
}
