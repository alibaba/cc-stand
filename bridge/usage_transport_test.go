package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	ar "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

type snapshotOnlyUsageAgent struct {
	stubAgent
	usage *ar.TokenUsageSnapshot
	end   func() error
}

func (a *snapshotOnlyUsageAgent) StartSession(ctx context.Context, id string) (ar.AgentSession, error) {
	sess, err := a.stubAgent.StartSession(ctx, id)
	if err != nil {
		return nil, err
	}
	return &snapshotOnlyUsageSession{AgentSession: sess, planned: a.usage, end: a.end}, nil
}
func (a *snapshotOnlyUsageAgent) StartToollessSession(ctx context.Context) (ar.AgentSession, error) {
	return a.StartSession(ctx, "")
}

type snapshotOnlyUsageSession struct {
	ar.AgentSession
	planned, usage *ar.TokenUsageSnapshot
	end            func() error
}

func (s *snapshotOnlyUsageSession) LastTokenUsage() *ar.TokenUsageSnapshot { return s.usage }
func (s *snapshotOnlyUsageSession) Send(string, []ar.ImageAttachment, []ar.FileAttachment) error {
	s.usage = s.planned
	if s.end != nil {
		return s.end()
	}
	// The provider closes without delivering even one business or usage event.
	return s.AgentSession.Close()
}
func TestUsageAllManagedLoopsCollectSnapshotWithoutEvents(t *testing.T) {
	for _, mode := range []string{"eof", "cancel", "send_error"} {
		for _, role := range []string{"proxy", "execution", "memory", "a2a"} {
			t.Run(mode+"/"+role, func(t *testing.T) {
				e, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
				u := queuedSnapshot("silent-turn", 42, "running")
				a := &snapshotOnlyUsageAgent{usage: u}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				switch mode {
				case "cancel":
					a.end = func() error { cancel(); return nil }
				case "send_error":
					a.end = func() error { return fmt.Errorf("synthetic Send failure after observation") }
				}
				name := fmt.Sprintf("usage-silent-%s-%d", role, time.Now().UnixNano())
				registerTestAgent(t, name, func(map[string]any) (ar.Agent, error) { return a, nil })
				e.cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{Type: name}
				e.cfg.Agents["execution"] = dingconfig.AgentConfig{Type: name}
				switch role {
				case "memory":
					_, _ = e.runMemoryAgent(ctx, sub, t.TempDir(), "synthetic", &memoryRunTrace{itemID: itemID, kind: "dream"})
				case "a2a":
					sess, _ := a.StartSession(context.Background(), "")
					ex := &agentExecutor{sess: sess, agent: a, usageEngine: e, agentName: "test"}
					_, _ = ex.Execute(ctx, "synthetic")
				default:
					_, _ = e.runAgentTurn(ctx, sub, itemID, role, buildDirectiveOnlyProxyTurnInput(sub, "test_usage", "synthetic"), nil)
				}
				waitUsageIdle(t, e.store)
				result, err := e.store.TokenUsage(context.Background(), 1, "", time.Now())
				if err != nil || result.Totals.Turns != 1 || result.Totals.Running != 0 || result.Totals.Partial != 1 || result.Totals.Total.Value == nil || *result.Totals.Total.Value != 52 {
					t.Fatalf("lost silent turn: %+v %v", result, err)
				}
			})
		}
	}
}

func TestUsagePureCallbackDoesNotWaitForBusinessOrRegistryLocks(t *testing.T) {
	e, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	item := e.store.Item(itemID)
	e.registerExternalExecuteLease(&ExternalExecuteStart{ItemID: itemID, ExecID: "usage-exec", SubscriptionID: item.SubscriptionID, usageAgentName: "original", usageSubName: item.Subscription})
	srv := &Server{engine: e}
	body, _ := json.Marshal(map[string]any{"item_id": itemID, "exec_id": "usage-exec", "event": ar.Event{Type: ar.EventUsage, Usage: queuedSnapshot("t", 42, "running")}})
	e.store.mu.Lock()
	e.executionRegistryMu.Lock()
	done := make(chan error, 1)
	go func() {
		_, err := srv.handleInternalExecuteEvent(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/internal/execute/event", strings.NewReader(string(body))))
		done <- err
	}()
	select {
	case err := <-done:
		e.executionRegistryMu.Unlock()
		e.store.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		e.executionRegistryMu.Unlock()
		e.store.mu.Unlock()
		<-done
		t.Fatal("usage callback waited on business/registry lock")
	}
	waitUsageIdle(t, e.store)
}

func TestUsageDelayedSnapshotKeepsObservationDay(t *testing.T) {
	s := usageStore(t)
	yesterday := time.Now().Add(-25 * time.Hour)
	u := queuedSnapshot("delayed", 42, "completed")
	u.ObservedAt = yesterday
	s.usageWriter.enqueue("round", "sub", "synthetic", "proxy", "work", "", u)
	waitUsageIdle(t, s)
	result, err := s.TokenUsage(context.Background(), 7, "", time.Now())
	if err != nil || result.Totals.Turns != 1 || !result.Recent[0].Records[0].At.Equal(yesterday) {
		t.Fatalf("delayed timestamp: %+v %v", result, err)
	}
	today, err := s.TokenUsage(context.Background(), 1, "", time.Now())
	if err != nil || today.Totals.Turns != 0 {
		t.Fatalf("charged to delivery day: %+v %v", today, err)
	}
}

func TestUsageTerminalCallbackIsOptionalAndIdempotent(t *testing.T) {
	for _, valid := range []bool{true, false} {
		t.Run(fmt.Sprint(valid), func(t *testing.T) {
			e, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
			start, err := e.BeginExternalExecute(itemID, "synthetic task")
			if err != nil {
				t.Fatal(err)
			}
			var usage any = "invalid optional telemetry"
			if valid {
				usage = queuedSnapshot("terminal-only", 42, "completed")
			}
			body, _ := json.Marshal(map[string]any{"item_id": itemID, "exec_id": start.ExecID, "workspace": start.Workspace, "session_id": start.SessionID, "result": "synthetic result", "token_usage": usage})
			srv := &Server{engine: e}
			for i := 0; i < 2; i++ {
				if _, err := srv.handleInternalExecuteResult(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/internal/execute/result", strings.NewReader(string(body)))); err != nil {
					t.Fatalf("optional telemetry changed business completion: %v", err)
				}
			}
			waitUsageIdle(t, e.store)
			got, err := e.store.TokenUsage(context.Background(), 1, "", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			want := int64(0)
			if valid {
				want = 1
			}
			if got.Totals.Turns != want {
				t.Fatalf("terminal duplicate/missing usage: %+v", got)
			}
			if valid && got.Recent[0].Records[0].AgentName != start.usageAgentName {
				t.Fatal("lost frozen terminal attribution")
			}
		})
	}
}
