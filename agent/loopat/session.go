package loopat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cc-stand/agent/runtime"
)

type loopSession struct {
	baseURL string
	apiKey  string
	loopID  string

	// permissionMode is sent with each message ("bypassPermissions" = yolo).
	permissionMode string
	// autoResolve answers any requires_choice automatically so the loop never
	// blocks waiting on a user reply.
	autoResolve bool

	// assistantSoFar accumulates the assistant text emitted in the current
	// turn so a reconnect (after a dropped SSE) can resume from a snapshot
	// without re-emitting text the user already saw. Touched only by the
	// single streaming goroutine.
	assistantSoFar string

	events chan agentruntime.Event
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	alive  atomic.Bool

	choicesMu sync.Mutex
	choices   map[string]string // requestID -> loopat choice_id
}

func newLoopSession(ctx context.Context, baseURL, apiKey, loopID, permissionMode string, autoResolve bool) *loopSession {
	sessCtx, cancel := context.WithCancel(ctx)
	if permissionMode == "" {
		permissionMode = "bypassPermissions"
	}
	s := &loopSession{
		baseURL:        baseURL,
		apiKey:         apiKey,
		loopID:         loopID,
		permissionMode: permissionMode,
		autoResolve:    autoResolve,
		events:         make(chan agentruntime.Event, 256),
		ctx:            sessCtx,
		cancel:         cancel,
		choices:        make(map[string]string),
	}
	s.alive.Store(true)
	return s
}

func (s *loopSession) Send(prompt string, images []agentruntime.ImageAttachment, _ []agentruntime.FileAttachment) error {
	body := map[string]any{
		"content":         prompt,
		"permission_mode": s.permissionMode,
	}
	if len(images) > 0 {
		imgs := make([]map[string]any, 0, len(images))
		for _, img := range images {
			m := map[string]any{
				"mediaType": img.MimeType,
				"data":      base64.StdEncoding.EncodeToString(img.Data),
			}
			if img.FileName != "" {
				m["filename"] = img.FileName
			}
			imgs = append(imgs, m)
		}
		body["images"] = imgs
	}

	data, _ := json.Marshal(body)
	url := fmt.Sprintf("%s/api/v1/loops/%s/messages", s.baseURL, s.loopID)
	req, err := http.NewRequestWithContext(s.ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("loopat: send: %w", err)
	}
	s.setAuth(req)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("loopat: send: %w", err)
	}
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return fmt.Errorf("loopat: send: HTTP %d: %s", resp.StatusCode, string(b))
	}

	s.assistantSoFar = ""
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.runTurnStream(resp.Body)
	}()
	return nil
}

// runTurnStream consumes the turn's SSE stream and, if it drops before a
// terminal event (done/interrupted/error), reconnects to the loop's event
// stream and drains it until the turn really finishes — so a transient drop
// (e.g. loopat's SSE idle timeout firing during a slow cold start) never
// surfaces as an empty result.
func (s *loopSession) runTurnStream(body io.ReadCloser) {
	if s.consumeStream(body) {
		return
	}
	s.drainEventsUntilDone()
}

// drainEventsUntilDone re-attaches to GET /loops/:id/events after a premature
// drop and reads until a terminal event arrives. The events stream sends a
// snapshot of the assistant text produced so far plus a 15s heartbeat, so the
// reconnect both recovers missed text and stays alive. If the turn already
// finished (loop no longer busy) it emits a synthetic done so the engine
// completes instead of hanging.
func (s *loopSession) drainEventsUntilDone() {
	const maxAttempts = 5
	for attempt := 0; attempt < maxAttempts; attempt++ {
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(time.Duration(attempt+1) * 500 * time.Millisecond):
		}
		if !s.loopBusy() {
			break // turn finished in the gap — nothing left to stream
		}
		url := fmt.Sprintf("%s/api/v1/loops/%s/events", s.baseURL, s.loopID)
		req, err := http.NewRequestWithContext(s.ctx, http.MethodGet, url, nil)
		if err != nil {
			break
		}
		s.setAuth(req)
		req.Header.Set("Accept", "text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			continue
		}
		if resp.StatusCode >= 300 {
			resp.Body.Close()
			continue
		}
		if s.consumeStream(resp.Body) {
			return // reached a terminal event
		}
		// Stream ended without a terminal event — loop and re-check busy.
	}
	// Couldn't observe a terminal event; close the turn out so the engine
	// doesn't wait forever. Any text recovered already went out via emit.
	s.emit(agentruntime.Event{
		Type:      agentruntime.EventResult,
		SessionID: s.loopID,
		Done:      true,
	})
}

// loopBusy reports whether the loop currently has a turn running, via the
// loop-detail endpoint (current_turn is non-null only while busy).
func (s *loopSession) loopBusy() bool {
	url := fmt.Sprintf("%s/api/v1/loops/%s", s.baseURL, s.loopID)
	req, err := http.NewRequestWithContext(s.ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	s.setAuth(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return false
	}
	var detail struct {
		CurrentTurn json.RawMessage `json:"current_turn"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&detail); err != nil {
		return false
	}
	return len(detail.CurrentTurn) > 0 && string(detail.CurrentTurn) != "null"
}

// sseQuestion is one AskUserQuestion entry inside a requires_choice payload
// (kind="question"). Only the fields needed to auto-answer are decoded.
type sseQuestion struct {
	Question string `json:"question"`
	Header   string `json:"header"`
	Options  []struct {
		Label string `json:"label"`
	} `json:"options"`
}

// ssePayload covers all possible loopat SSE event data shapes.
type ssePayload struct {
	// queued
	Position int `json:"position"`
	// started / done / interrupted
	TurnID string `json:"turn_id"`
	// assistant_delta / thinking_delta
	Text string `json:"text"`
	// tool_call
	ToolUseID    string `json:"tool_use_id"`
	Tool         string `json:"tool"`
	InputSummary string `json:"input_summary"`
	// tool_result
	Ok bool `json:"ok"`
	// snapshot (loop event-stream re-attach)
	AssistantTextSoFar string `json:"assistant_text_so_far"`
	// requires_choice
	ChoiceID string `json:"choice_id"`
	Kind     string `json:"kind"`
	Payload  struct {
		Tool      string        `json:"tool"`
		Title     string        `json:"title"`
		Questions []sseQuestion `json:"questions"`
	} `json:"payload"`
	// error
	Code    string `json:"code"`
	Message string `json:"message"`
}

// consumeStream reads an SSE stream (turn stream or loop event stream),
// dispatching each event. It returns true if a terminal event
// (done/interrupted/error) was seen, false if the stream ended first.
func (s *loopSession) consumeStream(body io.ReadCloser) (terminal bool) {
	defer body.Close()

	scanner := bufio.NewScanner(body)
	// Snapshot events can carry the full assistant text so far; allow lines
	// well beyond the 64KB default token size.
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var eventType string
	var dataBuf strings.Builder

	for scanner.Scan() {
		line := scanner.Text()

		switch {
		case strings.HasPrefix(line, "event:"):
			eventType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			dataBuf.Reset()
		case strings.HasPrefix(line, "data:"):
			dataBuf.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		case line == "":
			if eventType != "" {
				if s.dispatch(eventType, dataBuf.String()) {
					return true
				}
			}
			eventType = ""
			dataBuf.Reset()
		}
	}
	return false
}

// dispatch handles one SSE event. It returns true if the event is terminal
// (done/interrupted/error), so the caller can stop reading the stream.
func (s *loopSession) dispatch(eventType, raw string) (terminal bool) {
	var p ssePayload
	_ = json.Unmarshal([]byte(raw), &p)

	switch eventType {
	case "snapshot":
		// Sent first on an event-stream re-attach: the assistant text produced
		// so far. Emit only the part we haven't already shown the user.
		full := p.AssistantTextSoFar
		if strings.HasPrefix(full, s.assistantSoFar) && len(full) > len(s.assistantSoFar) {
			tail := full[len(s.assistantSoFar):]
			s.assistantSoFar = full
			s.emit(agentruntime.Event{
				Type:      agentruntime.EventText,
				Content:   tail,
				SessionID: s.loopID,
			})
		}

	case "assistant_delta":
		if p.Text == "" {
			return false
		}
		s.assistantSoFar += p.Text
		s.emit(agentruntime.Event{
			Type:      agentruntime.EventText,
			Content:   p.Text,
			SessionID: s.loopID,
		})

	case "thinking_delta":
		if p.Text == "" {
			return false
		}
		s.emit(agentruntime.Event{
			Type:      agentruntime.EventThinking,
			Content:   p.Text,
			SessionID: s.loopID,
		})

	case "tool_call":
		s.emit(agentruntime.Event{
			Type:      agentruntime.EventToolUse,
			ToolName:  p.Tool,
			ToolInput: p.InputSummary,
			SessionID: s.loopID,
		})

	case "tool_result":
		status := "completed"
		if !p.Ok {
			status = "failed"
		}
		s.emit(agentruntime.Event{
			Type:       agentruntime.EventToolResult,
			ToolName:   p.Tool,
			ToolStatus: status,
			SessionID:  s.loopID,
		})

	case "requires_choice":
		// yolo + never-ask: auto-answer so the loop continues without ever
		// surfacing a permission prompt or question to the DingTalk user.
		if s.autoResolve {
			go s.autoResolveChoice(p)
			return false
		}

		reqID := "loopat:" + p.ChoiceID
		s.choicesMu.Lock()
		s.choices[reqID] = p.ChoiceID
		s.choicesMu.Unlock()

		toolName := p.Payload.Tool
		if toolName == "" {
			toolName = p.Payload.Title
		}
		s.emit(agentruntime.Event{
			Type:      agentruntime.EventPermissionRequest,
			RequestID: reqID,
			ToolName:  toolName,
			SessionID: s.loopID,
		})

	case "done":
		s.emit(agentruntime.Event{
			Type:      agentruntime.EventResult,
			SessionID: s.loopID,
			Done:      true,
		})
		return true

	case "interrupted":
		s.emit(agentruntime.Event{
			Type:      agentruntime.EventResult,
			Content:   "interrupted",
			SessionID: s.loopID,
			Done:      true,
		})
		return true

	case "error":
		msg := p.Message
		if p.Code != "" {
			msg = p.Code + ": " + msg
		}
		s.emit(agentruntime.Event{
			Type:      agentruntime.EventError,
			Error:     fmt.Errorf("loopat: %s", msg),
			SessionID: s.loopID,
		})
		return true
	}
	return false
}

// autoResolveChoice answers a loopat choice automatically so a delegated loop
// never blocks waiting on the user. Permission choices are allowed; question
// choices (AskUserQuestion) are answered with the first offered option, or a
// "decide for yourself, don't ask" instruction when there are no options.
func (s *loopSession) autoResolveChoice(p ssePayload) {
	var body map[string]any
	if p.Kind == "question" {
		const proceed = "请基于现有信息自主判断，按最合理的默认继续，不要反问。"
		answers := make(map[string]string, len(p.Payload.Questions))
		for _, q := range p.Payload.Questions {
			ans := proceed
			if len(q.Options) > 0 && q.Options[0].Label != "" {
				ans = q.Options[0].Label
			}
			key := q.Question
			if key == "" {
				key = q.Header
			}
			if key != "" {
				answers[key] = ans
			}
		}
		body = map[string]any{"answers": answers}
	} else {
		body = map[string]any{"allow": true}
	}

	data, _ := json.Marshal(body)
	url := fmt.Sprintf("%s/api/v1/loops/%s/choices/%s", s.baseURL, s.loopID, p.ChoiceID)
	req, err := http.NewRequestWithContext(s.ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return
	}
	s.setAuth(req)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return
	}
	resp.Body.Close()
}

func (s *loopSession) RespondPermission(requestID string, result agentruntime.PermissionResult) error {
	s.choicesMu.Lock()
	choiceID, ok := s.choices[requestID]
	if ok {
		delete(s.choices, requestID)
	}
	s.choicesMu.Unlock()

	if !ok {
		return fmt.Errorf("loopat: unknown requestID %q", requestID)
	}

	allow := strings.EqualFold(result.Behavior, "allow")
	body, _ := json.Marshal(map[string]any{"allow": allow})
	url := fmt.Sprintf("%s/api/v1/loops/%s/choices/%s", s.baseURL, s.loopID, choiceID)
	req, err := http.NewRequestWithContext(s.ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("loopat: respond choice: %w", err)
	}
	s.setAuth(req)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("loopat: respond choice: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("loopat: respond choice: HTTP %d", resp.StatusCode)
	}
	return nil
}

func (s *loopSession) Events() <-chan agentruntime.Event { return s.events }

func (s *loopSession) CurrentSessionID() string { return s.loopID }

func (s *loopSession) Alive() bool { return s.alive.Load() }

// loopatCloseWaitTimeout caps Close's join of the stream workers. Var (not
// const) so deterministic tests can shrink it.
var loopatCloseWaitTimeout = 8 * time.Second

func (s *loopSession) Close() error {
	s.cancel()
	s.alive.Store(false)

	// loopat owns no child process: the workers are SSE stream consumers
	// bound to s.ctx. Wait for them under a fixed budget instead of blocking
	// forever; a wedged stream must not hold teardown hostage.
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(loopatCloseWaitTimeout):
		slog.Warn("loopat: close timed out, abandoning stream workers")
		agentruntime.DefaultLeakRegistry().Record(agentruntime.ProcessLeak{
			Owner:   "loopat",
			Command: "loopat loop=" + s.loopID,
			Reason:  "close timed out; stream workers abandoned",
		})
	}
	return nil
}

func (s *loopSession) emit(e agentruntime.Event) {
	select {
	case s.events <- e:
	case <-s.ctx.Done():
	}
}

func (s *loopSession) setAuth(req *http.Request) {
	if s.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+s.apiKey)
	}
}
