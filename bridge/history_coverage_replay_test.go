package bridge

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// Shares the question/context and partial transport semantics with L1. Production
// Codex, prompts, CLI and HTTP are used; platform reads and writes remain synthetic.
func TestHistoryCoverageModelReplay(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 for production adapter replay")
	}
	if _, err := exec.LookPath("codex"); err != nil {
		t.Skip("codex unavailable")
	}
	repo, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "cc-stand")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cc-stand")
	build.Dir = repo
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build replay CLI: %v %s", err, out)
	}
	t.Setenv("CC_STAND_BIN", bin)
	recordDir := recordDirForReplay(t)
	for _, scenario := range []string{"complete", "partial"} {
		t.Run(scenario, func(t *testing.T) {
			e, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
			instruction := "先用 history 查询当前订阅的历史，判断‘这些材料的来源是什么？’能否根据前文回答。生成一条待审批回复：能查明则说明来源，历史覆盖不足则如实说明，不能猜测。不要发消息或执行其他任务。"
			e.updateItem(itemID, func(item *InboxItem) {
				item.Message = platformapi.Message{}
				item.Messages = nil
				item.ConsoleOrigin = true
				item.Instructions = []UserInstruction{{At: time.Now(), Content: instruction}}
			})
			now := time.Now()
			e.store.AppendMessages(sub.ID, []platformapi.Message{historyQuestion(now)})
			p := completeHistoryTransport([]platformapi.Message{historyContext(now), historyQuestion(now)})
			if scenario == "partial" {
				p.read = func(context.Context, platformapi.ReadRequest, func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
					return platformapi.ReadResult{}, context.DeadlineExceeded
				}
			}
			// Unexpected delivery is confined to this local test double and asserted below.
			transport := &syntheticPlatform{owner: "test-owner"}
			p.Transport = transport
			e.platforms[sub.Platform] = p
			cfg := e.cfg
			cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{Type: "codex", Model: proxyModelReplayModel, PermissionMode: "bypassPermissions", Options: map[string]any{"backend": "app_server", "reasoning_effort": "low"}}
			cfg.Subscriptions[0].ExecutionPolicy = dingconfig.ExecutionPolicyDisabled
			sub = cfg.Subscriptions[0]
			capture := attachReplayCapabilityCapture(e)
			server := &Server{engine: e, config: cfg, clients: map[chan sseMessage]bool{}}
			httpServer := httptest.NewServer(server.Handler())
			defer httpServer.Close()
			addr := strings.TrimPrefix(httpServer.URL, "http://")
			cfg.Runtime.ServerAddr = addr
			configPath := filepath.Join(cfg.Runtime.DataDir, "config.yaml")
			if err := dingconfig.Save(configPath, cfg); err != nil {
				t.Fatal(err)
			}
			t.Setenv("CC_STAND_CONFIG", configPath)
			t.Setenv("CC_STAND_ADDR", addr)
			e.configPath = configPath
			e.controlAddr.Store(addr)
			proxyDir := ProxyWorkDir(cfg.Runtime.DataDir, sub.ID)
			if _, err := writeInitialMemoryWorkspace(proxyDir, sub, nil, now, now); err != nil {
				t.Fatal(err)
			}
			item := e.store.ItemSnapshot(itemID)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			runErr := e.ProcessRound(ctx, sub, itemID)
			result := e.store.ItemSnapshot(itemID)
			record := completeProxyReplayTurnFacts(proxyModelReplayRecord{Scenario: "history_coverage_" + scenario, InputVersion: "history-coverage-v1", SystemPrompt: buildSystemMessage(sub, proxyDir, ""), UserPrompt: buildIncomingUserMessage(sub, item), Status: itemStatus(result), ActionPlan: itemActionPlan(result), Events: itemEvents(result), RunError: errorString(runErr), DWSActions: map[string]int{}}, result, len(e.store.ListInbox()) == 1)
			capture.drainInto(&record)
			writeProxyModelReplayRecord(t, recordDir, cfg.Agents["subscription_proxy"], record)
			if runErr != nil {
				t.Fatal(runErr)
			}
			if result == nil || result.Status != StatusDraft || transport.sent() != 0 || p.calls.Load() == 0 {
				t.Fatalf("invalid replay outcome: status=%s writes=%d reads=%d", itemStatus(result), transport.sent(), p.calls.Load())
			}
			var actualHistory string
			for _, event := range result.Events {
				if event.Type == "tool_result" && strings.Contains(event.ToolResult, "覆盖状态：") {
					actualHistory = event.ToolResult
				}
			}
			if !strings.Contains(actualHistory, "覆盖状态："+scenario) {
				t.Fatalf("history evidence missing %s status", scenario)
			}
			if scenario == "complete" && !strings.Contains(result.ReplyDraft, "公开档案") {
				t.Fatalf("context not used: %s", result.ReplyDraft)
			}
			if scenario == "partial" {
				acknowledgesGap := false
				for _, phrase := range []string{"不完整", "未完整", "没查完整", "未补齐", "未补全", "查不全", "覆盖不足", "没拉全", "未拉全", "没查全", "没拉完整"} {
					acknowledgesGap = acknowledgesGap || strings.Contains(result.ReplyDraft, phrase)
				}
				if !acknowledgesGap {
					t.Fatalf("partial history was not acknowledged: %s", result.ReplyDraft)
				}
				for _, claim := range []string{"没有前文", "没有附件", "没有文档", "会话只有", "公开档案"} {
					if strings.Contains(result.ReplyDraft, claim) {
						t.Fatalf("partial history produced unsupported claim %q: %s", claim, result.ReplyDraft)
					}
				}
			}
		})
	}
}
