package bridge

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"

	"github.com/alibaba/cc-stand/dingconfig"
)

func queueFixture(t *testing.T) (*Engine, *subWorker, string, string) {
	t.Helper()
	e, sub, targetID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	e.skipProactiveProcessingForTest = true
	_, err := e.store.MutateItem(targetID, func(i *InboxItem) { i.Status = StatusProcessing })
	if err != nil {
		t.Fatal(err)
	}
	q, err := e.StartConsoleInstruction(context.Background(), sub.ID, "只核对合成报告的第二部分")
	if err != nil {
		t.Fatal(err)
	}
	w := e.workerFor(sub)
	w.mu.Lock()
	w.running[targetID] = true
	w.activeProxy = targetID
	w.waiting = append(w.waiting, q.ID)
	w.mu.Unlock()
	t.Cleanup(func() { w.mu.Lock(); clear(w.running); w.waiting = nil; w.activeProxy = ""; w.mu.Unlock() })
	return e, w, targetID, q.ID
}

func TestConsoleQueueSteerAtomicAndIdempotent(t *testing.T) {
	e, w, targetID, queuedID := queueFixture(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := e.SteerQueuedConsoleInstruction(queuedID, targetID); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	target, source := e.store.ItemSnapshot(targetID), e.store.ItemSnapshot(queuedID)
	if len(target.Instructions) != 1 || target.Revision != 2 || source.Status != StatusSuperseded || source.SteeredTo != targetID {
		t.Fatalf("transfer: instructions=%d revision=%d source=%s destination=%s", len(target.Instructions), target.Revision, source.Status, source.SteeredTo)
	}
	if w.beginRound(queuedID) {
		t.Fatal("transferred source claimed again")
	}
	w.endRound(targetID)
	w.mu.Lock()
	waiting, running := len(w.waiting), len(w.running)
	w.mu.Unlock()
	if waiting != 0 || running != 0 {
		t.Fatalf("retired source remained scheduled: %d/%d", waiting, running)
	}
	dir := e.store.dataDir
	if err := e.store.Close(); err != nil {
		t.Fatal(err)
	}
	restored, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if got := restored.ItemSnapshot(queuedID); got == nil || got.SteeredTo != targetID || got.Status != StatusSuperseded {
		t.Fatal("transfer marker lost after reopen")
	}
	if got := restored.ItemSnapshot(targetID); len(got.Instructions) != 1 {
		t.Fatal("target input lost after reopen")
	}
}

func TestConsoleQueueSteerRejectsChangedState(t *testing.T) {
	for _, scenario := range []string{"claimed", "started", "target_finished", "target_changed", "cross_subscription", "interrupted", "not_console", "delivered"} {
		t.Run(scenario, func(t *testing.T) {
			e, w, targetID, queuedID := queueFixture(t)
			switch scenario {
			case "claimed":
				w.mu.Lock()
				w.running[queuedID] = true
				w.mu.Unlock()
			case "target_changed":
				w.mu.Lock()
				w.activeProxy = "another-round"
				w.mu.Unlock()
			default:
				id := queuedID
				if scenario == "target_finished" || scenario == "cross_subscription" || scenario == "interrupted" {
					id = targetID
				}
				_, err := e.store.MutateItem(id, func(i *InboxItem) {
					switch scenario {
					case "started":
						i.Status = StatusProcessing
					case "target_finished":
						i.Status = StatusDraft
					case "cross_subscription":
						i.SubscriptionID = "other"
					case "interrupted":
						i.UserInterrupted = true
					case "not_console":
						i.ConsoleOrigin = false
					case "delivered":
						i.DeliveredInstrCount = 1
					}
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := e.SteerQueuedConsoleInstruction(queuedID, targetID); !errors.Is(err, errQueuedInstructionChanged) {
				t.Fatalf("error = %v", err)
			}
			if len(e.store.ItemSnapshot(targetID).Instructions) != 0 || e.store.ItemSnapshot(queuedID).SteeredTo != "" {
				t.Fatal("rejected request changed input ownership")
			}
		})
	}
}

func TestConsoleQueueSteerPersistenceFailureRollsBack(t *testing.T) {
	e, _, targetID, queuedID := queueFixture(t)
	if err := e.store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := e.SteerQueuedConsoleInstruction(queuedID, targetID); err == nil {
		t.Fatal("closed store accepted transfer")
	}
	if len(e.store.ItemSnapshot(targetID).Instructions) != 0 || e.store.ItemSnapshot(queuedID).Status != StatusQueued {
		t.Fatal("failed commit changed one side")
	}
}

func TestConsoleQueueFallback(t *testing.T) {
	for _, status := range []InboxStatus{StatusDraft, StatusPendingReply} {
		t.Run(string(status), func(t *testing.T) {
			agent := &stubAgent{behaviors: answering("下一轮完成")}
			e, sub := newRoundTestEngine(t, agent)
			defer drainEngine(e)
			current := newRoundItem(sub, nil, nil)
			current.Status = status
			if err := e.store.UpsertItem(current); err != nil {
				t.Fatal(err)
			}
			// 旧轮状态已更新，但 worker 尚未释放。
			w := e.workerFor(sub)
			w.mu.Lock()
			w.running[current.ID] = true
			w.activeProxy = current.ID
			w.mu.Unlock()
			next, err := e.StartConsoleInstruction(context.Background(), sub.ID, "下一轮")
			if err != nil {
				t.Fatal(err)
			}
			waitFor(t, roundTestTimeout, func() bool {
				w.mu.Lock()
				defer w.mu.Unlock()
				return len(w.waiting) == 1 && w.waiting[0] == next.ID
			}, "下一轮排队")
			w.mu.Lock()
			w.activeProxy = ""
			w.mu.Unlock()
			w.endRound(current.ID)
			waitFor(t, roundTestTimeout, func() bool {
				return e.store.ItemSnapshot(next.ID).Status == StatusPendingReply
			}, "下一轮完成")
			if agent.promptCount() != 1 || len(e.store.ItemSnapshot(current.ID).Instructions) != 0 {
				t.Fatal("回退排队时错误引导或重复执行")
			}
		})
	}
}

func TestConsoleQueueAutoSteersWithoutDuplicateTurn(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{hang: true}, {respond: func(string) string { return "已按引导处理" }}}}
	e, sub := newRoundTestEngine(t, agent)
	first, err := e.StartConsoleInstruction(context.Background(), sub.ID, "核对合成报告")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, roundTestTimeout, func() bool { return agent.promptCount() == 1 }, "initial turn")
	queued, err := e.StartConsoleInstruction(context.Background(), sub.ID, "只看第二部分")
	if err != nil {
		t.Fatal(err)
	}
	if queued.Status != StatusSuperseded || queued.SteeredTo != first.ID {
		t.Fatalf("自动引导回执 = %s / %q", queued.Status, queued.SteeredTo)
	}
	if err := e.SteerQueuedConsoleInstruction(queued.ID, first.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, roundTestTimeout, func() bool { return e.store.ItemSnapshot(first.ID).Status == StatusPendingReply }, "reentry completes")
	drainEngine(e)
	if agent.promptCount() != 2 {
		t.Fatalf("turns = %d, want initial + reentry", agent.promptCount())
	}
	agent.mu.Lock()
	prompt := agent.prompts[1]
	agent.mu.Unlock()
	if !strings.Contains(prompt, "只看第二部分") {
		t.Fatal("reentry prompt lost guided input")
	}
	if e.store.ItemSnapshot(queued.ID).Status != StatusSuperseded {
		t.Fatal("source ran again")
	}
	if got := e.store.ItemSnapshot(first.ID); len(got.Instructions) != 2 || got.DeliveredInstrCount != 2 {
		t.Fatal("guided input not delivered exactly once")
	}
}

func TestConsoleQueueSteerHTTPConflict(t *testing.T) {
	e, _, targetID, queuedID := queueFixture(t)
	// Exercise the real handler without startup recovery changing the fixture.
	server := &Server{engine: e, config: e.cfg, ownerControlToken: strings.Repeat("o", 32)}
	req := httptest.NewRequest(http.MethodPost, "/api/inbox/"+queuedID+"/steer", strings.NewReader(`{"target_id":"`+targetID+`"}`))
	req.Header.Set(ProxySubscriptionHeader, e.store.ItemSnapshot(targetID).SubscriptionID)
	var forbidden httpError
	if _, err := server.handleInboxByID(httptest.NewRecorder(), req); !errors.As(err, &forbidden) || forbidden.status != http.StatusForbidden {
		t.Fatalf("Proxy must not steer owner input: %v", err)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/inbox/"+queuedID+"/steer", strings.NewReader(`{"target_id":"missing"}`))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set(OwnerControlTokenHeader, server.ownerControlToken)
	_, err := server.handleInboxByID(httptest.NewRecorder(), req)
	var status httpError
	if !errors.As(err, &status) || status.status != http.StatusConflict {
		t.Fatalf("HTTP conflict = %v", err)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/inbox/"+queuedID+"/steer", strings.NewReader(`{"target_id":"`+targetID+`"}`))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set(OwnerControlTokenHeader, server.ownerControlToken)
	if _, err := server.handleInboxByID(httptest.NewRecorder(), req); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/inbox/"+queuedID+"/reprocess", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set(OwnerControlTokenHeader, server.ownerControlToken)
	if _, err := server.handleInboxByID(httptest.NewRecorder(), req); !errors.As(err, &status) || status.status != http.StatusConflict {
		t.Fatalf("reprocess conflict = %v", err)
	}
}

func TestConsoleQueueIMCommandWaitsAndSteers(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{hang: true}, {respond: func(string) string { return "已调整方向" }}}}
	e, store := newPollOnceCCStandCommandEngine(t, agent, platformapi.Message{
		ID: "im-command", OpenMessageID: "im-command", ConversationID: "cid-command",
		Sender: "合成操作者", SenderOpenID: "open-self", Content: "/cc-stand 只核对第二部分",
		CreateTimeUnixMilli: time.Now().Add(-time.Second).UnixMilli(),
	})
	active, err := e.StartConsoleInstruction(context.Background(), "sub-command", "核对合成报告")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, roundTestTimeout, func() bool { return agent.promptCount() == 1 }, "active console turn")
	if _, err := e.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	var command *InboxItem
	waitFor(t, roundTestTimeout, func() bool {
		for _, item := range store.ListInbox() {
			if item.OwnerCommand != nil {
				command = item
				return true
			}
		}
		return false
	}, "IM command accepted")
	if command.ConsoleOrigin || command.Status != StatusQueued || agent.promptCount() != 1 {
		t.Fatal("IM command must queue without interrupting or becoming console-origin")
	}
	if err := e.SteerQueuedConsoleInstruction(command.ID, active.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.SteerQueuedConsoleInstruction(command.ID, active.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, roundTestTimeout, func() bool { return store.ItemSnapshot(active.ID).Status == StatusPendingReply }, "steered turn completes")
	if agent.promptCount() != 2 {
		t.Fatalf("proxy turns=%d, want initial + reentry", agent.promptCount())
	}
	agent.mu.Lock()
	prompt := agent.prompts[1]
	agent.mu.Unlock()
	input := mustParseProxyTurnInputForTest(t, prompt)
	found := false
	for _, directive := range input.TurnDirectives.Directives {
		if directive.Kind == "instruction" && directive.Source == "operator" && directive.Text == withCCStandDingTalkCommandSource("只核对第二部分") {
			found = true
		}
	}
	if !found {
		t.Fatal("IM owner instruction missing source marker in reentry")
	}

	source, target := store.ItemSnapshot(command.ID), store.ItemSnapshot(active.ID)
	if source.Status != StatusSuperseded || source.SteeredTo != active.ID || source.OwnerCommand.MessageID != "im-command" || source.ConsoleOrigin || !target.ConsoleOrigin {
		t.Fatal("transfer changed source provenance or target outbound boundary")
	}
	if source.ActionPlan != nil || target.ActionPlan != nil || source.SentAt != nil || target.SentAt != nil {
		t.Fatal("queue/steer unexpectedly produced an outbound action")
	}
	if len(target.Instructions) != 2 || target.Instructions[1].Content != withCCStandDingTalkCommandSource("只核对第二部分") {
		t.Fatal("IM command was not delivered once with its source marker")
	}

}

func TestConsoleQueueIMCommandProvenanceAndPersistence(t *testing.T) {
	for _, scenario := range []string{"valid", "no_provenance", "other_messages", "modified_content"} {
		t.Run(scenario, func(t *testing.T) {
			e, _, targetID, _ := queueFixture(t)
			target := e.store.ItemSnapshot(targetID)
			sub, _ := e.subscription(target.SubscriptionID)
			q, err := e.submitProactive(context.Background(), eventSourceIM, "", sub, withCCStandDingTalkCommandSource("合成 IM 指令"), ProactiveOptions{ownerCommand: &OwnerCommand{MessageID: "im-source", Content: "合成 IM 指令"}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = e.store.MutateItem(q.ID, func(item *InboxItem) {
				switch scenario {
				case "no_provenance":
					item.OwnerCommand = nil
				case "other_messages":
					item.Messages = append(item.Messages, platformapi.Message{ID: "peer", Content: "普通消息"})
				case "modified_content":
					item.Messages[0].Content = "其他内容"
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			err = e.SteerQueuedConsoleInstruction(q.ID, targetID)
			if scenario != "valid" {
				if !errors.Is(err, errQueuedInstructionChanged) {
					t.Fatalf("untrusted source accepted: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			snapshot := e.store.ItemSnapshot(q.ID)
			snapshot.OwnerCommand.Content = "snapshot mutation"
			if e.store.ItemSnapshot(q.ID).OwnerCommand.Content != "合成 IM 指令" {
				t.Fatal("snapshot leaked owner-command pointer")
			}
			dir := e.store.dataDir
			if err := e.store.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			got := reopened.ItemSnapshot(q.ID)
			if got.OwnerCommand == nil || got.OwnerCommand.MessageID != "im-source" || got.SteeredTo != targetID {
				t.Fatal("command provenance/retirement lost after restart")
			}
		})
	}
}
