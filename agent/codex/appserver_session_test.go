package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

func TestAppServerReadLoopContinuesAfterOversizedLiveToolResult(t *testing.T) {
	s := &appServerSession{
		ctx:         context.Background(),
		events:      make(chan agentruntime.Event, 8),
		currentTurn: "large-result-turn",
	}
	s.alive.Store(true)
	s.threadID.Store("original-thread")
	// Put the large value before all identity/status fields. The next two
	// messages must still be read from the same stream and finish the turn.
	payload := `{"params":{"item":{"result":{"content":"` + strings.Repeat("x", 13*1024*1024) +
		`"},"id":"large-tool","type":"mcpToolCall","status":"completed"}},"method":"item/completed"}` + "\n" +
		`{"method":"item/completed","params":{"item":{"type":"agentMessage","text":"continued normally"}}}` + "\n" +
		`{"method":"turn/completed","params":{"turn":{"id":"large-result-turn","status":"completed"}}}` + "\n"
	s.wg.Add(1)
	s.readLoop(strings.NewReader(payload))
	var tool, reply, done bool
	for len(s.events) > 0 {
		event := <-s.Events()
		switch event.Type {
		case agentruntime.EventError:
			t.Fatalf("display overflow failed the task: %v", event.Error)
		case agentruntime.EventToolResult:
			tool = event.ToolCallID == "large-tool" && event.ToolStatus == "completed" &&
				event.ToolSuccess != nil && *event.ToolSuccess && strings.Contains(event.ToolResult, "展示内容过大")
		case agentruntime.EventText:
			reply = event.Content == "continued normally"
		case agentruntime.EventResult:
			done = event.Done && event.SessionID == "original-thread"
		}
	}
	if !tool || !reply || !done {
		t.Fatalf("continuation: tool=%v reply=%v done=%v", tool, reply, done)
	}
}

func TestCodexClientIdentityUsesCCStandNamespace(t *testing.T) {
	for label, value := range map[string]string{
		"agent name":           codexAgentClientName,
		"agent title":          codexAgentClientTitle,
		"runtime config name":  codexRuntimeConfigClientName,
		"runtime config title": codexRuntimeConfigClientTitle,
	} {
		if !strings.Contains(strings.ToLower(value), "cc-stand") && !strings.Contains(strings.ToLower(value), "cc stand") {
			t.Fatalf("%s = %q, want cc-stand identity", label, value)
		}
		if strings.Contains(strings.ToLower(value), "cc-connect") || strings.Contains(strings.ToLower(value), "cc connect") {
			t.Fatalf("%s retains legacy identity: %q", label, value)
		}
	}
}

func TestAppServerSessionStageImagesUsesCCStandNamespace(t *testing.T) {
	workDir := t.TempDir()
	s := &appServerSession{workDir: workDir}
	_, paths, err := s.stageImages("", []agentruntime.ImageAttachment{{MimeType: "image/png", Data: []byte("png")}})
	if err != nil {
		t.Fatalf("stageImages: %v", err)
	}
	if len(paths) != 1 {
		t.Fatalf("paths = %v, want one image", paths)
	}
	wantPrefix := agentruntime.WorkspaceImageDir(workDir) + string(filepath.Separator)
	if !strings.HasPrefix(paths[0], wantPrefix) {
		t.Fatalf("image path = %q, want prefix %q", paths[0], wantPrefix)
	}
	if _, err := os.Stat(paths[0]); err != nil {
		t.Fatalf("stat staged image: %v", err)
	}
}

func TestAppServerSessionStageImagesRejectsSymlinkedArtifactRoot(t *testing.T) {
	workDir := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(workDir, ".cc-stand")); err != nil {
		t.Skipf("create symlink: %v", err)
	}
	s := &appServerSession{workDir: workDir}

	if _, paths, err := s.stageImages("inspect", []agentruntime.ImageAttachment{{
		MimeType: "image/png",
		Data:     []byte("image-bytes"),
	}}); err == nil {
		t.Fatalf("stageImages() paths = %v, nil; want link rejection", paths)
	}
	if _, err := os.Stat(filepath.Join(outside, "images")); !os.IsNotExist(err) {
		t.Fatalf("outside image directory stat error = %v, want not-exist", err)
	}
}

func TestAppServerSession_ApplyThreadRuntimeState(t *testing.T) {
	s := &appServerSession{}
	effort := "xhigh"

	s.applyThreadRuntimeState("/tmp/project", "gpt-5.4", &effort)

	if got := s.GetWorkDir(); got != "/tmp/project" {
		t.Fatalf("GetWorkDir() = %q, want /tmp/project", got)
	}
	if got := s.GetModel(); got != "gpt-5.4" {
		t.Fatalf("GetModel() = %q, want gpt-5.4", got)
	}
	if got := s.GetReasoningEffort(); got != "xhigh" {
		t.Fatalf("GetReasoningEffort() = %q, want xhigh", got)
	}
}

func TestAppServerToolEventsPreserveStableCallIDAndToolType(t *testing.T) {
	s := &appServerSession{events: make(chan agentruntime.Event, 4)}
	started := map[string]any{"id": "mcp-17", "type": "mcpToolCall", "server": "svc", "tool": "lookup", "arguments": map[string]any{"q": "x"}}
	completed := map[string]any{"id": "mcp-17", "type": "mcpToolCall", "tool": "lookup", "status": "completed", "result": map[string]any{"ok": true}}
	s.handleItemStarted(started)
	s.handleItemCompleted(completed)
	use := <-s.events
	result := <-s.events
	if use.Type != agentruntime.EventToolUse || result.Type != agentruntime.EventToolResult || use.ToolCallID != "mcp-17" || result.ToolCallID != use.ToolCallID || result.ToolName != use.ToolName {
		t.Fatalf("app-server tool events are not paired: use=%#v result=%#v", use, result)
	}

	fileStarted := map[string]any{"id": "patch-9", "type": "fileChange", "changes": []any{"a.go"}}
	fileCompleted := map[string]any{"id": "patch-9", "type": "fileChange", "status": "completed", "changes": []any{"a.go"}}
	s.handleItemStarted(fileStarted)
	s.handleItemCompleted(fileCompleted)
	use = <-s.events
	result = <-s.events
	if use.ToolCallID != "patch-9" || result.ToolCallID != use.ToolCallID || result.ToolName != use.ToolName {
		t.Fatalf("app-server file change events are not paired: use=%#v result=%#v", use, result)
	}
}

func TestAppServerSession_BuildConnectArgsIncludesDeveloperInstructions(t *testing.T) {
	s := &appServerSession{
		model:                 "gpt-5.5",
		developerInstructions: "cc-stand protocol\n第二行",
	}

	args := s.buildConnectArgs()

	if !containsSequence(args, []string{"-c", `developer_instructions="cc-stand protocol\n第二行"`}) {
		t.Fatalf("app-server args missing developer_instructions: %v", args)
	}
}

func TestAppServerModeSettingsBypassPermissions(t *testing.T) {
	approval, sandbox := appServerModeSettings("bypassPermissions")
	if approval != "never" || sandbox != "danger-full-access" {
		t.Fatalf("appServerModeSettings(bypassPermissions) = (%q, %q), want (never, danger-full-access)", approval, sandbox)
	}
}

func TestAppServerSession_HandleRateLimitsUpdatedCachesUsage(t *testing.T) {
	s := &appServerSession{}
	raw, err := json.Marshal(appServerRateLimitsResponse{
		RateLimits: appServerRateLimitSnapshot{
			LimitID:   "codex",
			PlanType:  "pro",
			Primary:   &appServerRateLimitWindow{UsedPercent: 25, WindowDurationMins: 15, ResetsAt: 1730947200},
			Secondary: &appServerRateLimitWindow{UsedPercent: 42, WindowDurationMins: 60, ResetsAt: 1730950800},
			Credits:   &appServerCreditsSnapshot{HasCredits: true, Unlimited: false},
		},
	})
	if err != nil {
		t.Fatalf("marshal notification: %v", err)
	}

	s.handleNotification("account/rateLimits/updated", raw)

	report, err := s.GetUsage(context.Background())
	if err != nil {
		t.Fatalf("GetUsage() returned error: %v", err)
	}
	if report.Provider != "codex" {
		t.Fatalf("provider = %q, want codex", report.Provider)
	}
	if report.Plan != "pro" {
		t.Fatalf("plan = %q, want pro", report.Plan)
	}
	if len(report.Buckets) != 1 {
		t.Fatalf("buckets = %d, want 1", len(report.Buckets))
	}
	if got := report.Buckets[0].Name; got != "codex" {
		t.Fatalf("bucket name = %q, want codex", got)
	}
	if got := report.Buckets[0].Windows[0].WindowSeconds; got != 15*60 {
		t.Fatalf("primary window seconds = %d, want %d", got, 15*60)
	}
	if got := report.Buckets[0].Windows[1].UsedPercent; got != 42 {
		t.Fatalf("secondary used percent = %d, want 42", got)
	}
	if report.Credits == nil || !report.Credits.HasCredits {
		t.Fatalf("credits = %#v, want has credits", report.Credits)
	}
}

func TestAppServerSession_HandleThreadTokenUsageUpdatedCachesContextUsage(t *testing.T) {
	s := &appServerSession{}
	raw, err := json.Marshal(appServerThreadTokenUsageNotification{
		ThreadID: "thread-1",
		TurnID:   "turn-1",
		TokenUsage: struct {
			Total              codexTokenUsage `json:"total"`
			Last               codexTokenUsage `json:"last"`
			ModelContextWindow int             `json:"modelContextWindow"`
		}{
			Total: codexTokenUsage{
				TotalTokens:           52011395,
				InputTokens:           51847383,
				CachedInputTokens:     48187904,
				OutputTokens:          164012,
				ReasoningOutputTokens: 78910,
			},
			Last: codexTokenUsage{
				TotalTokens:           41061,
				InputTokens:           40849,
				CachedInputTokens:     36864,
				OutputTokens:          212,
				ReasoningOutputTokens: 32,
			},
			ModelContextWindow: 258400,
		},
	})
	if err != nil {
		t.Fatalf("marshal notification: %v", err)
	}

	s.handleNotification("thread/tokenUsage/updated", raw)

	usage := s.GetContextUsage()
	if usage == nil {
		t.Fatal("GetContextUsage() = nil, want cached context usage")
	}
	if usage.UsedTokens != 41061 {
		t.Fatalf("used tokens = %d, want 41061", usage.UsedTokens)
	}
	if usage.BaselineTokens != codexContextBaselineTokens {
		t.Fatalf("baseline tokens = %d, want %d", usage.BaselineTokens, codexContextBaselineTokens)
	}
	if usage.TotalTokens != 41061 {
		t.Fatalf("total tokens = %d, want 41061", usage.TotalTokens)
	}
	if usage.ContextWindow != 258400 {
		t.Fatalf("context window = %d, want 258400", usage.ContextWindow)
	}
	if usage.CachedInputTokens != 36864 {
		t.Fatalf("cached input tokens = %d, want 36864", usage.CachedInputTokens)
	}
	if usage.InputTokens != 40849 {
		t.Fatalf("input tokens = %d, want 40849", usage.InputTokens)
	}
}

func TestMapAppServerRateLimits_PrefersMultiBucketView(t *testing.T) {
	report := mapAppServerRateLimits(appServerRateLimitsResponse{
		RateLimits: appServerRateLimitSnapshot{
			LimitID:  "legacy",
			PlanType: "team",
			Primary:  &appServerRateLimitWindow{UsedPercent: 99, WindowDurationMins: 15},
		},
		RateLimitsByLimitID: map[string]appServerRateLimitSnapshot{
			"codex": {
				LimitID:   "codex",
				LimitName: "Codex",
				PlanType:  "team",
				Primary:   &appServerRateLimitWindow{UsedPercent: 10, WindowDurationMins: 15},
			},
			"codex_other": {
				LimitID:  "codex_other",
				PlanType: "team",
				Primary:  &appServerRateLimitWindow{UsedPercent: 20, WindowDurationMins: 60},
			},
		},
	})

	if report.Plan != "team" {
		t.Fatalf("plan = %q, want team", report.Plan)
	}
	if len(report.Buckets) != 2 {
		t.Fatalf("buckets = %d, want 2", len(report.Buckets))
	}
	if report.Buckets[0].Name != "Codex" {
		t.Fatalf("first bucket = %q, want Codex", report.Buckets[0].Name)
	}
	if report.Buckets[1].Name != "codex_other" {
		t.Fatalf("second bucket = %q, want codex_other", report.Buckets[1].Name)
	}
}

func TestAppServerSession_HandleRequestUserInputEmitsAskQuestion(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stdin := &lockedWriteCloser{}
	s := &appServerSession{
		events:           make(chan agentruntime.Event, 4),
		ctx:              ctx,
		pendingApprovals: make(map[string]chan agentruntime.PermissionResult),
		stdin:            stdin,
	}

	s.handleServerRequest(serverRequestProbe(t, `"rui-1"`, "item/tool/requestUserInput", map[string]any{
		"threadId": "thread-1",
		"turnId":   "turn-1",
		"itemId":   "call-1",
		"questions": []any{
			map[string]any{
				"id":       "database",
				"header":   "Database",
				"question": "Which database should we use?",
				"isOther":  true,
				"isSecret": false,
				"options": []any{
					map[string]any{"label": "Postgres", "description": "Use the existing relational database"},
					map[string]any{"label": "SQLite", "description": "Keep it embedded"},
				},
			},
		},
	}))

	var event agentruntime.Event
	select {
	case event = <-s.events:
	case <-time.After(time.Second):
		t.Fatal("expected AskUserQuestion event")
	}
	if event.Type != agentruntime.EventPermissionRequest {
		t.Fatalf("event type = %s, want %s", event.Type, agentruntime.EventPermissionRequest)
	}
	if event.ToolName != "AskUserQuestion" {
		t.Fatalf("tool name = %q, want AskUserQuestion", event.ToolName)
	}
	if event.RequestID != `"rui-1"` {
		t.Fatalf("request id = %q, want raw JSON id", event.RequestID)
	}
	if len(event.Questions) != 1 {
		t.Fatalf("questions = %d, want 1", len(event.Questions))
	}
	q := event.Questions[0]
	if q.Question != "Which database should we use?" || q.Header != "Database" {
		t.Fatalf("question = %#v", q)
	}
	if len(q.Options) != 2 || q.Options[0].Label != "Postgres" || q.Options[1].Description != "Keep it embedded" {
		t.Fatalf("options = %#v", q.Options)
	}
	if stdin.String() != "" {
		t.Fatalf("request_user_input should not write before the answer, got %q", stdin.String())
	}
}

func TestAppServerSession_HandleRequestUserInputWritesCodexResponse(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stdin := &lockedWriteCloser{}
	s := &appServerSession{
		events:           make(chan agentruntime.Event, 4),
		ctx:              ctx,
		pendingApprovals: make(map[string]chan agentruntime.PermissionResult),
		stdin:            stdin,
	}

	s.handleServerRequest(serverRequestProbe(t, `"rui-2"`, "item/tool/requestUserInput", map[string]any{
		"threadId": "thread-1",
		"turnId":   "turn-1",
		"itemId":   "call-2",
		"questions": []any{
			map[string]any{
				"id":       "database",
				"header":   "Database",
				"question": "Which database should we use?",
				"options": []any{
					map[string]any{"label": "Postgres", "description": "Use the existing relational database"},
					map[string]any{"label": "SQLite", "description": "Keep it embedded"},
				},
			},
		},
	}))

	var event agentruntime.Event
	select {
	case event = <-s.events:
	case <-time.After(time.Second):
		t.Fatal("expected AskUserQuestion event")
	}
	if err := s.RespondPermission(event.RequestID, agentruntime.PermissionResult{
		Behavior: "allow",
		UpdatedInput: map[string]any{
			"answers": map[string]any{
				"Which database should we use?": "Postgres",
			},
		},
	}); err != nil {
		t.Fatalf("RespondPermission() error = %v", err)
	}

	line := waitForWrittenJSONLine(t, stdin)
	var envelope struct {
		JSONRPC string `json:"jsonrpc"`
		ID      string `json:"id"`
		Result  struct {
			Answers map[string]struct {
				Answers []string `json:"answers"`
			} `json:"answers"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(line), &envelope); err != nil {
		t.Fatalf("decode response %q: %v", line, err)
	}
	if envelope.JSONRPC != "2.0" || envelope.ID != "rui-2" {
		t.Fatalf("envelope = %#v", envelope)
	}
	got := envelope.Result.Answers["database"].Answers
	if len(got) != 1 || got[0] != "Postgres" {
		t.Fatalf("answers[database] = %#v, want [Postgres]", got)
	}
}

func TestAppServerSession_SteerUsesActiveTurnPrecondition(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stdin := &lockedWriteCloser{}
	s := &appServerSession{
		events:  make(chan agentruntime.Event, 4),
		ctx:     ctx,
		stdin:   stdin,
		pending: make(map[int64]chan rpcResponseEnvelope),
	}
	s.alive.Store(true)
	s.threadID.Store("thread-1")
	s.currentTurn = "turn-1"

	done := make(chan error, 1)
	go func() {
		done <- s.Steer("追加条件", nil, nil)
	}()

	line := waitForWrittenJSONLine(t, stdin)
	var request struct {
		ID     int64  `json:"id"`
		Method string `json:"method"`
		Params struct {
			ThreadID       string           `json:"threadId"`
			ExpectedTurnID string           `json:"expectedTurnId"`
			Input          []map[string]any `json:"input"`
		} `json:"params"`
	}
	if err := json.Unmarshal([]byte(line), &request); err != nil {
		t.Fatalf("decode request %q: %v", line, err)
	}
	if request.Method != "turn/steer" {
		t.Fatalf("method = %q, want turn/steer", request.Method)
	}
	if request.Params.ThreadID != "thread-1" || request.Params.ExpectedTurnID != "turn-1" {
		t.Fatalf("steer precondition = %#v", request.Params)
	}
	if len(request.Params.Input) != 1 || request.Params.Input[0]["text"] != "追加条件" {
		t.Fatalf("steer input = %#v", request.Params.Input)
	}
	response, err := json.Marshal(map[string]any{"turnId": "turn-1"})
	if err != nil {
		t.Fatal(err)
	}
	s.handleResponse(rpcResponseEnvelope{ID: request.ID, Result: response})
	if err := <-done; err != nil {
		t.Fatalf("Steer() error = %v", err)
	}
}

func TestAppServerSession_SetSessionNameUsesThreadNameSet(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stdin := &lockedWriteCloser{}
	s := &appServerSession{
		ctx:     ctx,
		stdin:   stdin,
		pending: make(map[int64]chan rpcResponseEnvelope),
	}
	s.alive.Store(true)
	s.threadID.Store("thread-1")

	done := make(chan error, 1)
	go func() {
		done <- s.SetSessionName("团队支持群")
	}()

	line := waitForWrittenJSONLine(t, stdin)
	var request struct {
		ID     int64  `json:"id"`
		Method string `json:"method"`
		Params struct {
			ThreadID string `json:"threadId"`
			Name     string `json:"name"`
		} `json:"params"`
	}
	if err := json.Unmarshal([]byte(line), &request); err != nil {
		t.Fatalf("decode request %q: %v", line, err)
	}
	if request.Method != "thread/name/set" {
		t.Fatalf("method = %q, want thread/name/set", request.Method)
	}
	if request.Params.ThreadID != "thread-1" || request.Params.Name != "团队支持群" {
		t.Fatalf("name params = %#v", request.Params)
	}
	s.handleResponse(rpcResponseEnvelope{ID: request.ID, Result: json.RawMessage(`{}`)})
	if err := <-done; err != nil {
		t.Fatalf("SetSessionName() error = %v", err)
	}
}

func TestAppServerSession_SteerRejectsIdleSession(t *testing.T) {
	s := &appServerSession{}
	s.alive.Store(true)
	s.threadID.Store("thread-1")

	if err := s.Steer("追加条件", nil, nil); err == nil || !strings.Contains(err.Error(), "no active turn") {
		t.Fatalf("Steer() error = %v, want no active turn", err)
	}
}

func TestAppServerSession_SendRejectsConcurrentTurnStart(t *testing.T) {
	s := &appServerSession{}
	s.alive.Store(true)
	s.threadID.Store("thread-1")
	s.currentTurn = "turn-1"

	if err := s.Send("第二个 turn", nil, nil); err == nil || !strings.Contains(err.Error(), "already active") {
		t.Fatalf("Send() error = %v, want active-turn rejection", err)
	}
}

func TestAppServerSession_InterruptTargetsActiveTurnWithoutClearingIt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stdin := &lockedWriteCloser{}
	s := &appServerSession{
		events:  make(chan agentruntime.Event, 4),
		ctx:     ctx,
		stdin:   stdin,
		pending: make(map[int64]chan rpcResponseEnvelope),
	}
	s.alive.Store(true)
	s.threadID.Store("thread-1")
	s.currentTurn = "turn-1"

	done := make(chan error, 1)
	go func() {
		done <- s.Interrupt()
	}()

	line := waitForWrittenJSONLine(t, stdin)
	var request struct {
		ID     int64  `json:"id"`
		Method string `json:"method"`
		Params struct {
			ThreadID string `json:"threadId"`
			TurnID   string `json:"turnId"`
		} `json:"params"`
	}
	if err := json.Unmarshal([]byte(line), &request); err != nil {
		t.Fatalf("decode request %q: %v", line, err)
	}
	if request.Method != "turn/interrupt" {
		t.Fatalf("method = %q, want turn/interrupt", request.Method)
	}
	if request.Params.ThreadID != "thread-1" || request.Params.TurnID != "turn-1" {
		t.Fatalf("interrupt target = %#v", request.Params)
	}
	s.handleResponse(rpcResponseEnvelope{ID: request.ID, Result: json.RawMessage(`{}`)})
	if err := <-done; err != nil {
		t.Fatalf("Interrupt() error = %v", err)
	}
	s.stateMu.Lock()
	activeTurn := s.currentTurn
	s.stateMu.Unlock()
	if activeTurn != "turn-1" {
		t.Fatalf("currentTurn = %q, want turn-1 until turn/completed", activeTurn)
	}
}

func TestAppServerSession_TurnCompletedPreservesAbnormalStatus(t *testing.T) {
	s := &appServerSession{events: make(chan agentruntime.Event, 8)}
	s.threadID.Store("thread-1")

	for _, status := range []string{
		"interrupted",
		"turn_aborted",
		"aborted",
		"cancelled",
		"turn_cancelled",
		"canceled",
		"turn_canceled",
	} {
		t.Run(status, func(t *testing.T) {
			s.stateMu.Lock()
			s.currentTurn = "turn-" + status
			s.stateMu.Unlock()

			raw, err := json.Marshal(map[string]any{
				"threadId": "thread-1",
				"turn": map[string]any{
					"id":     "turn-" + status,
					"status": status,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			s.handleNotification("turn/completed", raw)

			select {
			case event := <-s.events:
				if event.Type != agentruntime.EventError || event.Error == nil {
					t.Fatalf("event = %#v, want EventError", event)
				}
				if got, _ := event.Metadata["turn_status"].(string); got != status {
					t.Fatalf("turn_status = %q, want %q", got, status)
				}
			case <-time.After(time.Second):
				t.Fatal("timed out waiting for abnormal terminal event")
			}
		})
	}
}

func TestAppServerSession_TurnCompletedNormalStatusEmitsDone(t *testing.T) {
	s := &appServerSession{events: make(chan agentruntime.Event, 4)}
	s.threadID.Store("thread-1")
	s.currentTurn = "turn-completed"
	s.pendingMsgs = []string{"final answer"}

	raw, err := json.Marshal(map[string]any{
		"threadId": "thread-1",
		"turn": map[string]any{
			"id":     "turn-completed",
			"status": "completed",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.handleNotification("turn/completed", raw)

	textEvent := <-s.events
	if textEvent.Type != agentruntime.EventText || textEvent.Content != "final answer" {
		t.Fatalf("text event = %#v", textEvent)
	}
	doneEvent := <-s.events
	if doneEvent.Type != agentruntime.EventResult || !doneEvent.Done {
		t.Fatalf("done event = %#v", doneEvent)
	}
}

func TestAppServerSession_CapturedInterruptCannotRetargetReplacementTurn(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stdin := &lockedWriteCloser{}
	s := &appServerSession{events: make(chan agentruntime.Event, 4), ctx: ctx, stdin: stdin, pending: make(map[int64]chan rpcResponseEnvelope)}
	s.alive.Store(true)
	s.threadID.Store("thread-1")
	s.currentTurn = "turn-a"
	interrupt, ok := s.CaptureTurnInterrupt()
	if !ok {
		t.Fatal("failed to capture active turn A")
	}
	s.stateMu.Lock()
	s.currentTurn = "turn-b"
	s.stateMu.Unlock()
	done := make(chan error, 1)
	go func() { done <- interrupt() }()
	line := waitForWrittenJSONLine(t, stdin)
	var request struct {
		ID     int64  `json:"id"`
		Method string `json:"method"`
		Params struct {
			TurnID string `json:"turnId"`
		} `json:"params"`
	}
	if err := json.Unmarshal([]byte(line), &request); err != nil {
		t.Fatal(err)
	}
	if request.Method != "turn/interrupt" || request.Params.TurnID != "turn-a" {
		t.Fatalf("captured interrupt retargeted replacement turn: %#v", request)
	}
	s.handleResponse(rpcResponseEnvelope{ID: request.ID, Result: json.RawMessage(`{}`)})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestAppServerSession_CaptureInterruptDoesNotWaitForBlockedTurnRequest(t *testing.T) {
	s := &appServerSession{}
	s.alive.Store(true)
	s.threadID.Store("thread-1")
	s.currentTurn = "turn-a"
	s.turnRequestMu.Lock()
	defer s.turnRequestMu.Unlock()
	done := make(chan bool, 1)
	go func() {
		_, ok := s.CaptureTurnInterrupt()
		done <- ok
	}()
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("failed to capture turn while turn request mutex was occupied")
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("CaptureTurnInterrupt waited for blocked Send/turn request")
	}
}

var _ interface {
	GetUsage(context.Context) (*agentruntime.UsageReport, error)
} = (*appServerSession)(nil)

var _ interface {
	GetContextUsage() *agentruntime.ContextUsage
} = (*appServerSession)(nil)

type lockedWriteCloser struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *lockedWriteCloser) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *lockedWriteCloser) Close() error { return nil }

func (w *lockedWriteCloser) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

var _ io.WriteCloser = (*lockedWriteCloser)(nil)

func serverRequestProbe(t *testing.T, idJSON, method string, params any) map[string]json.RawMessage {
	t.Helper()
	paramsJSON, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	methodJSON, err := json.Marshal(method)
	if err != nil {
		t.Fatalf("marshal method: %v", err)
	}
	return map[string]json.RawMessage{
		"id":     json.RawMessage(idJSON),
		"method": methodJSON,
		"params": paramsJSON,
	}
}

func waitForWrittenJSONLine(t *testing.T, w *lockedWriteCloser) string {
	t.Helper()
	deadline := time.After(time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for JSON response, buffer=%q", w.String())
		case <-ticker.C:
			for _, line := range strings.Split(w.String(), "\n") {
				line = strings.TrimSpace(line)
				if line != "" {
					return line
				}
			}
		}
	}
}
