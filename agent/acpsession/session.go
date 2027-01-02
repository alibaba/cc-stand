// Package acpsession implements the stdio ACP transport shared by cc-stand agents.
package acpsession

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/alibaba/cc-stand/agent/runtime"
	acp "github.com/coder/acp-go-sdk"
)

// Session owns a single process/connection and permits one prompt at a time.
// Process startup is lazy, allowing callers to attach a display name first.
type Session struct {
	cfg       Config
	resumeID  string
	forkID    string
	ctx       context.Context
	cancel    context.CancelFunc
	alive     atomic.Bool
	sessionID atomic.Value // durable provider identity
	wireID    acp.SessionId
	events    *eventSink
	startMu   sync.Mutex
	process   *process
	client    *client
	// sendMu serializes Send with terminal-event publication. Cancellation only
	// uses turnMu, which must never be held while waiting for event consumers.
	sendMu    sync.Mutex
	turnMu    sync.Mutex
	turn      *promptTurn
	prompted  bool
	closeOnce sync.Once
	closeErr  error
}

type promptTurn struct{ done chan struct{} }

func NewSession(parent context.Context, cfg Config, resumeID string) (*Session, error) {
	return newSession(parent, cfg, resumeID, "")
}

// NewForkSession asks the provider to create a new native session from sourceID.
// Support is checked against the provider's initialize response before a prompt
// can be delivered.
func NewForkSession(parent context.Context, cfg Config, sourceID string) (*Session, error) {
	sourceID = strings.TrimSpace(sourceID)
	if sourceID == "" {
		return nil, errors.New("acp: fork source session id is required")
	}
	return newSession(parent, cfg, "", sourceID)
}

func newSession(parent context.Context, cfg Config, resumeID, forkID string) (*Session, error) {
	if parent == nil {
		parent = context.Background()
	}
	if err := parent.Err(); err != nil {
		return nil, err
	}
	if cfg.Command == "" {
		return nil, errors.New("acp: agent command is required")
	}
	if cfg.WorkDir == "" {
		cfg.WorkDir = "."
	}
	cwd, err := filepath.Abs(cfg.WorkDir)
	if err != nil {
		return nil, fmt.Errorf("acp: resolve cwd: %w", err)
	}
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		return nil, fmt.Errorf("acp: create cwd: %w", err)
	}
	cfg.WorkDir, err = CanonicalWorkDir(cwd)
	if err != nil {
		return nil, err
	}
	if cfg.Env != nil {
		cfg.Env = append([]string{}, cfg.Env...)
	}
	cfg.SessionMeta = maps.Clone(cfg.SessionMeta)
	cfg.PromptMeta = maps.Clone(cfg.PromptMeta)
	cfg.ClientMeta = maps.Clone(cfg.ClientMeta)
	resumeID = strings.TrimSpace(resumeID)
	if resumeID == agentruntime.ContinueSession {
		resumeID = ""
	}
	ctx, cancel := context.WithCancel(parent)
	s := &Session{cfg: cfg, resumeID: resumeID, forkID: forkID, ctx: ctx, cancel: cancel, events: newEventSink(128)}
	s.sessionID.Store(resumeID)
	if cfg.PersistentID != "" {
		s.sessionID.Store(cfg.PersistentID)
	}
	s.alive.Store(true)
	go func() { <-ctx.Done(); _ = s.Close() }()
	return s, nil
}

func CanonicalWorkDir(raw string) (string, error) {
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	return filepath.Clean(abs), nil
}

func (s *Session) ensureStarted(ctx context.Context, progress func(agentruntime.SessionStartupProgress)) error {
	s.startMu.Lock()
	defer s.startMu.Unlock()
	if !s.alive.Load() {
		return errors.New("acp: session is closed")
	}
	if s.process != nil {
		select {
		case <-s.process.conn.Done():
			return errors.New("acp: connection closed")
		default:
			return nil
		}
	}
	client := newClient(s.ctx, s.cfg.WorkDir, s.cfg.Mode, s.cfg.Env, s.events)
	policy := defaultStartPolicy
	policy.progress = progress
	proc, err := startProcessWithPolicy(ctx, s.cfg, client, policy)
	if err != nil {
		return err
	}
	// A failed handshake/setup is never followed by a prompt on that process.
	success := false
	defer func() {
		if !success {
			_ = proc.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, sessionSetupTimeout)
	defer cancel()
	method := "session/new"
	var configOptions []acp.SessionConfigOption
	if s.forkID != "" {
		method = "session/fork"
		if proc.init.AgentCapabilities.SessionCapabilities.Fork == nil {
			return errors.New("acp: agent does not advertise session/fork")
		}
		var response acp.UnstableForkSessionResponse
		response, err = acp.SendRequest[acp.UnstableForkSessionResponse](proc.conn, ctx, method, acp.UnstableForkSessionRequest{
			SessionId: acp.SessionId(s.forkID), Cwd: s.cfg.WorkDir, McpServers: []acp.UnstableMcpServer{}, Meta: s.cfg.SessionMeta,
		})
		s.wireID = response.SessionId
		if err == nil {
			configOptions = forkConfigOptions(response.ConfigOptions)
		}
		if err == nil && (s.wireID == "" || string(s.wireID) == s.forkID) {
			return errors.New("acp: fork returned no independent session ID")
		}
	} else if s.resumeID != "" {
		s.wireID = acp.SessionId(s.resumeID)
		// Prefer the advertised resume operation, which does not replay history.
		// This also preserves Qoder's existing transport contract.
		switch {
		case proc.init.AgentCapabilities.SessionCapabilities.Resume != nil:
			method = "session/resume"
			var response *acp.ResumeSessionResponse
			response, err = acp.SendRequest[*acp.ResumeSessionResponse](proc.conn, ctx, "session/resume", acp.ResumeSessionRequest{
				SessionId: s.wireID, Cwd: s.cfg.WorkDir, McpServers: []acp.McpServer{}, Meta: s.cfg.SessionMeta,
			})
			if err == nil && response == nil {
				err = errors.New("agent returned null from session/resume; check provider configuration and session availability")
			}
			if response != nil {
				configOptions = response.ConfigOptions
			}
		case proc.init.AgentCapabilities.LoadSession:
			method = "session/load"
			var response *acp.LoadSessionResponse
			response, err = acp.SendRequest[*acp.LoadSessionResponse](proc.conn, ctx, "session/load", acp.LoadSessionRequest{
				SessionId: s.wireID, Cwd: s.cfg.WorkDir, McpServers: []acp.McpServer{}, Meta: s.cfg.SessionMeta,
			})
			if err == nil && response == nil {
				err = errors.New("agent returned null from session/load; check provider configuration and session availability")
			}
			if response != nil {
				configOptions = response.ConfigOptions
			}
		default:
			err = errors.New("agent does not advertise session/load or session/resume")
		}
	} else {
		var response acp.NewSessionResponse
		response, err = acp.SendRequest[acp.NewSessionResponse](proc.conn, ctx, "session/new", acp.NewSessionRequest{
			Cwd: s.cfg.WorkDir, McpServers: []acp.McpServer{}, Meta: s.cfg.SessionMeta,
		})
		s.wireID = response.SessionId
		configOptions = response.ConfigOptions
	}
	if err != nil {
		var rpcErr *acp.RequestError
		if errors.As(err, &rpcErr) {
			err = safeRequestError(method, err, ctx, proc.conn)
		}
		return fmt.Errorf("acp: open session: %w", err)
	}
	if s.wireID == "" {
		return errors.New("acp: agent returned an empty session ID")
	}
	if s.cfg.PersistentID == "" {
		s.sessionID.Store(string(s.wireID))
	}
	if s.cfg.Model != "" {
		if s.cfg.ModelConfigID != "" {
			if err := s.setModelConfig(ctx, proc, configOptions); err != nil {
				return s.unrestoredSetupError("set model", err)
			}
		} else {
			_, err = acp.SendRequest[map[string]any](proc.conn, ctx, "session/set_model", map[string]any{
				"sessionId": s.wireID, "modelId": s.cfg.Model,
			})
			if err != nil {
				return s.unrestoredSetupError("set model", safeRequestError("session/set_model", err, ctx, proc.conn))
			}
		}
	}
	if s.cfg.SessionMode != "" {
		_, err = acp.SendRequest[acp.SetSessionModeResponse](proc.conn, ctx, "session/set_mode", acp.SetSessionModeRequest{
			SessionId: s.wireID, ModeId: acp.SessionModeId(s.cfg.SessionMode),
		})
		if err != nil {
			return s.unrestoredSetupError("set mode", safeRequestError("session/set_mode", err, ctx, proc.conn))
		}
	}
	client.turnMu.Lock()
	client.sessionID = string(s.wireID)
	client.persistentID = s.CurrentSessionID()
	client.turnMu.Unlock()
	s.client, s.process = client, proc
	success = true
	go func() {
		<-proc.conn.Done()
		// An active Prompt owns its one terminal event; idle disconnects are
		// exposed by Alive/Send, not as a second terminal event for the last turn.
		s.alive.Store(false)
		s.turnMu.Lock()
		turn := s.turn
		s.turnMu.Unlock()
		if turn != nil {
			select {
			case <-turn.done:
			case <-s.ctx.Done():
			}
		}
		_ = s.Close()
	}()
	return nil
}

func forkConfigOptions(options []acp.UnstableSessionConfigOption) []acp.SessionConfigOption {
	result := make([]acp.SessionConfigOption, 0, len(options))
	for _, option := range options {
		if option.Select != nil {
			selectOption := *option.Select
			result = append(result, acp.SessionConfigOption{Select: &acp.SessionConfigOptionSelect{
				Meta: selectOption.Meta, Category: selectOption.Category, CurrentValue: selectOption.CurrentValue,
				Description: selectOption.Description, Id: selectOption.Id, Name: selectOption.Name,
				Options: selectOption.Options, Type: selectOption.Type,
			}})
		}
		if option.Boolean != nil {
			boolOption := *option.Boolean
			result = append(result, acp.SessionConfigOption{Boolean: &acp.SessionConfigOptionBoolean{
				Meta: boolOption.Meta, Category: boolOption.Category, CurrentValue: boolOption.CurrentValue,
				Description: boolOption.Description, Id: boolOption.Id, Name: boolOption.Name, Type: boolOption.Type,
			}})
		}
	}
	return result
}

func (s *Session) setModelConfig(ctx context.Context, proc *process, options []acp.SessionConfigOption) error {
	selector, err := modelConfigSelector(options, s.cfg.ModelConfigID)
	if err != nil {
		return err
	}
	advertised := false
	for _, entry := range configSelectEntries(selector.Options) {
		if string(entry.Value) == s.cfg.Model {
			advertised = true
			break
		}
	}
	if !advertised {
		return errors.New("agent did not advertise the requested model config value")
	}
	response, err := acp.SendRequest[*acp.SetSessionConfigOptionResponse](proc.conn, ctx, "session/set_config_option", acp.SetSessionConfigOptionRequest{
		ValueId: &acp.SetSessionConfigOptionValueId{
			ConfigId: acp.SessionConfigId(s.cfg.ModelConfigID), SessionId: s.wireID, Value: acp.SessionConfigValueId(s.cfg.Model),
		},
	})
	if err != nil {
		return safeRequestError("session/set_config_option", err, ctx, proc.conn)
	}
	if response == nil {
		return errors.New("agent returned null from session/set_config_option")
	}
	selector, err = modelConfigSelector(response.ConfigOptions, s.cfg.ModelConfigID)
	if err != nil {
		return err
	}
	if string(selector.CurrentValue) != s.cfg.Model {
		return errors.New("agent did not confirm the requested model config value")
	}
	return nil
}

// unrestoredSetupError keeps the setup stage in the message. A failure after
// resume or load also carries ErrSessionNotRestored so the bridge can drop the
// unbound id and start a new session once. A fresh session/new failure stays a
// plain setup error.
func (s *Session) unrestoredSetupError(stage string, err error) error {
	wrapped := fmt.Errorf("acp: %s: %w", stage, err)
	if s.resumeID != "" {
		wrapped = fmt.Errorf("%w: %w", wrapped, ErrSessionNotRestored)
	}
	return wrapped
}

// unrestoredRefusal is the prompt-stage form of a resume that did not bind the
// requested id: the provider accepts session/prompt and returns stop_reason
// refusal without any agent text, thought, or tool. A refusal that already
// produced output is a completed turn.
func (s *Session) unrestoredRefusal(reason acp.StopReason, content string, produced bool) bool {
	return s.resumeID != "" && reason == acp.StopReasonRefusal && strings.TrimSpace(content) == "" && !produced
}

func (s *Session) Send(prompt string, images []agentruntime.ImageAttachment, files []agentruntime.FileAttachment) error {
	return s.SendWithProgress(s.ctx, prompt, images, files, nil)
}

func (s *Session) SendWithProgress(ctx context.Context, prompt string, images []agentruntime.ImageAttachment, files []agentruntime.FileAttachment, progress func(agentruntime.SessionStartupProgress)) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	// Only startup uses the caller's context. A successfully delivered prompt is
	// still canceled through the existing exact-turn interrupt contract.
	startupCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.ctx, cancel)
	defer func() { stop(); cancel() }()
	if err := startupCtx.Err(); err != nil {
		return err
	}
	if err := s.ensureStarted(startupCtx, progress); err != nil {
		return err
	}
	if err := startupCtx.Err(); err != nil {
		return err
	}
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if !s.alive.Load() {
		return errors.New("acp: session is closed")
	}
	if s.turn != nil {
		return errors.New("acp: a prompt turn is already running")
	}
	if len(images) > 0 && !s.process.init.AgentCapabilities.PromptCapabilities.Image {
		return errors.New("acp: agent does not support image prompts")
	}
	if len(files) > 0 {
		paths := agentruntime.SaveFilesToDisk(s.cfg.WorkDir, files)
		if len(paths) != len(files) {
			return errors.New("acp: could not stage all attachments")
		}
		prompt = agentruntime.AppendFileRefs(prompt, paths)
	}
	if !s.prompted && strings.TrimSpace(s.cfg.SystemPrompt) != "" {
		prompt = s.cfg.SystemPrompt + "\n\n" + prompt
	}
	blocks := []acp.ContentBlock{acp.TextBlock(prompt)}
	for _, image := range images {
		if len(image.Data) == 0 || image.MimeType == "" {
			return errors.New("acp: invalid image attachment")
		}
		blocks = append(blocks, acp.ImageBlock(base64.StdEncoding.EncodeToString(image.Data), image.MimeType))
	}
	turn := &promptTurn{done: make(chan struct{})}
	s.turn, s.prompted = turn, true
	s.client.beginTurn()
	go s.runPrompt(turn, blocks)
	return nil
}

func (s *Session) runPrompt(turn *promptTurn, blocks []acp.ContentBlock) {
	response, err := acp.SendRequest[acp.PromptResponse](s.process.conn, s.ctx, "session/prompt", acp.PromptRequest{
		SessionId: s.wireID, Prompt: blocks, Meta: s.cfg.PromptMeta,
	})
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	content, produced := s.client.endTurn()
	event := agentruntime.Event{Type: agentruntime.EventResult, Content: content, SessionID: s.CurrentSessionID(), Done: true,
		Metadata: map[string]any{"stop_reason": string(response.StopReason)}}
	if err == nil && response.StopReason == acp.StopReasonCancelled {
		err = context.Canceled
	}
	var inlineErr error
	if err == nil && s.cfg.InlinePromptError != nil {
		inlineErr = s.cfg.InlinePromptError(content)
	}
	if err == nil && s.unrestoredRefusal(response.StopReason, content, produced) {
		// Do not pass this through safeRequestError: that type drops the
		// stop reason and the missing-resume sentinel.
		event = agentruntime.Event{Type: agentruntime.EventError, Error: fmt.Errorf("acp: prompt: resumed session was not restored (stop_reason=%s): %w", response.StopReason, ErrSessionNotRestored), SessionID: s.CurrentSessionID()}
	} else if inlineErr != nil {
		event = agentruntime.Event{Type: agentruntime.EventError, Error: inlineErr, SessionID: s.CurrentSessionID()}
	} else if err != nil {
		event = agentruntime.Event{Type: agentruntime.EventError, Error: fmt.Errorf("acp prompt: %w", safeRequestError("session/prompt", err, s.ctx, s.process.conn)), SessionID: s.CurrentSessionID()}
	} else if response.Usage != nil {
		event.InputTokens, event.OutputTokens = response.Usage.InputTokens, response.Usage.OutputTokens
		if response.Usage.CachedReadTokens != nil {
			event.CacheReadInputTokens = *response.Usage.CachedReadTokens
		}
		if response.Usage.CachedWriteTokens != nil {
			event.CacheCreationInputTokens = *response.Usage.CachedWriteTokens
		}
	}
	s.events.emit(s.ctx, event)
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	s.turn = nil
	// runPrompt alone closes done, after all updates and the terminal event.
	close(turn.done)
}

func (s *Session) CaptureTurnInterrupt() (func() error, bool) {
	s.turnMu.Lock()
	turn := s.turn
	s.turnMu.Unlock()
	if turn == nil {
		return nil, false
	}
	return func() error { return s.interruptTurn(turn) }, true
}

func (s *Session) Interrupt() error {
	interrupt, active := s.CaptureTurnInterrupt()
	if !active {
		return nil
	}
	return interrupt()
}

func (s *Session) interruptTurn(turn *promptTurn) error {
	s.turnMu.Lock()
	if s.turn != turn {
		s.turnMu.Unlock()
		return nil
	}
	// Keep the lock until the notification is written: a delayed cancellation
	// must never target the next prompt, which shares this ACP session ID.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	err := s.process.conn.SendNotification(ctx, "session/cancel", acp.CancelNotification{SessionId: s.wireID})
	cancel()
	s.turnMu.Unlock()
	if err == nil {
		select {
		case <-turn.done:
			return nil
		case <-time.After(3 * time.Second):
		}
	}
	s.turnMu.Lock()
	active := s.turn == turn
	if active {
		s.alive.Store(false)
	}
	s.turnMu.Unlock()
	if active {
		return s.Close()
	}
	return nil
}

func (s *Session) RespondPermission(id string, result agentruntime.PermissionResult) error {
	s.startMu.Lock()
	client := s.client
	s.startMu.Unlock()
	if client == nil {
		return errors.New("acp: session has not started")
	}
	return client.respondPermission(id, result)
}

// SetLaunchName supplies a name to the provider-specific argument builder.
func (s *Session) SetLaunchName(name string) error {
	s.startMu.Lock()
	defer s.startMu.Unlock()
	if s.process != nil {
		return errors.New("acp: session name must be set before the first prompt")
	}
	s.cfg.name = strings.TrimSpace(name)
	return nil
}

func (s *Session) Events() <-chan agentruntime.Event { return s.events.ch }
func (s *Session) CurrentSessionID() string          { id, _ := s.sessionID.Load().(string); return id }
func (s *Session) Alive() bool                       { return s.alive.Load() }
func (s *Session) PID() int {
	s.startMu.Lock()
	defer s.startMu.Unlock()
	if s.process == nil || s.process.cmd.Process == nil {
		return 0
	}
	return s.process.cmd.Process.Pid
}

func (s *Session) Close() error {
	s.closeOnce.Do(func() {
		s.alive.Store(false)
		s.cancel()
		s.startMu.Lock()
		proc := s.process
		s.startMu.Unlock()
		if proc != nil {
			if proc.init.AgentCapabilities.SessionCapabilities.Close != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				_, _ = acp.SendRequest[acp.CloseSessionResponse](proc.conn, ctx, "session/close", acp.CloseSessionRequest{SessionId: s.wireID})
				cancel()
			}
			s.closeErr = proc.Close()
		}
		s.events.close()
	})
	return s.closeErr
}

func truncStr(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes]) + "..."
}

type eventSink struct {
	mu     sync.RWMutex
	ch     chan agentruntime.Event
	closed bool
}

func newEventSink(size int) *eventSink { return &eventSink{ch: make(chan agentruntime.Event, size)} }
func (s *eventSink) emit(ctx context.Context, event agentruntime.Event) {
	if s == nil {
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return
	}
	select {
	case s.ch <- event:
	case <-ctx.Done():
	}
}
func (s *eventSink) close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		close(s.ch)
	}
}
