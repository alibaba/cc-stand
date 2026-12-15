package qwenwork

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/alibaba/cc-stand/agent/runtime"
)

// session retains the durable native session ID, while each turn owns one native
// child. The pump is the sole event producer; Close waits for it before closing
// events. A terminal event is published only after the child has been reclaimed.
type session struct {
	ctx              context.Context
	cancel           context.CancelFunc
	cfg              nativeConfig
	auth             *AuthManager
	configDir        string
	events           chan agentruntime.Event
	mu               sync.Mutex
	id, name         string
	inner            *nativeTurn
	busy, closed     bool
	wg               sync.WaitGroup
	closeOnce        sync.Once
	closeErr         error
	cleanupErr       error // guarded by mu; retained even after the inner is released
	onClose          func()
	onCleanupFailure func()
}

func newSession(ctx context.Context, cfg nativeConfig, auth *AuthManager, dir, id string) *session {
	ctx, cancel := context.WithCancel(ctx)
	if id == agentruntime.ContinueSession {
		id = ""
	}
	return &session{ctx: ctx, cancel: cancel, cfg: cfg, auth: auth, configDir: dir, id: strings.TrimSpace(id), events: make(chan agentruntime.Event, 128)}
}

func (s *session) Send(prompt string, images []agentruntime.ImageAttachment, files []agentruntime.FileAttachment) error {
	return s.SendWithProgress(s.ctx, prompt, images, files, nil)
}
func (s *session) SendWithProgress(ctx context.Context, prompt string, images []agentruntime.ImageAttachment, files []agentruntime.FileAttachment, progress func(agentruntime.SessionStartupProgress)) error {
	if ctx == nil {
		ctx = s.ctx
	}
	s.mu.Lock()
	if s.closed || s.ctx.Err() != nil {
		s.mu.Unlock()
		return errors.New("qwenwork: 会话已关闭")
	}
	if s.busy {
		s.mu.Unlock()
		return errors.New("qwenwork: 已有活动轮次")
	}
	s.busy = true
	s.wg.Add(1)
	id, name := s.id, s.name
	s.mu.Unlock()
	success := false
	defer func() {
		if !success {
			s.mu.Lock()
			s.busy = false
			s.inner = nil
			s.mu.Unlock()
			s.wg.Done()
		}
	}()
	startup, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.ctx, cancel)
	defer func() { stop(); cancel() }()
	cfg, err := authenticatedConfig(startup, s.auth, s.cfg, s.configDir)
	if err != nil {
		return err
	}
	inner, err := newNativeTurn(startup, s.ctx, cfg, id, name)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		s.recordCleanupFailure(inner.Close())
		return errors.New("qwenwork: 会话已关闭")
	}
	s.inner = inner
	s.mu.Unlock()
	if err := inner.SendWithProgress(startup, prompt, images, files, progress); err != nil {
		s.recordCleanupFailure(inner.Close())
		return err
	}
	success = true
	go s.pump(inner)
	return nil
}

func (s *session) emit(event agentruntime.Event) {
	select {
	case s.events <- event:
	case <-s.ctx.Done():
	}
}
func (s *session) recordCleanupFailure(err error) {
	if err == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	s.cleanupErr = err
	s.mu.Unlock()
	if s.onCleanupFailure != nil {
		s.onCleanupFailure()
	}
}
func (s *session) pump(inner *nativeTurn) {
	defer s.wg.Done()
	terminal := false
	for event := range inner.Events() {
		if (event.Type != agentruntime.EventResult || !event.Done) && event.Type != agentruntime.EventError {
			s.emit(event)
			continue
		}
		terminal = true
		id := inner.CurrentSessionID()
		err := inner.Close()
		if err != nil {
			// Preserve the business result; a completed tool/action must not be
			// presented as an unexecuted task eligible for replay.
			if event.Metadata == nil {
				event.Metadata = map[string]any{}
			}
			event.Metadata["native_cleanup_failed"] = true
			event.Metadata["native_cleanup_reason"] = err.Error()
			s.recordCleanupFailure(err)
		}
		s.mu.Lock()
		s.id = id
		s.inner = nil
		s.busy = false
		s.emit(event)
		s.mu.Unlock()
		break
	}
	if !terminal {
		err := inner.Close()
		s.recordCleanupFailure(err)
		s.mu.Lock()
		s.id = inner.CurrentSessionID()
		s.inner = nil
		s.busy = false
		if s.ctx.Err() == nil {
			event := agentruntime.Event{Type: agentruntime.EventError, SessionID: s.id, Error: errors.New("千问办公连接在终态前关闭；任务没有自动重执行")}
			if err != nil {
				event.Metadata = map[string]any{"native_cleanup_failed": true, "native_cleanup_reason": err.Error()}
			}
			s.emit(event)
		}
		s.mu.Unlock()
	}
}

func (s *session) Events() <-chan agentruntime.Event { return s.events }
func (s *session) CurrentSessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inner != nil {
		if id := s.inner.CurrentSessionID(); id != "" {
			return id
		}
	}
	return s.id
}
func (s *session) Alive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && s.ctx.Err() == nil
}
func (s *session) SetSessionName(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy {
		return errors.New("qwenwork: 活动轮次不能修改名称")
	}
	s.name = strings.TrimSpace(name)
	return nil
}
func (s *session) RespondPermission(id string, result agentruntime.PermissionResult) error {
	s.mu.Lock()
	inner := s.inner
	s.mu.Unlock()
	if inner == nil {
		return errors.New("qwenwork: 无活动权限请求")
	}
	return inner.RespondPermission(id, result)
}
func (s *session) CaptureTurnInterrupt() (func() error, bool) {
	s.mu.Lock()
	inner := s.inner
	s.mu.Unlock()
	if inner == nil {
		return nil, false
	}
	return inner.CaptureTurnInterrupt()
}
func (s *session) Interrupt() error {
	fn, ok := s.CaptureTurnInterrupt()
	if !ok {
		return nil
	}
	return fn()
}
func (s *session) Close() error {
	s.closeOnce.Do(func() {
		s.cancel()
		s.mu.Lock()
		s.closed = true
		inner := s.inner
		s.mu.Unlock()
		if inner != nil {
			s.closeErr = inner.Close()
		}
		s.wg.Wait()
		s.mu.Lock()
		if s.closeErr == nil {
			s.closeErr = s.cleanupErr
		}
		s.mu.Unlock()
		close(s.events)
		if s.onClose != nil {
			s.onClose()
		}
	})
	return s.closeErr
}

var _ agentruntime.SessionProgressSender = (*session)(nil)
var _ agentruntime.TurnInterruptCapturer = (*session)(nil)
var _ agentruntime.SessionNamer = (*session)(nil)
