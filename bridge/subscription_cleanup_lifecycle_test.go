package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

func recordCleanupLifecycleLeak(t *testing.T) agentruntime.ProcessLeak {
	t.Helper()
	entry := agentruntime.ProcessLeak{
		Owner: "synthetic-cleanup:" + t.Name(), Command: "synthetic-agent",
		AbandonedAt: time.Now(), Reason: "synthetic teardown failure",
	}
	registry := agentruntime.DefaultLeakRegistry()
	registry.Record(entry)
	t.Cleanup(func() {
		remaining := slices.DeleteFunc(registry.Snapshot(), func(got agentruntime.ProcessLeak) bool { return got == entry })
		registry.Load(remaining)
	})
	return entry
}

func TestSubscriptionCleanupLeakFixturePreservesOtherEntries(t *testing.T) {
	before := agentruntime.DefaultLeakRegistry().Snapshot()
	var owned, other agentruntime.ProcessLeak
	t.Run("scoped_entry", func(child *testing.T) {
		owned = recordCleanupLifecycleLeak(child)
		other = recordCleanupLifecycleLeak(t)
	})
	after := agentruntime.DefaultLeakRegistry().Snapshot()
	if slices.Contains(after, owned) || !slices.Contains(after, other) {
		t.Fatal("leak fixture did not remove only its own entry")
	}
	for _, entry := range before {
		if !slices.Contains(after, entry) {
			t.Fatal("leak fixture erased a pre-existing entry")
		}
	}
}

func TestSubscriptionCleanupLeakEvidenceBlocksAdmission(t *testing.T) {
	for _, source := range []string{"memory_only", "persisted_only"} {
		t.Run(source, func(t *testing.T) {
			s := newCleanupAPIFixture(t)
			preview := cleanupAPIPreview(t, s)
			if len(preview.Blockers) != 0 {
				t.Fatalf("fixture already blocked: %v", preview.Blockers)
			}
			body := subscriptionCleanupRequest{
				Categories: []string{"messages"}, Confirmed: true, AllowRestart: true,
				RequestID: "cleanup-lifecycle-request", PreviewToken: preview.PreviewToken,
			}
			leakPath := filepath.Join(s.engine.store.dataDir, leakedProcessesFile)
			if source == "memory_only" {
				recordCleanupLifecycleLeak(t)
				if _, err := os.Stat(leakPath); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("memory-only fixture has persisted leak evidence: %v", err)
				}
			} else {
				data, err := json.Marshal([]agentruntime.ProcessLeak{{Owner: "synthetic-cleanup", Reason: "synthetic teardown failure"}})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(leakPath, data, 0600); err != nil {
					t.Fatal(err)
				}
				if len(agentruntime.DefaultLeakRegistry().Snapshot()) != 0 {
					t.Fatal("persisted-only fixture has live-memory leak evidence")
				}
			}
			const blocker = "存在尚未确认退出的 Agent 进程，请先处理诊断中的泄漏进程。"
			if got := cleanupAPIPreview(t, s); !slices.Contains(got.Blockers, blocker) {
				t.Fatalf("preview missed leak evidence: %v", got.Blockers)
			}
			rec := cleanupAPIRequest(t, s, http.MethodPost, "/api/subscriptions/cleanup-target/cleanup", body)
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), blocker) {
				t.Fatalf("submission ignored new leak evidence: %d %s", rec.Code, rec.Body.String())
			}
			job, err := s.engine.store.SubscriptionCleanupJob("cleanup-target", body.RequestID)
			if err != nil || job != nil || s.engine.cleanupPending.Load() {
				t.Fatalf("blocked submission changed state: job=%+v err=%v", job, err)
			}
		})
	}
}

func TestSubscriptionCleanupMemoryLeakBlocksShutdownSeal(t *testing.T) {
	f, s := newCleanupShutdownFixture(t)
	s.Close()
	if s.cleanupCloseFailed.Load() {
		t.Fatal("synthetic server failed to close")
	}
	recordCleanupLifecycleLeak(t)
	if _, err := os.Stat(filepath.Join(f.dir, leakedProcessesFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("memory-only fixture has persisted leak evidence: %v", err)
	}
	if err := s.ConfirmSubscriptionCleanupShutdown(); err == nil {
		t.Fatal("live-memory leak allowed a shutdown seal")
	}
	if job := f.result(); job.ShutdownConfirmed || job.Status != "queued" {
		t.Fatalf("rejected seal changed the job: %+v", job)
	}
	f.reopen(true)
	if job := f.result(); job.ShutdownConfirmed || job.Status != "failed" {
		t.Fatalf("unsealed cleanup ran on restart: %+v", job)
	}
	f.assertTargetUnchanged()
	f.assertOtherUnchanged()
}

type cleanupLifecycleSession struct {
	events   chan agentruntime.Event
	sendErr  error
	closeErr error
	closes   atomic.Int32
}

func (s *cleanupLifecycleSession) Send(string, []agentruntime.ImageAttachment, []agentruntime.FileAttachment) error {
	return s.sendErr
}
func (*cleanupLifecycleSession) RespondPermission(string, agentruntime.PermissionResult) error {
	return nil
}
func (s *cleanupLifecycleSession) Events() <-chan agentruntime.Event { return s.events }
func (*cleanupLifecycleSession) CurrentSessionID() string            { return "synthetic-session" }
func (*cleanupLifecycleSession) Alive() bool                         { return true }
func (s *cleanupLifecycleSession) Close() error {
	s.closes.Add(1)
	return s.closeErr
}

type cleanupLifecycleAgent struct {
	sess    agentruntime.AgentSession
	stopErr error
	stops   atomic.Int32
}

func (*cleanupLifecycleAgent) Name() string           { return "synthetic-cleanup" }
func (*cleanupLifecycleAgent) SetSessionEnv([]string) {}
func (a *cleanupLifecycleAgent) StartSession(context.Context, string) (agentruntime.AgentSession, error) {
	return a.sess, nil
}
func (*cleanupLifecycleAgent) ListSessions(context.Context) ([]agentruntime.AgentSessionInfo, error) {
	return nil, nil
}
func (a *cleanupLifecycleAgent) Stop() error {
	a.stops.Add(1)
	return a.stopErr
}

// The real factory must propagate Engine evidence without adapter leak tracking.
func newCleanupLifecycleRuntime(t *testing.T, s *Server, agent *cleanupLifecycleAgent) *agentRuntime {
	t.Helper()
	s.engine.agentRegistry = agentruntime.NewRegistry()
	s.engine.agentRegistry.MustRegister(agentruntime.Definition{
		Type: agent.Name(),
		New:  func(map[string]any) (agentruntime.Agent, error) { return agent, nil },
	})
	sub, ok := s.engine.subscription("cleanup-target")
	if !ok {
		t.Fatal("missing synthetic subscription")
	}
	sub.ProxyAgent = agent.Name()
	rt, _, err := s.engine.runtimeFor(sub, "proxy")
	if err != nil {
		t.Fatal(err)
	}
	rt.session, err = agent.StartSession(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	rt.sessionTeardown = newRuntimeSessionTeardown(rt.session)
	return rt
}

func assertCleanupLifecycleEvidence(t *testing.T, s *Server, body subscriptionCleanupRequest, failed bool) {
	t.Helper()
	if len(agentruntime.DefaultLeakRegistry().Snapshot()) != 0 || len(LoadLeakedProcesses(s.engine.store.dataDir)) != 0 {
		t.Fatal("synthetic teardown must not rely on leak-registry evidence")
	}
	if got := cleanupAPIPreview(t, s); slices.Contains(got.Blockers, cleanupUnsafeTeardownBlocker) != failed {
		t.Fatalf("preview lost earlier teardown evidence: %v", got.Blockers)
	}
	if failed {
		rec := cleanupAPIRequest(t, s, http.MethodPost, "/api/subscriptions/cleanup-target/cleanup", body)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), cleanupUnsafeTeardownBlocker) {
			t.Fatalf("stale preview admitted unsafe cleanup: %d %s", rec.Code, rec.Body.String())
		}
		if job, err := s.engine.store.SubscriptionCleanupJob("cleanup-target", body.RequestID); err != nil || job != nil || s.engine.cleanupPending.Load() {
			t.Fatalf("rejected admission changed state: job=%+v err=%v", job, err)
		}
	}
	// A previously queued job must be refused independently at the shutdown seal.
	sub, _ := s.engine.subscription("cleanup-target")
	if _, err := s.engine.store.QueueSubscriptionCleanup(SubscriptionCleanupJob{
		ID: body.RequestID, RequestID: body.RequestID, SubscriptionID: sub.ID,
		Categories: body.Categories, SourceFingerprint: SubscriptionCleanupSourceFingerprint(sub),
	}); err != nil {
		t.Fatal(err)
	}
	s.engine.cleanupPending.Store(true)
	s.Close()
	s.Close()
	if s.cleanupCloseFailed.Load() || len(s.engine.runtimes) != 0 {
		t.Fatal("replacement runtime did not close successfully")
	}
	if err := s.ConfirmSubscriptionCleanupShutdown(); (err != nil) != failed {
		t.Fatalf("shutdown seal forgot earlier teardown: %v", err)
	}
	job, err := s.engine.store.SubscriptionCleanupJob(sub.ID, body.RequestID)
	if err != nil || job == nil || job.ShutdownConfirmed == failed || job.Status != "queued" {
		t.Fatalf("incorrect shutdown seal: job=%+v err=%v", job, err)
	}
}

func TestSubscriptionCleanupRuntimeResetFailureSurvivesReplacement(t *testing.T) {
	closeErr := errors.New("synthetic earlier runtime close failure")
	stopErr := errors.New("synthetic earlier runtime stop failure")
	for _, removal := range []string{"proxy_reset", "boundary_replace"} {
		for _, tc := range []struct {
			name              string
			closeErr, stopErr error
			timeout           bool
		}{
			{"session_close", closeErr, nil, false},
			{"agent_stop", nil, stopErr, false},
			{"session_timeout", nil, nil, true},
			{"clean", nil, nil, false},
		} {
			t.Run(removal+"/"+tc.name, func(t *testing.T) {
				s := newCleanupAPIFixture(t)
				t.Cleanup(s.Close)
				body := cleanupAPIBody(t, s)
				sess := &cleanupLifecycleSession{closeErr: tc.closeErr}
				agent := &cleanupLifecycleAgent{sess: sess, stopErr: tc.stopErr}
				var release func()
				var hung *hungCloseSession
				if tc.timeout {
					withShortTeardownJoin(t, 20*time.Millisecond)
					releaseCh := make(chan struct{})
					release = sync.OnceFunc(func() { close(releaseCh) })
					t.Cleanup(release)
					hung = newHungCloseSession(releaseCh, nil)
					agent.sess = hung
				}
				old := newCleanupLifecycleRuntime(t, s, agent)
				key := sessionKey("cleanup-target", "proxy")
				var err error
				if removal == "proxy_reset" {
					var sid string
					sid, err = s.engine.ResetProxySession(context.Background(), "cleanup-target")
					if sid != "" {
						t.Fatalf("model-free reset returned a session: %q", sid)
					}
				} else {
					s.engine.runtimeLifecycleMu.RLock()
					lifecycle := s.engine.runtimeLifecycleLock(key)
					lifecycle.Lock()
					err = s.engine.replaceRuntimeAtBoundary(key, old)
					lifecycle.Unlock()
					s.engine.runtimeLifecycleMu.RUnlock()
				}
				failed := tc.closeErr != nil || tc.stopErr != nil || tc.timeout
				if (err != nil) != failed || s.engine.runtimeIsCurrent(key, old) || agent.stops.Load() != 1 {
					t.Fatalf("runtime removal semantics changed: err=%v stops=%d", err, agent.stops.Load())
				}
				for _, want := range []error{tc.closeErr, tc.stopErr} {
					if want != nil && !errors.Is(err, want) {
						t.Fatalf("runtime removal lost teardown error %v: %v", want, err)
					}
				}
				if tc.timeout {
					if !strings.Contains(err.Error(), "session teardown timed out") {
						t.Fatalf("expected bridge teardown timeout: %v", err)
					}
					release()
					select {
					case <-old.sessionTeardown.done:
					case <-time.After(5 * time.Second):
						t.Fatal("synthetic close did not finish")
					}
					if err := s.engine.closeRuntimeSession(old.subID, old.role, old); err != nil || old.cleanupBlocked.Load() || hung.count.Load() != 1 {
						t.Fatalf("late successful join changed existing behavior: %v", err)
					}
				} else if sess.closes.Load() != 1 {
					t.Fatal("old runtime session was not closed exactly once")
				}
				replacement := &cleanupLifecycleSession{}
				replacementAgent := &cleanupLifecycleAgent{sess: replacement}
				if fresh := newCleanupLifecycleRuntime(t, s, replacementAgent); fresh == old {
					t.Fatal("runtime was not replaced")
				}
				assertCleanupLifecycleEvidence(t, s, body, failed)
				if replacement.closes.Load() != 1 || replacementAgent.stops.Load() != 1 {
					t.Fatal("earlier failure prevented successful replacement teardown")
				}
			})
		}
	}
}

func TestSubscriptionCleanupRuntimeDiscardAndInterruptFailures(t *testing.T) {
	for _, owner := range []string{"discard", "async_interrupt"} {
		t.Run(owner, func(t *testing.T) {
			s := newCleanupAPIFixture(t)
			t.Cleanup(s.Close)
			body := cleanupAPIBody(t, s)
			sess := &cleanupLifecycleSession{closeErr: errors.New("synthetic discarded session close failure")}
			agent := &cleanupLifecycleAgent{sess: sess}
			rt := newCleanupLifecycleRuntime(t, s, agent)
			if owner == "async_interrupt" {
				_, cancel := rt.beginTurn(context.Background(), "synthetic-turn")
				rt.turnMu.Lock()
				rt.turnSession = rt.session
				rt.turnTeardown = rt.sessionTeardown
				rt.turnMu.Unlock()
				if !s.engine.interruptTurnForItem(rt.subID, rt.role, "synthetic-turn") {
					t.Fatal("fallback interrupt was not claimed")
				}
				// Require the async owner itself to record evidence, before discard
				// or a synchronous close can hide missing ownership propagation.
				waitFor(t, 5*time.Second, s.engine.cleanupUnsafeTeardown.Load, "async teardown evidence")
				rt.endTurn(cancel)
			} else {
				rt.turnMu.Lock()
				rt.sessionTainted = true
				rt.turnMu.Unlock()
			}
			rt.mu.Lock()
			rt.discardTaintedSession()
			rt.mu.Unlock()
			if rt.session != nil || rt.sessionTeardown != nil || rt.cleanupBlocked.Load() || sess.closes.Load() != 1 {
				t.Fatal("tainted-session discard semantics changed")
			}
			if _, err := s.engine.ResetProxySession(context.Background(), rt.subID); err != nil {
				t.Fatalf("reset after discard changed: %v", err)
			}
			newCleanupLifecycleRuntime(t, s, &cleanupLifecycleAgent{sess: &cleanupLifecycleSession{}})
			assertCleanupLifecycleEvidence(t, s, body, true)
		})
	}
}

func TestSubscriptionCleanupA2ATeardownErrorsBlockSeal(t *testing.T) {
	closeErr := errors.New("synthetic session close failure")
	stopErr := errors.New("synthetic agent stop failure")
	for _, tc := range []struct {
		name              string
		closeErr, stopErr error
	}{
		{"session_close", closeErr, nil},
		{"agent_stop", nil, stopErr},
		{"both", closeErr, stopErr},
		{"clean", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, s := newCleanupShutdownFixture(t)
			sess := &cleanupLifecycleSession{closeErr: tc.closeErr}
			agent := &cleanupLifecycleAgent{sess: sess, stopErr: tc.stopErr}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s.a2aExec = &agentExecutor{agentType: "synthetic-cleanup", sess: sess, agent: agent, sessCancel: cancel}
			s.Close()
			s.Close()
			err := s.a2aExec.Close()
			failed := tc.closeErr != nil || tc.stopErr != nil
			if (err != nil) != failed || s.cleanupCloseFailed.Load() != failed {
				t.Fatalf("teardown failure was not propagated: err=%v failed=%v", err, s.cleanupCloseFailed.Load())
			}
			for _, want := range []error{tc.closeErr, tc.stopErr} {
				if want != nil && !errors.Is(err, want) {
					t.Fatalf("Close lost teardown error %v: %v", want, err)
				}
			}
			if sess.closes.Load() != 1 || agent.stops.Load() != 1 || ctx.Err() != context.Canceled {
				t.Fatalf("incomplete or repeated teardown: closes=%d stops=%d canceled=%v", sess.closes.Load(), agent.stops.Load(), ctx.Err())
			}
			if err := s.ConfirmSubscriptionCleanupShutdown(); (err != nil) != failed {
				t.Fatalf("shutdown confirmation: %v", err)
			}
			if job := f.result(); job.ShutdownConfirmed == failed || job.Status != "queued" {
				t.Fatalf("incorrect shutdown seal: %+v", job)
			}
			f.assertTargetUnchanged()
		})
	}
}

func TestSubscriptionCleanupA2AResetFailureSurvivesReplacement(t *testing.T) {
	for _, trigger := range []string{"send_failure", "events_closed"} {
		t.Run(trigger, func(t *testing.T) {
			f, s := newCleanupShutdownFixture(t)
			closeErr := errors.New("synthetic earlier close failure")
			stopErr := errors.New("synthetic earlier stop failure")
			sendErr := errors.New("synthetic send failure")
			sess := &cleanupLifecycleSession{closeErr: closeErr, events: make(chan agentruntime.Event, 1)}
			wantText := "synthetic partial result"
			if trigger == "send_failure" {
				sess.sendErr = sendErr
				wantText = ""
			} else {
				sess.events <- agentruntime.Event{Type: agentruntime.EventText, Content: " synthetic partial result "}
				close(sess.events)
			}
			agent := &cleanupLifecycleAgent{sess: sess, stopErr: stopErr}
			ex := &agentExecutor{agentType: "synthetic-cleanup", sess: sess, agent: agent}
			s.a2aExec = ex
			text, err := ex.Execute(context.Background(), "synthetic request")
			if text != wantText || (trigger == "send_failure" && !errors.Is(err, sendErr)) || (trigger == "events_closed" && err != nil) {
				t.Fatalf("Execute result semantics changed: text=%q err=%v", text, err)
			}
			if ex.sess != nil || ex.agent != nil || sess.closes.Load() != 1 || agent.stops.Load() != 1 {
				t.Fatal("Execute did not reset the failed session and agent")
			}
			replacement := &cleanupLifecycleSession{events: make(chan agentruntime.Event, 1)}
			replacement.events <- agentruntime.Event{Type: agentruntime.EventResult, Content: "synthetic replacement result"}
			replacementAgent := &cleanupLifecycleAgent{sess: replacement}
			ex.registry = agentruntime.NewRegistry()
			ex.registry.MustRegister(agentruntime.Definition{
				Type: ex.agentType,
				New:  func(map[string]any) (agentruntime.Agent, error) { return replacementAgent, nil },
			})
			if text, err := ex.Execute(context.Background(), "synthetic next request"); err != nil || text != "synthetic replacement result" {
				t.Fatalf("replacement Execute changed: text=%q err=%v", text, err)
			}
			s.Close()
			if !s.cleanupCloseFailed.Load() {
				t.Fatal("successful replacement teardown hid the earlier reset failure")
			}
			if err := ex.Close(); !errors.Is(err, closeErr) || !errors.Is(err, stopErr) {
				t.Fatalf("Close lost earlier reset errors: %v", err)
			}
			if replacement.closes.Load() != 1 || replacementAgent.stops.Load() != 1 {
				t.Fatal("earlier reset failure prevented replacement teardown")
			}
			if err := s.ConfirmSubscriptionCleanupShutdown(); err == nil || f.result().ShutdownConfirmed {
				t.Fatal("earlier reset failure allowed a shutdown seal")
			}
			f.assertTargetUnchanged()
		})
	}
}
