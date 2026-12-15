package oneshotcli

import (
	"bufio"
	"bytes"
	"context"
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
	"unicode/utf8"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/cliresolve"
	"github.com/alibaba/cc-stand/internal/procgroup"
)

const (
	maxStreamLineBytes = 16 * 1024 * 1024
	stderrTailBytes    = 32 * 1024
	closeGraceTimeout  = 2 * time.Second
)

// TurnInput carries the per-turn input passed to Descriptor.PrepareTurn.
type TurnInput struct {
	WorkDir      string
	Model        string
	Mode         string
	SessionID    string
	IsResume     bool
	SystemPrompt string
	Prompt       string
	ImagePaths   []string
}

// TurnPlan describes the subprocess command and line parser for a single turn.
type TurnPlan struct {
	Args      []string
	StdinText *string // Non-nil writes StdinText to stdin in a background goroutine and closes stdin.
	ExtraEnv  []string
	OnLine    func(line string, emit func(agentruntime.Event)) (stopScan bool)
	Finalize  func(exitErr error, cancelled bool, stderr string, emit func(agentruntime.Event)) TurnOutcome
	Cleanup   func()
}

// TurnOutcome is the final state computed after one subprocess turn finishes.
type TurnOutcome struct {
	SessionID        string
	Content          string
	Err              error
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
}

// Descriptor defines a one-shot CLI agent backed by per-turn subprocesses
// (`agy`, `qwen`, etc.).
type Descriptor struct {
	ID                           string
	DisplayName                  string
	DefaultBinary                string
	BinOptionKeys                []string
	InstallHint                  string
	Contract                     string
	Models                       []agentruntime.ModelOption
	ProjectSkillsDir             string
	UserSkillsDir                string
	ProjectMemoryRel             string
	GlobalMemoryRel              string
	SystemPromptPrependFirstTurn bool
	PrepareTurn                  func(ctx context.Context, binPath string, in TurnInput) (*TurnPlan, error)
}

func NormalizeMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "yolo", "bypass", "bypasspermissions", "dangerously-skip-permissions", "auto", "force":
		return "yolo"
	default:
		return "default"
	}
}

// BaseAgent implements agentruntime.Agent for one-shot stream-json / print-mode CLIs.
type BaseAgent struct {
	desc         Descriptor
	binPath      string
	workDir      string
	model        string
	mode         string
	systemPrompt string
	sessionEnv   []string
	mu           sync.Mutex
}

func NewBaseAgent(desc Descriptor, opts map[string]any) (*BaseAgent, error) {
	workDir := "."
	if opts != nil {
		if raw, _ := opts["work_dir"].(string); strings.TrimSpace(raw) != "" {
			workDir = raw
		}
	}
	var model, rawMode, systemPrompt string
	if opts != nil {
		model, _ = opts["model"].(string)
		rawMode, _ = opts["mode"].(string)
		systemPrompt, _ = opts["system_prompt"].(string)
	}
	keys := append([]string(nil), desc.BinOptionKeys...)
	keys = append(keys, desc.ID+"_bin", "bin_path", "cmd")
	binPath, err := cliresolve.ResolveFromOptions(opts, desc.DefaultBinary, keys...)
	if err != nil {
		if desc.InstallHint != "" {
			return nil, fmt.Errorf("%s: %w (%s)", desc.ID, err, desc.InstallHint)
		}
		return nil, fmt.Errorf("%s: %w", desc.ID, err)
	}

	return &BaseAgent{
		desc:         desc,
		binPath:      binPath,
		workDir:      workDir,
		model:        model,
		mode:         NormalizeMode(rawMode),
		systemPrompt: systemPrompt,
	}, nil
}

// Definition builds an agentruntime.Definition from a Descriptor.
func Definition(desc Descriptor) agentruntime.Definition {
	contract := desc.Contract
	if contract == "" {
		contract = desc.ID + "/oneshot-stream-json/v1"
	}
	return agentruntime.Definition{
		Type:        desc.ID,
		DisplayName: desc.DisplayName,
		New: func(opts map[string]any) (agentruntime.Agent, error) {
			return NewBaseAgent(desc, opts)
		},
		Prompt: agentruntime.PromptDelivery{
			SystemPrompt: desc.SystemPromptPrependFirstTurn,
			Contract:     contract,
		},
	}
}

func (a *BaseAgent) Name() string           { return a.desc.ID }
func (a *BaseAgent) CLIBinaryName() string  { return a.desc.DefaultBinary }
func (a *BaseAgent) CLIDisplayName() string { return a.desc.DisplayName }
func (a *BaseAgent) ResolvedBinary() string { return a.binPath }
func (*BaseAgent) SessionEnvIsStartBound()  {}

func (a *BaseAgent) SetWorkDir(dir string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.workDir = dir
	slog.Info("oneshot agent: work_dir changed", "agent", a.desc.ID, "work_dir", dir)
}

func (a *BaseAgent) GetWorkDir() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.workDir
}

func (a *BaseAgent) SetModel(model string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.model = model
	slog.Info("oneshot agent: model changed", "agent", a.desc.ID, "model", model)
}

func (a *BaseAgent) GetModel() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.model
}

func (a *BaseAgent) AvailableModels(_ context.Context) []agentruntime.ModelOption {
	if len(a.desc.Models) == 0 {
		return nil
	}
	return append([]agentruntime.ModelOption(nil), a.desc.Models...)
}

func (a *BaseAgent) SetSessionEnv(env []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sessionEnv = append([]string(nil), env...)
}

func (a *BaseAgent) StartSession(ctx context.Context, sessionID string) (agentruntime.AgentSession, error) {
	a.mu.Lock()
	cfg := sessionConfig{
		desc:         a.desc,
		binPath:      a.binPath,
		workDir:      a.workDir,
		model:        a.model,
		mode:         a.mode,
		systemPrompt: a.systemPrompt,
		extraEnv:     append([]string(nil), a.sessionEnv...),
		resumeID:     sessionID,
	}
	a.mu.Unlock()
	return newSession(ctx, cfg)
}

func (a *BaseAgent) ListSessions(_ context.Context) ([]agentruntime.AgentSessionInfo, error) {
	return nil, nil
}

func (a *BaseAgent) Stop() error { return nil }

func (a *BaseAgent) SetMode(mode string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.mode = NormalizeMode(mode)
	slog.Info("oneshot agent: mode changed", "agent", a.desc.ID, "mode", a.mode)
}

func (a *BaseAgent) GetMode() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.mode
}

func (a *BaseAgent) PermissionModes() []agentruntime.PermissionModeInfo {
	return []agentruntime.PermissionModeInfo{
		{Key: "default", Name: "Default", NameZh: "默认", Desc: "Standard permissions", DescZh: "标准权限模式"},
		{Key: "yolo", Name: "YOLO", NameZh: "全自动", Desc: "Skip all permission checks", DescZh: "跳过所有权限检查"},
	}
}

func (a *BaseAgent) SkillDirs() []string {
	workDir := a.GetWorkDir()
	absDir, err := filepath.Abs(workDir)
	if err != nil {
		absDir = workDir
	}
	projRel := a.desc.ProjectSkillsDir
	if projRel == "" {
		projRel = "." + a.desc.ID + "/skills"
	}
	dirs := []string{filepath.Join(absDir, filepath.FromSlash(projRel))}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		userRel := a.desc.UserSkillsDir
		if userRel == "" {
			userRel = projRel
		}
		dirs = append(dirs, filepath.Join(home, filepath.FromSlash(userRel)))
	}
	return dirs
}

func (a *BaseAgent) ProjectMemoryFile() string {
	workDir := a.GetWorkDir()
	absDir, err := filepath.Abs(workDir)
	if err != nil {
		absDir = workDir
	}
	rel := a.desc.ProjectMemoryRel
	if rel == "" {
		rel = "AGENTS.md"
	}
	return filepath.Join(absDir, filepath.FromSlash(rel))
}

func (a *BaseAgent) GlobalMemoryFile() string {
	if a.desc.GlobalMemoryRel == "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, filepath.FromSlash(a.desc.GlobalMemoryRel))
}

type sessionConfig struct {
	desc         Descriptor
	binPath      string
	workDir      string
	model        string
	mode         string
	systemPrompt string
	extraEnv     []string
	resumeID     string
}

type eventSink struct {
	mu     sync.RWMutex
	ch     chan agentruntime.Event
	closed bool
}

func (s *eventSink) emit(ctx context.Context, ev agentruntime.Event) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return
	}
	select {
	case s.ch <- ev:
	case <-ctx.Done():
	}
}

func (s *eventSink) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		close(s.ch)
	}
}

// Session implements agentruntime.AgentSession over per-turn CLI subprocesses.
type Session struct {
	cfg       sessionConfig
	workDir   string
	ctx       context.Context
	cancel    context.CancelFunc
	events    *eventSink
	alive     atomic.Bool
	sessionID atomic.Value // string

	turnMu     sync.Mutex
	turnSeq    uint64
	turnActive bool
	turnCancel context.CancelFunc
	proc       *exec.Cmd

	wg        sync.WaitGroup
	closeOnce sync.Once
}

func newSession(parent context.Context, cfg sessionConfig) (*Session, error) {
	if parent == nil {
		parent = context.Background()
	}
	if err := parent.Err(); err != nil {
		return nil, err
	}
	workDir := strings.TrimSpace(cfg.workDir)
	if workDir == "" {
		workDir = "."
	}
	absDir, err := filepath.Abs(workDir)
	if err != nil {
		return nil, fmt.Errorf("%s: resolve work_dir: %w", cfg.desc.ID, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	resumeID := strings.TrimSpace(cfg.resumeID)
	if resumeID == agentruntime.ContinueSession {
		resumeID = ""
	}
	s := &Session{
		cfg:     cfg,
		workDir: filepath.Clean(absDir),
		ctx:     ctx,
		cancel:  cancel,
		events:  &eventSink{ch: make(chan agentruntime.Event, 128)},
	}
	if resumeID != "" {
		s.sessionID.Store(resumeID)
	}
	s.alive.Store(true)
	go func() {
		select {
		case <-parent.Done():
			_ = s.Interrupt()
		case <-ctx.Done():
		}
	}()
	return s, nil
}

func (s *Session) Send(prompt string, images []agentruntime.ImageAttachment, files []agentruntime.FileAttachment) error {
	label := s.cfg.desc.ID
	if !s.alive.Load() {
		return fmt.Errorf("%s: session is closed", label)
	}
	if err := os.MkdirAll(s.workDir, 0o755); err != nil {
		return fmt.Errorf("%s: create work_dir: %w", label, err)
	}

	s.turnMu.Lock()
	if s.turnActive {
		s.turnMu.Unlock()
		return fmt.Errorf("%s: a turn is already running", label)
	}
	s.turnSeq++
	turnSeq := s.turnSeq
	turnCtx, turnCancel := context.WithCancel(s.ctx)
	s.turnActive = true
	s.turnCancel = turnCancel
	s.turnMu.Unlock()

	cleanupAbort := func() {
		s.turnMu.Lock()
		if s.turnSeq == turnSeq {
			s.turnActive = false
			s.turnCancel = nil
			s.proc = nil
		}
		s.turnMu.Unlock()
		turnCancel()
	}

	if len(files) > 0 {
		filePaths := agentruntime.SaveFilesToDisk(s.workDir, files)
		prompt = agentruntime.AppendFileRefs(prompt, filePaths)
	}
	var imagePaths []string
	if len(images) > 0 {
		var imgFiles []agentruntime.FileAttachment
		for i, img := range images {
			ext := ".png"
			if strings.Contains(img.MimeType, "jpeg") || strings.Contains(img.MimeType, "jpg") {
				ext = ".jpg"
			} else if strings.Contains(img.MimeType, "webp") {
				ext = ".webp"
			}
			name := img.FileName
			if strings.TrimSpace(name) == "" {
				name = fmt.Sprintf("image-%d%s", i+1, ext)
			}
			imgFiles = append(imgFiles, agentruntime.FileAttachment{FileName: name, Data: img.Data})
		}
		imagePaths = agentruntime.SaveFilesToDisk(s.workDir, imgFiles)
		prompt = agentruntime.AppendFileRefs(prompt, imagePaths)
	}

	currentID := s.CurrentSessionID()
	isResume := currentID != ""
	if !isResume && s.cfg.desc.SystemPromptPrependFirstTurn {
		if sys := strings.TrimSpace(s.cfg.systemPrompt); sys != "" {
			prompt = sys + "\n\n---\n\n" + prompt
		}
	}

	plan, err := s.cfg.desc.PrepareTurn(turnCtx, s.cfg.binPath, TurnInput{
		WorkDir:      s.workDir,
		Model:        s.cfg.model,
		Mode:         s.cfg.mode,
		SessionID:    currentID,
		IsResume:     isResume,
		SystemPrompt: s.cfg.systemPrompt,
		Prompt:       prompt,
		ImagePaths:   imagePaths,
	})
	if err != nil {
		cleanupAbort()
		return err
	}

	cmd := exec.Command(s.cfg.binPath, plan.Args...)
	cmd.Dir = s.workDir
	procgroup.Prepare(cmd)
	env := os.Environ()
	if len(s.cfg.extraEnv) > 0 {
		env = agentruntime.MergeEnv(env, s.cfg.extraEnv)
	}
	if len(plan.ExtraEnv) > 0 {
		env = agentruntime.MergeEnv(env, plan.ExtraEnv)
	}
	cmd.Env = env

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		if plan.Cleanup != nil {
			plan.Cleanup()
		}
		cleanupAbort()
		return fmt.Errorf("%s: stdout pipe: %w", label, err)
	}

	var stdinPipe io.WriteCloser
	if plan.StdinText != nil {
		stdinPipe, err = cmd.StdinPipe()
		if err != nil {
			if plan.Cleanup != nil {
				plan.Cleanup()
			}
			cleanupAbort()
			return fmt.Errorf("%s: stdin pipe: %w", label, err)
		}
	} else {
		devNull, openErr := os.Open(os.DevNull)
		if openErr == nil {
			cmd.Stdin = devNull
			defer devNull.Close()
		}
	}

	stderrBuf := &tailBuffer{limit: stderrTailBytes}
	cmd.Stderr = stderrBuf

	if err := cmd.Start(); err != nil {
		if stdinPipe != nil {
			_ = stdinPipe.Close()
		}
		if plan.Cleanup != nil {
			plan.Cleanup()
		}
		cleanupAbort()
		return fmt.Errorf("%s: start: %w", label, err)
	}

	s.turnMu.Lock()
	s.proc = cmd
	s.turnMu.Unlock()

	s.wg.Add(1)
	go s.runTurn(turnCtx, turnSeq, cmd, stdinPipe, stdout, stderrBuf, plan)
	return nil
}

func (s *Session) runTurn(
	turnCtx context.Context,
	turnSeq uint64,
	cmd *exec.Cmd,
	stdinPipe io.WriteCloser,
	stdout io.ReadCloser,
	stderrBuf *tailBuffer,
	plan *TurnPlan,
) {
	defer s.wg.Done()
	if plan.Cleanup != nil {
		defer plan.Cleanup()
	}

	var closeStdinOnce sync.Once
	closeStdin := func() {
		if stdinPipe != nil {
			closeStdinOnce.Do(func() { _ = stdinPipe.Close() })
		}
	}

	writeErrCh := make(chan error, 1)
	if stdinPipe != nil && plan.StdinText != nil {
		text := *plan.StdinText
		go func() {
			_, err := io.WriteString(stdinPipe, text)
			closeStdin()
			writeErrCh <- err
		}()
	} else {
		writeErrCh <- nil
	}

	stopWatch := make(chan struct{})
	go func() {
		select {
		case <-turnCtx.Done():
			closeStdin()
			_ = procgroup.Terminate(cmd)
			select {
			case <-stopWatch:
			case <-time.After(closeGraceTimeout):
				_ = procgroup.ForceKill(cmd)
			}
			_ = stdout.Close()
		case <-stopWatch:
		}
	}()

	emit := func(ev agentruntime.Event) {
		if ev.SessionID != "" {
			s.sessionID.Store(ev.SessionID)
		} else if cur := s.CurrentSessionID(); cur != "" {
			ev.SessionID = cur
		}
		s.events.emit(s.ctx, ev)
	}

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), maxStreamLineBytes)
	stoppedEarly := false
	for scanner.Scan() {
		line := scanner.Text()
		if plan.OnLine != nil && plan.OnLine(line, emit) {
			stoppedEarly = true
			break
		}
	}
	scanErr := scanner.Err()
	if stoppedEarly || scanErr != nil {
		closeStdin()
		_ = procgroup.Terminate(cmd)
		_ = stdout.Close()
	}

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()
	var exitErr error
	select {
	case exitErr = <-waitCh:
	case <-time.After(closeGraceTimeout):
		_ = procgroup.ForceKill(cmd)
		select {
		case exitErr = <-waitCh:
		case <-time.After(2 * time.Second):
			exitErr = fmt.Errorf("%s: process did not exit after force kill", s.cfg.desc.ID)
		}
	}
	close(stopWatch)
	writeErr := <-writeErrCh

	cancelled := turnCtx.Err() != nil && !stoppedEarly
	if scanErr != nil && exitErr == nil && !cancelled {
		exitErr = fmt.Errorf("stdout scan: %w", scanErr)
	}
	if writeErr != nil && exitErr == nil && !cancelled && !stoppedEarly {
		exitErr = fmt.Errorf("stdin write: %w", writeErr)
	}

	s.turnMu.Lock()
	var toCancel context.CancelFunc
	if s.turnSeq == turnSeq {
		s.turnActive = false
		toCancel = s.turnCancel
		s.turnCancel = nil
		s.proc = nil
	}
	s.turnMu.Unlock()
	if toCancel != nil {
		toCancel()
	}

	if !s.alive.Load() {
		return
	}

	var outcome TurnOutcome
	if plan.Finalize != nil {
		outcome = plan.Finalize(exitErr, cancelled, stderrBuf.String(), emit)
	} else if exitErr != nil {
		outcome.Err = exitErr
	}
	if outcome.SessionID != "" {
		s.sessionID.Store(outcome.SessionID)
	}
	sid := s.CurrentSessionID()
	if outcome.Err != nil {
		s.events.emit(s.ctx, agentruntime.Event{
			Type:      agentruntime.EventError,
			Error:     outcome.Err,
			SessionID: sid,
		})
		return
	}
	s.events.emit(s.ctx, agentruntime.Event{
		Type:                     agentruntime.EventResult,
		Content:                  outcome.Content,
		SessionID:                sid,
		Done:                     true,
		InputTokens:              int(outcome.InputTokens),
		OutputTokens:             int(outcome.OutputTokens),
		CacheReadInputTokens:     int(outcome.CacheReadTokens),
		CacheCreationInputTokens: int(outcome.CacheWriteTokens),
	})
}

func (s *Session) Interrupt() error {
	s.turnMu.Lock()
	turnSeq := s.turnSeq
	active := s.turnActive
	s.turnMu.Unlock()
	if !active {
		return nil
	}
	return s.interruptTurn(turnSeq)
}

func (s *Session) CaptureTurnInterrupt() (func() error, bool) {
	s.turnMu.Lock()
	turnSeq := s.turnSeq
	active := s.turnActive
	s.turnMu.Unlock()
	if !active {
		return nil, false
	}
	return func() error { return s.interruptTurn(turnSeq) }, true
}

func (s *Session) interruptTurn(expected uint64) error {
	s.turnMu.Lock()
	if !s.turnActive || s.turnSeq != expected {
		s.turnMu.Unlock()
		return nil
	}
	cancel := s.turnCancel
	proc := s.proc
	s.turnMu.Unlock()
	if proc != nil {
		_ = procgroup.Terminate(proc)
	}
	if cancel != nil {
		cancel()
	}
	return nil
}

func (s *Session) RespondPermission(_ string, _ agentruntime.PermissionResult) error {
	return errors.New("interactive permission responses are not supported in non-interactive CLI mode")
}

func (s *Session) Events() <-chan agentruntime.Event { return s.events.ch }

func (s *Session) CurrentSessionID() string {
	val, _ := s.sessionID.Load().(string)
	return val
}

func (s *Session) Alive() bool { return s.alive.Load() }

func (s *Session) Close() error {
	s.closeOnce.Do(func() {
		s.alive.Store(false)
		s.turnMu.Lock()
		cancel := s.turnCancel
		proc := s.proc
		s.turnActive = false
		s.turnCancel = nil
		s.proc = nil
		s.turnMu.Unlock()
		if proc != nil {
			_ = procgroup.Terminate(proc)
		}
		if cancel != nil {
			cancel()
		}
		s.cancel()

		done := make(chan struct{})
		go func() {
			s.wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(closeGraceTimeout + 3*time.Second):
		}
		s.events.close()
	})
	return nil
}

type tailBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	b.buf.Write(p)
	if b.limit > 0 && b.buf.Len() > b.limit {
		data := b.buf.Bytes()
		cut := len(data) - b.limit
		for cut < len(data) && !utf8.RuneStart(data[cut]) {
			cut++
		}
		trimmed := append([]byte(nil), data[cut:]...)
		b.buf.Reset()
		b.buf.Write(trimmed)
	}
	return n, nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(b.buf.String())
}

var (
	_ agentruntime.AgentSession          = (*Session)(nil)
	_ agentruntime.Interruptible         = (*Session)(nil)
	_ agentruntime.TurnInterruptCapturer = (*Session)(nil)
)
