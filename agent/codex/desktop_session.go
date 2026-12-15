package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

type codexDesktopTurn struct {
	TurnID string `json:"turnId"`
	ID     string `json:"id"`
	Status string `json:"status"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
	Items []struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		Message string `json:"message"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"items"`
	Params struct {
		Input []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"input"`
	} `json:"params"`
}

type codexDesktopConversationState struct {
	codexDesktopConversationSummary
	Turns       []codexDesktopTurn `json:"turns"`
	TurnHistory *struct {
		Kind    string `json:"kind"`
		History struct {
			EntitiesByKey map[string]json.RawMessage `json:"entitiesByKey"`
		} `json:"history"`
	} `json:"turnHistory"`
}

func (s codexDesktopConversationState) turn(turnID string) *codexDesktopTurn {
	turnID = strings.TrimSpace(turnID)
	for index := range s.Turns {
		if s.Turns[index].id() == turnID {
			return &s.Turns[index]
		}
	}
	if s.TurnHistory == nil {
		return nil
	}
	for _, raw := range s.TurnHistory.History.EntitiesByKey {
		var turn codexDesktopTurn
		if json.Unmarshal(raw, &turn) == nil && turn.id() == turnID {
			return &turn
		}
	}
	return nil
}

func (t *codexDesktopTurn) id() string {
	if t == nil {
		return ""
	}
	if id := strings.TrimSpace(t.TurnID); id != "" {
		return id
	}
	return strings.TrimSpace(t.ID)
}

func (t *codexDesktopTurn) userPrompt() string {
	if t == nil {
		return ""
	}
	parts := make([]string, 0, len(t.Params.Input))
	for _, input := range t.Params.Input {
		if input.Type == "text" && strings.TrimSpace(input.Text) != "" {
			parts = append(parts, strings.TrimSpace(input.Text))
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

func (s codexDesktopConversationState) latestUserPrompt() string {
	latestID := ""
	latestPrompt := ""
	consider := func(turn codexDesktopTurn) {
		id := turn.id()
		prompt := turn.userPrompt()
		// Codex thread/turn IDs are UUIDv7, so their canonical string order is
		// chronological. Empty-input continuation/compaction turns are skipped
		// in favor of the latest actual user request.
		if id != "" && prompt != "" && id > latestID {
			latestID = id
			latestPrompt = prompt
		}
	}
	for _, turn := range s.Turns {
		consider(turn)
	}
	if s.TurnHistory != nil {
		for _, raw := range s.TurnHistory.History.EntitiesByKey {
			var turn codexDesktopTurn
			if json.Unmarshal(raw, &turn) == nil {
				consider(turn)
			}
		}
	}
	return summarizeCodexDesktopTask(latestPrompt)
}

func summarizeCodexDesktopTask(prompt string) string {
	prompt = strings.TrimSpace(prompt)
	if marker := strings.LastIndex(prompt, "## My request:"); marker >= 0 {
		prompt = strings.TrimSpace(prompt[marker+len("## My request:"):])
	}
	prompt = strings.Join(strings.Fields(prompt), " ")
	const maxRunes = 240
	runes := []rune(prompt)
	if len(runes) > maxRunes {
		prompt = string(runes[:maxRunes]) + "…"
	}
	return prompt
}

func (t *codexDesktopTurn) finalText() string {
	if t == nil {
		return ""
	}
	for index := len(t.Items) - 1; index >= 0; index-- {
		if t.Items[index].Type != "agentMessage" {
			continue
		}
		if text := strings.TrimSpace(t.Items[index].Text); text != "" {
			return text
		}
	}
	return ""
}

type codexDesktopIPCSession struct {
	ctx       context.Context
	cancel    context.CancelFunc
	client    *codexDesktopIPCClient
	threadID  string
	ownerID   string
	workDir   string
	codexHome string
	events    chan agentruntime.Event
	alive     atomic.Bool

	mu        sync.Mutex
	sent      bool
	following bool
	closeOnce sync.Once
	wg        sync.WaitGroup
}

func newCodexDesktopIPCSession(ctx context.Context, workDir, threadID, codexHome string) (*codexDesktopIPCSession, error) {
	return newCodexDesktopIPCSessionAtPath(ctx, workDir, threadID, codexHome, codexDesktopIPCPath(codexHome))
}

func newCodexDesktopIPCSessionAtPath(ctx context.Context, workDir, threadID, codexHome, socketPath string) (*codexDesktopIPCSession, error) {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return nil, errors.New("codex Desktop IPC thread id is required")
	}
	client, err := dialCodexDesktopIPC(ctx, socketPath)
	if err != nil {
		return nil, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = client.Close()
		}
	}()
	ownerCtx, cancelOwner := context.WithTimeout(ctx, 3*time.Second)
	ownerID, err := client.findThreadOwner(ownerCtx, threadID)
	cancelOwner()
	if err != nil {
		if isCodexDesktopNoClient(err) {
			return nil, fmt.Errorf("codex Desktop thread %q no longer has an IPC owner; refresh the execution list before continuing", threadID)
		}
		return nil, err
	}
	snapshotCtx, cancelSnapshot := context.WithTimeout(ctx, 3*time.Second)
	snapshot, err := client.snapshot(snapshotCtx, threadID, ownerID)
	cancelSnapshot()
	if err != nil {
		return nil, err
	}
	summary, err := decodeCodexDesktopConversationSummary(snapshot)
	if err != nil {
		return nil, err
	}
	wantCWD := canonicalCodexCWD(workDir)
	if gotCWD := canonicalCodexCWD(summary.CWD); gotCWD == "" || gotCWD != wantCWD {
		return nil, fmt.Errorf("codex Desktop thread %q cwd is %q, want %q", threadID, gotCWD, wantCWD)
	}
	status, resumable := codexDesktopStatus(summary.ThreadRuntimeStatus.Type)
	if status == agentruntime.AgentSessionStatusRunning {
		return nil, fmt.Errorf("codex Desktop thread %q has an active turn; finish or cancel it in Desktop before continuing", threadID)
	}
	if !resumable {
		return nil, fmt.Errorf("codex Desktop thread %q has unsupported runtime status %q", threadID, summary.ThreadRuntimeStatus.Type)
	}
	sessionCtx, sessionCancel := context.WithCancel(ctx)
	session := &codexDesktopIPCSession{
		ctx:       sessionCtx,
		cancel:    sessionCancel,
		client:    client,
		threadID:  threadID,
		ownerID:   ownerID,
		workDir:   wantCWD,
		codexHome: strings.TrimSpace(codexHome),
		events:    make(chan agentruntime.Event, 32),
		following: true,
	}
	session.alive.Store(true)
	cleanup = false
	return session, nil
}

func (s *codexDesktopIPCSession) Send(prompt string, images []agentruntime.ImageAttachment, files []agentruntime.FileAttachment) error {
	if len(images) != 0 || len(files) != 0 {
		return errors.New("codex Desktop IPC continuation does not support attachments")
	}
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return errors.New("codex Desktop IPC prompt is empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sent {
		return errors.New("codex Desktop IPC session accepts one prompt per run")
	}
	if !s.alive.Load() {
		return errors.New("codex Desktop IPC session is closed")
	}
	checkCtx, cancelCheck := context.WithTimeout(s.ctx, 3*time.Second)
	snapshot, err := s.client.snapshot(checkCtx, s.threadID, s.ownerID)
	cancelCheck()
	if err != nil {
		return err
	}
	summary, err := decodeCodexDesktopConversationSummary(snapshot)
	if err != nil {
		return err
	}
	status, resumable := codexDesktopStatus(summary.ThreadRuntimeStatus.Type)
	if status == agentruntime.AgentSessionStatusRunning {
		return fmt.Errorf("codex Desktop thread %q became active before continuation; retry after it finishes", s.threadID)
	}
	if !resumable {
		return fmt.Errorf("codex Desktop thread %q changed to unsupported runtime status %q before continuation", s.threadID, summary.ThreadRuntimeStatus.Type)
	}
	startedAt := time.Now().UTC()
	startCtx, cancelStart := context.WithTimeout(s.ctx, 30*time.Second)
	turnID, err := s.client.startTurn(startCtx, s.threadID, s.ownerID, prompt)
	cancelStart()
	if err != nil {
		return err
	}
	s.sent = true
	s.wg.Add(1)
	go s.monitor(startedAt, turnID)
	return nil
}

func (s *codexDesktopIPCSession) monitor(startedAt time.Time, turnID string) {
	defer s.wg.Done()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	consecutiveErrors := 0
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		}
		snapshotCtx, cancelSnapshot := context.WithTimeout(s.ctx, 3*time.Second)
		snapshot, err := s.client.snapshot(snapshotCtx, s.threadID, s.ownerID)
		cancelSnapshot()
		if err != nil {
			if s.ctx.Err() != nil {
				return
			}
			consecutiveErrors++
			if consecutiveErrors < 3 {
				continue
			}
			if text, _ := latestCodexFinalAnswerAfter(s.threadID, s.codexHome, startedAt); text != "" {
				s.emit(agentruntime.Event{Type: agentruntime.EventResult, Content: text, Done: true, SessionID: s.threadID})
				return
			}
			s.emitError(err)
			return
		}
		consecutiveErrors = 0
		var state codexDesktopConversationState
		if err := json.Unmarshal(snapshot.State, &state); err != nil {
			s.emitError(fmt.Errorf("codex Desktop IPC decode turn state: %w", err))
			return
		}
		turn := state.turn(turnID)
		if turn == nil {
			continue
		}
		switch strings.TrimSpace(turn.Status) {
		case "failed", "cancelled", "interrupted":
			message := "Codex Desktop task " + strings.TrimSpace(turn.Status)
			if turn.Error != nil && strings.TrimSpace(turn.Error.Message) != "" {
				message += ": " + strings.TrimSpace(turn.Error.Message)
			}
			s.emitError(errors.New(message))
			return
		case "completed":
			text := turn.finalText()
			if text == "" {
				text, _ = latestCodexFinalAnswerAfter(s.threadID, s.codexHome, startedAt)
			}
			if text == "" {
				text = "Codex Desktop task completed, but IPC did not expose a final assistant message."
			}
			s.emit(agentruntime.Event{Type: agentruntime.EventResult, Content: text, Done: true, SessionID: s.threadID})
			return
		}
	}
}

func latestCodexFinalAnswerAfter(sessionID, codexHome string, after time.Time) (string, error) {
	root := filepath.Join(resolveCodexHomeDir(codexHome), "sessions")
	var paths []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil || info == nil || info.IsDir() {
			return nil
		}
		if strings.HasSuffix(path, ".jsonl") && strings.Contains(filepath.Base(path), sessionID) {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	var latestAt time.Time
	latestText := ""
	for _, path := range paths {
		file, err := os.Open(path)
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 64*1024), 32*1024*1024)
		for scanner.Scan() {
			var raw struct {
				Timestamp string `json:"timestamp"`
				Type      string `json:"type"`
				Payload   struct {
					Type    string `json:"type"`
					Role    string `json:"role"`
					Phase   string `json:"phase"`
					Content []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
				} `json:"payload"`
			}
			if json.Unmarshal(scanner.Bytes(), &raw) != nil || raw.Type != "response_item" ||
				raw.Payload.Type != "message" || raw.Payload.Role != "assistant" || raw.Payload.Phase != "final_answer" {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, raw.Timestamp)
			if err != nil || at.Before(after) || !at.After(latestAt) {
				continue
			}
			parts := make([]string, 0, len(raw.Payload.Content))
			for _, content := range raw.Payload.Content {
				if content.Type == "output_text" && strings.TrimSpace(content.Text) != "" {
					parts = append(parts, content.Text)
				}
			}
			if len(parts) != 0 {
				latestAt = at
				latestText = strings.Join(parts, "\n")
			}
		}
		_ = file.Close()
	}
	return strings.TrimSpace(latestText), nil
}

func (s *codexDesktopIPCSession) emit(event agentruntime.Event) bool {
	select {
	case s.events <- event:
		return true
	case <-s.ctx.Done():
		return false
	}
}

func (s *codexDesktopIPCSession) emitError(err error) {
	if err == nil {
		return
	}
	s.emit(agentruntime.Event{Type: agentruntime.EventError, Content: err.Error(), Error: err, Done: true, SessionID: s.threadID})
}

func (s *codexDesktopIPCSession) RespondPermission(string, agentruntime.PermissionResult) error {
	return agentruntime.ErrNotSupported
}

func (s *codexDesktopIPCSession) Events() <-chan agentruntime.Event { return s.events }

func (s *codexDesktopIPCSession) CurrentSessionID() string { return s.threadID }

func (s *codexDesktopIPCSession) Alive() bool { return s.alive.Load() }

func (s *codexDesktopIPCSession) Close() error {
	var closeErr error
	s.closeOnce.Do(func() {
		s.alive.Store(false)
		s.cancel()
		// Send holds mu until it has either returned or registered its monitor
		// goroutine. Crossing this mutex before Wait prevents a concurrent Send
		// from calling wg.Add after Close has already observed a zero count.
		s.mu.Lock()
		s.mu.Unlock()
		s.wg.Wait()
		if s.following {
			_ = s.client.setFollowing(s.threadID, s.ownerID, false)
			s.following = false
		}
		closeErr = s.client.Close()
		close(s.events)
	})
	return closeErr
}

var _ agentruntime.AgentSession = (*codexDesktopIPCSession)(nil)
