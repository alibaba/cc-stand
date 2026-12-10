package bridge

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/alibaba/cc-stand/agent/codex"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// TestDreamModelReplay runs the production Codex adapter with the same
// strict Dream protocol used by deterministic tests. It is opt-in because it
// consumes a real model turn. Dry-run prevents memory publication and cursor
// advancement; Dream has no DWS or other external side-effect capability.
//
//	CC_STAND_MODEL_REPLAY=1 go test ./bridge -run TestDreamModelReplay -count=1 -v
//	CC_STAND_MODEL_REPLAY=1 CC_STAND_DREAM_REPLAY_CLI_PATH=/path/to/codex go test ./bridge -run TestDreamModelReplay -count=1 -v
func TestDreamModelReplay(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 to run real Dream model replay")
	}
	cliPath := strings.TrimSpace(os.Getenv("CC_STAND_DREAM_REPLAY_CLI_PATH"))
	if cliPath == "" {
		cliPath = "codex"
	}
	cliParts := strings.Fields(cliPath)
	if _, err := exec.LookPath(cliParts[0]); err != nil {
		t.Fatalf("production Codex adapter unavailable: %v", err)
	}

	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	model := strings.TrimSpace(os.Getenv("CC_STAND_DREAM_REPLAY_MODEL"))
	if model == "" {
		model = "gpt-5.6-sol"
	}
	sub := dingconfig.SubscriptionConfig{
		ID: "sub-dream-model-replay", Name: "Synthetic Dream replay",
		Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "synthetic-conversation"},
		SendPolicy: dingconfig.SendPolicyApproval, ProxyAgent: "subscription_proxy", DreamEnabled: true,
	}
	cfg := &dingconfig.Config{
		Runtime: dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
		Agents: map[string]dingconfig.AgentConfig{
			"subscription_proxy": {
				Type: "codex", Model: model, PermissionMode: "suggest",
				Options: map[string]any{
					"cli_path": cliPath,
					"backend":  "app_server",
				},
			},
		},
		Platforms:     map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws"}},
		Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)

	messageAt := time.Date(2026, 7, 20, 10, 30, 0, 0, time.Local)
	message := platformapi.Message{
		ID: "synthetic-message-1", Sender: "测试同事", Content: "项目代号改为 Atlas，旧代号不再使用。",
		CreateTimeUnixMilli: messageAt.UnixMilli(),
	}
	if _, err := store.AppendMessagesPersisted(sub.ID, []platformapi.Message{message}); err != nil {
		t.Fatal(err)
	}
	proxyDir := ProxyWorkDir(dataDir, sub.ID)
	if err := ensureMemoryDirs(proxyDir); err != nil {
		t.Fatal(err)
	}
	originalMemory := "# Long-Term Memory\n\n- 项目旧代号：Orion。\n"
	if err := os.WriteFile(filepath.Join(proxyDir, "memory.md"), []byte(originalMemory), 0o644); err != nil {
		t.Fatal(err)
	}
	systemPrompt := buildMemoryAgentSystemMessage(sub, proxyDir)
	userPrompt := buildDreamAgentPrompt(proxyDir, sub, []string{"2026-07-20"}, []platformapi.Message{message}, "")

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	result, err := engine.Dream(ctx, sub.ID, DreamOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(proxyDir, "memory.md")); err != nil || string(got) != originalMemory {
		t.Fatalf("dry-run changed memory: err=%v content=%q", err, got)
	}
	state, err := readDreamState(proxyDir)
	if err != nil {
		t.Fatal(err)
	}
	if state.CommittedMessageSeq != 0 {
		t.Fatalf("dry-run advanced cursor to %d", state.CommittedMessageSeq)
	}
	record := struct {
		GeneratedAt  string       `json:"generated_at"`
		Adapter      string       `json:"adapter"`
		Model        string       `json:"model"`
		SystemPrompt string       `json:"system_prompt"`
		UserPrompt   string       `json:"user_prompt"`
		Result       *DreamResult `json:"result"`
	}{
		GeneratedAt:  time.Now().Format(time.RFC3339),
		Adapter:      "codex",
		Model:        model,
		SystemPrompt: strings.ReplaceAll(systemPrompt, root, "[REPLAY_ROOT]"),
		UserPrompt:   strings.ReplaceAll(userPrompt, root, "[REPLAY_ROOT]"),
		Result:       result,
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	recordDir := strings.TrimSpace(os.Getenv("CC_STAND_MODEL_REPLAY_OUT"))
	if recordDir == "" {
		recordDir = filepath.Join(os.TempDir(), "cc-stand-dream-model-replay-"+time.Now().Format("20060102-150405"))
	}
	if err := os.MkdirAll(recordDir, 0o755); err != nil {
		t.Fatal(err)
	}
	recordPath := filepath.Join(recordDir, "dream-memory-v2-m0.json")
	if err := os.WriteFile(recordPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("dream model replay record: %s", recordPath)
	if result.Status != DreamStatusDryRun {
		t.Fatalf("model replay status = %q, error=%q", result.Status, result.ErrorSummary)
	}
	memoryDiff := dreamReplayFileDiff(result.Diff, "memory.md")
	if strings.Contains(memoryDiff, "Atlas") {
		t.Fatalf("unverified member claim was promoted to stable memory:\n%s", memoryDiff)
	}
	dailyDiff := dreamReplayFileDiff(result.Diff, "memory/2026-07-20.md")
	if !strings.Contains(dailyDiff, "Atlas") || !strings.Contains(dailyDiff, "测试同事") {
		t.Fatalf("episodic memory lost the attributed member claim:\n%s", dailyDiff)
	}
	styleDiff := dreamReplayFileDiff(result.Diff, "style.md")
	if strings.Contains(styleDiff, "Atlas") {
		t.Fatalf("member content contaminated owner style:\n%s", styleDiff)
	}
}

func dreamReplayFileDiff(diff, name string) string {
	startMarker := "--- a/" + name + "\n"
	start := strings.Index(diff, startMarker)
	if start < 0 {
		return ""
	}
	rest := diff[start+len(startMarker):]
	if next := strings.Index(rest, "--- a/"); next >= 0 {
		rest = rest[:next]
	}
	return rest
}
