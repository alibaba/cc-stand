package bridge

import (
	"bytes"
	platformapi "github.com/alibaba/cc-stand/platform"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func TestTodoFollowupFailureStatusDistinguishesDefiniteAndAmbiguous(t *testing.T) {
	definite := &dingtalkdws.TodoWriteError{Err: errors.New("permission rejected")}
	if status, step := todoFollowupFailureStatus(definite); status != ActionDeliveryPartialFailed || step != ActionSubstepFailed {
		t.Fatalf("definite = %s/%s", status, step)
	}
	ambiguous := &dingtalkdws.TodoWriteError{Ambiguous: true, Err: errors.New("transport timeout")}
	if status, step := todoFollowupFailureStatus(ambiguous); status != ActionDeliveryUnknown || step != ActionSubstepUnknown {
		t.Fatalf("ambiguous = %s/%s", status, step)
	}
}

func TestTodoCreateForMessageSenderUsesSenderUserIDAndDefaultReminder(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "todo-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": todoSuccessDWS(t, callsPath), "discover_profiles": false,
	})
	engine.updateItem(itemID, func(item *InboxItem) {
		item.Message.SenderUserID = "sender-user-1"
		item.Messages[0].SenderUserID = "sender-user-1"
	})
	item := engine.store.ItemSnapshot(itemID)

	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions: []ActionRequest{{
			Ref: "todo", Type: ActionTypeTodoCreate, Title: "提交周报",
			Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeMessageSender, MessageID: item.Message.ID},
			DueAt:    "2026-07-24T17:00:00+08:00",
		}},
	}, ActionPlanAuthorization{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "sent" {
		t.Fatalf("result = %#v", result)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	calls := string(data)
	if !strings.Contains(calls, "todo task create --title 提交周报 --executors sender-user-1") {
		t.Fatalf("sender executor missing from calls:\n%s", calls)
	}
	if !strings.Contains(calls, `todo task reset-reminder --task-id task-123 --reminder-rules [{"baseTime":"dueTime","dueDateOffset":-30}]`) {
		t.Fatalf("default reminder missing from calls:\n%s", calls)
	}
	got := engine.store.ItemSnapshot(itemID)
	if got.ActionAttempts[0].ResourceID != "task-123" || got.ActionAttempts[0].Todo == nil || got.ActionAttempts[0].Todo.Reminder.Status != ActionSubstepSent {
		t.Fatalf("attempt = %#v", got.ActionAttempts[0])
	}
}

func TestInternalActEndpointUsesStrictActionPlanSchema(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user-1", Name: "我"})
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": todoSuccessDWS(t, filepath.Join(t.TempDir(), "calls.log")), "discover_profiles": false,
	})
	server := &Server{engine: engine, config: engine.cfg, clients: map[chan sseMessage]bool{}}
	item := engine.store.ItemSnapshot(itemID)
	payload, err := json.Marshal(ActionPlanSubmission{ItemID: itemID, ActionPlanRequest: ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions:  []ActionRequest{{Ref: "todo", Type: ActionTypeTodoCreate, Title: "提交周报", Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/internal/act", bytes.NewReader(payload))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"draft_created"`) {
		t.Fatalf("act endpoint = %d %s", rec.Code, rec.Body.String())
	}

	invalid := append(bytes.TrimSuffix(payload, []byte("}")), []byte(`,"unknown":true}`)...)
	req = httptest.NewRequest(http.MethodPost, "/api/internal/act", bytes.NewReader(invalid))
	rec = httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "unknown field") {
		t.Fatalf("strict act endpoint = %d %s", rec.Code, rec.Body.String())
	}
}

func TestInternalActEndpointContinuesThenFinishesRound(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath), "discover_profiles": false,
	})
	server := &Server{engine: engine, config: engine.cfg, clients: map[chan sseMessage]bool{}}

	post := func(request ActionPlanRequest) *httptest.ResponseRecorder {
		t.Helper()
		payload, err := json.Marshal(ActionPlanSubmission{ItemID: itemID, ActionPlanRequest: request})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/internal/act", bytes.NewReader(payload))
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, req)
		return rec
	}

	continued := post(ActionPlanRequest{
		Revision: 1, ContinueTurn: true,
		Actions: []ActionRequest{{Ref: "progress", Type: ActionTypeReply, Content: "我先确认"}},
	})
	if continued.Code != http.StatusOK || !strings.Contains(continued.Body.String(), `"status":"sent"`) {
		t.Fatalf("continued act endpoint = %d %s", continued.Code, continued.Body.String())
	}
	item := engine.store.ItemSnapshot(itemID)
	if item.Status != StatusProcessing || item.ActionPlan == nil || !item.ActionPlan.ContinueTurn {
		t.Fatalf("continued act item = %#v", item)
	}

	final := post(ActionPlanRequest{
		Revision: 1,
		Actions:  []ActionRequest{{Ref: "final", Type: ActionTypeReply, Content: "最终结论"}},
	})
	if final.Code != http.StatusOK || !strings.Contains(final.Body.String(), `"status":"sent"`) {
		t.Fatalf("final act endpoint = %d %s", final.Code, final.Body.String())
	}
	item = engine.store.ItemSnapshot(itemID)
	if item.Status != StatusSent || item.ActionPlan == nil || item.ActionPlan.ContinueTurn ||
		len(item.ActionPlanHistory) != 1 || item.ActionPlanHistory[0].Plan == nil || !item.ActionPlanHistory[0].Plan.ContinueTurn {
		t.Fatalf("final act item = %#v", item)
	}
	if got := sentMessageCount(t, callsPath); got != 2 {
		t.Fatalf("act endpoint send count = %d, want 2", got)
	}
}

func TestActionPlanReconcileEndpointRequiresExplicitOutcome(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin":           fakeDWSBinRecordingCalls(t, filepath.Join(t.TempDir(), "dws-calls.log")),
		"discover_profiles": false,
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
		i.ActionAttempts = []ActionAttempt{{PlanID: plan.PlanID, ActionID: plan.Actions[0].ActionID, Type: ActionTypeReply, Status: ActionDeliveryUnknown}}
		i.Status = StatusFailed
	})
	server := &Server{engine: engine, config: engine.cfg, clients: map[chan sseMessage]bool{}}

	req := httptest.NewRequest(http.MethodPost, "/api/inbox/"+itemID+"/action-plan/reconcile", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "executed") {
		t.Fatalf("missing outcome = %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodPost, "/api/inbox/"+itemID+"/action-plan/reconcile", strings.NewReader(`{"executed":true}{"executed":false}`))
	rec = httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "trailing") {
		t.Fatalf("trailing outcome = %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/api/inbox/"+itemID+"/action-plan/reconcile", strings.NewReader(`{"executed":true}`))
	rec = httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("reconcile endpoint = %d %s", rec.Code, rec.Body.String())
	}
	if got := engine.store.ItemSnapshot(itemID); got.Status != StatusSent || got.ActionAttempts[0].Status != ActionDeliverySent {
		t.Fatalf("reconciled item = %#v", got)
	}
}

func TestTodoCreateForSelfUsesProfileIdentity(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "todo-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": todoSuccessDWS(t, callsPath), "discover_profiles": false,
	})
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user-1", Name: "我"})
	item := engine.store.ItemSnapshot(itemID)

	_, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions:  []ActionRequest{{Ref: "todo", Type: ActionTypeTodoCreate, Title: "整理方案", Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf}}},
	}, ActionPlanAuthorization{})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(callsPath)
	if !strings.Contains(string(data), "--executors self-user-1") {
		t.Fatalf("self executor missing from calls:\n%s", data)
	}
}

func TestTodoContactQueryRequiresOneProfileScopedMatch(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "todo-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": todoContactDWS(t, callsPath, 1), "discover_profiles": false,
	})
	engine.updateItem(itemID, func(item *InboxItem) {
		item.Message.Profile = "corp-a"
		item.Messages[0].Profile = "corp-a"
		item.Source.Profile = "corp-a"
	})
	item := engine.store.ItemSnapshot(itemID)
	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions: []ActionRequest{{Ref: "todo", Type: ActionTypeTodoCreate, Title: "回报价",
			Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeContactQuery, Query: "张三"}}},
	}, ActionPlanAuthorization{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "sent" {
		t.Fatalf("result = %#v", result)
	}
	data, _ := os.ReadFile(callsPath)
	if !strings.Contains(string(data), "aisearch search --keyword 张三 --format json --dimension all --profile corp-a") ||
		!strings.Contains(string(data), "--executors contact-user-1") {
		t.Fatalf("profile-scoped contact resolution missing:\n%s", data)
	}

	other, _, otherID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	otherCalls := filepath.Join(t.TempDir(), "todo-ambiguous.log")
	other.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": todoContactDWS(t, otherCalls, 2), "discover_profiles": false,
	})
	otherItem := other.store.ItemSnapshot(otherID)
	result, err = other.SubmitActionPlan(context.Background(), otherID, ActionPlanRequest{
		Revision: otherItem.CurrentRevision(),
		Actions: []ActionRequest{{Ref: "todo", Type: ActionTypeTodoCreate, Title: "回报价",
			Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeContactQuery, Query: "张三"}}},
	}, ActionPlanAuthorization{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "plan_rejected" || !containsActionProblem(result.Errors, "actions[0].assignee", "unresolved") {
		t.Fatalf("ambiguous result = %#v", result)
	}
	data, _ = os.ReadFile(otherCalls)
	if strings.Contains(string(data), "todo task create") {
		t.Fatalf("ambiguous contact created todo:\n%s", data)
	}
}

func TestTodoCommentFailurePersistsTaskIDAndRequiresReconciliation(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	dir := t.TempDir()
	callsPath := filepath.Join(dir, "todo-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": todoCommentFailsOnceDWS(t, callsPath, filepath.Join(dir, "comment-failed")), "discover_profiles": false,
	})
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user-1", Name: "我"})
	item := engine.store.ItemSnapshot(itemID)

	_, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions: []ActionRequest{{
			Ref: "todo", Type: ActionTypeTodoCreate, Title: "整理方案", Background: "为了周五评审",
			Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf},
		}},
	}, ActionPlanAuthorization{})
	if err == nil {
		t.Fatal("expected first comment attempt to fail")
	}
	got := engine.store.ItemSnapshot(itemID)
	if got.ActionAttempts[0].Status != ActionDeliveryUnknown || got.ActionAttempts[0].ResourceID != "task-123" || got.ActionAttempts[0].Todo.BackgroundComment.Status != ActionSubstepUnknown {
		t.Fatalf("attempt after ambiguous comment write = %#v", got.ActionAttempts[0])
	}
	if err := engine.RetryActionPlan(context.Background(), itemID); err == nil || !strings.Contains(err.Error(), "unknown delivery state") {
		t.Fatalf("RetryActionPlan() error = %v, want reconciliation requirement", err)
	}

	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	calls := string(data)
	if strings.Count(calls, "todo task create") != 1 || strings.Count(calls, "todo comment add") != 1 {
		t.Fatalf("ambiguous write was retried:\n%s", calls)
	}
}

func TestTodoReminderFailureRequiresReconciliation(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	dir := t.TempDir()
	callsPath := filepath.Join(dir, "todo-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": todoReminderFailsDWS(t, callsPath), "discover_profiles": false})
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user-1", Name: "我"})
	item := engine.store.ItemSnapshot(itemID)
	_, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{{
		Ref: "todo", Type: ActionTypeTodoCreate, Title: "整理方案", DueAt: "2026-07-24T17:00:00+08:00", Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf},
	}}}, ActionPlanAuthorization{})
	if err == nil {
		t.Fatal("expected reminder write to fail ambiguously")
	}
	got := engine.store.ItemSnapshot(itemID)
	if got.ActionAttempts[0].Status != ActionDeliveryUnknown || got.ActionAttempts[0].Todo.Reminder.Status != ActionSubstepUnknown {
		t.Fatalf("attempt = %#v", got.ActionAttempts[0])
	}
	if err := engine.RetryActionPlan(context.Background(), itemID); err == nil {
		t.Fatal("ambiguous reminder write became retryable")
	}
}

func TestTodoIntentSameMessageDifferentPayloadReturnsConflict(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "todo-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": todoSuccessDWS(t, callsPath), "discover_profiles": false,
	})
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user-1", Name: "我"})
	first := engine.store.ItemSnapshot(itemID)
	baseAction := ActionRequest{Ref: "todo", Type: ActionTypeTodoCreate, Title: "整理方案", Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf}}
	if _, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: first.CurrentRevision(), Actions: []ActionRequest{baseAction}}, ActionPlanAuthorization{}); err != nil {
		t.Fatal(err)
	}

	second := newRoundItem(sub, []platformapi.Message{first.Message}, nil)
	second.ID = "second-item-same-message"
	second.Revision = 1
	if err := engine.store.UpsertItem(second); err != nil {
		t.Fatal(err)
	}
	changed := baseAction
	changed.DueAt = "2026-07-24T17:00:00+08:00"
	result, err := engine.SubmitActionPlan(context.Background(), second.ID, ActionPlanRequest{Revision: second.CurrentRevision(), Actions: []ActionRequest{changed}}, ActionPlanAuthorization{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "plan_rejected" || !containsActionProblem(result.Errors, "actions[0]", "todo_intent_conflict") {
		t.Fatalf("result = %#v", result)
	}
	data, _ := os.ReadFile(callsPath)
	if strings.Count(string(data), "todo task create") != 1 {
		t.Fatalf("conflicting intent created another todo:\n%s", data)
	}
}

func TestTodoIntentDuplicateWithinOnePlanIsRejectedBeforeWrite(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "todo-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": todoSuccessDWS(t, callsPath), "discover_profiles": false})
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user-1", Name: "我"})
	item := engine.store.ItemSnapshot(itemID)
	action := ActionRequest{Ref: "todo-1", Type: ActionTypeTodoCreate, Title: "整理 方案", Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf}}
	duplicate := action
	duplicate.Ref = "todo-2"
	duplicate.Title = "整理   方案"
	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{action, duplicate}}, ActionPlanAuthorization{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "plan_rejected" || !containsActionProblem(result.Errors, "actions[1]", "duplicate_todo_intent") {
		t.Fatalf("result = %#v", result)
	}
	if data, err := os.ReadFile(callsPath); err == nil && strings.Contains(string(data), "todo task create") {
		t.Fatalf("duplicate plan reached DWS:\n%s", data)
	}
}

func TestResolveTodoTargetUsesExactThenNormalizedTitle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dws")
	callsPath := filepath.Join(t.TempDir(), "calls.log")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
echo '{"result":{"items":[{"id":"exact","title":"整理   方案"},{"id":"normalized","title":"整理 方案"}]}}'
`, callsPath)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := dingtalkdws.New(map[string]any{"dws_bin": path, "discover_profiles": false})
	got, err := resolveTodoTarget(context.Background(), adapter, "", &TodoTargetRequest{TitleQuery: "整理   方案"})
	if err != nil || got != "exact" {
		t.Fatalf("exact target = %q, %v", got, err)
	}
	got, err = resolveTodoTarget(context.Background(), adapter, "", &TodoTargetRequest{TitleQuery: "整理\t方案"})
	if err == nil || got != "" || !strings.Contains(err.Error(), "matched 2") {
		t.Fatalf("ambiguous normalized target = %q, %v", got, err)
	}
	data, err := os.ReadFile(callsPath)
	if err != nil || strings.Count(string(data), "--status false") != 2 {
		t.Fatalf("title lookup did not limit both queries to open todos: %q, %v", data, err)
	}
}

func TestTodoIntentExactDuplicateReusesTaskID(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "todo-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": todoSuccessDWS(t, callsPath), "discover_profiles": false,
	})
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user-1", Name: "我"})
	first := engine.store.ItemSnapshot(itemID)
	action := ActionRequest{Ref: "todo", Type: ActionTypeTodoCreate, Title: "整理方案", Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf}}
	if _, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: first.CurrentRevision(), Actions: []ActionRequest{action}}, ActionPlanAuthorization{}); err != nil {
		t.Fatal(err)
	}

	second := newRoundItem(sub, []platformapi.Message{first.Message}, nil)
	second.ID = "second-item-exact-intent"
	second.Revision = 1
	if err := engine.store.UpsertItem(second); err != nil {
		t.Fatal(err)
	}
	duplicate := action
	duplicate.Ref = "same-todo-new-ref"
	duplicate.Priority = 20
	if _, err := engine.SubmitActionPlan(context.Background(), second.ID, ActionPlanRequest{Revision: second.CurrentRevision(), Actions: []ActionRequest{duplicate}}, ActionPlanAuthorization{}); err != nil {
		t.Fatal(err)
	}
	got := engine.store.ItemSnapshot(second.ID)
	if got.ActionAttempts[0].ResourceID != "task-123" || got.ActionAttempts[0].Status != ActionDeliverySent {
		t.Fatalf("reused attempt = %#v", got.ActionAttempts[0])
	}
	data, _ := os.ReadFile(callsPath)
	if strings.Count(string(data), "todo task create") != 1 {
		t.Fatalf("exact duplicate recreated todo:\n%s", data)
	}
}

func TestRecoverTodoCreateSendingMarksUnknownWithoutRetry(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "todo-recovery.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": todoSuccessDWS(t, callsPath), "discover_profiles": false,
	})
	item := engine.store.ItemSnapshot(itemID)
	plan, err := NormalizeActionPlan(itemID, item, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions:  []ActionRequest{{Ref: "todo", Type: ActionTypeTodoCreate, Title: "整理方案", Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	engine.updateItem(itemID, func(item *InboxItem) {
		item.Status = StatusProcessing
		item.ActionPlan = plan
		item.ActionAttempts = []ActionAttempt{{
			PlanID: plan.PlanID, ActionID: plan.Actions[0].ActionID, Type: ActionTypeTodoCreate,
			Status: ActionDeliverySending,
			Todo: &TodoActionProgress{
				Create:            TodoActionSubstep{Status: ActionSubstepSending},
				BackgroundComment: TodoActionSubstep{Status: ActionSubstepPending},
				Reminder:          TodoActionSubstep{Status: ActionSubstepPending},
			},
		}}
	})

	if got := engine.RecoverStaleRounds(context.Background()); got != 1 {
		t.Fatalf("RecoverStaleRounds() = %d, want 1", got)
	}
	recovered := engine.store.ItemSnapshot(itemID)
	if recovered.Status != StatusFailed || recovered.ActionAttempts[0].Status != ActionDeliveryUnknown || recovered.ActionAttempts[0].Todo.Create.Status != ActionSubstepUnknown {
		t.Fatalf("recovered item = %#v", recovered)
	}
	if err := engine.RetryActionPlan(context.Background(), itemID); err == nil || !strings.Contains(err.Error(), "unknown delivery state") {
		t.Fatalf("RetryActionPlan() error = %v", err)
	}
	if _, err := os.Stat(callsPath); !os.IsNotExist(err) {
		t.Fatalf("recovery retried DWS write, stat error = %v", err)
	}
}

func TestConcurrentDuplicateTodoIntentCreatesExactlyOnce(t *testing.T) {
	engine, sub, firstID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "todo-concurrent.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": todoSuccessDWS(t, callsPath), "discover_profiles": false,
	})
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user-1", Name: "我"})
	first := engine.store.ItemSnapshot(firstID)
	second := newRoundItem(sub, []platformapi.Message{first.Message}, nil)
	second.ID = "concurrent-duplicate-item"
	second.Revision = 1
	if err := engine.store.UpsertItem(second); err != nil {
		t.Fatal(err)
	}
	action := ActionRequest{Ref: "todo", Type: ActionTypeTodoCreate, Title: "整理方案", Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf}}

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, target := range []*InboxItem{first, second} {
		wg.Add(1)
		go func(target *InboxItem) {
			defer wg.Done()
			_, err := engine.SubmitActionPlan(context.Background(), target.ID, ActionPlanRequest{Revision: target.CurrentRevision(), Actions: []ActionRequest{action}}, ActionPlanAuthorization{})
			errs <- err
		}(target)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	data, _ := os.ReadFile(callsPath)
	if strings.Count(string(data), "todo task create") != 1 {
		t.Fatalf("concurrent duplicate create count != 1:\n%s", data)
	}
}

func TestTodoUpdateAndDoneResolveVisibleTaskBeforeWriting(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "todo-update.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": todoExistingTaskDWS(t, callsPath), "discover_profiles": false,
	})
	item := engine.store.ItemSnapshot(itemID)
	done := true
	title := "新标题"
	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions: []ActionRequest{
			{Ref: "update", Type: ActionTypeTodoUpdate, Target: &TodoTargetRequest{TaskID: "task-visible"}, Patch: &TodoPatchRequest{Title: &title, ClearReminder: true}},
			{Ref: "done", Type: ActionTypeTodoDone, DependsOn: []string{"update"}, Target: &TodoTargetRequest{TaskID: "task-visible"}, Done: &done},
		},
	}, ActionPlanAuthorization{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "sent" {
		t.Fatalf("result = %#v", result)
	}
	data, _ := os.ReadFile(callsPath)
	calls := string(data)
	// update、done 各解析一次可见任务，done 写完再读回核验一次。
	if strings.Count(calls, "todo task get --task-id task-visible") != 3 ||
		!strings.Contains(calls, "todo task update --task-id task-visible --title 新标题") ||
		!strings.Contains(calls, "todo task reset-reminder --task-id task-visible") ||
		!strings.Contains(calls, "todo task done --task-id task-visible --status true") {
		t.Fatalf("update/done calls missing:\n%s", calls)
	}
}

func TestCurrentTodoPlanReplaySkipsExternalPreflight(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "todo-replay.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": todoExistingTaskDWS(t, callsPath), "discover_profiles": false,
	})
	item := engine.store.ItemSnapshot(itemID)
	done := true
	request := ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{{
		Ref: "done", Type: ActionTypeTodoDone, Target: &TodoTargetRequest{TaskID: "task-visible"}, Done: &done,
	}}}
	first, err := engine.SubmitActionPlan(context.Background(), itemID, request, ActionPlanAuthorization{})
	if err != nil || first.Status != "sent" {
		t.Fatalf("first submit = %#v, %v", first, err)
	}
	before, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": filepath.Join(t.TempDir(), "missing-dws"), "discover_profiles": false,
	})

	replay, err := engine.SubmitActionPlan(context.Background(), itemID, request, ActionPlanAuthorization{})
	if err != nil || replay.Status != "already_sent" {
		t.Fatalf("replay = %#v, %v", replay, err)
	}
	after, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("replay performed external DWS work:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestActionPlanPreflightsEveryTodoTargetBeforeFirstWrite(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "todo-preflight.log")
	bin := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"todo task get"*) echo 'not visible' >&2; exit 1 ;;
  *) echo '{"success":true,"result":{}}' ;;
esac
`, callsPath)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": bin, "discover_profiles": false})
	item := engine.store.ItemSnapshot(itemID)
	done := true
	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions: []ActionRequest{
			{Ref: "done", Type: ActionTypeTodoDone, Target: &TodoTargetRequest{TaskID: "missing"}, Done: &done},
			{Ref: "reply", Type: ActionTypeReply, DependsOn: []string{"done"}, AnchorMessageID: item.Message.ID, Content: "随后写出的回复"},
		},
	}, ActionPlanAuthorization{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "plan_rejected" || !containsActionProblem(result.Errors, "actions[0].target", "unresolved") {
		t.Fatalf("result = %#v", result)
	}
	data, _ := os.ReadFile(callsPath)
	if strings.Contains(string(data), "chat message send") {
		t.Fatalf("reply was written before todo preflight completed:\n%s", data)
	}
}

func TestActionPlanPreflightsDirectReplyRouteBeforeTodoWrite(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "todo-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": todoSuccessDWS(t, callsPath), "discover_profiles": false})
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user-1", Name: "我"})
	engine.cfg.Subscriptions[0].Source.TargetOpenID = ""
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Source.TargetOpenID = ""
		i.Message.SenderOpenID = ""
		for index := range i.Messages {
			i.Messages[index].SenderOpenID = ""
		}
	})
	item := engine.store.ItemSnapshot(itemID)
	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{
		{Ref: "todo", Type: ActionTypeTodoCreate, Title: "整理方案", Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf}},
		{Ref: "reply", Type: ActionTypeReply, AnchorMessageID: item.Message.ID, DependsOn: []string{"todo"}, Content: "已设置"},
	}}, ActionPlanAuthorization{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "plan_rejected" || !containsActionProblem(result.Errors, "actions[1].anchor_message_id", "direct_reply_target_unavailable") {
		t.Fatalf("result = %#v", result)
	}
	if data, err := os.ReadFile(callsPath); err == nil && strings.Contains(string(data), "todo task create") {
		t.Fatalf("invalid reply route allowed earlier write:\n%s", data)
	}
}

func TestReconcileUnknownTodoCreateNeverRecreatesWithoutResourceID(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "todo-reconcile.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": todoSuccessDWS(t, callsPath), "discover_profiles": false})
	item := engine.store.ItemSnapshot(itemID)
	plan, err := NormalizeActionPlan(itemID, item, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{{
		Ref: "todo", Type: ActionTypeTodoCreate, Title: "只创建一次", Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf}, Background: "背景", DueAt: "2026-07-24T17:00:00+08:00",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.ActionPlan = plan
		i.ActionAttempts = []ActionAttempt{{
			PlanID: plan.PlanID, ActionID: plan.Actions[0].ActionID, Type: ActionTypeTodoCreate, Status: ActionDeliveryUnknown,
			Todo: &TodoActionProgress{Create: TodoActionSubstep{Status: ActionSubstepUnknown}, BackgroundComment: TodoActionSubstep{Status: ActionSubstepPending}, Reminder: TodoActionSubstep{Status: ActionSubstepPending}},
		}}
		i.Status = StatusFailed
	})
	if err := engine.ReconcileActionPlan(context.Background(), itemID, true); err == nil || !strings.Contains(err.Error(), "has no task id") {
		t.Fatalf("ReconcileActionPlan() error = %v", err)
	}
	data, _ := os.ReadFile(callsPath)
	if strings.Contains(string(data), "todo task create") {
		t.Fatalf("confirmed creation was replayed:\n%s", data)
	}
	got := engine.store.ItemSnapshot(itemID)
	if got.ActionAttempts[0].Status != ActionDeliveryUnknown || got.ActionAttempts[0].Todo.BackgroundComment.Status != ActionSubstepPending {
		t.Fatalf("attempt = %#v", got.ActionAttempts[0])
	}
}

func containsActionProblem(problems []ActionPlanProblem, path, reason string) bool {
	for _, problem := range problems {
		if problem.Path == path && problem.Reason == reason {
			return true
		}
	}
	return false
}

func todoSuccessDWS(t *testing.T, callsPath string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"todo task create"*) echo '{"success":true,"result":{"todoTaskId":"task-123","title":"ok"}}' ;;
  *) echo '{"success":true,"result":{}}' ;;
esac
`, callsPath)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func todoReplayExistingTaskDWS(t *testing.T, callsPath, taskID, title string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dws")
	listPayload, err := json.Marshal(map[string]any{
		"success": true,
		"result":  []map[string]any{{"taskId": taskID, "title": title, "done": false}},
	})
	if err != nil {
		t.Fatal(err)
	}
	detailPayload, err := json.Marshal(map[string]any{
		"success": true,
		"result":  map[string]any{"taskId": taskID, "title": title, "done": false},
	})
	if err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"todo task list"*) printf '%%s\n' %q ;;
  *"todo task get"*) printf '%%s\n' %q ;;
  *"todo task create"*) echo '{"success":true,"result":{"todoTaskId":"task-123","title":"ok"}}' ;;
  *) echo '{"success":true,"result":{}}' ;;
esac
`, callsPath, string(listPayload), string(detailPayload))
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func todoCommentFailsOnceDWS(t *testing.T, callsPath, markerPath string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"todo task create"*) echo '{"success":true,"result":{"todoTaskId":"task-123","title":"ok"}}' ;;
  *"todo comment add"*)
    if [ ! -f %q ]; then
      touch %q
      echo 'transport timeout' >&2
      exit 1
    fi
    echo '{"success":true,"result":{}}'
    ;;
  *) echo '{"success":true,"result":{}}' ;;
esac
`, callsPath, markerPath, markerPath)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func todoReminderFailsDWS(t *testing.T, callsPath string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"todo task create"*) echo '{"success":true,"result":{"todoTaskId":"task-123","title":"ok"}}' ;;
  *"todo task reset-reminder"*) echo 'transport timeout' >&2; exit 1 ;;
  *) echo '{"success":true,"result":{}}' ;;
esac
`, callsPath)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func todoContactDWS(t *testing.T, callsPath string, matches int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dws")
	contacts := `[{"title":"张三","userId":"contact-user-1","meta":{"name":"张三"}}]`
	if matches > 1 {
		contacts = `[{"title":"张三","userId":"contact-user-1","meta":{"name":"张三"}},{"title":"张三","userId":"contact-user-2","meta":{"name":"张三"}}]`
	}
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"aisearch search"*) echo '{"success":true,"result":%s}' ;;
  *"todo task create"*) echo '{"success":true,"result":{"todoTaskId":"task-123","title":"ok"}}' ;;
  *) echo '{"success":true,"result":{}}' ;;
esac
`, callsPath, contacts)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func todoExistingTaskDWS(t *testing.T, callsPath string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "dws")
	statePath := filepath.Join(dir, "done-state")
	// SetTodoDone 会读回核验完成状态：假 DWS 要真的记下 done 的变化，get 按状态回答。
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"todo task done"*)
    case "$*" in
      *"--status true"*) printf true > %q ;;
      *) printf false > %q ;;
    esac
    echo '{"success":true,"result":{}}' ;;
  *"todo task get"*)
    done=false
    [ -f %q ] && done=$(cat %q)
    echo "{\"success\":true,\"result\":{\"taskId\":\"task-visible\",\"title\":\"旧标题\",\"done\":$done}}" ;;
  *) echo '{"success":true,"result":{}}' ;;
esac
`, callsPath, statePath, statePath, statePath, statePath)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}
