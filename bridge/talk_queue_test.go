package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// This fixture adds only the optional native Queue capability. Tests which use
// newTalkEngineFixture still exercise an App without that capability.
func newTalkQueueFixture(t *testing.T) (*talkEngineFixture, *talkQueueApp) {
	t.Helper()
	f := newTalkEngineFixture(t, "")
	q := &talkQueueApp{talkEngineApp: f.app, receipts: map[string]agentruntime.AppTurnReceipt{}}
	f.agents = agentruntime.NewRegistry()
	f.agents.MustRegister(agentruntime.Definition{Type: "codex", New: func(opts map[string]any) (agentruntime.Agent, error) {
		if cwd, _ := opts["work_dir"].(string); cwd == f.origin.WorkDir {
			return q, nil
		}
		if f.proxy != nil {
			return f.proxy, nil
		}
		return nil, fmt.Errorf("unexpected synthetic source cwd")
	}})
	f.engine.agentRegistry = f.agents
	return f, q
}

type talkQueueApp struct {
	*talkEngineApp
	queueMu      sync.Mutex
	calls        []talkEngineAppDelivery
	receipts     map[string]agentruntime.AppTurnReceipt
	findUnknown  bool
	emptyQueueID bool
	queueUnknown bool
	queueBudget  time.Duration
	finds        int
}

func (a *talkQueueApp) QueueAppTurn(ctx context.Context, sessionID, eventID, prompt string) (agentruntime.AppTurnReceipt, error) {
	a.queueMu.Lock()
	defer a.queueMu.Unlock()
	if deadline, ok := ctx.Deadline(); ok {
		a.queueBudget = time.Until(deadline)
	}
	a.calls = append(a.calls, talkEngineAppDelivery{sessionID, eventID, prompt})
	receipt := agentruntime.AppTurnReceipt{State: "queued", QueueID: fmt.Sprintf("synthetic-app-queue-%d", len(a.calls))}
	if a.emptyQueueID {
		receipt.QueueID = ""
	}
	a.receipts[talkHash(sessionID, eventID, prompt)] = receipt
	if a.queueUnknown {
		return agentruntime.AppTurnReceipt{State: "unknown"}, context.DeadlineExceeded
	}
	return receipt, nil
}

func (a *talkQueueApp) FindAppTurn(ctx context.Context, sessionID, eventID, prompt string) (agentruntime.AppTurnReceipt, error) {
	a.queueMu.Lock()
	a.finds++
	unknown := a.findUnknown
	receipt, ok := a.receipts[talkHash(sessionID, eventID, prompt)]
	a.queueMu.Unlock()
	if unknown {
		return agentruntime.AppTurnReceipt{State: "unknown"}, nil
	}
	if ok {
		return receipt, nil
	}
	return a.talkEngineApp.FindAppTurn(ctx, sessionID, eventID, prompt)
}

func (a *talkQueueApp) queueCalls() []talkEngineAppDelivery {
	a.queueMu.Lock()
	defer a.queueMu.Unlock()
	return append([]talkEngineAppDelivery(nil), a.calls...)
}

func (a *talkQueueApp) startQueued(eventID, turnID string) {
	a.queueMu.Lock()
	defer a.queueMu.Unlock()
	for _, call := range a.calls {
		if call.EventID == eventID {
			key := talkHash(call.SessionID, call.EventID, call.Prompt)
			receipt := a.receipts[key]
			receipt.State, receipt.TurnID = "accepted", turnID
			a.receipts[key] = receipt
		}
	}
}

func talkQueueJSON(t *testing.T, value any) map[string]any {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

func requireTalkQueued(t *testing.T, f *talkEngineFixture, q *talkQueueApp, id, after string, pending int) *TalkRecord {
	t.Helper()
	talk := f.engine.store.Talk(id)
	if talk.Delivery == nil || talk.Delivery.State != "queued" || talkQueueJSON(t, talk.Delivery)["queue_id"] == nil || talk.EventID != after || len(talk.Pending) != pending || len(q.queueCalls()) != 1 || len(f.app.deliveries()) != 0 {
		t.Fatalf("native queue must retain its pending input and old watermark: talk=%+v calls=%+v", talk, q.queueCalls())
	}
	return talk
}

func TestTalkQueueBusyNativeQueueRequiresActualTurnBeforeClose(t *testing.T) {
	f, q := newTalkQueueFixture(t)
	f.app.setState("busy")
	start := f.start(t)
	f.approve(t, f.startItem(t, start.TalkID).ID)
	f.transport.add(f.peerMessage("native-queue-1", "已完成合成任务，请关闭监听。"))
	f.poll(t)
	queued := requireTalkQueued(t, f, q, start.TalkID, start.EventID, 1)
	status, err := f.engine.TalkStatus(context.Background(), start.TalkID)
	if err != nil || talkQueueJSON(t, status)["app_delivery_status"] != "queued" || talkQueueJSON(t, status)["app_queue_id"] != talkQueueJSON(t, queued.Delivery)["queue_id"] || status.PendingCount != 1 {
		t.Fatalf("public status must expose actual delivery receipt only: %+v, %v", status, err)
	}
	_, err = f.engine.CloseTalk(context.Background(), start.TalkID, f.closeRequest("queue-old-watermark", start.EventID))
	requireTalkEngineError(t, err, "pending_messages")
	f.transport.add(f.peerMessage("native-queue-2", "后到的合成消息属于下一批。"))
	f.poll(t)
	requireTalkQueued(t, f, q, start.TalkID, start.EventID, 2)
	q.startQueued(queued.Delivery.EventID, "synthetic-actual-queued-turn-1")
	f.poll(t)
	accepted := f.engine.store.Talk(start.TalkID)
	if accepted.Delivery.State != "accepted" || accepted.Delivery.TurnID != "synthetic-actual-queued-turn-1" || accepted.EventID != queued.Delivery.EventID || len(accepted.Pending) != 1 || accepted.Pending[0].ID != "native-queue-2" || len(q.queueCalls()) != 1 {
		t.Fatalf("precise turn receipt must consume only its own batch: %+v", accepted)
	}
	f.poll(t)
	second := f.engine.store.Talk(start.TalkID)
	if len(q.queueCalls()) != 2 || second.Delivery.State != "queued" || second.EventID != accepted.EventID {
		t.Fatalf("remaining batch was not queued independently: %+v", second)
	}
	q.startQueued(second.Delivery.EventID, "synthetic-actual-queued-turn-2")
	f.poll(t)
	final := f.engine.store.Talk(start.TalkID)
	_, err = f.engine.CloseTalk(context.Background(), start.TalkID, f.closeRequest("queue-stale-after", accepted.EventID))
	requireTalkEngineError(t, err, "stale_close")
	closed, err := f.engine.CloseTalk(context.Background(), start.TalkID, f.closeRequest("queue-completed", final.EventID))
	if err != nil || closed.ListenStatus != "closed" || closed.PendingCount != 0 || f.transport.sent() != 1 || f.app.backgroundStarts() != 0 {
		t.Fatalf("queue completion changed approval/output ownership: %+v, %v", closed, err)
	}
}

func TestTalkQueueNativeSubmissionBudget(t *testing.T) {
	f, q := newTalkQueueFixture(t)
	f.app.setState("busy")
	start := f.start(t)
	f.approve(t, f.startItem(t, start.TalkID).ID)
	f.transport.add(f.peerMessage("native-queue-budget", "无需实际等待的合成预算检查"))
	f.poll(t)
	requireTalkQueued(t, f, q, start.TalkID, start.EventID, 1)
	q.queueMu.Lock()
	budget := q.queueBudget
	q.queueMu.Unlock()
	if budget < 19*time.Second || budget > 20*time.Second {
		t.Fatalf("native Queue must receive its dedicated 20s budget: got=%s", budget)
	}
}

func TestTalkQueueRestartUnknownAndLateReceiptNeverResubmit(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprintf("response_lost_%t", lost), func(t *testing.T) {
			f, q := newTalkQueueFixture(t)
			q.queueUnknown = lost
			f.app.setState("busy")
			start := f.start(t)
			f.approve(t, f.startItem(t, start.TalkID).ID)
			f.transport.add(f.peerMessage("queue-restart", "合成入队恢复消息"))
			f.poll(t)
			before := f.engine.store.Talk(start.TalkID)
			if before.Delivery == nil || len(q.queueCalls()) != 1 {
				t.Fatalf("no durable queue claim before restart: %+v", before)
			}
			q.queueMu.Lock()
			q.findUnknown = true
			q.queueMu.Unlock()
			f.restart(t)
			f.poll(t)
			pending := f.engine.store.Talk(start.TalkID)
			if pending.EventID != start.EventID || len(pending.Pending) != 1 || pending.Delivery.EventID != before.Delivery.EventID || len(q.queueCalls()) != 1 {
				t.Fatalf("unknown reconciliation consumed or replaced the immutable claim: %+v", pending)
			}
			q.queueMu.Lock()
			q.findUnknown = false
			q.queueMu.Unlock()
			f.poll(t)
			requireTalkQueued(t, f, q, start.TalkID, start.EventID, 1)
			q.startQueued(before.Delivery.EventID, "synthetic-recovered-queue-turn")
			f.poll(t)
			for _, late := range []agentruntime.AppTurnReceipt{{State: "queued", QueueID: "late-queue"}, {State: "unknown"}, {State: "busy"}} {
				if err := f.engine.finishTalkDelivery(start.TalkID, before.Delivery, late); err != nil {
					t.Fatal(err)
				}
			}
			accepted := f.engine.store.Talk(start.TalkID)
			if accepted.EventID != before.Delivery.EventID || accepted.Delivery.State != "accepted" || accepted.Delivery.TurnID != "synthetic-recovered-queue-turn" || len(accepted.Pending) != 0 || len(q.queueCalls()) != 1 {
				t.Fatalf("late callback downgraded the precise turn receipt: %+v", accepted)
			}
		})
	}
}

func TestTalkQueueMissingQueueIDIsUnknownAndCannotClose(t *testing.T) {
	f, q := newTalkQueueFixture(t)
	q.emptyQueueID = true
	f.app.setState("busy")
	start := f.start(t)
	f.approve(t, f.startItem(t, start.TalkID).ID)
	f.transport.add(f.peerMessage("missing-queue-receipt", "合成缺少队列 ID"))
	f.poll(t)
	got := f.engine.store.Talk(start.TalkID)
	if got.Delivery == nil || got.Delivery.State != "unknown" || got.EventID != start.EventID || len(got.Pending) != 1 {
		t.Fatalf("unproven queue receipt consumed input: %+v", got)
	}
	f.poll(t)
	if len(q.queueCalls()) != 1 {
		t.Fatal("unproven queue receipt was submitted again")
	}
	// Even an incomplete old record with empty refs must not authorize close.
	if _, err := f.engine.store.MutateTalk(start.TalkID, func(next *TalkRecord) error {
		next.Pending = nil
		next.Delivery.State = "queued"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, err := f.engine.CloseTalk(context.Background(), start.TalkID, f.closeRequest("unresolved-queue-close", start.EventID))
	requireTalkEngineError(t, err, "unresolved_delivery")
}

func TestTalkQueueExpiredRetainsOriginSlotAndFindsLateActualTurn(t *testing.T) {
	f, q := newTalkQueueFixture(t)
	f.app.setState("busy")
	start := f.start(t)
	f.approve(t, f.startItem(t, start.TalkID).ID)
	f.transport.add(f.peerMessage("expired-queued", "合成过期前入队消息"))
	f.poll(t)
	queued := requireTalkQueued(t, f, q, start.TalkID, start.EventID, 1)
	if _, err := f.engine.store.MutateTalk(start.TalkID, func(next *TalkRecord) error {
		next.ExpiresAt = time.Now().Add(-time.Second)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.poll(t)
	expired := f.engine.store.Talk(start.TalkID)
	if expired.State != "expired" || expired.Generation != queued.Generation+1 || len(expired.Pending) != 1 {
		t.Fatalf("TTL did not retain unresolved input: %+v", expired)
	}
	f.transport.mu.Lock()
	readsAtExpiry := f.transport.reads
	f.transport.mu.Unlock()
	q.queueMu.Lock()
	findsAtExpiry := q.finds
	q.queueMu.Unlock()
	f.transport.add(f.peerMessage("after-queue-expiry", "过期后的消息不能新摄取"))
	f.poll(t)
	f.restart(t)
	q.startQueued(queued.Delivery.EventID, "synthetic-late-actual-turn")
	f.poll(t)
	got := f.engine.store.Talk(start.TalkID)
	if got.State != "expired" || got.Generation != expired.Generation || got.Delivery.State != "accepted" || got.Delivery.TurnID != "synthetic-late-actual-turn" || got.EventID != queued.Delivery.EventID || len(got.Pending) != 0 || got.SeenMessageIDs["after-queue-expiry"] || len(q.queueCalls()) != 1 {
		t.Fatalf("expiry discarded exact receipt, revived the lease, or ingested new input: %+v", got)
	}
	f.transport.mu.Lock()
	readsAfter := f.transport.reads
	f.transport.mu.Unlock()
	q.queueMu.Lock()
	findsAfter := q.finds
	q.queueMu.Unlock()
	if readsAfter != readsAtExpiry || findsAfter <= findsAtExpiry {
		t.Fatalf("expired claim must only reconcile through Find: reads=%d->%d finds=%d->%d", readsAtExpiry, readsAfter, findsAtExpiry, findsAfter)
	}
}

func TestTalkQueueCloseReconcilesActualTurnBeforeNextPoll(t *testing.T) {
	for _, known := range []bool{false, true} {
		t.Run(fmt.Sprintf("actual_turn_known_%t", known), func(t *testing.T) {
			f, q := newTalkQueueFixture(t)
			f.app.setState("busy")
			start := f.start(t)
			f.approve(t, f.startItem(t, start.TalkID).ID)
			f.transport.add(f.peerMessage("close-before-daemon-poll", "完成后立即关闭的合成消息"))
			f.poll(t)
			queued := requireTalkQueued(t, f, q, start.TalkID, start.EventID, 1)
			if known {
				q.startQueued(queued.Delivery.EventID, "synthetic-immediate-actual-turn")
			}
			closed, err := f.engine.CloseTalk(context.Background(), start.TalkID, f.closeRequest("model-close-before-poll", queued.Delivery.EventID))
			if !known {
				requireTalkEngineError(t, err, "stale_close")
				if got := f.engine.store.Talk(start.TalkID); got.State != "active" || len(got.Pending) != 1 || got.EventID != start.EventID {
					t.Fatalf("unproven requested event granted close: %+v", got)
				}
				return
			}
			if err != nil || closed.ListenStatus != "closed" || closed.EventID != queued.Delivery.EventID || closed.PendingCount != 0 || f.engine.store.Talk(start.TalkID).Delivery.TurnID != "synthetic-immediate-actual-turn" || len(q.queueCalls()) != 1 {
				t.Fatalf("exact read-only receipt did not admit immediate completion close: %+v, %v", closed, err)
			}
		})
	}
}

func TestTalkQueueConcurrentSnapshotsCannotReplaceClaim(t *testing.T) {
	f, q := newTalkQueueFixture(t)
	f.app.setState("busy")
	start := f.start(t)
	f.approve(t, f.startItem(t, start.TalkID).ID)
	f.transport.add(f.peerMessage("concurrent-queue", "两个派发入口同时看见的合成消息"))
	if _, err := f.engine.scanTalkMessages(context.Background(), start.TalkID); err != nil {
		t.Fatal(err)
	}
	snapshot := f.engine.store.Talk(start.TalkID)
	gate, results := make(chan struct{}), make(chan error, 2)
	for range 2 {
		go func() {
			<-gate
			results <- f.engine.deliverTalkMessages(context.Background(), snapshot)
		}()
	}
	close(gate)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	requireTalkQueued(t, f, q, start.TalkID, start.EventID, 1)
}

func TestTalkQueueTTLStopsIngestionBeforeExpiryPoll(t *testing.T) {
	f, q := newTalkQueueFixture(t)
	f.app.setState("busy")
	start := f.start(t)
	f.approve(t, f.startItem(t, start.TalkID).ID)
	f.transport.add(f.peerMessage("before-ingest-expiry", "过期前已保存的合成输入"))
	f.poll(t)
	queued := requireTalkQueued(t, f, q, start.TalkID, start.EventID, 1)
	if _, err := f.engine.store.MutateTalk(start.TalkID, func(next *TalkRecord) error {
		next.ExpiresAt = time.Now().Add(-time.Second)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	msg := f.peerMessage("after-ingest-expiry", "TTL后正常订阅仍可归档，不能新增Talk引用")
	sub := queued.Subscription
	sub.ID = "synthetic-normal-history-after-expiry"
	if _, owned, err := f.engine.withMessageLease(context.Background(), sub, []platformapi.Message{msg}, []platformapi.Message{msg}, func(owned bool) (int, error) {
		return f.engine.store.PersistMessages(sub.ID, []platformapi.Message{msg}, msg.CreateTimeUnixMilli)
	}); err != nil || owned {
		t.Fatalf("TTL-expired lease still admitted profile input: owned=%t err=%v", owned, err)
	}
	f.transport.mu.Lock()
	beforeReads := f.transport.reads
	f.transport.mu.Unlock()
	if n, err := f.engine.scanTalkMessages(context.Background(), start.TalkID); err != nil || n != 0 {
		t.Fatalf("TTL-expired direct reader admitted input: n=%d err=%v", n, err)
	}
	f.transport.mu.Lock()
	afterReads := f.transport.reads
	f.transport.mu.Unlock()
	if got := f.engine.store.Talk(start.TalkID); got.State != "active" || got.EventID != start.EventID || len(got.Pending) != 1 || got.SeenMessageIDs[msg.ID] || afterReads != beforeReads {
		t.Fatalf("wall-clock TTL did not fence ingestion ahead of lifecycle poll: %+v reads=%d->%d", got, beforeReads, afterReads)
	}
}

func TestTalkQueueMessengerInheritsOnlyConfiguredCLIAndHome(t *testing.T) {
	f, q := newTalkQueueFixture(t)
	const home = "/synthetic/codex-home"
	const cli = "/synthetic/codex --synthetic-cli-flag"
	f.engine.pollMu.Lock()
	for role, cfg := range f.engine.cfg.Agents {
		cfg.Options = map[string]any{"codex_home": home, "cli_path": cli, "provider": "must-not-inherit", "app_server_url": "http://synthetic.invalid", "env": map[string]any{"SYNTHETIC": "must-not-inherit"}}
		cfg.Model, cfg.SystemPrompt, cfg.PermissionMode, cfg.WorkDir = "must-not-inherit", "must-not-inherit", "must-not-inherit", "/synthetic/other-cwd"
		f.engine.cfg.Agents[role] = cfg
	}
	// The built-in matcher only copies type and model, not CLI options.
	f.engine.cfg.Agents[dingconfig.SemanticMatcherProfile] = dingconfig.AgentConfig{Type: "codex"}
	f.engine.cfg.Agents["unrelated-agent"] = dingconfig.AgentConfig{Type: "claudecode", Options: map[string]any{"cli_path": "unrelated-cli", "codex_home": "/unrelated/home"}}
	f.engine.pollMu.Unlock()
	var received map[string]any
	agents := agentruntime.NewRegistry()
	agents.MustRegister(agentruntime.Definition{Type: "codex", New: func(opts map[string]any) (agentruntime.Agent, error) {
		received = opts
		return q, nil
	}})
	f.engine.agentRegistry = agents
	adapter, messenger, err := f.engine.talkMessenger(f.origin)
	if err != nil {
		t.Fatal(err)
	}
	defer adapter.Stop()
	want := map[string]any{"work_dir": f.origin.WorkDir, "codex_home": home, "cli_path": cli}
	if messenger != q || !reflect.DeepEqual(received, want) {
		t.Fatalf("original App adapter inherited wrong options: got=%+v want=%+v", received, want)
	}
}

func TestTalkQueueMessengerRejectsAmbiguousCLIOrHome(t *testing.T) {
	for _, conflict := range []string{"cli_path", "codex_home", "cli_path_absent"} {
		t.Run(conflict, func(t *testing.T) {
			f, q := newTalkQueueFixture(t)
			common := map[string]any{"codex_home": "/synthetic/same-home", "cli_path": "/synthetic/same-codex"}
			other := map[string]any{"codex_home": common["codex_home"], "cli_path": common["cli_path"]}
			if conflict == "cli_path_absent" {
				delete(other, "cli_path")
			} else {
				other[conflict] = "/synthetic/different-value"
			}
			f.engine.pollMu.Lock()
			f.engine.cfg.Agents = map[string]dingconfig.AgentConfig{
				"subscription_proxy": {Type: "codex", Options: common},
				"execution":          {Type: "codex", Options: other},
			}
			f.engine.pollMu.Unlock()
			creates := 0
			agents := agentruntime.NewRegistry()
			agents.MustRegister(agentruntime.Definition{Type: "codex", New: func(map[string]any) (agentruntime.Agent, error) { creates++; return q, nil }})
			f.engine.agentRegistry = agents
			adapter, _, err := f.engine.talkMessenger(f.origin)
			if adapter != nil {
				_ = adapter.Stop()
			}
			requireTalkEngineError(t, err, "invalid_origin")
			if creates != 0 || len(q.queueCalls()) != 0 || f.app.backgroundStarts() != 0 {
				t.Fatal("ambiguous original App configuration constructed an adapter or started work")
			}
		})
	}
}

func TestTalkQueueOneUnmappedClaimPerOriginalApp(t *testing.T) {
	for _, terminal := range []bool{false, true} {
		t.Run(fmt.Sprintf("prior_expired_%t", terminal), func(t *testing.T) {
			f, q := newTalkQueueFixture(t)
			f.app.setState("busy")
			start := f.start(t)
			f.approve(t, f.startItem(t, start.TalkID).ID)
			f.transport.add(f.peerMessage("origin-queue-one", "第一个联系人的合成输入"))
			if _, err := f.engine.scanTalkMessages(context.Background(), start.TalkID); err != nil {
				t.Fatal(err)
			}
			first := f.engine.store.Talk(start.TalkID)
			// A separate source, same App owner. Reuse the synthetic archive only;
			// this test drives dispatch directly and never writes a second platform.
			second := cloneTalkRecord(first)
			second.ID, second.RequestID, second.Fingerprint = "talk_synthetic_second", "synthetic-second", "synthetic-second-fingerprint"
			second.Subscription.ID = second.ID
			second.Subscription.Source.Target, second.Subscription.Source.TargetOpenID = "synthetic-other-peer", "synthetic-other-peer"
			second.EventID, second.State, second.Delivery = "event_synthetic_second_initial", "active", nil
			second.CreatedAt = first.CreatedAt.Add(time.Millisecond)
			if created, err := f.engine.store.CreateTalk(second); err != nil || !created {
				t.Fatalf("create second synthetic talk: %t %v", created, err)
			}
			if err := f.engine.deliverTalkMessages(context.Background(), first); err != nil {
				t.Fatal(err)
			}
			claim := f.engine.store.Talk(first.ID)
			if claim.Delivery == nil {
				t.Fatal("first source did not acquire its unmapped claim")
			}
			if terminal {
				if _, err := f.engine.store.MutateTalk(first.ID, func(next *TalkRecord) error { next.State = "expired"; next.Generation++; return nil }); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.engine.deliverTalkMessages(context.Background(), second); err != nil {
				t.Fatal(err)
			}
			if got := f.engine.store.Talk(second.ID); len(q.queueCalls()) != 1 || got.Delivery != nil || len(got.Pending) != 1 {
				t.Fatalf("second talk passed the original App's unresolved predecessor: %+v calls=%d", got, len(q.queueCalls()))
			}
			q.startQueued(claim.Delivery.EventID, "synthetic-first-source-turn")
			if err := f.engine.deliverTalkMessages(context.Background(), f.engine.store.Talk(first.ID)); err != nil {
				t.Fatal(err)
			}
			if err := f.engine.deliverTalkMessages(context.Background(), f.engine.store.Talk(second.ID)); err != nil {
				t.Fatal(err)
			}
			if got := f.engine.store.Talk(second.ID); len(q.queueCalls()) != 2 || got.Delivery == nil || got.Delivery.State != "queued" {
				t.Fatalf("precise predecessor receipt did not release the original App slot: %+v", got)
			}
		})
	}
}
