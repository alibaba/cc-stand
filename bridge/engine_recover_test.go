package bridge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// 启动恢复：上个进程遗留的 processing/queued 轮次——
// 有成功表情恢复 sent，有草稿回落 draft，无产出标记 failed，终态不动。
func TestRecoverStaleRounds(t *testing.T) {
	agent := &stubAgent{}
	engine, _ := newRoundTestEngine(t, agent)

	now := time.Now()
	mk := func(id string, status InboxStatus, draft, execResult string) *InboxItem {
		return &InboxItem{
			ID: id, SubscriptionID: "sub_test", Status: status,
			CreatedAt: now, UpdatedAt: now,
			Message:         platformapi.Message{ID: id, Content: "msg"},
			ReplyDraft:      draft,
			ExecutionResult: execResult,
		}
	}
	for _, item := range []*InboxItem{
		mk("p1", StatusProcessing, "", ""),
		mk("p2", StatusProcessing, "草稿在此", ""),
		mk("p3", StatusProcessing, "", "执行结果"),
		mk("p4", StatusProcessing, "", ""),
		mk("p5", StatusProcessing, "", ""),
		mk("p6", StatusProcessing, "", "执行结果优先"),
		mk("p7", StatusProcessing, "", ""),
		mk("p8", StatusProcessing, "", "旧 legacy 结果"),
		mk("p9", StatusProcessing, "", ""),
		mk("p10", StatusProcessing, "", "历史 legacy 结果"),
		mk("p11", StatusProcessing, "", ""),
		mk("p12", StatusProcessing, "待审批草稿优先", "历史执行结果"),
		mk("q1", StatusQueued, "", ""),
		mk("s1", StatusSent, "", ""),
		mk("d1", StatusDraft, "已有草稿", ""),
	} {
		if err := engine.store.UpsertItem(item); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := engine.store.MutateItem("p4", func(i *InboxItem) {
		i.ReactionSentAt = &now
		i.Error = "stale error"
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"p5", "p6"} {
		if _, err := engine.store.MutateItem(id, func(i *InboxItem) {
			i.ReactionSentAt = &now
			i.AsyncExec = id == "p5"
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := engine.store.MutateItem("p7", func(i *InboxItem) {
		i.ReactionSentAt = &now
		i.ExecResults = []ExecResultEvent{{ExecID: "exec-modern", ItemID: i.ID, Result: "现代执行结果优先"}}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.store.MutateItem("p8", func(i *InboxItem) {
		i.ReactionSentAt = &now
		i.ExecResults = []ExecResultEvent{
			{ExecID: "exec-result", Result: "现代执行结果"},
			{ExecID: "exec-error", Error: "现代执行错误"},
		}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.store.MutateItem("p9", func(i *InboxItem) {
		i.ReactionSentAt = &now
		i.ExecResults = []ExecResultEvent{{ExecID: "exec-error-only", Error: "仅错误结果"}}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.store.MutateItem("p10", func(i *InboxItem) {
		i.ReactionSentAt = &now
		i.AsyncExec = true
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.store.MutateItem("p11", func(i *InboxItem) {
		i.ReactionSentAt = &now
		i.AsyncExec = true
		i.ExecResults = []ExecResultEvent{{ExecID: "exec-history", Result: "历史现代结果"}}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.store.MutateItem("p12", func(i *InboxItem) {
		i.ReactionSentAt = &now
		i.AsyncExec = true
	}); err != nil {
		t.Fatal(err)
	}

	if n := engine.RecoverStaleRounds(context.Background()); n != 13 {
		t.Fatalf("recovered = %d, want 13", n)
	}

	want := map[string]InboxStatus{
		"p1":  StatusFailed, // 无产出 → failed
		"p2":  StatusDraft,  // 有草稿 → draft
		"p3":  StatusDraft,  // 有执行结果 → draft（结果作为草稿）
		"p4":  StatusSent,   // 表情已成功写入 → sent
		"p5":  StatusFailed, // 表情后执行中断 → failed，不能被表情遮蔽
		"p6":  StatusDraft,  // 表情后执行完成 → draft，执行结果优先
		"p7":  StatusDraft,  // 表情后现代执行结果 → draft，不能恢复为 sent
		"p8":  StatusDraft,  // legacy + modern result/error 均保留
		"p9":  StatusDraft,  // error-only modern result 也是有效输出
		"p10": StatusFailed, // 新执行中断优先于历史 legacy result
		"p11": StatusFailed, // 新执行中断优先于历史 modern result
		"p12": StatusDraft,  // 已提交回复草稿优先于仍标记 active 的 execution
		"q1":  StatusFailed,
		"s1":  StatusSent,  // 终态不动
		"d1":  StatusDraft, // 非在途不动
	}
	for id, status := range want {
		got := engine.store.Item(id)
		if got.Status != status {
			t.Errorf("%s: status = %s, want %s", id, got.Status, status)
		}
	}
	if got := engine.store.Item("p3"); got.ReplyDraft != "执行结果" {
		t.Errorf("p3 draft = %q, want execution result promoted", got.ReplyDraft)
	}
	if got := engine.store.Item("p1"); got.Error == "" {
		t.Error("p1 should carry recovery error message")
	}
	if got := engine.store.Item("p4"); got.SentAt == nil || !got.SentAt.Equal(now) || got.Error != "" {
		t.Fatalf("p4 recovery = %#v, want reaction timestamp promoted and error cleared", got)
	}
	if got := engine.store.Item("p5"); got.SentAt != nil || !strings.Contains(got.Error, "执行中断") {
		t.Fatalf("p5 recovery = %#v, want interrupted execution failure", got)
	}
	if got := engine.store.Item("p6"); got.SentAt != nil || got.ReplyDraft != "执行结果优先" {
		t.Fatalf("p6 recovery = %#v, want execution result draft", got)
	}
	if got := engine.store.Item("p7"); got.SentAt != nil || got.ReplyDraft != "现代执行结果优先" {
		t.Fatalf("p7 recovery = %#v, want modern execution result draft", got)
	}
	if got := engine.store.Item("p8"); got.SentAt != nil || got.ReplyDraft != "旧 legacy 结果\n\n现代执行结果\n\n现代执行错误" {
		t.Fatalf("p8 recovery = %#v, want mixed execution output draft", got)
	}
	if got := engine.store.Item("p9"); got.SentAt != nil || got.ReplyDraft != "仅错误结果" {
		t.Fatalf("p9 recovery = %#v, want error-only execution draft", got)
	}
	for _, id := range []string{"p10", "p11"} {
		if got := engine.store.Item(id); got.Status != StatusFailed || got.SentAt != nil || !strings.Contains(got.Error, "执行中断") {
			t.Fatalf("%s recovery = %#v, want active execution failure", id, got)
		}
	}
	if got := engine.store.Item("p12"); got.SentAt != nil || got.ReplyDraft != "待审批草稿优先" {
		t.Fatalf("p12 recovery = %#v, want reply draft to win", got)
	}
}

func TestRecoverReactionOnlyRoundPersistenceFailureIsNotCounted(t *testing.T) {
	engine, _ := newRoundTestEngine(t, &stubAgent{})
	now := time.Now()
	item := &InboxItem{
		ID: "reaction-persist-failure", SubscriptionID: "sub_test", Status: StatusProcessing,
		CreatedAt: now, UpdatedAt: now, ReactionSentAt: &now,
		Message:     platformapi.Message{ID: "reaction-persist-failure", Content: "msg"},
		ExecResults: []ExecResultEvent{{ExecID: "exec", Result: "must win over reaction"}},
	}
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	engine.store.SetFaultPersist(func() error { return fmt.Errorf("injected persist failure") })

	if recovered := engine.RecoverStaleRounds(context.Background()); recovered != 0 {
		t.Fatalf("recovered = %d, want 0 after persistence failure", recovered)
	}
	got := engine.store.ItemSnapshot(item.ID)
	if got.Status != StatusProcessing || got.SentAt != nil || got.ReplyDraft != "" {
		t.Fatalf("item = %#v, want unchanged processing state", got)
	}
}

func TestRecoverActionPlanRestoresPendingActionsAndAsyncExecution(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	now := time.Now()
	item := &InboxItem{ID: "action-plan-recovery", SubscriptionID: sub.ID, Status: StatusProcessing, CreatedAt: now, UpdatedAt: now,
		Message: platformapi.Message{ID: "m1", SenderOpenID: "open-1"}, AsyncExec: true, ActiveExecIDs: []string{"exec-1"}}
	plan, err := NormalizeActionPlan(item.ID, item, ActionPlanRequest{Revision: 1, Actions: []ActionRequest{{Ref: "reply", Type: ActionTypeReply, AnchorMessageID: "m1", Content: "收到"}}})
	if err != nil {
		t.Fatal(err)
	}
	item.ActionPlan = plan
	item.ActionAttempts = []ActionAttempt{{PlanID: plan.PlanID, ActionID: plan.Actions[0].ActionID, Type: ActionTypeReply, Status: ActionDeliveryPending}}
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	if recovered := engine.RecoverStaleRounds(context.Background()); recovered != 1 {
		t.Fatalf("recovered = %d", recovered)
	}
	got := engine.store.ItemSnapshot(item.ID)
	if got.Status != StatusDraft || got.AsyncExec || got.ActionAttempts[0].Status != ActionDeliveryPending {
		t.Fatalf("recovered item = %#v", got)
	}
	foundResultRound := false
	for _, candidate := range engine.store.ListInbox() {
		for _, result := range candidate.ExecResults {
			if result.ItemID == item.ID && result.ExecID == "exec-1" {
				foundResultRound = true
			}
		}
	}
	if !foundResultRound {
		t.Fatal("interrupted async execution did not create a durable result round")
	}
}

func TestRecoverQueuedDurableExecutionResultReactivatesProxyRound(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	worker := engine.workerFor(sub)
	worker.mu.Lock()
	worker.running["existing-round"] = true
	worker.mu.Unlock()
	defer func() {
		worker.mu.Lock()
		delete(worker.running, "existing-round")
		worker.waiting = nil
		worker.mu.Unlock()
	}()

	event := ExecResultEvent{ExecID: "exec-recover-result", ItemID: "origin", Result: "done"}
	item := worker.newExecutionResultRound(sub, ResultRoundInput{Event: event})
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	if recovered := engine.RecoverStaleRounds(context.Background()); recovered != 1 {
		t.Fatalf("RecoverStaleRounds = %d, want 1", recovered)
	}
	if got := engine.store.ItemSnapshot(item.ID); got.Status != StatusQueued || got.ReplyDraft != "" {
		t.Fatalf("queued result was demoted before replay: %#v", got)
	}

	engine.activateRecoveredExecutionResultRounds()
	waitFor(t, time.Second, func() bool {
		worker.mu.Lock()
		defer worker.mu.Unlock()
		for _, waitingID := range worker.waiting {
			if waitingID == item.ID {
				return true
			}
		}
		return false
	}, "recovered execution result round to enter Proxy queue")
}

func TestRecoverSentExecutionResultRetriesOriginalTriggerReaction(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	now := time.Now()
	source := &InboxItem{
		ID: "source", SubscriptionID: sub.ID, Status: StatusSuperseded,
		CreatedAt: now, UpdatedAt: now,
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-trigger"},
		TriggerReactions: []TriggerReaction{{
			MessageID: "message", OpenMessageID: "open-message", ConversationID: "cid-trigger",
			Emoji: "收到", AddedAt: now, RemoveAttempts: 1, LastError: "previous failure",
		}},
	}
	callback := &InboxItem{
		ID: "callback", SubscriptionID: sub.ID, Status: StatusSent,
		CreatedAt: now, UpdatedAt: now, SentAt: &now,
		ExecResults: []ExecResultEvent{{ExecID: "exec", ItemID: source.ID, Result: "done"}},
	}
	detached := &InboxItem{
		ID: "detached", SubscriptionID: sub.ID, Status: StatusProcessing,
		CreatedAt: now, UpdatedAt: now, SentAt: &now,
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-trigger"},
		TriggerReactions: []TriggerReaction{{
			MessageID: "detached-message", OpenMessageID: "detached-open-message", ConversationID: "cid-trigger",
			Emoji: "赞", AddedAt: now, RemoveAttempts: 1, LastError: "previous failure",
		}},
	}
	for _, item := range []*InboxItem{source, callback, detached} {
		if err := engine.store.UpsertItem(item); err != nil {
			t.Fatal(err)
		}
	}

	engine.RecoverStaleRounds(context.Background())
	got := engine.store.ItemSnapshot(source.ID).TriggerReactions[0]
	if got.RemovedAt == nil || got.RemoveAttempts != 2 || got.LastError != "" {
		t.Fatalf("recovered source reaction = %#v", got)
	}
	detachedReaction := engine.store.ItemSnapshot(detached.ID).TriggerReactions[0]
	if detachedReaction.RemovedAt == nil || detachedReaction.RemoveAttempts != 2 || detachedReaction.LastError != "" {
		t.Fatalf("recovered detached reaction = %#v", detachedReaction)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil || string(data) == "" {
		t.Fatalf("cleanup command missing: data=%q err=%v", data, err)
	}
}

func TestRecoverReactionOnlyRoundRetriesTriggerReactionCleanup(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	now := time.Now()
	item := &InboxItem{
		ID: "reaction-recovery", SubscriptionID: sub.ID, Status: StatusProcessing,
		CreatedAt: now, UpdatedAt: now, ReactionSentAt: &now, Error: "interrupted",
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-reaction-recovery"},
		TriggerReactions: []TriggerReaction{{
			MessageID: "message", OpenMessageID: "open-message", ConversationID: "cid-reaction-recovery",
			Emoji: "收到", AddedAt: now, RemoveAttempts: 1, LastError: "previous failure",
		}},
	}
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	if recovered := engine.RecoverStaleRounds(context.Background()); recovered != 1 {
		t.Fatalf("recovered stale rounds = %d, want 1", recovered)
	}
	got := engine.store.ItemSnapshot(item.ID)
	if got.Status != StatusSent || got.SentAt == nil || !got.SentAt.Equal(now) || got.Error != "" {
		t.Fatalf("recovered item = %#v, want sent at reaction timestamp", got)
	}
	if reaction := got.TriggerReactions[0]; reaction.RemovedAt == nil || reaction.RemoveAttempts != 2 || reaction.LastError != "" {
		t.Fatalf("recovered trigger reaction = %#v", reaction)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil || !strings.Contains(string(data), "chat message remove-emoji") {
		t.Fatalf("reaction-only recovery cleanup missing: data=%q err=%v", data, err)
	}
}

func TestRecoverIgnoredRetriesTriggerReaction(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	now := time.Now()
	item := &InboxItem{
		ID: "ignored", SubscriptionID: sub.ID, Status: StatusIgnored,
		CreatedAt: now, UpdatedAt: now,
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-trigger"},
		TriggerReactions: []TriggerReaction{{
			MessageID: "message", OpenMessageID: "open-message", ConversationID: "cid-trigger",
			Emoji: "收到", AddedAt: now, RemoveAttempts: 1, LastError: "previous failure",
		}},
	}
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	if recovered := engine.RecoverStaleRounds(context.Background()); recovered != 0 {
		t.Fatalf("recovered stale rounds = %d, want 0", recovered)
	}
	got := engine.store.ItemSnapshot(item.ID)
	if got.Status != StatusIgnored {
		t.Fatalf("item status = %q, want ignored", got.Status)
	}
	if reaction := got.TriggerReactions[0]; reaction.RemovedAt == nil || reaction.RemoveAttempts != 2 || reaction.LastError != "" {
		t.Fatalf("recovered ignored reaction = %#v", reaction)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil || !strings.Contains(string(data), "chat message remove-emoji") {
		t.Fatalf("ignored recovery cleanup missing: data=%q err=%v", data, err)
	}
}
