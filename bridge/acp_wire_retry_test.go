package bridge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/agent/acpsession"
	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/acptest"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func TestACPRetrySubprocess(t *testing.T) { acptest.Run() }

type wireRetryAgent struct {
	*stubAgent
	cfg acpsession.Config
}

func (a *wireRetryAgent) StartSession(ctx context.Context, id string) (agentruntime.AgentSession, error) {
	return acpsession.NewSession(ctx, a.cfg, id)
}

func TestACPWireInitializeAndPromptRetryBudgetsAreIndependent(t *testing.T) {
	root := t.TempDir()
	record := filepath.Join(root, "requests.jsonl")
	faultPath := filepath.Join(root, "faults.json")
	data, err := json.Marshal(map[string][]acptest.Fault{
		"initialize":     {{Code: -32603, Bare: true}},
		"session/prompt": {{Code: 500, ToolStatus: "completed"}, {Code: -32603}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(faultPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	agent := &wireRetryAgent{stubAgent: &stubAgent{}, cfg: acpsession.Config{
		Command: os.Args[0], WorkDir: root,
		Args: func(_, _ string) []string {
			return []string{"-test.run=^TestACPRetrySubprocess$", "--", acptest.Marker}
		},
		Env: agentruntime.MergeEnv(os.Environ(), []string{"CC_STAND_ACP_RECORD=" + record, "ACP_TEST_FAULTS_FILE=" + faultPath}),
	}}
	engine, sub := newRoundTestEngine(t, agent)
	t.Cleanup(engine.ResetRuntimes)
	item := newRoundItem(sub, []platformapi.Message{testMessage("m1", "ORIGINAL_TASK")}, nil)
	if err := engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	if err := engine.ProcessRound(t.Context(), sub, item.ID); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, request := range acptest.Read(t, record) {
		counts[request.Method]++
	}
	if counts["initialize"] != 2 || counts["session/new"] != 1 || counts["session/prompt"] != 3 {
		t.Fatalf("requests=%v", counts)
	}
	got := engine.store.ItemSnapshot(item.ID)
	if got.ACPPromptRecoveryCount != 2 || got.DeliveredMsgCount != 1 {
		t.Fatal("retry budgets/cursor changed")
	}
	controls, tools := 0, 0
	for _, event := range got.Events {
		if event.Control != "" {
			controls++
		}
		if event.Type == agentruntime.EventToolResult {
			tools++
		}
		if event.Error != "" || strings.Contains(event.Content, "synthetic-private") {
			t.Fatalf("unsafe/error event=%#v", event)
		}
	}
	if controls != 5 || tools != 1 {
		t.Fatalf("controls=%d tool results=%d", controls, tools)
	}
}
