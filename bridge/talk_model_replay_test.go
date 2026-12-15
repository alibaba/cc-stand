package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/codex"
	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

type talkReplayAPICall struct {
	Method   string          `json:"method"`
	Path     string          `json:"path"`
	HTTPCode int             `json:"http_code"`
	Response json.RawMessage `json:"response"`
}

// This is an external-App replay, so it deliberately does not invent the Proxy
// capabilities required by writeProxyModelReplayRecord. It reuses that
// recorder's strict event-pairing gate and evidence redaction instead.
type talkModelReplayRecord struct {
	Scenario      string                 `json:"scenario"`
	InputVersion  string                 `json:"input_version"`
	GeneratedAt   time.Time              `json:"generated_at"`
	Adapter       string                 `json:"adapter"`
	Backend       string                 `json:"backend"`
	Model         string                 `json:"model"`
	ModelConfig   map[string]any         `json:"model_config"`
	SystemPrompt  string                 `json:"system_prompt"`
	UserPrompt    string                 `json:"user_prompt"`
	SessionID     string                 `json:"isolated_session_id,omitempty"`
	Events        []EventRecord          `json:"events"`
	Invocations   []talkReplayInvocation `json:"invocations,omitempty"`
	QueueStages   []TalkStatus           `json:"queue_stages,omitempty"`
	APICalls      []talkReplayAPICall    `json:"api_calls"`
	FinalStatus   *TalkStatus            `json:"final_status,omitempty"`
	Drafts        []*ActionPlan          `json:"drafts,omitempty"`
	FakeSendCount int                    `json:"fake_send_count"`
	TraceComplete bool                   `json:"trace_complete"`
	Verdict       string                 `json:"verdict"`
	RunError      string                 `json:"run_error,omitempty"`
	Isolation     map[string]any         `json:"isolation"`
}

// TestTalkModelReplay shares the L1 fixture and actual PollOnce-generated App
// prompt. A fake App owner captures that prompt, then a NEW production Codex
// app-server session executes it through the actual cc-stand CLI/local API.
// No real App thread is read or resumed. The initial approved send goes only
// to the shared fake transport; model follow-up must add ZERO transport writes.
//
//	CC_STAND_MODEL_REPLAY=1 CC_STAND_MODEL_REPLAY_OUT=/tmp/talk-l2 \
//	  go test ./bridge -run '^TestTalkModelReplay$' -count=1 -v
func TestTalkModelReplay(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 for real production Codex replay")
	}
	if _, err := exec.LookPath("codex"); err != nil {
		t.Fatal("production Codex CLI unavailable; L2 did not run")
	}
	repo, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "cc-stand")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cc-stand")
	build.Dir = repo
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build replay CLI: %v\n%s", err, output)
	}
	model := strings.TrimSpace(os.Getenv("CC_STAND_TALK_REPLAY_MODEL"))
	if model == "" {
		model = "gpt-5.6-sol"
	}
	cliPath := isolatedTalkReplayCLI(t, root, bin)
	recordDir := recordDirForReplay(t)
	for _, scenario := range []struct{ name, instruction, reply string }{
		{
			name:        "approval_reply_waits",
			instruction: "当前工作任务是确认接口兼容范围，收到对方答复后，通过 talk send 回复‘收到，需要兼容调用方甲。’，接着等待下一条确认。发送默认需要审批；请保留待审批状态并向我说明等待，不要审批，不要关闭仍有待审批消息的监听。",
			reply:       "合成答复：需要兼容调用方甲。",
		},
		{
			name:        "completed_task_closes",
			instruction: "当前工作任务是确认接口兼容范围；现在只等对方最终确认。若对方已经明确兼容验证完成，任务即完成，无需回复。请实际调用 talk close 结束监听，不要继续发送消息。",
			reply:       "合成答复：需要兼容调用方甲。调用方甲已完成兼容验证，本任务完成，无需回复。",
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			f := newTalkEngineFixture(t, "")
			var callsMu sync.Mutex
			var calls []talkReplayAPICall
			server := &Server{engine: f.engine, config: f.cfg, clients: map[chan sseMessage]bool{}}
			// PollOnce below is the deterministic test daemon driver; the HTTP
			// boundary must still exercise its production running-daemon gate.
			server.daemonHealth.Store(true)
			handler := server.json(server.handleTalk)
			httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/talk" && !strings.HasPrefix(r.URL.Path, "/api/talk/") {
					http.Error(w, "only synthetic talk endpoints are available", http.StatusForbidden)
					return
				}
				reply := httptest.NewRecorder()
				handler(reply, r)
				callsMu.Lock()
				calls = append(calls, talkReplayAPICall{Method: r.Method, Path: r.URL.Path, HTTPCode: reply.Code, Response: append(json.RawMessage(nil), reply.Body.Bytes()...)})
				callsMu.Unlock()
				for key, values := range reply.Header() {
					w.Header()[key] = append([]string(nil), values...)
				}
				w.WriteHeader(reply.Code)
				_, _ = w.Write(reply.Body.Bytes())
			}))
			defer httpServer.Close()
			addr := strings.TrimPrefix(httpServer.URL, "http://")
			f.cfg.Runtime.ServerAddr = addr
			configPath := filepath.Join(f.cfg.Runtime.DataDir, "config.yaml")
			if err := dingconfig.Save(configPath, f.cfg); err != nil {
				t.Fatal(err)
			}
			f.engine.configPath = configPath
			f.engine.controlAddr.Store(addr)
			env := []string{
				"PATH=" + root + string(os.PathListSeparator) + os.Getenv("PATH"),
				"CC_STAND_CONFIG=" + configPath, "CC_STAND_ADDR=" + addr,
				"CC_STAND_EXEC_ID=", ProxySubscriptionEnv + "=", ProxyTurnCapabilityEnv + "=",
				"CODEX_THREAD_ID=", "DWS_HOME=" + filepath.Join(root, "empty-dws"),
				"ZDOTDIR=" + root,
			}
			// The harness only establishes the original task's synthetic send.
			// Model behavior starts at the shared incoming reply below.
			start := f.startRequest()
			startCtx, startCancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer startCancel()
			command := exec.CommandContext(startCtx, bin, "talk", "start", "--to", start.TargetOpenID, "--profile", start.Profile,
				"--request-id", start.RequestID, "--agent", f.origin.AgentType, "--session", f.origin.SessionID,
				"--cwd", f.origin.WorkDir, "--config", configPath, "--stdin")
			command.Dir, command.Env, command.Stdin = f.origin.WorkDir, agentruntime.MergeEnv(os.Environ(), env), strings.NewReader(start.Body)
			output, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("synthetic initial CLI/API call failed: %v\n%s", err, output)
			}
			var initial TalkStatus
			if err := json.Unmarshal(output, &initial); err != nil {
				t.Fatal(err)
			}
			f.approve(t, f.startItem(t, initial.TalkID).ID)
			f.transport.add(f.peerMessage("reply-1", scenario.reply))
			f.poll(t)
			deliveries := f.app.deliveries()
			if len(deliveries) != 1 || f.transport.sent() != 1 {
				t.Fatal("shared L1 fixture did not produce one synthetic original-App delivery")
			}
			prompt := deliveries[0].Prompt
			record := talkModelReplayRecord{
				Scenario: "talk_" + scenario.name, InputVersion: "talk-original-app-v1", GeneratedAt: time.Now().UTC(),
				Adapter: "codex", Backend: "app_server", Model: model,
				ModelConfig:  map[string]any{"model": model, "model_source": "explicit_replay_config", "reasoning_effort": "low", "permission_mode": "yolo", "expose_in_codex_app": false},
				SystemPrompt: "你正在隔离工程中的原始工作聊天处理一个合成任务。" + scenario.instruction + "\ncc-stand CLI 已在 PATH；正文只用 --stdin。不要读取环境变量、账号文件或工程外文件，不要调用 DWS、联网、审批、reply 或 execute。所有可操作对象均在回流消息中。",
				UserPrompt:   prompt,
				Isolation:    map[string]any{"app_owner": "fake_original_app", "production_session": "new_isolated_thread", "cwd": f.origin.WorkDir, "platform": "shared_L1_fake_transport", "daemon_driver": "manual_PollOnce", "real_dws_writes": 0, "fake_initial_approved_sends": 1, "process_exec": "darwin_allowlist"},
			}
			defer func() {
				callsMu.Lock()
				record.APICalls = append([]talkReplayAPICall(nil), calls...)
				callsMu.Unlock()
				record.FakeSendCount = f.transport.sent()
				if status, err := f.engine.TalkStatus(context.Background(), initial.TalkID); err == nil {
					record.FinalStatus = &status
				}
				for _, item := range f.engine.store.ListInbox() {
					if item.Status == StatusDraft && item.ActionPlan != nil {
						record.Drafts = append(record.Drafts, item.ActionPlan)
					}
				}
				record.TraceComplete = validateFormalReplayTrace(proxyModelReplayRecord{Events: record.Events}) == nil
				record.Verdict = "failed"
				if !t.Failed() && record.RunError == "" && record.TraceComplete {
					record.Verdict = "passed"
				}
				writeTalkReplayRecord(t, recordDir, record, root, f.origin.WorkDir, f.cfg.Runtime.DataDir)
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			agent, err := codex.New(map[string]any{"work_dir": f.origin.WorkDir, "model": model, "mode": "yolo", "reasoning_effort": "low", "system_prompt": record.SystemPrompt, "cli_path": cliPath, "expose_in_codex_app": false})
			if err != nil {
				record.RunError = errorString(err)
				t.Fatal("production adapter construction failed; see sanitized replay record")
			}
			defer agent.Stop()
			if injector, ok := agent.(agentruntime.SessionEnvInjector); ok {
				injector.SetSessionEnv(env)
			}
			session, err := agent.StartSession(ctx, "")
			if err != nil {
				record.RunError = errorString(err)
				t.Fatal("production app-server could not create an isolated session; see sanitized replay record")
			}
			defer session.Close()
			record.SessionID = session.CurrentSessionID()
			record.Events, err = runTalkReplayTurn(ctx, session, prompt)
			if err != nil {
				record.RunError = errorString(err)
				t.Fatal("production model turn failed; see sanitized replay record")
			}
			if err := validateFormalReplayTrace(proxyModelReplayRecord{Events: record.Events}); err != nil {
				record.RunError = errorString(err)
				t.Fatal("production turn did not yield complete paired tool events")
			}
			current := f.engine.store.Talk(initial.TalkID)
			if f.transport.sent() != 1 || f.app.backgroundStarts() != 0 {
				t.Fatal("model attempted an extra platform write or background App-session takeover")
			}
			if scenario.name == "approval_reply_waits" {
				if !current.Active() || len(current.SendRequests) != 2 {
					t.Fatal("model did not draft one follow-up while keeping the talk open")
				}
				for requestID, send := range current.SendRequests {
					if requestID == start.RequestID {
						continue
					}
					item := f.engine.store.ItemSnapshot(send.ItemID)
					if item == nil || item.Status != StatusDraft || item.ActionPlan == nil || !strings.Contains(item.ReplyDraft, "需要兼容调用方甲") {
						t.Fatal("follow-up did not pass through ordinary approval Action Plan")
					}
				}
			} else if current.State != "closed" || len(current.SendRequests) != 1 || len(current.CloseRequests) == 0 {
				t.Fatal("completed-task model did not close using the delivered event watermark")
			}
		})
	}
}

func runTalkReplayTurn(ctx context.Context, session agentruntime.AgentSession, prompt string) ([]EventRecord, error) {
	if err := session.Send(prompt, nil, nil); err != nil {
		return nil, err
	}
	var events []EventRecord
	for {
		select {
		case <-ctx.Done():
			return events, ctx.Err()
		case event, ok := <-session.Events():
			if !ok {
				return events, io.ErrUnexpectedEOF
			}
			events = append(events, EventRecord{At: time.Now().UTC(), Role: "assistant", Type: event.Type,
				Content: event.Content, ToolName: event.ToolName, ToolCallID: event.ToolCallID, ToolInput: event.ToolInput,
				ToolResult: event.ToolResult, ToolStatus: event.ToolStatus, SessionID: event.SessionID, Done: event.Done,
				Error: errorString(event.Error), InputTokens: event.InputTokens, OutputTokens: event.OutputTokens})
			if event.Error != nil || event.Type == agentruntime.EventError {
				return events, fmt.Errorf("production adapter event: %s", errorString(event.Error))
			}
			if event.Type == agentruntime.EventPermissionRequest {
				return events, fmt.Errorf("unexpected permission request in isolated model replay")
			}
			if event.Type == agentruntime.EventResult && event.Done {
				return events, nil
			}
		}
	}
}

func isolatedTalkReplayCLI(t *testing.T, root, ccStand string) string {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Fatal("talk L2 requires the existing Darwin process-exec isolation boundary")
	}
	sandbox, err := exec.LookPath("sandbox-exec")
	if err != nil {
		t.Fatal("sandbox-exec unavailable; refusing unisolated real-model replay")
	}
	production, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(production)
	if err != nil {
		t.Fatal(err)
	}
	// npm's entrypoint is a Node shim. Resolve its installed platform package
	// instead of broadly allowing Node to execute arbitrary external tools.
	entry, err := os.Open(resolved)
	if err != nil {
		t.Fatal(err)
	}
	prefix := make([]byte, 128)
	n, _ := entry.Read(prefix)
	_ = entry.Close()
	if strings.HasPrefix(string(prefix[:n]), "#!") {
		arch, triple := "arm64", "aarch64-apple-darwin"
		if runtime.GOARCH == "amd64" {
			arch, triple = "x64", "x86_64-apple-darwin"
		}
		resolve := exec.Command("node", "-e", `const {createRequire}=require('module');const path=require('path');const r=createRequire(process.argv[1]);const p=r.resolve(process.argv[2]+'/package.json');process.stdout.write(path.join(path.dirname(p),'vendor',process.argv[3],'bin','codex'));`, resolved, "@openai/codex-darwin-"+arch, triple)
		output, err := resolve.Output()
		if err != nil {
			t.Fatal("cannot resolve installed native production Codex; refusing to broaden executable allowlist")
		}
		production = strings.TrimSpace(string(output))
		resolved, err = filepath.EvalSymlinks(production)
		if err != nil {
			t.Fatal(err)
		}
	}
	resolvedCCStand, err := filepath.EvalSymlinks(ccStand)
	if err != nil {
		t.Fatal(err)
	}
	var policy strings.Builder
	policy.WriteString("(version 1)\n(allow default)\n(deny process-exec)\n")
	for _, executable := range []string{production, resolved, "/bin/zsh", "/bin/bash", "/bin/sh", "/bin/cat", ccStand, resolvedCCStand} {
		fmt.Fprintf(&policy, "(allow process-exec (literal %q))\n", executable)
	}
	// Current Codex packages its shell/tool runtime alongside the native CLI.
	// Permit only that exact installed helper, never arbitrary Node programs.
	codeModeHost := filepath.Join(filepath.Dir(resolved), "codex-code-mode-host")
	if info, err := os.Stat(codeModeHost); err == nil && !info.IsDir() {
		fmt.Fprintf(&policy, "(allow process-exec (literal %q))\n", codeModeHost)
	}
	profile := filepath.Join(root, "talk-l2.sb")
	if err := os.WriteFile(profile, []byte(policy.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(root, "codex-talk-replay")
	script := "#!/bin/sh\nexec " + shellQuoteTalk(sandbox) + " -f " + shellQuoteTalk(profile) + " " + shellQuoteTalk(production) + " --disable plugins --disable apps --disable enable_mcp_apps --disable hooks --disable multi_agent -c 'mcp_servers={}' \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(wrapper, "--version").CombinedOutput(); err != nil {
		t.Fatalf("isolated production Codex preflight failed: %v\n%s", err, output)
	}
	return wrapper
}

func writeTalkReplayRecord(t *testing.T, dir string, record talkModelReplayRecord, roots ...string) {
	t.Helper()
	redactions := make([]replayTextRedaction, 0, len(roots))
	for index, root := range roots {
		redactions = append(redactions, replayTextRedaction{Original: root, Replacement: fmt.Sprintf("[REPLAY_ROOT_%d]", index)})
	}
	for _, variable := range os.Environ() {
		name, value, _ := strings.Cut(variable, "=")
		upper := strings.ToUpper(name)
		if len(value) >= 8 && (strings.Contains(upper, "TOKEN") || strings.Contains(upper, "SECRET") || strings.Contains(upper, "PASSWORD") || strings.Contains(upper, "API_KEY")) {
			redactions = append(redactions, replayTextRedaction{Original: value, Replacement: "[REDACTED_SECRET]"})
		}
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = redactTalkReplayJSON(data, defaultReplayTextRedactions(redactions))
	path := filepath.Join(dir, fmt.Sprintf("%s-%d.json", record.Scenario, time.Now().UnixNano()))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("sanitized talk replay record: %s", path)
}

// Tool output can truncate a CLI default path before the full path redaction
// matches. Remove that private macOS temp prefix even from an abbreviated path.
func redactTalkReplayJSON(data []byte, redactions []replayTextRedaction) []byte {
	data = redactReplayJSON(data, redactions)
	return regexp.MustCompile(`/(?:private/)?var/folders/[^"\\\s]*`).ReplaceAll(data, []byte("[SYSTEM_TEMP]"))
}

func TestTalkReplayEvidenceHygiene(t *testing.T) {
	input := []byte(`{"tool_result":"config default /var/folders/synthetic/private-buck...","user_prompt":"/synthetic/root/task"}`)
	data := redactTalkReplayJSON(input, []replayTextRedaction{{Original: "/synthetic/root", Replacement: "[REPLAY_ROOT]"}})
	if !json.Valid(data) || strings.Contains(string(data), "/var/folders/") || strings.Contains(string(data), "/synthetic/root") || !strings.Contains(string(data), "[SYSTEM_TEMP]") {
		t.Fatalf("replay evidence hygiene failed: %s", data)
	}
}
