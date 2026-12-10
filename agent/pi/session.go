package pi

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
)

const (
	handshakeTimeout = 45 * time.Second
	maxRPCFrame      = 16 * 1024 * 1024
)

type rpcResponse struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	Command string          `json:"command"`
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   string          `json:"error"`
}

type pendingRPC struct {
	command string
	ch      chan rpcResponse
	turn    *turnState
}

type turnState struct {
	epoch     uint64
	requestID string
	ack       chan rpcResponse
	done      chan struct{}
	doneOnce  sync.Once

	ackReceived bool
	evidence    bool
	interrupted bool
	writing     bool
	terminal    bool
	finalSet    bool
	finalNormal bool
	finalText   string
	textDeltas  map[int]bool
	thinkDeltas map[int]bool
}

func (t *turnState) finish() { t.doneOnce.Do(func() { close(t.done) }) }

type Session struct {
	cfg             sessionConfig
	identity        sessionIdentity
	toolless        bool
	imagesSupported bool

	promptPath string
	basePath   string
	cleanupDir string

	cmd       *exec.Cmd
	stdin     io.WriteCloser
	stdout    *os.File
	release   func()
	waitDone  chan struct{}
	readDone  chan struct{}
	processMu sync.Mutex
	killOnce  sync.Once
	killErr   error

	writeMu sync.Mutex
	pendMu  sync.Mutex
	pending map[string]pendingRPC
	seq     atomic.Uint64

	mu     sync.Mutex
	turn   *turnState
	epoch  uint64
	closed bool
	alive  atomic.Bool

	events *eventQueue

	controlMu sync.Mutex
	closeOnce sync.Once
	closeErr  error
}

func startSession(ctx context.Context, cfg sessionConfig, requestedID string, toolless bool) (agentruntime.AgentSession, error) {
	identity, err := prepareIdentity(cfg, requestedID)
	if err != nil {
		return nil, err
	}
	s := &Session{cfg: cfg, identity: identity, toolless: toolless,
		pending: make(map[string]pendingRPC), events: newEventQueue(),
		waitDone: make(chan struct{}), readDone: make(chan struct{}), release: func() {}}
	if toolless {
		if err := s.prepareToolless(); err != nil {
			s.events.close()
			return nil, err
		}
	} else {
		s.promptPath = filepath.Join(identity.partition, ".cc-stand-append-"+identity.id)
		if err := writePrivateFile(s.promptPath, []byte(cfg.systemPrompt)); err != nil {
			s.events.close()
			return nil, errors.New("pi: private startup prompt cannot be written")
		}
	}
	if err := s.launch(ctx); err != nil {
		s.cleanupFiles()
		s.events.close()
		return nil, err
	}
	s.alive.Store(true)
	handshake, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	response, err := s.request(handshake, "get_state", nil)
	if err != nil {
		_ = s.Close()
		return nil, errors.New("pi: native handshake failed before prompt delivery")
	}
	if err := s.verifyHandshake(response); err != nil {
		_ = s.Close()
		return nil, err
	}
	if s.toolless && s.cfg.model != "" {
		if err := s.selectToollessModel(handshake); err != nil {
			_ = s.Close()
			return nil, err
		}
	}
	return s, nil
}

func (s *Session) selectToollessModel(ctx context.Context) error {
	provider, modelID, ok := strings.Cut(s.cfg.model, "/")
	if !ok || provider == "" || modelID == "" {
		return errors.New("pi: toolless model must use provider/model before prompt delivery")
	}
	response, err := s.request(ctx, "set_model", map[string]any{"provider": provider, "modelId": modelID})
	if err != nil || !response.Success || response.Command != "set_model" {
		return errors.New("pi: native model selection failed before prompt delivery")
	}
	var selected struct {
		Provider string   `json:"provider"`
		ID       string   `json:"id"`
		Input    []string `json:"input"`
	}
	if json.Unmarshal(response.Data, &selected) != nil || selected.Provider != provider || selected.ID != modelID {
		return errors.New("pi: native model selection mismatch before prompt delivery")
	}
	s.imagesSupported = false
	for _, input := range selected.Input {
		if input == "image" {
			s.imagesSupported = true
		}
	}
	return nil
}

func (s *Session) prepareToolless() error {
	dir, err := os.MkdirTemp("", "cc-stand-pi-output-only-")
	if err != nil {
		return errors.New("pi: output-only workspace cannot be created")
	}
	s.cleanupDir = dir
	s.identity.cwd = dir
	s.identity.file = ""
	s.basePath = filepath.Join(dir, "system.md")
	s.promptPath = filepath.Join(dir, "append-system.md")
	if err := writePrivateFile(s.basePath, []byte("You are an output-only assistant. Return only the requested answer.")); err != nil {
		_ = os.RemoveAll(dir)
		return errors.New("pi: output-only system prompt cannot be written")
	}
	if err := writePrivateFile(s.promptPath, []byte(s.cfg.systemPrompt)); err != nil {
		_ = os.RemoveAll(dir)
		return errors.New("pi: output-only append prompt cannot be written")
	}
	return nil
}

func (s *Session) launch(ctx context.Context) error {
	release, err := s.launchAttempt(ctx, s.cfg.startOwned)
	if err == nil {
		s.release = release
		return nil
	}
	if ctx.Err() != nil || !agentruntime.GuardianFallbackAllowed(err) {
		return errors.New("pi: native process startup failed before prompt delivery")
	}
	agentruntime.LogGuardianFallback(err)
	slog.Warn("pi: running without independent guardian cleanup")
	release, directErr := s.launchAttempt(ctx, s.cfg.startDirect)
	if directErr != nil {
		return errors.New("pi: direct native process startup failed before prompt delivery")
	}
	s.release = release
	return nil
}

func (s *Session) launchAttempt(ctx context.Context, starter ownedStarter) (func(), error) {
	if starter == nil {
		return nil, errors.New("pi: process starter unavailable")
	}
	args := append([]string(nil), s.cfg.extraArgs...)
	args = append(args, "--mode", "rpc")
	if s.toolless {
		// Pi 1.5.0 can leave RPC startup pending when --no-session is combined with --session-id.
		args = append(args, "--no-session",
			"--no-tools", "--no-extensions", "--no-mcp", "--no-skills", "--no-prompt-templates", "--no-context-files",
			"--system-prompt", s.basePath, "--append-system-prompt", s.promptPath, "--no-approve")
	} else {
		args = append(args, "--session-dir", s.identity.partition, "--append-system-prompt", s.promptPath)
		if s.identity.resume {
			args = append(args, "--session", s.identity.file)
		} else {
			args = append(args, "--session-id", s.identity.id)
		}
		if s.cfg.role == "proxy" {
			args = append(args, "--no-approve")
		}
	}
	if s.cfg.model != "" && !s.toolless {
		args = append(args, "--model", s.cfg.model)
	}
	if s.cfg.thinking != "" {
		args = append(args, "--thinking", s.cfg.thinking)
	}
	cmd := exec.Command(s.cfg.command, args...) //nolint:gosec -- explicitly configured executable, never a shell command.
	cmd.Dir = s.identity.cwd
	cmd.Env = s.cfg.env
	cmd.WaitDelay = 2 * time.Second
	preparePiProcess(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, writer, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	cmd.Stdout = writer
	// A nil stderr is the null device. An exec copy pipe could be inherited by
	// descendants and prevent Wait from converging after the leader exits.
	release, err := starter(ctx, cmd)
	_ = writer.Close()
	if err != nil {
		_ = stdin.Close()
		if closer, ok := cmd.Stdin.(io.Closer); ok {
			_ = closer.Close()
		}
		_ = stdout.Close()
		return nil, err
	}
	s.processMu.Lock()
	s.cmd, s.stdin, s.stdout = cmd, stdin, stdout
	s.processMu.Unlock()
	go s.waitForProcess(cmd, release)
	go s.readLoop(stdout)
	return release, nil
}

func (s *Session) waitForProcess(cmd *exec.Cmd, release func()) {
	defer close(s.waitDone)
	defer release()
	_ = cmd.Wait()
	// Leader exit is not proof that tool descendants exited. The guardian and
	// direct fallback both converge on the same owned process-group cleanup.
	_ = s.killProcessGroup()
}

func (s *Session) verifyHandshake(response rpcResponse) error {
	if !response.Success || response.Command != "get_state" {
		return errors.New("pi: native handshake was rejected before prompt delivery")
	}
	var state struct {
		SessionID   string `json:"sessionId"`
		SessionFile string `json:"sessionFile"`
		Model       struct {
			Input []string `json:"input"`
		} `json:"model"`
	}
	if json.Unmarshal(response.Data, &state) != nil {
		return errors.New("pi: native session identity mismatch before prompt delivery")
	}
	for _, input := range state.Model.Input {
		if input == "image" {
			s.imagesSupported = true
		}
	}
	if s.toolless {
		if state.SessionID == "" || strings.ContainsAny(state.SessionID, "/\\\x00") {
			return errors.New("pi: native session identity mismatch before prompt delivery")
		}
		if state.SessionFile != "" {
			return errors.New("pi: output-only session unexpectedly enabled transcript persistence")
		}
		s.identity.id = state.SessionID
		return nil
	}
	if state.SessionID != s.identity.id {
		return errors.New("pi: native session identity mismatch before prompt delivery")
	}
	if err := verifySessionFileBoundary(state.SessionFile, s.identity.partition); err != nil {
		return err
	}
	if s.identity.resume && filepath.Clean(state.SessionFile) != filepath.Clean(s.identity.file) {
		return errors.New("pi: native resume returned a different transcript")
	}
	s.identity.file = state.SessionFile
	return nil
}

func verifySessionFileBoundary(path, partition string) error {
	if path == "" || !filepath.IsAbs(path) {
		return errors.New("pi: native session file is outside private storage")
	}
	relative, err := filepath.Rel(partition, path)
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return errors.New("pi: native session file is outside private storage")
	}
	if info, err := os.Lstat(path); err == nil && (!info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
		return errors.New("pi: native session file is not a regular private file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("pi: native session file cannot be verified")
	}
	return nil
}

func (s *Session) nextID(prefix string) string {
	return fmt.Sprintf("cc-stand-pi-%d-%d", s.epoch, s.seq.Add(1))
}

func (s *Session) request(ctx context.Context, command string, fields map[string]any) (rpcResponse, error) {
	id := s.nextID(command)
	request := map[string]any{"id": id, "type": command}
	for key, value := range fields {
		request[key] = value
	}
	ch := make(chan rpcResponse, 2)
	s.pendMu.Lock()
	s.pending[id] = pendingRPC{command: command, ch: ch}
	s.pendMu.Unlock()
	defer func() {
		s.pendMu.Lock()
		delete(s.pending, id)
		s.pendMu.Unlock()
	}()
	if err := s.write(request); err != nil {
		return rpcResponse{}, err
	}
	select {
	case response := <-ch:
		return response, nil
	case <-ctx.Done():
		return rpcResponse{}, ctx.Err()
	case <-s.waitDone:
		return rpcResponse{}, errors.New("pi: RPC disconnected")
	}
}

func (s *Session) write(value any) error {
	_, err := s.writeN(value)
	return err
}

func (s *Session) writeN(value any) (int, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return 0, errors.New("pi: RPC request cannot be encoded")
	}
	data = append(data, '\n')
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed || !s.alive.Load() && s.cmd == nil {
		return 0, errors.New("pi: RPC is closed")
	}
	n, err := s.stdin.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	return n, err
}

func (s *Session) Send(prompt string, images []agentruntime.ImageAttachment, files []agentruntime.FileAttachment) error {
	return s.SendWithProgress(context.Background(), prompt, images, files, nil)
}

func (s *Session) SendWithProgress(ctx context.Context, prompt string, images []agentruntime.ImageAttachment, files []agentruntime.FileAttachment, _ func(agentruntime.SessionStartupProgress)) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return errors.New("pi: turn canceled before prompt delivery")
	}
	s.mu.Lock()
	if s.closed || !s.alive.Load() {
		s.mu.Unlock()
		return errors.New("pi: session is closed")
	}
	if s.turn != nil {
		s.mu.Unlock()
		return errors.New("pi: another turn is already active")
	}
	s.epoch++
	turn := &turnState{epoch: s.epoch, requestID: s.nextID("prompt"), ack: make(chan rpcResponse, 1), done: make(chan struct{})}
	s.turn = turn
	s.mu.Unlock()

	staged, nativeImages, err := s.preparePrompt(prompt, images, files, turn.epoch)
	if err != nil {
		s.clearTurn(turn)
		return err
	}
	request := map[string]any{"id": turn.requestID, "type": "prompt", "message": staged}
	if len(nativeImages) > 0 {
		request["images"] = nativeImages
	}
	s.pendMu.Lock()
	s.pending[turn.requestID] = pendingRPC{command: "prompt", turn: turn}
	s.pendMu.Unlock()

	stop := context.AfterFunc(ctx, func() {
		s.mu.Lock()
		writing := turn.writing
		s.mu.Unlock()
		if writing {
			s.failTurn(turn, "interrupted")
			return
		}
		_ = s.interruptEpoch(turn.epoch)
	})
	defer stop()
	s.mu.Lock()
	if turn.interrupted || s.closed || ctx.Err() != nil {
		s.mu.Unlock()
		s.clearTurn(turn)
		return errors.New("pi: turn interrupted before prompt delivery")
	}
	turn.writing = true
	s.mu.Unlock()
	written, writeErr := s.writeN(request)
	s.mu.Lock()
	turn.writing = false
	terminal := turn.terminal
	s.mu.Unlock()
	if writeErr != nil {
		if written == 0 && !terminal {
			s.clearTurn(turn)
			return errors.New("pi: prompt write failed before delivery")
		}
		if !terminal {
			s.failTurn(turn, "write_failed")
		}
		return nil
	}
	select {
	case response := <-turn.ack:
		if !response.Success {
			s.mu.Lock()
			evidence := turn.evidence
			s.mu.Unlock()
			if !evidence {
				s.clearTurn(turn)
				return errors.New("pi: prompt rejected before delivery")
			}
			s.failTurn(turn, "delivery_unknown")
			return nil
		}
		var data struct {
			Disposition string `json:"disposition"`
		}
		if json.Unmarshal(response.Data, &data) != nil {
			s.failTurn(turn, "invalid_response")
			return nil
		}
		switch data.Disposition {
		case "started":
			return nil
		case "handled", "queued":
			s.failTurn(turn, "not_started")
			return nil
		default:
			s.failTurn(turn, "invalid_response")
			return nil
		}
	case <-turn.done:
		return nil
	case <-s.waitDone:
		s.failTurn(turn, "delivery_unknown")
		return nil
	}
}

func (s *Session) clearTurn(turn *turnState) {
	s.mu.Lock()
	if s.turn == turn {
		s.turn = nil
	}
	turn.terminal = true
	s.mu.Unlock()
	turn.finish()
	s.pendMu.Lock()
	delete(s.pending, turn.requestID)
	s.pendMu.Unlock()
}

func (s *Session) RespondPermission(string, agentruntime.PermissionResult) error {
	return errors.New("pi: per-tool permission requests are unsupported")
}

func (s *Session) Events() <-chan agentruntime.Event { return s.events.out }
func (s *Session) CurrentSessionID() string          { return s.identity.id }
func (s *Session) Alive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && s.alive.Load()
}

func (s *Session) CaptureTurnInterrupt() (func() error, bool) {
	s.mu.Lock()
	turn := s.turn
	s.mu.Unlock()
	if turn == nil {
		return nil, false
	}
	epoch := turn.epoch
	return func() error { return s.interruptEpoch(epoch) }, true
}

func (s *Session) Interrupt() error {
	interrupt, ok := s.CaptureTurnInterrupt()
	if !ok {
		return errors.New("pi: no active turn")
	}
	return interrupt()
}

func (s *Session) interruptEpoch(epoch uint64) error {
	s.controlMu.Lock()
	defer s.controlMu.Unlock()
	s.mu.Lock()
	turn := s.turn
	if turn == nil || turn.epoch != epoch || turn.terminal || s.closed {
		s.mu.Unlock()
		return nil
	}
	turn.interrupted = true
	turn.finish()
	s.mu.Unlock()
	// Only validation and writes are serialized. Native responses arrive on the
	// reader goroutine and are never waited for while holding controlMu.
	if err := s.writeAsyncControl("clear_queue"); err != nil {
		s.failTurn(turn, "interrupted")
		return nil
	}
	if err := s.writeAsyncControl("abort"); err != nil {
		s.failTurn(turn, "interrupted")
		return nil
	}
	s.failTurn(turn, "interrupted")
	return nil
}

func (s *Session) writeAsyncControl(command string) error {
	id := s.nextID(command)
	s.pendMu.Lock()
	s.pending[id] = pendingRPC{command: command, ch: make(chan rpcResponse, 1)}
	s.pendMu.Unlock()
	if err := s.write(map[string]any{"id": id, "type": command}); err != nil {
		s.removePending(id)
		return err
	}
	return nil
}

func (s *Session) readLoop(stdout *os.File) {
	defer close(s.readDone)
	reader := bufio.NewReader(stdout)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			if len(line) > maxRPCFrame {
				s.transportFailed("frame_too_large")
			} else {
				line = []byte(strings.TrimSuffix(string(line), "\n"))
				line = []byte(strings.TrimSuffix(string(line), "\r"))
				var raw map[string]json.RawMessage
				if json.Unmarshal(line, &raw) != nil {
					s.transportFailed("invalid_frame")
				} else if !s.handleRecord(raw) {
					s.transportFailed("protocol_error")
				}
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				s.transportFailed("disconnected")
			} else {
				s.transportFailed("disconnected")
			}
			return
		}
	}
}

func (s *Session) handleRecord(raw map[string]json.RawMessage) bool {
	var typeName string
	if json.Unmarshal(raw["type"], &typeName) != nil {
		return false
	}
	if typeName == "response" {
		data, _ := json.Marshal(raw)
		var response rpcResponse
		var success bool
		if json.Unmarshal(data, &response) != nil || response.ID == "" || json.Unmarshal(raw["success"], &success) != nil {
			return false
		}
		s.pendMu.Lock()
		pending, ok := s.pending[response.ID]
		s.pendMu.Unlock()
		if !ok || pending.command != response.Command {
			return false
		}
		if pending.turn != nil {
			s.handlePromptResponse(pending.turn, response)
		} else {
			select {
			case pending.ch <- response:
			default:
				return false
			}
			s.pendMu.Lock()
			delete(s.pending, response.ID)
			s.pendMu.Unlock()
		}
		return true
	}
	if typeName == "extension_ui_request" {
		return s.handleExtensionUI(raw)
	}
	s.handleNativeEvent(typeName, raw)
	return true
}

func (s *Session) handlePromptResponse(turn *turnState, response rpcResponse) {
	s.mu.Lock()
	if turn.terminal {
		s.mu.Unlock()
		s.removePending(turn.requestID)
		return
	}
	first := !turn.ackReceived
	if first {
		turn.ackReceived = true
	}
	s.mu.Unlock()
	if first {
		turn.ack <- response
		return
	}
	// The fixed protocol emits a second success=false response with the same
	// request ID after a post-start failure. v1.5.0 omitted this response; this
	// adapter consumes the fixed behavior and never guesses from get_state.
	if !response.Success {
		s.failTurn(turn, "post_start_failure")
		return
	}
	s.failTurn(turn, "duplicate_response")
}

func (s *Session) handleExtensionUI(raw map[string]json.RawMessage) bool {
	var request struct {
		ID     string `json:"id"`
		Method string `json:"method"`
	}
	if json.Unmarshal(mustRaw(raw), &request) != nil || request.ID == "" {
		return false
	}
	switch request.Method {
	case "notify", "setStatus", "setWidget", "setTitle", "set_editor_text":
		return true
	case "select", "confirm", "input", "editor":
		return s.write(map[string]any{"type": "extension_ui_response", "id": request.ID, "cancelled": true}) == nil
	default:
		return false
	}
}

func mustRaw(raw map[string]json.RawMessage) []byte {
	data, _ := json.Marshal(raw)
	return data
}

func (s *Session) handleNativeEvent(typeName string, raw map[string]json.RawMessage) {
	s.mu.Lock()
	turn := s.turn
	if turn != nil && !turn.terminal {
		switch typeName {
		case "agent_start", "turn_start", "message_start", "message_update", "message_end", "tool_execution_start", "tool_execution_update", "tool_execution_end":
			turn.evidence = true
		}
	}
	s.mu.Unlock()
	if turn == nil {
		return
	}
	switch typeName {
	case "message_update":
		var nested struct {
			Event struct {
				Type         string `json:"type"`
				Delta        string `json:"delta"`
				Content      string `json:"content"`
				Reason       string `json:"reason"`
				ContentIndex int    `json:"contentIndex"`
			} `json:"assistantMessageEvent"`
		}
		if json.Unmarshal(mustRaw(raw), &nested) != nil {
			s.failTurn(turn, "protocol_error")
			return
		}
		switch nested.Event.Type {
		case "text_start":
			s.mu.Lock()
			if turn.textDeltas == nil {
				turn.textDeltas = make(map[int]bool)
			}
			delete(turn.textDeltas, nested.Event.ContentIndex)
			s.mu.Unlock()
		case "thinking_start":
			s.mu.Lock()
			if turn.thinkDeltas == nil {
				turn.thinkDeltas = make(map[int]bool)
			}
			delete(turn.thinkDeltas, nested.Event.ContentIndex)
			s.mu.Unlock()
		case "text_delta":
			s.mu.Lock()
			if turn.textDeltas == nil {
				turn.textDeltas = make(map[int]bool)
			}
			turn.textDeltas[nested.Event.ContentIndex] = true
			s.mu.Unlock()
			s.emitDisplay(turn, agentruntime.Event{Type: agentruntime.EventText, Content: nested.Event.Delta, SessionID: s.identity.id})
		case "thinking_delta":
			s.mu.Lock()
			if turn.thinkDeltas == nil {
				turn.thinkDeltas = make(map[int]bool)
			}
			turn.thinkDeltas[nested.Event.ContentIndex] = true
			s.mu.Unlock()
			s.emitDisplay(turn, agentruntime.Event{Type: agentruntime.EventThinking, Content: nested.Event.Delta, SessionID: s.identity.id})
		case "text_end":
			s.mu.Lock()
			seen := turn.textDeltas[nested.Event.ContentIndex]
			delete(turn.textDeltas, nested.Event.ContentIndex)
			s.mu.Unlock()
			if !seen {
				s.emitDisplay(turn, agentruntime.Event{Type: agentruntime.EventText, Content: nested.Event.Content, SessionID: s.identity.id})
			}
		case "thinking_end":
			s.mu.Lock()
			seen := turn.thinkDeltas[nested.Event.ContentIndex]
			delete(turn.thinkDeltas, nested.Event.ContentIndex)
			s.mu.Unlock()
			if !seen {
				s.emitDisplay(turn, agentruntime.Event{Type: agentruntime.EventThinking, Content: nested.Event.Content, SessionID: s.identity.id})
			}
		case "error":
			s.mu.Lock()
			turn.finalSet, turn.finalNormal, turn.finalText = false, false, ""
			s.mu.Unlock()
		}
	case "message_end":
		var record struct {
			Message struct {
				Role       string `json:"role"`
				StopReason string `json:"stopReason"`
				Content    []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(mustRaw(raw), &record) != nil || record.Message.Role != "assistant" {
			return
		}
		var text strings.Builder
		for _, block := range record.Message.Content {
			if block.Type == "text" {
				text.WriteString(block.Text)
			}
		}
		s.mu.Lock()
		turn.finalSet = true
		turn.finalNormal = record.Message.StopReason == "stop"
		turn.finalText = text.String()
		s.mu.Unlock()
	case "tool_execution_start":
		if s.toolless {
			s.failTurn(turn, "toolless_violation")
			return
		}
		var event struct {
			ID   string         `json:"toolCallId"`
			Name string         `json:"toolName"`
			Args map[string]any `json:"args"`
		}
		if json.Unmarshal(mustRaw(raw), &event) != nil || event.ID == "" {
			s.failTurn(turn, "protocol_error")
			return
		}
		args, _ := json.Marshal(event.Args)
		s.emitCritical(turn, agentruntime.Event{Type: agentruntime.EventToolUse, ToolCallID: event.ID, ToolName: event.Name, ToolInput: string(args), SessionID: s.identity.id})
	case "tool_execution_end":
		var event struct {
			ID      string `json:"toolCallId"`
			Name    string `json:"toolName"`
			IsError bool   `json:"isError"`
			Result  any    `json:"result"`
		}
		if json.Unmarshal(mustRaw(raw), &event) != nil || event.ID == "" {
			s.failTurn(turn, "protocol_error")
			return
		}
		result := toolResultText(event.Result)
		success := !event.IsError
		status := "completed"
		if !success {
			status = "failed"
		}
		s.emitCritical(turn, agentruntime.Event{Type: agentruntime.EventToolResult, ToolCallID: event.ID, ToolName: event.Name, ToolResult: result, ToolStatus: status, ToolSuccess: &success, SessionID: s.identity.id})
	case "extension_error":
		s.failTurn(turn, "extension_failure")
	case "compaction_end":
		var event struct {
			Error string `json:"errorMessage"`
		}
		if json.Unmarshal(mustRaw(raw), &event) == nil && event.Error != "" {
			s.failTurn(turn, "compaction_failure")
		}
	case "agent_settled":
		var event struct {
			Aborted bool `json:"aborted"`
		}
		if json.Unmarshal(mustRaw(raw), &event) != nil {
			s.failTurn(turn, "protocol_error")
			return
		}
		s.mu.Lock()
		interrupted := turn.interrupted
		valid := turn.finalSet && turn.finalNormal && !event.Aborted && !interrupted
		content := turn.finalText
		s.mu.Unlock()
		if !valid {
			s.failTurn(turn, "invalid_settlement")
			return
		}
		s.finishSuccess(turn, content)
	}
}

func toolResultText(result any) string {
	if object, ok := result.(map[string]any); ok {
		if content, ok := object["content"].([]any); ok {
			var text strings.Builder
			for _, item := range content {
				if block, ok := item.(map[string]any); ok && block["type"] == "text" {
					text.WriteString(fmt.Sprint(block["text"]))
				}
			}
			return text.String()
		}
	}
	if text, ok := result.(string); ok {
		return text
	}
	data, _ := json.Marshal(result)
	return string(data)
}

func (s *Session) emitDisplay(turn *turnState, event agentruntime.Event) {
	if event.Content == "" {
		return
	}
	if !s.events.publish(event, false) {
		s.failTurn(turn, "display_overflow")
	}
}

func (s *Session) emitCritical(turn *turnState, event agentruntime.Event) {
	if !s.events.publish(event, false) {
		s.failTurn(turn, "control_overflow")
	}
}

func (s *Session) finishSuccess(turn *turnState, content string) {
	s.mu.Lock()
	if s.turn != turn || turn.terminal {
		s.mu.Unlock()
		return
	}
	turn.terminal = true
	ackReceived := turn.ackReceived
	s.turn = nil
	s.mu.Unlock()
	turn.finish()
	if ackReceived {
		s.removePending(turn.requestID)
	}
	s.events.publish(agentruntime.Event{Type: agentruntime.EventResult, Done: true, Content: content, SessionID: s.identity.id}, true)
}

func (s *Session) failTurn(turn *turnState, reason string) {
	s.mu.Lock()
	if s.turn != turn || turn.terminal {
		s.mu.Unlock()
		return
	}
	turn.terminal = true
	s.turn = nil
	s.mu.Unlock()
	turn.finish()
	s.removePending(turn.requestID)
	s.events.publish(agentruntime.Event{Type: agentruntime.EventError, Done: true,
		Error: errors.New("pi: native turn failed (" + reason + "); prompt was not replayed"), SessionID: s.identity.id}, true)
	// Delivered and uncertain failures retire the transport. Cleanup errors never
	// rewrite this business result into a retryable Send error.
	go func() { _ = s.Close() }()
}

func (s *Session) removePending(id string) {
	s.pendMu.Lock()
	delete(s.pending, id)
	s.pendMu.Unlock()
}

func (s *Session) transportFailed(reason string) {
	s.pendMu.Lock()
	pending := s.pending
	s.pending = make(map[string]pendingRPC)
	s.pendMu.Unlock()
	for _, item := range pending {
		if item.ch != nil {
			select {
			case item.ch <- rpcResponse{Command: item.command, Error: "disconnected"}:
			default:
			}
		}
	}
	s.mu.Lock()
	turn := s.turn
	s.alive.Store(false)
	s.mu.Unlock()
	if turn != nil {
		s.failTurn(turn, reason)
	}
}

func (s *Session) preparePrompt(prompt string, images []agentruntime.ImageAttachment, files []agentruntime.FileAttachment, epoch uint64) (string, []map[string]string, error) {
	if len(images) > 0 && !s.imagesSupported {
		return "", nil, errors.New("pi: selected model does not accept images; zero prompt delivered")
	}
	paths, err := stageAttachments(s.identity.cwd, epoch, files)
	if err != nil {
		return "", nil, errors.New("pi: attachment staging failed; zero prompt delivered")
	}
	if len(paths) > 0 {
		prompt += "\n\nPlease read these attached files:\n" + strings.Join(paths, "\n")
	}
	if strings.HasPrefix(prompt, "/") {
		prompt = "\n" + prompt
	}
	nativeImages := make([]map[string]string, 0, len(images))
	for _, image := range images {
		mime := strings.ToLower(strings.TrimSpace(image.MimeType))
		if mime == "" {
			mime = "image/png"
		}
		switch mime {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
		default:
			return "", nil, errors.New("pi: unsupported native image type; zero prompt delivered")
		}
		if len(image.Data) == 0 || len(image.Data) > maxRPCFrame/2 {
			return "", nil, errors.New("pi: invalid native image data; zero prompt delivered")
		}
		nativeImages = append(nativeImages, map[string]string{"type": "image", "data": base64.StdEncoding.EncodeToString(image.Data), "mimeType": mime})
	}
	return prompt, nativeImages, nil
}

func (s *Session) CloseEphemeral() error { return s.Close() }

func (s *Session) Close() error {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.alive.Store(false)
		s.mu.Unlock()
		s.processMu.Lock()
		stdin, cmd := s.stdin, s.cmd
		s.processMu.Unlock()
		if stdin != nil {
			_ = stdin.Close()
		}
		if cmd != nil && cmd.Process != nil {
			select {
			case <-s.waitDone:
			case <-time.After(s.cfg.closeGrace):
			}
			killErr := s.killProcessGroup()
			select {
			case <-s.waitDone:
			case <-time.After(s.cfg.closeKillWait):
				s.closeErr = errors.Join(s.closeErr, errors.New("pi: native process cleanup timed out"))
			}
			if killErr != nil {
				s.closeErr = errors.Join(s.closeErr, killErr)
			}
		}
		if s.stdout != nil {
			_ = s.stdout.Close()
		}
		select {
		case <-s.readDone:
		case <-time.After(s.cfg.closeReadWait):
			s.closeErr = errors.Join(s.closeErr, errors.New("pi: native output cleanup timed out"))
		}
		s.events.close()
		select {
		case <-s.events.done:
		case <-time.After(s.cfg.closeReadWait):
			s.events.abandon()
			<-s.events.done
		}
		s.cleanupFiles()
		if s.closeErr != nil {
			pid, command := 0, filepath.Base(s.cfg.command)
			if cmd != nil && cmd.Process != nil {
				pid = cmd.Process.Pid
			}
			s.cfg.leakRegistry.Record(agentruntime.ProcessLeak{Owner: "pi", PID: pid, Command: command, Reason: "bounded native process cleanup failed"})
		}
	})
	return s.closeErr
}

func (s *Session) cleanupFiles() {
	if s.promptPath != "" {
		_ = os.Remove(s.promptPath)
	}
	if s.cleanupDir != "" {
		_ = os.RemoveAll(s.cleanupDir)
	}
}

var (
	_ agentruntime.AgentSession           = (*Session)(nil)
	_ agentruntime.SessionProgressSender  = (*Session)(nil)
	_ agentruntime.TurnInterruptCapturer  = (*Session)(nil)
	_ agentruntime.Interruptible          = (*Session)(nil)
	_ agentruntime.EphemeralSessionCloser = (*Session)(nil)
)
