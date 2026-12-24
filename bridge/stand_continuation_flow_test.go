package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/eventinbox"
	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
)

// Mirror an active Proxy in exactly the lane chosen by the dispatch handler.
func installContinuationTurn(t *testing.T, e *Engine, item *InboxItem) (string, string) {
	t.Helper()
	sub, ok := e.subscriptionForItem(item)
	if !ok {
		t.Fatal("missing continuation subscription")
	}
	key := processingKey(sub)
	w := e.workerFor(sub)
	w.mu.Lock()
	previousItem, previousRev := w.activeProxy, w.activeRevision
	w.activeProxy, w.activeRevision = item.ID, item.CurrentRevision()
	w.mu.Unlock()
	rt := &agentRuntime{subID: sub.ID, role: "proxy"}
	_, cancel := rt.beginTurn(context.Background(), item.ID)
	rt.turnMu.Lock()
	rt.turnGlobalAuthority = sub.IsGlobalAgent()
	capability := rt.turnCapability
	rt.turnMu.Unlock()
	runtimeKey := e.proxyRuntimeKey(sub.ID, item.ID)
	e.mu.Lock()
	previous := e.runtimes[runtimeKey]
	e.runtimes[runtimeKey] = rt
	e.mu.Unlock()
	t.Cleanup(func() {
		rt.endTurn(cancel)
		w.mu.Lock()
		w.activeProxy, w.activeRevision = previousItem, previousRev
		w.mu.Unlock()
		e.mu.Lock()
		if previous == nil {
			delete(e.runtimes, runtimeKey)
		} else {
			e.runtimes[runtimeKey] = previous
		}
		e.mu.Unlock()
	})
	return key, capability
}

func TestStandContinuationMissionReturnAfterWake(t *testing.T) {
	ctx := context.Background()
	e, a, b, other := continuationFixture(t)
	sub, _ := e.subscription("launch")
	start := newRoundItem(sub, nil, nil)
	start.CCID, start.StandID = a.ID, a.StandID
	if err := e.store.UpsertItem(start); err != nil {
		t.Fatal(err)
	}
	source, capA := installContinuationTurn(t, e, start)
	record := startRecord(t, e, source, capA)
	request := ContinuationRequest{ProxySubscriptionID: source, CCID: other.ID, MissionID: record.ID, Content: "核实构建 42", RequestID: "check"}
	if _, err := e.SubmitContinuation(ctx, "send", request, capA, false); !errors.Is(err, errContinuationDenied) {
		t.Fatalf("cross-scope request bypassed switch: %v", err)
	}
	request.CCID, request.StandID = "", b.StandID
	if _, err := e.SubmitContinuation(ctx, "send", request, "stale", false); err == nil {
		t.Fatal("unverified actor")
	}
	sent, err := e.SubmitContinuation(ctx, "send", request, capA, false)
	if err != nil {
		t.Fatal(err)
	}
	child := internalItem(t, e, sent.ID)
	e.reloadCCs()
	binding, capB := installContinuationTurn(t, e, child)
	if !strings.HasPrefix(binding, "standchat_") {
		t.Fatalf("wrong binding %q", binding)
	}
	detail := recordCommand(t, e, binding, capB, "show", MissionRecordRequest{ID: record.ID}).(MissionRecordDetail)
	if len(detail.Messages) != 1 || !containsMissionString(detail.Record.Participants, binding) {
		t.Fatal("receiving Stand did not join the original mission")
	}
	if _, err := e.SendSubscriptionMessage(ctx, SubscriptionMessageRequest{ProxySubscriptionID: binding, To: source, Content: "try legacy send", MissionID: record.ID}, capB, false); !errors.Is(err, errContinuationInternal) {
		t.Fatalf("old message bypass: %v", err)
	}
	wake, err := e.SubmitContinuation(ctx, "wake", ContinuationRequest{ProxySubscriptionID: binding, After: "10m", Content: "查询状态", RequestID: "check-again"}, capB, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.CancelContinuationWake(ContinuationRequest{ProxySubscriptionID: source, ID: wake.ID}, capA, false); !errors.Is(err, errContinuationDenied) {
		t.Fatalf("foreign wait cancellation: %v", err)
	}
	e.deliverContinuationWakes(ctx, time.Now().Add(11*time.Minute))
	back := internalItem(t, e, wake.ID)
	// No model session is supplied. All linkage must be on the new input.
	bSub, _ := e.subscriptionForItem(back)
	prompt := buildIncomingUserMessageWithMission(bSub, back, e.missionTurnContextForSubscription(bSub, back))
	if !strings.Contains(prompt, `"stand_continuation"`) || !strings.Contains(prompt, "continuation reply --in-reply-to") {
		t.Fatal("the wake must expose the continuation and its internal reply command")
	}
	in, err := parseProxyTurnInput(prompt)
	if err != nil || in.Continuation == nil || in.Continuation.ReturningTo != sent.ID || in.Continuation.OriginalRequest != request.Content ||
		len(in.MissionContext.Records) == 0 || in.MissionContext.Records[0].ID != record.ID ||
		strings.Contains(prompt, start.ID) || strings.Contains(prompt, capA) || strings.Contains(prompt, child.Continuation.To.Binding) {
		t.Fatal("cold start missing original request, leaking internal identity, or missing mission")
	}
	if line := ccRoundLogLine(bSub, back, time.Now()); !strings.Contains(line, "定时唤醒") || strings.Contains(line, "本人") || strings.Contains(line, request.Content) {
		t.Fatal("an internal wake was filed as an owner instruction")
	}
	w := e.workerFor(bSub)
	result := w.newExecutionResultRound(bSub, ResultRoundInput{Event: ExecResultEvent{ItemID: back.ID, ExecID: "exec"}})
	progress := w.newExecutionProgressRound(bSub, ExecutionProgressEvent{ItemID: back.ID, ExecID: "exec"}, back)
	for _, round := range []*InboxItem{child, back, progress, result} {
		if !round.continuationInternalOnly() || !errors.Is(e.ccActionAllowed(round, ActionTypeReply), errContinuationInternal) || !errors.Is(e.ccActionAllowed(round, ActionTypeTodoCreate), errContinuationInternal) {
			t.Fatal("an internal continuation or derived round acquired outbound authority")
		}
	}
	key, capWake := installContinuationTurn(t, e, back)
	reply := ContinuationRequest{ProxySubscriptionID: key, InReplyTo: sent.ID, Content: "构建 42 已通过"}
	rc, err := e.SubmitContinuation(ctx, "reply", reply, capWake, false)
	if err != nil {
		t.Fatal(err)
	}
	got := internalItem(t, e, rc.ID)
	if got.CCID != a.ID || got.StandID != a.StandID || got.Continuation.ReturnID != "" || got.Continuation.MissionID != record.ID ||
		got.Continuation.OriginalRequest != request.Content || got.SendPolicy != a.EffectiveSendPolicy() {
		t.Fatal("returned outside the origin CC")
	}
	dup, err := e.SubmitContinuation(ctx, "reply", reply, capWake, false)
	if err != nil || !dup.Duplicate || rc.ID != dup.ID {
		t.Fatal("result replay did not resolve to the first receipt")
	}
	reply.Content = "第二个结果"
	if _, err := e.SubmitContinuation(ctx, "reply", reply, capWake, false); !errors.Is(err, eventinbox.ErrConflict) {
		t.Fatalf("second result accepted: %v", err)
	}
	shared := recordCommand(t, e, source, capA, "show", MissionRecordRequest{ID: record.ID}).(MissionRecordDetail)
	if len(shared.Messages) != 3 || len(shared.Record.Participants) != 2 {
		t.Fatalf("unexpected mission history: messages=%d members=%d", len(shared.Messages), len(shared.Record.Participants))
	}
}

func TestStandContinuationCrossScopeAndStaleTurn(t *testing.T) {
	e, a, _, c := continuationFixture(t)
	ctx := context.Background()
	r := ContinuationRequest{FromCC: a.ID, CCID: c.ID, Content: "核实接口"}
	if _, err := e.SubmitContinuation(ctx, "send", r, "", true); !errors.Is(err, errContinuationDenied) {
		t.Fatal("cross-scope request not gated")
	}
	setCoordination := func(enabled bool) {
		t.Helper()
		if _, _, err := e.UpdateConfig(func(cfg *dingconfig.Config) error {
			cfg.Runtime.AllowCrossSubscriptionCoordination = enabled
			return nil
		}, nil); err != nil {
			t.Fatal(err)
		}
	}
	setCoordination(true)
	out := continuationDo(t, e, "send", r)
	setCoordination(false)
	received := internalItem(t, e, out.ID)
	if e.subscriptionMessagePolicy(received) == nil {
		t.Fatal("revoked request still executable")
	}
	returned := continuationDo(t, e, "reply", ContinuationRequest{FromCC: c.ID, InReplyTo: out.ID, Content: "已核实"})
	if err := e.subscriptionMessagePolicy(internalItem(t, e, returned.ID)); err != nil {
		t.Fatalf("existing return requires active permission: %v", err)
	}
	key, cap := installContinuationTurn(t, e, received)
	if _, err := e.store.MutateItem(received.ID, func(i *InboxItem) { i.Revision++ }); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SubmitContinuation(ctx, "wake", ContinuationRequest{ProxySubscriptionID: key, After: "1m", Content: "later"}, cap, false); err == nil {
		t.Fatal("stale turn registered a wake")
	}
}

func TestStandContinuationReturnAndWakeDoNotFollowRebinding(t *testing.T) {
	e, a, b, _ := continuationFixture(t)
	delegated := continuationDo(t, e, "send", ContinuationRequest{FromCC: a.ID, CCID: b.ID, Content: "核对接口"})
	wake := continuationDo(t, e, "wake", ContinuationRequest{FromCC: a.ID, Content: "检查结果", At: time.Now().Add(time.Minute).Format(time.RFC3339)})
	a.StandID = b.StandID
	mustPutCCRule(t, e.store, a)
	e.reloadCCs()
	if _, err := e.SubmitContinuation(context.Background(), "reply", ContinuationRequest{FromCC: b.ID, InReplyTo: delegated.ID, Content: "返回"}, "", true); !errors.Is(err, errContinuationChanged) {
		t.Fatalf("returned to new stand: %v", err)
	}
	e.deliverContinuationWakes(context.Background(), time.Now().Add(2*time.Minute))
	ev, ok, err := e.store.EventInbox().ByKey(eventSourceStand, wake.ID)
	if err != nil || !ok || ev.Status != eventinbox.StatusFailed || len(e.store.ListInbox()) != 1 {
		t.Fatal("old wake moved to a new stand")
	}
}

func TestStandContinuationConcurrentDedupAndRecovery(t *testing.T) {
	e, a, b, _ := continuationFixture(t)
	var wg sync.WaitGroup
	ctx := context.Background()
	r := ContinuationRequest{FromCC: a.ID, CCID: b.ID, RequestID: "one", Content: "one"}
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.SubmitContinuation(ctx, "send", r, "", true); err != nil {
				t.Errorf("concurrent submit: %v", err)
			}
		}()
	}
	wg.Wait()
	if len(e.store.ListInbox()) != 1 {
		t.Fatal("duplicate round")
	}
	r.RequestID = "interrupted-after-accept"
	now := time.Now().UTC()
	ev, p, err := e.buildContinuation("send", r, missionActor{}, true, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := e.store.acceptContinuation(ctx, ev, p, missionActor{}, now); err != nil || !ok {
		t.Fatalf("failed to accept: %v", err)
	}
	if e.RecoverEvents(ctx) != 1 || e.RecoverEvents(ctx) != 0 || len(e.store.ListInbox()) != 2 {
		t.Fatal("accepted event lost or delivered repeatedly")
	}
}

func TestStandContinuationTwoWaitsShareOnlyTheRightRequest(t *testing.T) {
	e, a, b, _ := continuationFixture(t)
	ctx := context.Background()
	deferWake := func(task string) (ContinuationReceipt, ContinuationReceipt, string, string) {
		t.Helper()
		request := continuationDo(t, e, "send", ContinuationRequest{FromCC: a.ID, CCID: b.ID, Content: task})
		key, cap := installContinuationTurn(t, e, internalItem(t, e, request.ID))
		wake, err := e.SubmitContinuation(ctx, "wake", ContinuationRequest{ProxySubscriptionID: key, RequestID: "later", After: "5m", Content: "重新查询"}, cap, false)
		if err != nil {
			t.Fatal(err)
		}
		return request, wake, key, cap
	}
	first, one, _, _ := deferWake("支付评审")
	second, two, key, cap := deferWake("库存评审")
	if first.ID == second.ID || one.ID == two.ID {
		t.Fatal("two distinct rounds shared their idempotency key")
	}
	if err := e.CancelContinuationWake(ContinuationRequest{ID: one.ID, ProxySubscriptionID: key}, cap, false); !errors.Is(err, errContinuationDenied) {
		t.Fatalf("sibling task cancelled a wait: %v", err)
	}
	if _, err := e.SubmitContinuation(ctx, "reply", ContinuationRequest{ProxySubscriptionID: key, InReplyTo: first.ID, Content: "incorrect"}, cap, false); !errors.Is(err, errContinuationDenied) {
		t.Fatalf("sibling returned against another task: %v", err)
	}
	if _, err := e.SubmitContinuation(ctx, "reply", ContinuationRequest{ProxySubscriptionID: key, InReplyTo: second.ID, Content: "库存评审完成"}, cap, false); err != nil {
		t.Fatal(err)
	}
	e.deliverContinuationWakes(ctx, time.Now().Add(6*time.Minute))
	if e.store.ItemSnapshot(continuationRoundID(two.ID)) != nil {
		t.Fatal("completed delegation was woken again")
	}
	wake := internalItem(t, e, one.ID)
	if wake.Continuation.ReturnID != first.ID || wake.Continuation.OriginalRequest != "支付评审" {
		t.Fatal("wake lost the only still active request")
	}
}

func TestStandContinuationNestedResultKeepsOuterAuthority(t *testing.T) {
	e, a, b, _ := continuationFixture(t)
	ctx := context.Background()
	ab := continuationDo(t, e, "send", ContinuationRequest{FromCC: a.ID, CCID: b.ID, Content: "请核实 A"})
	keyB, capB := installContinuationTurn(t, e, internalItem(t, e, ab.ID))
	bc, err := e.SubmitContinuation(ctx, "send", ContinuationRequest{ProxySubscriptionID: keyB, StandID: b.StandID, Content: "请核实 B"}, capB, false)
	if err != nil {
		t.Fatal(err)
	}
	e.reloadCCs()
	keyC, capC := installContinuationTurn(t, e, internalItem(t, e, bc.ID))
	cb, err := e.SubmitContinuation(ctx, "reply", ContinuationRequest{ProxySubscriptionID: keyC, InReplyTo: bc.ID, Content: "B 已核实"}, capC, false)
	if err != nil {
		t.Fatal(err)
	}
	result := internalItem(t, e, cb.ID)
	if result.Continuation.ReturnID != ab.ID || !errors.Is(e.ccActionAllowed(result, ActionTypeReply), errContinuationInternal) {
		t.Fatal("subtask answer released upstream restriction")
	}
	keyB, capB = installContinuationTurn(t, e, result)
	ba, err := e.SubmitContinuation(ctx, "reply", ContinuationRequest{ProxySubscriptionID: keyB, InReplyTo: ab.ID, Content: "汇总完成"}, capB, false)
	if err != nil {
		t.Fatal(err)
	}
	final := internalItem(t, e, ba.ID)
	if final.CCID != a.ID || final.continuationInternalOnly() || final.Continuation.Hops != 4 {
		t.Fatal("wrong final result destination or depth")
	}
}

func TestStandContinuationTargetsAreReadOnly(t *testing.T) {
	e, a, b, other := continuationFixture(t)
	targets, err := e.continuationTargets(ContinuationRequest{FromCC: a.ID}, "", true)
	if err != nil {
		t.Fatal(err)
	}
	var independent, local bool
	for _, target := range targets {
		if target.CCID == a.ID || target.CCID == other.ID {
			t.Fatal("discovery included self or a disabled cross-conversation target")
		}
		independent = independent || target.StandID == b.StandID && target.CCID == ""
		local = local || target.CCID == b.ID
	}
	if !independent || !local {
		t.Fatal("missing independent or explicit CC address")
	}
	if _, err := e.continuationTargets(ContinuationRequest{FromStand: b.StandID}, "", true); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := e.store.GetCC(standChatCCID(b.StandID)); err != nil || ok {
		t.Fatal("read-only target discovery created a chat CC")
	}
}

func TestStandContinuationWebAndCLIRequestBoundaries(t *testing.T) {
	s, store, _ := newCCEnsureServer(t, "", func(cfg *dingconfig.Config, _ tree.Workspace, _ *Store) {
		cfg.Subscriptions = []dingconfig.SubscriptionConfig{ccTestSubscription("group", "开发群", "group")}
	})
	a := mustTakeoverCC(t, store, "group")
	s.ownerControlToken = strings.Repeat("t", 32)
	s.engine.skipProactiveProcessingForTest = true
	h := s.Handler()
	request := func(method, path, body string, headers map[string]string, want int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:12345"
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Fatalf("%s: status=%d, want %d, response=%s", path, rec.Code, want, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	path := "/api/internal/continuation/wake"
	body := fmt.Sprintf(`{"from_cc":%q,"content":"检查构建","after":"10m"}`, a.ID)
	request(http.MethodPost, path, body, nil, http.StatusForbidden)
	credentials := map[string]string{OwnerControlTokenHeader: s.ownerControlToken}
	request(http.MethodPost, path, `{"hops":0}`, credentials, http.StatusBadRequest)
	request(http.MethodPost, path, body, map[string]string{ProxySubscriptionHeader: "group", OwnerControlTokenHeader: s.ownerControlToken}, http.StatusForbidden)
	var receipt ContinuationReceipt
	if err := json.Unmarshal(request(http.MethodPost, path, body, credentials, 200), &receipt); err != nil || receipt.ID == "" {
		t.Fatal("no receipt")
	}
	seen := request(http.MethodGet, "/api/continuations", "", ownerOrigin, 200)
	if !strings.Contains(string(seen), receipt.ID) || strings.Contains(string(seen), "request_hash") || strings.Contains(string(seen), "binding") {
		t.Fatal("invalid activity projection")
	}
	cancel := "/api/continuations/" + receipt.ID + "/cancel"
	request(http.MethodPost, cancel, "", map[string]string{ProxySubscriptionHeader: "group"}, http.StatusForbidden)
	request(http.MethodPost, cancel, "", ownerOrigin, 200)
	request(http.MethodPost, cancel, "", ownerOrigin, http.StatusConflict)
}
