package bridge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/eventinbox"
)

func TestStandContinuationDeliveryFailureDoesNotAddParticipantOrRepeat(t *testing.T) {
	e, a, b, _ := continuationFixture(t)
	ctx := context.Background()
	value, err := e.MissionRecordCommand(ctx, "start", MissionRecordRequest{ProxySubscriptionID: a.Source.Ref, Goal: stringPointer("等待评审")}, "", true)
	if err != nil {
		t.Fatal(err)
	}
	mission := value.(MissionRecordView).MissionRecord
	if _, err := e.store.db.db.Exec(`CREATE TRIGGER stop_delivery BEFORE INSERT ON inbox
WHEN json_extract(NEW.data,'$.continuation') IS NOT NULL BEGIN SELECT RAISE(ABORT,'injected database outage'); END`); err != nil {
		t.Fatal(err)
	}
	request := ContinuationRequest{FromCC: a.ID, StandID: b.StandID, RequestID: "check", MissionID: mission.ID, Content: "核实"}
	receipt := continuationDo(t, e, "send", request)
	r, err := e.store.MissionRecord(ctx, mission.ID)
	if err != nil || len(r.Participants) != 1 || len(e.store.ListInbox()) != 0 || receipt.Status != eventinbox.StatusPending {
		t.Fatal("delivery failure committed partial work")
	}
	if _, err := e.store.db.db.Exec("DROP TRIGGER stop_delivery"); err != nil {
		t.Fatal(err)
	}
	e.retryPendingContinuations(ctx, time.Now().Add(10*time.Second))
	e.retryPendingContinuations(ctx, time.Now().Add(20*time.Second))
	r, err = e.store.MissionRecord(ctx, mission.ID)
	if err != nil || len(r.Participants) != 2 || len(e.store.ListInbox()) != 1 {
		t.Fatal("partial or duplicate delivery")
	}
	if _, _, err := e.store.EventInbox().Prune(time.Now().Add(time.Hour), time.Time{}); err != nil {
		t.Fatal(err)
	}
	again := continuationDo(t, e, "send", request)
	if !again.Duplicate || again.ID != receipt.ID || len(e.store.ListInbox()) != 1 {
		t.Fatal("event expiry erased inbox deduplication")
	}
}

func TestStandContinuationOnlyOriginCanCommitAndClaim(t *testing.T) {
	e, a, b, _ := continuationFixture(t)
	ctx := context.Background()
	received := continuationDo(t, e, "send", ContinuationRequest{FromCC: a.ID, CCID: b.ID, Content: "构建状态"})
	worker := internalItem(t, e, received.ID)
	plan := ActionPlanRequest{Revision: 1, Actions: []ActionRequest{{Ref: "reply", Type: ActionTypeReply, Content: "构建已完成"}}}
	if _, err := e.SubmitActionPlan(ctx, worker.ID, plan, ActionPlanAuthorization{}); !errors.Is(err, errContinuationInternal) {
		t.Fatalf("recipient created action plan: %v", err)
	}
	if _, err := e.InternalReply(ctx, worker.ID, "reply", false, nil); !errors.Is(err, errContinuationInternal) {
		t.Fatalf("recipient submitted reply: %v", err)
	}
	key, cap := installContinuationTurn(t, e, worker)
	server := &Server{engine: e}
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/todos/actions/todo_create", strings.NewReader(`{"cc_id":"unrelated"}`))
	req.Header.Set(ProxySubscriptionHeader, key)
	req.Header.Set(ProxyTurnCapabilityHeader, cap)
	_, err := server.handlePluginActionExecute(req, "todos", "todo_create")
	var denied httpError
	if !errors.As(err, &denied) || denied.status != http.StatusForbidden {
		t.Fatalf("recipient plugin action not denied: %v", err)
	}
	if i := e.store.ItemSnapshot(worker.ID); i.ActionPlan != nil || len(i.ActionAttempts) != 0 {
		t.Fatal("recipient produced an outbound attempt")
	}
	answer, err := e.SubmitContinuation(ctx, "reply", ContinuationRequest{ProxySubscriptionID: key, InReplyTo: received.ID, Content: "已完成"}, cap, false)
	if err != nil {
		t.Fatal(err)
	}
	origin := internalItem(t, e, answer.ID)
	result, err := e.SubmitActionPlan(ctx, origin.ID, plan, ActionPlanAuthorization{})
	if err != nil || result.Status != "draft_created" {
		t.Fatalf("origin approval policy not applied: %s %v", result.Status, err)
	}
	draft := e.store.ItemSnapshot(origin.ID)
	a.Folder = "new"
	mustPutCCRule(t, e.store, a)
	if err := e.approveActionPlan(ctx, draft.ID, draft.ActionPlan.PlanID); !errors.Is(err, errContinuationChanged) {
		t.Fatalf("stale approval not rejected: %v", err)
	}
	if i := e.store.ItemSnapshot(draft.ID); i.ActionPlanApproved || i.ActionAttempts[0].Status != ActionDeliveryPending {
		t.Fatal("rebind persisted approval or claimed the action")
	}
}

func TestStandContinuationWakeSurvivesServerRestart(t *testing.T) {
	f := newStandChatFixture(t, true)
	ctx := context.Background()
	f.engine.skipProactiveProcessingForTest = true
	r := ContinuationRequest{FromStand: f.stand.ID, Content: "重新核对", RequestID: "review", After: "48h"}
	wait := continuationDo(t, f.engine, "wake", r)
	f.restart(t, true)
	f.engine.skipProactiveProcessingForTest = true
	due := time.UnixMilli(wait.NotBeforeMS)
	f.engine.deliverContinuationWakes(ctx, due.Add(-time.Second))
	if len(f.store.ListInbox()) != 0 {
		t.Fatal("future event ran on restart")
	}
	// Simulate a crash after claiming a delayed event and before opening the round.
	ids, err := f.store.EventInbox().ReleaseDue(due, eventReplayWindow, 1)
	if err != nil || len(ids) != 1 {
		t.Fatalf("unexpected due events: %v (%v)", ids, err)
	}
	f.restart(t, true)
	f.engine.skipProactiveProcessingForTest = true
	f.engine.RecoverEvents(ctx)
	f.engine.RecoverEvents(ctx)
	round := internalItem(t, f.engine, wait.ID)
	if len(f.store.ListInbox()) != 1 || round.StandID != f.stand.ID || round.ChatSession == "" {
		t.Fatal("pending wake lost or duplicated on restart")
	}
}

func TestStandContinuationDaemonDeliversOnceWithoutMessagePolling(t *testing.T) {
	e, a, _, _ := continuationFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	stop := e.startContinuationDelivery(ctx)
	defer stop()
	defer cancel()
	r := continuationDo(t, e, "wake", ContinuationRequest{FromCC: a.ID, After: "1s", Content: "核实状态"})
	waitFor(t, roundTestTimeout, func() bool {
		row, ok, err := e.store.EventInbox().ByKey(eventSourceStand, r.ID)
		return err == nil && ok && row.Status == eventinbox.StatusDone
	}, "one-shot continuation delivery without PollOnce")
	cancel()
	stop()
	woken := internalItem(t, e, r.ID)
	if woken.CreatedAt.UnixMilli() < r.NotBeforeMS || woken.CCID != a.ID || len(e.store.ListInbox()) != 1 {
		t.Fatal("wake was early, duplicated, or outside the original lane")
	}
}

func TestStandContinuationCycleBound(t *testing.T) {
	e, a, b, _ := continuationFixture(t)
	ctx := context.Background()
	first := continuationDo(t, e, "send", ContinuationRequest{FromCC: a.ID, CCID: b.ID, Content: "start"})
	last := first
	for n := 2; n <= maxContinuationHops+1; n++ {
		item := internalItem(t, e, last.ID)
		key, cap := installContinuationTurn(t, e, item)
		next, err := e.SubmitContinuation(ctx, "send", ContinuationRequest{ProxySubscriptionID: key, CCID: item.Continuation.From.CCID, Content: fmt.Sprintf("hop %d", n)}, cap, false)
		if err != nil {
			t.Fatal(err)
		}
		if got := internalItem(t, e, next.ID); got.Continuation.Hops != n || got.Continuation.RootID != first.ID || got.Continuation.ParentID != last.ID {
			t.Fatal("continuation lost root, parent or depth")
		}
		last = next
	}
	held := internalItem(t, e, last.ID)
	if !last.Blocked || held.Status != StatusDraft || held.Error == "" || held.ActionPlan != nil {
		t.Fatal("loop was not stopped for owner review")
	}
	e.RecoverStaleRounds(ctx)
	if e.store.ItemSnapshot(held.ID).Status != StatusDraft {
		t.Fatal("recovery restarted the loop")
	}
}
