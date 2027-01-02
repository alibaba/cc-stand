package bridge

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

// Direct turn tests need the same durable output destination as real rounds.
func seedTurnOutputItem(t *testing.T, engine *Engine, id string) {
	t.Helper()
	if err := engine.store.UpsertItem(&InboxItem{ID: id, SubscriptionID: engine.cfg.Subscriptions[0].ID, Status: StatusProcessing, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
}

func TestRunAgentTurnFlushesStreamingOutputBeforeTerminal(t *testing.T) {
	engine, _ := newRotateTestEngine(t)
	defer engine.store.Close()
	sub := engine.cfg.Subscriptions[0]
	seedTurnOutputItem(t, engine, "stream")
	sess := newCtxUsageSession(nil)
	sess.events = make(chan agentruntime.Event, 16)
	rt := &agentRuntime{agent: &nonRotatableAgent{}, session: sess, agentType: "fake"}
	installRotateTestRuntime(t, engine, sub, "proxy", rt)
	for _, event := range []agentruntime.Event{
		{Type: agentruntime.EventText, Content: "a"},
		{Type: agentruntime.EventText, Content: "b"},
		{Type: agentruntime.EventToolUse, ToolCallID: "tool", ToolName: "Read"},
		{Type: agentruntime.EventToolResult, ToolCallID: "tool", ToolResult: "ok"},
		{Type: agentruntime.EventText, Content: "c"},
		{Type: agentruntime.EventResult, Done: true},
	} {
		sess.events <- event
	}
	var broadcasts []EventRecord
	engine.SetBroadcast(func(name string, payload any) {
		if name == "agent_event" {
			rec := payload.(EventRecord)
			item := engine.store.ItemSnapshot("stream")
			if len(item.Events) == 0 || item.Events[len(item.Events)-1].Type != rec.Type {
				t.Error("broadcast preceded persistence")
			}
			if rec.SubscriptionID != sub.ID || item.Events[len(item.Events)-1].SubscriptionID != "" {
				t.Error("only the broadcast should carry the subscription scope")
			}
			broadcasts = append(broadcasts, rec)
		}
	})
	got, err := engine.runAgentTurn(t.Context(), sub, "stream", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "synthetic"), nil)
	if err != nil || got != "abc" {
		t.Fatalf("result=%q error=%v", got, err)
	}
	item := engine.store.ItemSnapshot("stream")
	if len(item.Events) != 5 || item.Events[0].Content != "ab" || item.Events[3].Content != "c" || !item.Events[4].Done || len(broadcasts) != 5 {
		t.Fatalf("terminal output/order mismatch: %+v broadcasts=%d", item.Events, len(broadcasts))
	}
}

func TestRunAgentTurnFlushesConsumedTailOnExit(t *testing.T) {
	for _, exit := range []string{"cancel", "close", "persist_failure"} {
		t.Run(exit, func(t *testing.T) {
			engine, _ := newRotateTestEngine(t)
			defer engine.store.Close()
			sub := engine.cfg.Subscriptions[0]
			seedTurnOutputItem(t, engine, "tail")
			sess := newCtxUsageSession(nil)
			rt := &agentRuntime{agent: &nonRotatableAgent{}, session: sess, agentType: "fake"}
			installRotateTestRuntime(t, engine, sub, "proxy", rt)
			timer := newManualAgentTurnIdleTimer()
			engine.agentTurnIdleTimerFactory = func(time.Duration) agentTurnIdleTimer { return timer }
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := engine.runAgentTurn(ctx, sub, "tail", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "synthetic"), nil)
				done <- err
			}()
			for _, content := range []string{"tail-a", "tail-b"} {
				sess.events <- agentruntime.Event{Type: agentruntime.EventText, Content: content}
				select {
				case <-timer.reset:
				case <-time.After(time.Second):
					t.Fatal("chunk not consumed")
				}
			}
			var fault error
			switch exit {
			case "cancel":
				cancel()
			case "close":
				_ = sess.Close()
			case "persist_failure":
				fault = errors.New("synthetic commit failure")
				engine.store.SetFaultPersist(func() error { return fault })
				sess.events <- agentruntime.Event{Type: agentruntime.EventResult, Done: true}
			}
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("exit reported success")
				}
				if fault != nil && !errors.Is(err, fault) {
					t.Fatalf("lost persist error: %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("turn did not stop")
			}
			engine.store.SetFaultPersist(nil)
			item := engine.store.ItemSnapshot("tail")
			if fault != nil {
				for _, rec := range item.Events {
					if rec.Done {
						t.Fatal("published completion after persist failure")
					}
				}
			} else if len(item.Events) != 1 || item.Events[0].Content != "tail-atail-b" {
				t.Fatalf("consumed tail lost: %+v", item.Events)
			}
		})
	}
}

func TestAppendEventRecordKeepsMetadataAndSessionBoundaries(t *testing.T) {
	var item InboxItem
	for _, rec := range []EventRecord{
		{Type: agentruntime.EventText, Content: "one", SessionID: "one"},
		{Type: agentruntime.EventText, Content: "two", SessionID: "two"},
		{Type: agentruntime.EventText, Content: "checkpoint", SessionID: "two", Metadata: map[string]any{"important": true}},
		{Type: agentruntime.EventText, Content: "tail", SessionID: "two"},
	} {
		appendEventRecord(&item, rec)
	}
	if len(item.Events) != 4 || !strings.Contains(item.Events[2].Content, "checkpoint") || item.Events[2].Metadata["important"] != true {
		t.Fatalf("merged across semantic boundary: %+v", item.Events)
	}
}
