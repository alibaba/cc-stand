package bridge

import (
	"context"
	"errors"
	"testing"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
)

type failedReleaseAgent struct{ *startBoundEnvAgent }

func (a *failedReleaseAgent) StartSession(ctx context.Context, id string) (agentruntime.AgentSession, error) {
	s, err := a.startBoundEnvAgent.StartSession(ctx, id)
	if err != nil {
		return nil, err
	}
	return failedReleaseSession{s}, nil
}

type failedReleaseSession struct{ agentruntime.AgentSession }

func (s failedReleaseSession) Close() error {
	_ = s.AgentSession.Close()
	return errors.New("synthetic cleanup failure")
}

func TestProxyReleaseFailurePreservesResultAndBlocksReplacement(t *testing.T) {
	a := &failedReleaseAgent{&startBoundEnvAgent{stubAgent: &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "completed" }}}}}}
	e, sub := newRoundTestEngine(t, a)
	seedTurnOutputItem(t, e, "synthetic")
	result, err := e.runAgentTurn(context.Background(), sub, "synthetic", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "finish"), nil)
	if err != nil || result != "completed" {
		t.Fatalf("completed result lost: %q %v", result, err)
	}
	_, err = e.runAgentTurn(context.Background(), sub, "synthetic-next", "proxy", buildDirectiveOnlyProxyTurnInput(sub, "test_task", "next"), nil)
	if !errors.Is(err, errNotDelivered) {
		t.Fatalf("replacement not fenced: %v", err)
	}
	if a.promptCount() != 1 || len(a.startedSessionIDs()) != 1 {
		t.Fatal("completed task replayed or competing session started")
	}
	if e.store.Session(e.runtimeKey(sub, "proxy")) != "stub-session" {
		t.Fatal("persisted session identity lost")
	}
}

func TestProxyReleaseIgnoresCheckpointAndExecutionKeepsSession(t *testing.T) {
	for _, role := range []string{"proxy", "execution"} {
		t.Run(role, func(t *testing.T) {
			a := &startBoundEnvAgent{stubAgent: &stubAgent{behaviors: []stubBehavior{{respond: func(string) string { return "final" }, midTurnCheckpoint: true}}}}
			e, sub := newRoundTestEngine(t, a)
			seedTurnOutputItem(t, e, "synthetic")
			result, err := e.runAgentTurn(context.Background(), sub, "synthetic", role, buildDirectiveOnlyProxyTurnInput(sub, "test_task", "finish"), nil)
			if err != nil || result != "final" {
				t.Fatalf("checkpoint ended turn: %q %v", result, err)
			}
			rt, _, err := e.runtimeFor(sub, role)
			if err != nil {
				t.Fatal(err)
			}
			rt.mu.Lock()
			retained := rt.session != nil
			rt.mu.Unlock()
			if retained != (role == "execution") {
				t.Fatalf("%s retained=%v", role, retained)
			}
			e.ResetRuntimes()
		})
	}
}
