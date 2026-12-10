package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/codex"
	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

type talkReplayInvocation struct {
	Prompt string        `json:"prompt"`
	Events []EventRecord `json:"events"`
}

// The production model retains one isolated session across the busy turn and
// consumption. Queue/turn receipts belong to the shared L1 fake App owner;
// this replay does not write to the real Desktop Queue or real DWS.
func TestTalkQueuedModelReplay(t *testing.T) {
	if os.Getenv("CC_STAND_MODEL_REPLAY") != "1" {
		t.Skip("set CC_STAND_MODEL_REPLAY=1 for the production Codex queued-turn replay")
	}
	repo, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "cc-stand")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cc-stand")
	build.Dir = repo
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build replay CLI: %v\n%s", err, out)
	}
	cli := isolatedTalkReplayCLI(t, root, bin)
	model := strings.TrimSpace(os.Getenv("CC_STAND_TALK_REPLAY_MODEL"))
	if model == "" {
		model = "gpt-5.6-sol"
	}
	f, queue := newTalkQueueFixture(t)
	var callsMu sync.Mutex
	var calls []talkReplayAPICall
	statusEntered, releaseStatus := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseStatus) }) }
	defer release()
	var gateStatus atomic.Bool
	server := &Server{engine: f.engine, config: f.cfg, clients: map[chan sseMessage]bool{}}
	server.daemonHealth.Store(true)
	handler := server.json(server.handleTalk)
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/talk" && !strings.HasPrefix(r.URL.Path, "/api/talk/") {
			http.Error(w, "synthetic talk endpoints only", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodGet && gateStatus.CompareAndSwap(true, false) {
			close(statusEntered)
			select {
			case <-releaseStatus:
			case <-r.Context().Done():
				return
			}
		}
		reply := httptest.NewRecorder()
		handler(reply, r)
		callsMu.Lock()
		calls = append(calls, talkReplayAPICall{Method: r.Method, Path: r.URL.Path, HTTPCode: reply.Code, Response: append(json.RawMessage(nil), reply.Body.Bytes()...)})
		callsMu.Unlock()
		for k, values := range reply.Header() {
			w.Header()[k] = append([]string(nil), values...)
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
	env := []string{"PATH=" + root + string(os.PathListSeparator) + os.Getenv("PATH"), "CC_STAND_CONFIG=" + configPath, "CC_STAND_ADDR=" + addr,
		"CC_STAND_EXEC_ID=", ProxySubscriptionEnv + "=", ProxyTurnCapabilityEnv + "=", "CODEX_THREAD_ID=", "DWS_HOME=" + filepath.Join(root, "empty-dws"), "ZDOTDIR=" + root}
	record := talkModelReplayRecord{Scenario: "talk_queued_completed_task_closes", InputVersion: "talk-original-app-queue-v1", GeneratedAt: time.Now().UTC(),
		Adapter: "codex", Backend: "app_server", Model: model,
		ModelConfig:  map[string]any{"model": model, "reasoning_effort": "low", "permission_mode": "yolo", "expose_in_codex_app": false},
		SystemPrompt: "你在隔离工程的原始工作聊天中验证合成任务。按每轮指令操作；cc-stand 在 PATH，所有来源参数必须保持原样。只允许 talk status 和任务完成后的 talk close。不要联网、审批、发消息、读取环境变量或账号文件，不要使用 DWS、reply、execute。",
		Isolation:    map[string]any{"app_owner": "shared_L1_fake_queue_owner", "production_session": "same_isolated_thread_two_turns", "platform": "shared_L1_fake_transport", "real_dws_writes": 0, "process_exec": "darwin_allowlist"}}
	dir := recordDirForReplay(t)
	defer func() {
		callsMu.Lock()
		record.APICalls = append([]talkReplayAPICall(nil), calls...)
		callsMu.Unlock()
		record.FakeSendCount = f.transport.sent()
		record.TraceComplete = len(record.Invocations) == 2
		for _, inv := range record.Invocations {
			if validateFormalReplayTrace(proxyModelReplayRecord{Events: inv.Events}) != nil {
				record.TraceComplete = false
			}
		}
		record.Verdict = "failed"
		if !t.Failed() && record.RunError == "" && record.TraceComplete {
			record.Verdict = "passed"
		}
		writeTalkReplayRecord(t, dir, record, root, f.origin.WorkDir, f.cfg.Runtime.DataDir)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	agent, err := codex.New(map[string]any{"work_dir": f.origin.WorkDir, "model": model, "mode": "yolo", "reasoning_effort": "low", "system_prompt": record.SystemPrompt, "cli_path": cli, "expose_in_codex_app": false})
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Stop()
	if inj, ok := agent.(agentruntime.SessionEnvInjector); ok {
		inj.SetSessionEnv(env)
	}
	session, err := agent.StartSession(ctx, "")
	if err != nil {
		record.RunError = errorString(err)
		t.Fatal("isolated session did not start")
	}
	defer session.Close()
	record.SessionID = session.CurrentSessionID()
	if record.SessionID == "" {
		t.Fatal("original isolated session has no identity")
	}
	f.origin.SessionID = record.SessionID
	start := f.startRequest()
	cmd := exec.CommandContext(ctx, bin, "talk", "start", "--to", start.TargetOpenID, "--profile", start.Profile, "--agent", "codex", "--session", f.origin.SessionID, "--cwd", f.origin.WorkDir, "--request-id", start.RequestID, "--stdin", "--json")
	cmd.Dir, cmd.Env, cmd.Stdin = f.origin.WorkDir, agentruntime.MergeEnv(os.Environ(), env), strings.NewReader(start.Body)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("synthetic CLI start failed: %v\n%s", err, out)
	}
	var initial TalkStatus
	if err := json.Unmarshal(out, &initial); err != nil {
		t.Fatal(err)
	}
	f.approve(t, f.startItem(t, initial.TalkID).ID)
	firstPrompt := fmt.Sprintf("当前任务只等待联系人确认。请实际执行一次 cc-stand talk status %s --json，然后说明仍在等待。不要发送消息，不要关闭监听。", initial.TalkID)
	gateStatus.Store(true)
	type result struct {
		events []EventRecord
		err    error
	}
	firstDone := make(chan result, 1)
	go func() { events, err := runTalkReplayTurn(ctx, session, firstPrompt); firstDone <- result{events, err} }()
	select {
	case <-statusEntered:
	case r := <-firstDone:
		record.RunError = errorString(r.err)
		t.Fatal("model did not call gated status before ending")
	case <-ctx.Done():
		t.Fatal("gated status timed out")
	}
	f.app.setState("busy")
	f.transport.add(f.peerMessage("queued-confirmation", "合成联系人已确认兼容验证完成，本任务完成，无需回复。"))
	f.poll(t)
	queued, err := f.engine.TalkStatus(ctx, initial.TalkID)
	if err != nil {
		t.Fatal(err)
	}
	record.QueueStages = append(record.QueueStages, queued)
	if queued.AppDeliveryStatus != "queued" || queued.AppQueueID == "" || queued.EventID != initial.EventID || queued.PendingCount != 1 || len(queue.queueCalls()) != 1 {
		t.Fatal("busy input was not safely queued behind the production turn")
	}
	_, err = f.engine.CloseTalk(ctx, initial.TalkID, f.closeRequest("before-consumption", initial.EventID))
	if err == nil {
		t.Fatal("queued input allowed premature close")
	}
	release()
	first := <-firstDone
	record.Invocations = append(record.Invocations, talkReplayInvocation{Prompt: firstPrompt, Events: first.events})
	if first.err != nil {
		record.RunError = errorString(first.err)
		t.Fatal("original waiting turn failed")
	}
	call := queue.queueCalls()[0]
	queue.startQueued(call.EventID, "synthetic-consumer-turn")
	f.poll(t)
	started, err := f.engine.TalkStatus(ctx, initial.TalkID)
	if err != nil {
		t.Fatal(err)
	}
	record.QueueStages = append(record.QueueStages, started)
	if started.EventID != call.EventID || started.PendingCount != 0 {
		t.Fatal("queued input did not advance only at exact consumption")
	}
	record.UserPrompt = call.Prompt
	record.Events, err = runTalkReplayTurn(ctx, session, call.Prompt)
	record.Invocations = append(record.Invocations, talkReplayInvocation{Prompt: call.Prompt, Events: record.Events})
	if err != nil {
		record.RunError = errorString(err)
		t.Fatal("queued confirmation model turn failed")
	}
	status, err := f.engine.TalkStatus(ctx, initial.TalkID)
	if err != nil {
		t.Fatal(err)
	}
	record.FinalStatus = &status
	record.QueueStages = append(record.QueueStages, status)
	if status.ListenStatus != "closed" || session.CurrentSessionID() != record.SessionID || f.transport.sent() != 1 || f.app.backgroundStarts() != 0 || len(queue.queueCalls()) != 1 {
		t.Fatal("queued model did not close in the same original session without extra writes")
	}
}
