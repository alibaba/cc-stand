package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// Same multipart input and synthetic PNG as L1; no real IM dependencies/writes.
func TestConsoleImageModelReplay(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 for production image replay")
	}
	if _, err := exec.LookPath("codex"); err != nil {
		t.Fatal("codex is unavailable")
	}
	repoDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("CC_STAND_BIN") == "" {
		bin := filepath.Join(t.TempDir(), "cc-stand")
		build := exec.Command("go", "build", "-o", bin, "./cmd/cc-stand")
		build.Dir = repoDir
		if output, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build replay CLI: %v\n%s", err, output)
		}
		t.Setenv("CC_STAND_BIN", bin)
	}
	for _, scenario := range consoleImageScenarios {
		t.Run(scenario.name, func(t *testing.T) {
			engine, _ := newRoundTestEngine(t, &stubAgent{})
			engine.skipProactiveProcessingForTest = true
			cfg := engine.cfg
			cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{
				Type: "codex", Model: proxyModelReplayModel, PermissionMode: "default",
				Options: map[string]any{"backend": "app_server", "reasoning_effort": "low", "expose_in_codex_app": false},
			}
			cfg.Subscriptions[0].ExecutionPolicy = dingconfig.ExecutionPolicyDisabled
			calls := filepath.Join(t.TempDir(), "dws-calls")
			engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinRecordingCalls(t, calls)})
			server := mustNewServer(t, "", cfg, engine)
			httpServer := httptest.NewServer(server.Handler())
			defer httpServer.Close()
			addr := strings.TrimPrefix(httpServer.URL, "http://")
			cfg.Runtime.ServerAddr = addr
			engine.controlAddr.Store(addr)
			configPath := filepath.Join(cfg.Runtime.DataDir, "config.yaml")
			if err := dingconfig.Save(configPath, cfg); err != nil {
				t.Fatal(err)
			}
			engine.configPath = configPath
			t.Setenv("CC_STAND_CONFIG", configPath)
			t.Setenv("CC_STAND_ADDR", addr)
			sub := cfg.Subscriptions[0]
			proxyDir := ProxyWorkDir(cfg.Runtime.DataDir, sub.ID)
			now := time.Now()
			if _, err := writeInitialMemoryWorkspace(proxyDir, sub, nil, now, now); err != nil {
				t.Fatal(err)
			}
			recorder := httptest.NewRecorder()
			data := consoleTestImage(t)
			server.Handler().ServeHTTP(recorder, consoleUploadRequest(t, "/api/subscriptions/"+sub.ID+"/agent", scenario.content, data))
			if recorder.Code != http.StatusOK {
				t.Fatal(recorder.Body.String())
			}
			var item InboxItem
			if err := json.Unmarshal(recorder.Body.Bytes(), &item); err != nil {
				t.Fatal(err)
			}
			capture := attachReplayCapabilityCapture(engine)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			runErr := engine.ProcessRound(ctx, sub, item.ID)
			result := engine.store.ItemSnapshot(item.ID)
			record := completeProxyReplayTurnFacts(proxyModelReplayRecord{
				Scenario: "console_image_" + scenario.name, InputVersion: "console-image-input-v1",
				SystemPrompt: buildSystemMessage(sub, proxyDir, ""), UserPrompt: buildIncomingUserMessage(sub, &item),
				Status: itemStatus(result), ReplyDraft: itemReplyDraft(result), ActionPlan: itemActionPlan(result), Events: itemEvents(result),
				RunError: errorString(runErr), DWSActions: replayDWSCommandCounts(t, calls),
				ModelConfig: map[string]any{"image_sha256": fmt.Sprintf("%x", sha256.Sum256(data)), "image_count": 1},
			}, result, len(engine.store.ListInbox()) == 1)
			capture.drainInto(&record)
			writeProxyModelReplayRecord(t, recordDirForReplay(t), cfg.Agents["subscription_proxy"], record,
				replayTextRedaction{Original: cfg.Runtime.DataDir, Replacement: "[REPLAY_ROOT]"},
				replayTextRedaction{Original: repoDir, Replacement: "[REPOSITORY_ROOT]"})
			if runErr != nil {
				t.Fatal(runErr)
			}
			if result == nil || result.ActionPlan != nil || result.SentAt != nil || len(result.AllMessages()) != 0 || len(record.DWSActions) != 0 {
				t.Fatal("image replay produced an external action or an IM message")
			}
			output := result.ReplyDraft
			for _, event := range result.Events {
				if event.Role != "user" {
					output += event.Content
				}
			}
			if !strings.Contains(output, "红") && !strings.Contains(strings.ToLower(output), "red") {
				t.Fatalf("model did not identify the synthetic image color: %s", output)
			}
		})
	}
}
