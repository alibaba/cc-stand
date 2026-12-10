//go:build !windows

package codex

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

func TestCodexDesktopIPCListOverlaysOwnerStatus(t *testing.T) {
	workDir := t.TempDir()
	server := newFakeCodexDesktopIPCRouter(t, workDir)
	server.mu.Lock()
	server.active = true
	server.mu.Unlock()
	base := []agentruntime.AgentSessionInfo{{
		ID: server.targetID, Title: "旧标题", Summary: "正在实现 IPC", CWD: workDir,
		Status: agentruntime.AgentSessionStatusIdle, Resumable: true, Source: "vscode",
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	overlay, err := listCodexDesktopSessionsAtPath(ctx, workDir, server.path, base)
	if err != nil {
		t.Fatalf("listCodexDesktopSessionsAtPath: %v", err)
	}
	merged := mergeCodexDesktopSessions(base, overlay)
	if len(merged) != 1 {
		t.Fatalf("merged sessions = %#v", merged)
	}
	got := merged[0]
	if got.ID != server.targetID || got.Title != "Desktop target" || got.Summary != "Desktop 当前任务" {
		t.Fatalf("Desktop metadata = %#v", got)
	}
	if got.Status != agentruntime.AgentSessionStatusRunning || got.Resumable || got.Transport != codexDesktopIPCTransport {
		t.Fatalf("Desktop status overlay = %#v", got)
	}
	if got.Source != "vscode" {
		t.Fatalf("provider source = %q, want vscode", got.Source)
	}
}

func TestCodexDesktopIPCSessionContinuesOriginalThreadAndReturnsResult(t *testing.T) {
	workDir := t.TempDir()
	server := newFakeCodexDesktopIPCRouter(t, workDir)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	session, err := newCodexDesktopIPCSessionAtPath(ctx, workDir, server.targetID, t.TempDir(), server.path)
	if err != nil {
		t.Fatalf("newCodexDesktopIPCSessionAtPath: %v", err)
	}
	defer session.Close()
	if err := session.Send("继续完成 IPC", nil, nil); err != nil {
		t.Fatalf("Send: %v", err)
	}
	select {
	case event := <-session.Events():
		if event.Type != agentruntime.EventResult || !event.Done || event.Content != "IPC 完成" || event.SessionID != server.targetID {
			t.Fatalf("result event = %#v", event)
		}
	case <-ctx.Done():
		t.Fatal("timeout waiting for Desktop IPC result")
	}
	server.mu.Lock()
	prompt := server.prompt
	startVersion := server.startVersion
	startTarget := server.startTarget
	server.mu.Unlock()
	if prompt != "继续完成 IPC" || startVersion != codexDesktopIPCStartTurnVersion || startTarget != server.ownerID {
		t.Fatalf("Desktop IPC start prompt=%q version=%d target=%q", prompt, startVersion, startTarget)
	}
}

func TestCodexDesktopIPCSessionRejectsActiveTarget(t *testing.T) {
	workDir := t.TempDir()
	server := newFakeCodexDesktopIPCRouter(t, workDir)
	server.mu.Lock()
	server.active = true
	server.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := newCodexDesktopIPCSessionAtPath(ctx, workDir, server.targetID, t.TempDir(), server.path)
	if err == nil || !strings.Contains(err.Error(), "active turn") {
		t.Fatalf("active target error = %v", err)
	}
}

func TestCodexDesktopIPCSessionRejectsWrongCWD(t *testing.T) {
	server := newFakeCodexDesktopIPCRouter(t, t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := newCodexDesktopIPCSessionAtPath(ctx, t.TempDir(), server.targetID, t.TempDir(), server.path)
	if err == nil || !strings.Contains(err.Error(), "cwd is") {
		t.Fatalf("wrong cwd error = %v", err)
	}
}

func TestCodexDesktopConversationStateLatestUserPrompt(t *testing.T) {
	state := codexDesktopConversationState{}
	state.TurnHistory = &struct {
		Kind    string `json:"kind"`
		History struct {
			EntitiesByKey map[string]json.RawMessage `json:"entitiesByKey"`
		} `json:"history"`
	}{}
	state.TurnHistory.History.EntitiesByKey = map[string]json.RawMessage{
		"new-empty": json.RawMessage(`{"turnId":"019fffff-0000-7000-8000-000000000003","params":{"input":[]}}`),
		"latest":    json.RawMessage(`{"turnId":"019fffff-0000-7000-8000-000000000002","params":{"input":[{"type":"text","text":"<in-app-browser-context>ambient</in-app-browser-context>\n\n## My request:\n继续实现 Desktop IPC"}]}}`),
		"older":     json.RawMessage(`{"turnId":"019fffff-0000-7000-8000-000000000001","params":{"input":[{"type":"text","text":"旧任务"}]}}`),
	}
	if got := state.latestUserPrompt(); got != "继续实现 Desktop IPC" {
		t.Fatalf("latest user prompt = %q", got)
	}
}

func TestCodexDesktopIPCTransportFallsBackOnlyAfterWriterRelease(t *testing.T) {
	workDir := t.TempDir()
	codexHome := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(exe, " ") {
		t.Skip("cli_path contains spaces")
	}
	rawAgent, err := New(map[string]any{
		"work_dir":   workDir,
		"codex_home": codexHome,
		"cli_path":   exe + " -test.run=^TestDefaultBackendHelper$ --",
		"env":        map[string]string{"CC_STAND_CODEX_DEFAULT_HELPER": "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	agent := rawAgent.(*Agent)
	threadID := "01a06164-e07d-7382-80d2-36d358990102"

	// There is no Desktop socket and no writer lock. The old opaque Desktop
	// route can therefore resume safely through the adapter's normal transport.
	session, err := agent.StartExternalSession(context.Background(), threadID, codexDesktopIPCTransport)
	if err != nil {
		t.Fatalf("released writer fallback: %v", err)
	}
	if _, ok := session.(*appServerSession); !ok {
		t.Fatalf("fallback session type = %T, want *appServerSession", session)
	}
	_ = session.Close()

	lockDir := filepath.Join(codexHome, "thread-writer-locks")
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockFile, err := os.OpenFile(filepath.Join(lockDir, threadID+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lockFile.Close()
	if err := lockCodexThreadWriterLockForTest(lockFile); err != nil {
		t.Fatal(err)
	}
	defer unlockCodexThreadWriterLockForTest(lockFile)
	if _, err := agent.StartExternalSession(context.Background(), threadID, codexDesktopIPCTransport); err == nil ||
		!strings.Contains(err.Error(), "writer is still active") {
		t.Fatalf("held writer fallback error = %v", err)
	}
}

func TestIntegrationCodexDesktopIPCList(t *testing.T) {
	if os.Getenv("CODEX_DESKTOP_IPC_INTEGRATION") == "" {
		t.Skip("set CODEX_DESKTOP_IPC_INTEGRATION=1 to run")
	}
	workDir := strings.TrimSpace(os.Getenv("CODEX_DESKTOP_IPC_WORK_DIR"))
	targetID := strings.TrimSpace(os.Getenv("CODEX_DESKTOP_IPC_THREAD_ID"))
	if workDir == "" || targetID == "" {
		t.Fatal("CODEX_DESKTOP_IPC_WORK_DIR and CODEX_DESKTOP_IPC_THREAD_ID are required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	base, err := listCodexAppServerSessions(ctx, sessionStartConfig{workDir: workDir, cliBin: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	overlay, err := listCodexDesktopSessions(ctx, workDir, "", base)
	if err != nil {
		t.Fatalf("Desktop IPC overlay: %v", err)
	}
	for _, session := range mergeCodexDesktopSessions(base, overlay) {
		if session.ID != targetID {
			continue
		}
		if session.CWD != canonicalCodexCWD(workDir) || session.Status != agentruntime.AgentSessionStatusRunning ||
			session.Transport != codexDesktopIPCTransport || session.Title == "" {
			t.Fatalf("Desktop IPC target = %#v", session)
		}
		return
	}
	t.Fatalf("Desktop IPC target %q was not returned", targetID)
}

func TestIntegrationCodexDesktopIPCContinue(t *testing.T) {
	if os.Getenv("CODEX_DESKTOP_IPC_CONTINUE_INTEGRATION") == "" {
		t.Skip("set CODEX_DESKTOP_IPC_CONTINUE_INTEGRATION=1 to run")
	}
	workDir := strings.TrimSpace(os.Getenv("CODEX_DESKTOP_IPC_WORK_DIR"))
	targetID := strings.TrimSpace(os.Getenv("CODEX_DESKTOP_IPC_THREAD_ID"))
	prompt := strings.TrimSpace(os.Getenv("CODEX_DESKTOP_IPC_PROMPT"))
	expected := strings.TrimSpace(os.Getenv("CODEX_DESKTOP_IPC_EXPECTED"))
	if workDir == "" || targetID == "" || prompt == "" || expected == "" {
		t.Fatal("CODEX_DESKTOP_IPC_WORK_DIR, CODEX_DESKTOP_IPC_THREAD_ID, CODEX_DESKTOP_IPC_PROMPT, and CODEX_DESKTOP_IPC_EXPECTED are required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	session, err := newCodexDesktopIPCSession(ctx, workDir, targetID, "")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if err := session.Send(prompt, nil, nil); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case event := <-session.Events():
			if event.Type == agentruntime.EventError {
				t.Fatalf("Desktop IPC continuation: %v", event.Error)
			}
			if event.Type == agentruntime.EventResult {
				if strings.TrimSpace(event.Content) != expected {
					t.Fatalf("result = %q, want %q", event.Content, expected)
				}
				return
			}
		case <-ctx.Done():
			t.Fatal("timeout waiting for Desktop IPC continuation")
		}
	}
}

type fakeCodexDesktopIPCRouter struct {
	path     string
	targetID string
	ownerID  string
	workDir  string
	listener net.Listener

	mu            sync.Mutex
	active        bool
	started       bool
	completed     bool
	prompt        string
	startVersion  int
	startTarget   string
	startSnapshot int
	catalogTask   string
}

func newFakeCodexDesktopIPCRouter(t *testing.T, workDir string) *fakeCodexDesktopIPCRouter {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "cc-stand-codex-ipc-test-")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ipc.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	server := &fakeCodexDesktopIPCRouter{
		path: path, targetID: "desktop-target", ownerID: "desktop-owner", workDir: workDir, listener: listener,
		catalogTask: "Desktop 当前任务",
	}
	go server.serve()
	t.Cleanup(func() {
		_ = listener.Close()
		_ = os.RemoveAll(dir)
	})
	return server
}

func (s *fakeCodexDesktopIPCRouter) serve() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		go s.handle(conn)
	}
}

func (s *fakeCodexDesktopIPCRouter) handle(conn net.Conn) {
	defer conn.Close()
	for {
		message, err := readFakeCodexDesktopIPCMessage(conn)
		if err != nil {
			return
		}
		switch message.Type {
		case "request":
			s.handleRequest(conn, message)
		case "broadcast":
			s.handleBroadcast(conn, message)
		case "client-discovery-response":
			continue
		}
	}
}

func (s *fakeCodexDesktopIPCRouter) handleRequest(conn net.Conn, message codexDesktopIPCMessage) {
	switch message.Method {
	case "initialize":
		writeFakeCodexDesktopIPCMessage(conn, map[string]any{
			"type": "response", "requestId": message.RequestID, "resultType": "success", "method": "initialize",
			"handledByClientId": "cc-stand-client", "result": map[string]any{"clientId": "cc-stand-client"},
		})
	case "thread-owner-discovery":
		writeFakeCodexDesktopIPCMessage(conn, map[string]any{
			"type": "response", "requestId": message.RequestID, "resultType": "success",
			"method": message.Method, "handledByClientId": s.ownerID, "result": map[string]any{},
		})
	case "thread-follower-start-turn":
		var params struct {
			TurnStart struct {
				Request struct {
					Input []struct {
						Text string `json:"text"`
					} `json:"input"`
				} `json:"request"`
			} `json:"turnStart"`
		}
		_ = json.Unmarshal(message.Params, &params)
		s.mu.Lock()
		s.started = true
		s.active = true
		s.completed = false
		s.startSnapshot = 0
		s.startVersion = message.Version
		s.startTarget = message.TargetClientID
		if len(params.TurnStart.Request.Input) != 0 {
			s.prompt = params.TurnStart.Request.Input[0].Text
		}
		s.mu.Unlock()
		writeFakeCodexDesktopIPCMessage(conn, map[string]any{
			"type": "response", "requestId": message.RequestID, "resultType": "success",
			"method": message.Method, "handledByClientId": s.ownerID,
			"result": map[string]any{"result": map[string]any{"turn": map[string]any{
				"id": "desktop-turn", "status": "inProgress", "items": []any{},
			}}},
		})
	}
}

func (s *fakeCodexDesktopIPCRouter) handleBroadcast(conn net.Conn, message codexDesktopIPCMessage) {
	if message.Method != "thread-stream-following-changed" {
		return
	}
	var params struct {
		ConversationID string `json:"conversationId"`
		Following      bool   `json:"following"`
	}
	if json.Unmarshal(message.Params, &params) != nil || !params.Following || params.ConversationID != s.targetID {
		return
	}
	s.mu.Lock()
	if s.started {
		s.startSnapshot++
		if s.startSnapshot >= 2 {
			s.active = false
			s.completed = true
		}
	}
	active := s.active
	completed := s.completed
	revision := s.startSnapshot + 1
	s.mu.Unlock()
	status := "idle"
	if active {
		status = "active"
	}
	entities := map[string]any{
		"turn:catalog": map[string]any{
			"turnId": "019fffff-0000-7000-8000-000000000001", "status": "completed",
			"params": map[string]any{"input": []any{map[string]any{
				"type": "text", "text": s.catalogTask,
			}}},
			"items": []any{},
		},
	}
	if s.started {
		turnStatus := "inProgress"
		items := []any{}
		if completed {
			turnStatus = "completed"
			items = []any{map[string]any{"type": "agentMessage", "text": "IPC 完成"}}
		}
		entities["turn:desktop-turn"] = map[string]any{
			"turnId": "desktop-turn", "status": turnStatus, "items": items,
		}
	}
	state := map[string]any{
		"id": s.targetID, "title": "Desktop target", "cwd": s.workDir,
		"threadRuntimeStatus": map[string]any{"type": status},
		"turns":               []any{},
		"turnHistory": map[string]any{
			"kind": "canonical", "history": map[string]any{"entitiesByKey": entities},
		},
	}
	writeFakeCodexDesktopIPCMessage(conn, map[string]any{
		"type": "broadcast", "method": "thread-stream-state-changed", "sourceClientId": s.ownerID,
		"targetClientIds": []string{"cc-stand-client"}, "version": 11,
		"params": map[string]any{
			"conversationId": s.targetID, "hostId": "local",
			"change": map[string]any{"type": "snapshot", "revision": revision, "conversationState": state},
		},
	})
}

func readFakeCodexDesktopIPCMessage(conn net.Conn) (codexDesktopIPCMessage, error) {
	header := make([]byte, 4)
	if _, err := io.ReadFull(conn, header); err != nil {
		return codexDesktopIPCMessage{}, err
	}
	payload := make([]byte, binary.LittleEndian.Uint32(header))
	if _, err := io.ReadFull(conn, payload); err != nil {
		return codexDesktopIPCMessage{}, err
	}
	var message codexDesktopIPCMessage
	err := json.Unmarshal(payload, &message)
	return message, err
}

func writeFakeCodexDesktopIPCMessage(conn net.Conn, message any) {
	payload, _ := json.Marshal(message)
	frame := make([]byte, 4+len(payload))
	binary.LittleEndian.PutUint32(frame[:4], uint32(len(payload)))
	copy(frame[4:], payload)
	_, _ = conn.Write(frame)
}
