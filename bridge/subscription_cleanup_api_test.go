package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

func newCleanupAPIFixture(t *testing.T) *Server {
	t.Helper()
	// Engine construction must not reconcile the host's owned Agent processes.
	t.Setenv(agentruntime.OwnedProcessRegistryEnv, t.TempDir())
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = t.TempDir()
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID: "cleanup-target", Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: "user", Target: "synthetic-peer", Profile: "synthetic-org"},
	}}
	store, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	server := &Server{
		engine: NewEngine(cfg, store), config: cfg,
		updateTokenKey:    []byte(strings.Repeat("p", 32)),
		ownerControlToken: strings.Repeat("o", 32),
		cleanupRestart:    func(bool) {},
	}
	// Even a broken admission fence must not reach an installed Agent adapter.
	server.engine.agentRegistry = agentruntime.NewRegistry()
	server.recoverOnce.Do(func() {})
	return server
}

func cleanupAPIRequest(t *testing.T, s *Server, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:18420"+path, bytes.NewReader(data))
	req.RemoteAddr = "127.0.0.1:40001"
	req.Header.Set("Origin", "http://127.0.0.1:18420")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.json(s.handleSubscriptionByID)(rec, req)
	return rec
}

func cleanupAPIPreview(t *testing.T, s *Server) subscriptionCleanupPreview {
	t.Helper()
	rec := cleanupAPIRequest(t, s, http.MethodGet, "/api/subscriptions/cleanup-target/cleanup", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview: %d %s", rec.Code, rec.Body.String())
	}
	var result subscriptionCleanupPreview
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func cleanupAPIBody(t *testing.T, s *Server) subscriptionCleanupRequest {
	t.Helper()
	return subscriptionCleanupRequest{
		Categories: []string{"messages"}, Confirmed: true, AllowRestart: true,
		RequestID: "cleanup-request-0001", PreviewToken: cleanupAPIPreview(t, s).PreviewToken,
	}
}

func newCleanupShutdownFixture(t *testing.T) (*cleanupFixture, *Server) {
	t.Helper()
	f := newCleanupFixture(t)
	_, err := f.store.QueueSubscriptionCleanup(SubscriptionCleanupJob{
		ID: "cleanup-1", SubscriptionID: "target", RequestID: "request-1",
		Categories:        []string{SubscriptionCleanupMessages, SubscriptionCleanupProcessing},
		SourceFingerprint: SubscriptionCleanupSourceFingerprint(f.cfg.Subscriptions[0]),
	})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{engine: &Engine{store: f.store}}
	s.engine.cleanupPending.Store(true)
	return f, s
}

func TestSubscriptionCleanupShutdownConfirmationPersistsSeal(t *testing.T) {
	f, s := newCleanupShutdownFixture(t)
	queued := f.result()
	if queued.ShutdownConfirmed {
		t.Fatal("queue unexpectedly confirmed shutdown")
	}
	if err := s.ConfirmSubscriptionCleanupShutdown(); err != nil {
		t.Fatal(err)
	}
	sealed := f.result()
	if !sealed.ShutdownConfirmed || sealed.Status != "queued" || !sealed.RequiresRestart || sealed.Error != "" || len(sealed.Results) != 0 {
		t.Fatalf("safe shutdown did not persist a queued seal: %+v", sealed)
	}
	if sealed.ID != queued.ID || !sealed.Cutoff.Equal(queued.Cutoff) || !sealed.CreatedAt.Equal(queued.CreatedAt) {
		t.Fatal("shutdown confirmation replaced the queued job")
	}
	f.assertTargetUnchanged()
	f.reopen(true)
	if got := f.result(); got.Status != "completed" || !got.ShutdownConfirmed || got.RequiresRestart || len(got.Results) != 2 {
		t.Fatalf("sealed job did not complete on restart: %+v", got)
	}
	if f.store.Item("target-item") != nil || len(f.store.LoadMessages("target", 0, 0, 10)) != 0 || f.store.SubscriptionCleanupCutoff("target").IsZero() {
		t.Fatal("sealed cleanup did not remove the selected records")
	}
	f.assertOtherUnchanged()
}

func TestSubscriptionCleanupShutdownConfirmationBlocked(t *testing.T) {
	for _, tc := range []struct {
		name  string
		block func(*cleanupFixture, *Server)
	}{
		{"not_pending", func(_ *cleanupFixture, s *Server) { s.engine.cleanupPending.Store(false) }},
		{"active_turns", func(_ *cleanupFixture, s *Server) { s.engine.activeTurns.Store(1) }},
		{"close_failed", func(_ *cleanupFixture, s *Server) { s.cleanupCloseFailed.Store(true) }},
		{"runtime", func(_ *cleanupFixture, s *Server) {
			s.engine.mu.Lock()
			s.engine.runtimes = map[string]*agentRuntime{sessionKey("target", "proxy"): {}}
			s.engine.mu.Unlock()
		}},
		{"execution_process", func(_ *cleanupFixture, s *Server) {
			s.engine.mu.Lock()
			s.engine.executionProcesses = map[string]*externalExecuteProcess{"synthetic-exec": {}}
			s.engine.mu.Unlock()
		}},
		{"leaked_process", func(f *cleanupFixture, _ *Server) {
			f.write(leakedProcessesFile, []byte(`[{"owner":"synthetic-agent","pid":4242,"reason":"synthetic abandoned teardown"}]`))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, s := newCleanupShutdownFixture(t)
			tc.block(f, s)
			if err := s.ConfirmSubscriptionCleanupShutdown(); err == nil {
				t.Fatal("unsafe shutdown was confirmed")
			}
			if got := f.result(); got.ShutdownConfirmed || got.Status != "queued" || !got.RequiresRestart || len(got.Results) != 0 {
				t.Fatalf("rejected confirmation changed the queued job: %+v", got)
			}
			f.assertTargetUnchanged()
			// A crash before Abort must still leave startup without deletion authority.
			f.reopen(true)
			if got := f.result(); got.Status != "failed" || got.ShutdownConfirmed || got.RequiresRestart || len(got.Results) != 0 {
				t.Fatalf("rejected confirmation allowed startup cleanup: %+v", got)
			}
			f.assertTargetUnchanged()
			f.assertOtherUnchanged()
		})
	}
}

func TestSubscriptionCleanupAbortShutdownPreservesRecords(t *testing.T) {
	for _, state := range []string{"unconfirmed", "sealed"} {
		t.Run(state, func(t *testing.T) {
			f, s := newCleanupShutdownFixture(t)
			if state != "unconfirmed" {
				if err := s.ConfirmSubscriptionCleanupShutdown(); err != nil {
					t.Fatal(err)
				}
			}
			const reason = "synthetic unsafe shutdown"
			if err := s.AbortSubscriptionCleanup(reason); err != nil {
				t.Fatal(err)
			}
			if got := f.result(); got.Status != "failed" || got.ShutdownConfirmed || got.RequiresRestart || got.Error != reason || len(got.Results) != 0 {
				t.Fatalf("abort did not revoke cleanup authority: %+v", got)
			}
			if err := s.ConfirmSubscriptionCleanupShutdown(); err == nil {
				t.Fatal("aborted job was sealed again")
			}
			f.reopen(true)
			if got := f.result(); got.Status != "failed" || got.ShutdownConfirmed || got.RequiresRestart || got.Error != reason || len(got.Results) != 0 {
				t.Fatalf("aborted job changed on restart: %+v", got)
			}
			f.assertTargetUnchanged()
			f.assertOtherUnchanged()
		})
	}
}

func TestSubscriptionCleanupShutdownRequiresStoreOwnership(t *testing.T) {
	f, s := newCleanupShutdownFixture(t)
	queued := *f.result()
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfirmSubscriptionCleanupShutdown(); !errors.Is(err, ErrStoreClosed) {
		t.Fatalf("closed store confirmation: %v", err)
	}
	if err := s.AbortSubscriptionCleanup("stale owner"); !errors.Is(err, ErrStoreClosed) {
		t.Fatalf("closed store abort: %v", err)
	}
	if _, err := f.store.QueueSubscriptionCleanup(queued); !errors.Is(err, ErrStoreClosed) {
		t.Fatalf("closed store queue: %v", err)
	}
	if got := f.result(); got.Status != "queued" || got.ShutdownConfirmed || got.Error != "" {
		t.Fatalf("closed store changed cleanup authority: %+v", got)
	}
	f.reopen(true)
	if got := f.result(); got.Status != "failed" || got.ShutdownConfirmed || len(got.Results) != 0 {
		t.Fatalf("unconfirmed cleanup ran after ownership was released: %+v", got)
	}
	f.assertTargetUnchanged()
	f.assertOtherUnchanged()
}

func TestSubscriptionCleanupAPIAuthorityAlwaysRequired(t *testing.T) {
	s := newCleanupAPIFixture(t)
	cases := []struct {
		name    string
		mutate  func(*http.Request)
		allowed bool
	}{
		{"local browser", func(r *http.Request) {}, true},
		{"anonymous", func(r *http.Request) { r.Header.Del("Origin"); r.Header.Del("Sec-Fetch-Site") }, false},
		{"cross origin", func(r *http.Request) { r.Header.Set("Origin", "http://foreign.invalid") }, false},
		{"forwarded host", func(r *http.Request) {
			r.Header.Set("Origin", "http://foreign.invalid")
			r.Header.Set("X-Forwarded-Host", "foreign.invalid")
		}, false},
		{"DNS rebinding", func(r *http.Request) { r.Host = "foreign.invalid"; r.Header.Set("Origin", "http://foreign.invalid") }, false},
		{"remote", func(r *http.Request) { r.RemoteAddr = "192.0.2.2:443" }, false},
		{"proxy", func(r *http.Request) { r.Header.Set(ProxySubscriptionHeader, "cleanup-target") }, false},
		{"global capability", func(r *http.Request) { r.Header.Set(ProxyTurnCapabilityHeader, "global-turn") }, false},
		{"wrong scheme", func(r *http.Request) { r.Header.Set("Origin", "https://127.0.0.1:18420") }, false},
		{"fetch metadata GET", func(r *http.Request) { r.Method = http.MethodGet; r.Header.Del("Origin") }, true},
		{"fetch metadata POST", func(r *http.Request) { r.Header.Del("Origin") }, false},
		{"cross site", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, false},
		{"owner token", func(r *http.Request) {
			r.Header.Del("Origin")
			r.Header.Del("Sec-Fetch-Site")
			r.Header.Set(OwnerControlTokenHeader, s.ownerControlToken)
		}, true},
		{"bad owner token", func(r *http.Request) { r.Header.Set(OwnerControlTokenHeader, "wrong") }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18420/api/subscriptions/cleanup-target/cleanup", nil)
			req.RemoteAddr = "127.0.0.1:40001"
			req.Header.Set("Origin", "http://127.0.0.1:18420")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			tc.mutate(req)
			if err := s.authorizeSubscriptionCleanup(req); (err == nil) != tc.allowed {
				t.Fatalf("allowed=%v err=%v", tc.allowed, err)
			}
		})
	}
}

func TestSubscriptionCleanupAPIConfirmationAndSelection(t *testing.T) {
	for _, name := range []string{"empty", "unknown", "duplicate", "unconfirmed", "restart denied", "invalid request id", "stale token", "no restart", "active agent", "memory agent"} {
		t.Run(name, func(t *testing.T) {
			s := newCleanupAPIFixture(t)
			body := cleanupAPIBody(t, s)
			switch name {
			case "empty":
				body.Categories = nil
			case "unknown":
				body.Categories = []string{"all"}
			case "duplicate":
				body.Categories = []string{"messages", "messages"}
			case "unconfirmed":
				body.Confirmed = false
			case "restart denied":
				body.AllowRestart = false
			case "invalid request id":
				body.RequestID = "../../file"
			case "stale token":
				body.PreviewToken = "stale"
			case "no restart":
				s.SetSubscriptionCleanupRestart(nil)
			case "active agent":
				s.engine.activeTurns.Store(1)
			case "memory agent":
				s.engine.dreamAgentGate <- struct{}{}
			}
			rec := cleanupAPIRequest(t, s, http.MethodPost, "/api/subscriptions/cleanup-target/cleanup", body)
			if rec.Code != http.StatusBadRequest && rec.Code != http.StatusConflict {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			job, err := s.engine.store.SubscriptionCleanupJob("cleanup-target", "")
			if err != nil || job != nil || s.engine.cleanupPending.Load() {
				t.Fatalf("invalid request mutated state: job=%+v err=%v", job, err)
			}
		})
	}
}

func TestSubscriptionCleanupAPIVersionUpdateClaimRejectsWithoutSideEffects(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var restarts atomic.Int32
		s := newCleanupAPIFixture(t)
		defer s.engine.store.Close()
		s.SetSubscriptionCleanupRestart(func(bool) { restarts.Add(1) })
		body := cleanupAPIBody(t, s)
		if !s.claimVersionUpdate() {
			t.Fatal("version update could not claim an idle server")
		}
		defer s.releaseVersionUpdate()

		rec := cleanupAPIRequest(t, s, http.MethodPost, "/api/subscriptions/cleanup-target/cleanup", body)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "版本更新正在进行") {
			t.Fatalf("cleanup bypassed version update claim: %d %s", rec.Code, rec.Body.String())
		}
		job, err := s.engine.store.SubscriptionCleanupJob("cleanup-target", "")
		if err != nil || job != nil || s.engine.cleanupPending.Load() || len(s.engine.dreamAgentGate) != 0 {
			t.Fatalf("rejected cleanup changed admission state: job=%+v err=%v", job, err)
		}
		if s.claimVersionUpdate() {
			t.Fatal("rejected cleanup released the existing version update claim")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if got := restarts.Load(); got != 0 {
			t.Fatalf("rejected cleanup requested %d restarts", got)
		}
	})
}

func TestSubscriptionCleanupAPIRacesVersionUpdateClaim(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var restarts atomic.Int32
		var wantRestarts int32
		s := newCleanupAPIFixture(t)
		defer s.engine.store.Close()
		s.SetSubscriptionCleanupRestart(func(bool) { restarts.Add(1) })
		body := cleanupAPIBody(t, s)
		start := make(chan struct{})
		cleanupDone := make(chan *httptest.ResponseRecorder, 1)
		updateDone := make(chan bool, 1)
		go func() {
			<-start
			cleanupDone <- cleanupAPIRequest(t, s, http.MethodPost, "/api/subscriptions/cleanup-target/cleanup", body)
		}()
		go func() {
			<-start
			updateDone <- s.claimVersionUpdate()
		}()
		// Both contenders are parked at the same barrier before either may claim.
		synctest.Wait()
		close(start)
		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()
		var rec *httptest.ResponseRecorder
		var updateClaimed bool
		select {
		case rec = <-cleanupDone:
		case <-deadline.C:
			t.Fatal("cleanup admission deadlocked with version update")
		}
		select {
		case updateClaimed = <-updateDone:
		case <-deadline.C:
			t.Fatal("version update claim deadlocked with cleanup")
		}
		cleanupClaimed := rec.Code == http.StatusAccepted
		if cleanupClaimed == updateClaimed {
			t.Fatalf("want exactly one admission: cleanup=%d update=%v body=%s", rec.Code, updateClaimed, rec.Body.String())
		}
		job, err := s.engine.store.SubscriptionCleanupJob("cleanup-target", "")
		if err != nil {
			t.Fatal(err)
		}
		if cleanupClaimed {
			wantRestarts = 1
			if job == nil || job.ID != body.RequestID || job.Status != "queued" || job.ShutdownConfirmed || !job.RequiresRestart || !s.engine.cleanupPending.Load() || len(s.engine.dreamAgentGate) != 1 {
				t.Fatalf("cleanup winner did not retain its queued job and barriers: %+v", job)
			}
		} else {
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "版本更新正在进行") || job != nil || s.engine.cleanupPending.Load() || len(s.engine.dreamAgentGate) != 0 {
				t.Fatalf("cleanup loser changed state: status=%d job=%+v body=%s", rec.Code, job, rec.Body.String())
			}
		}
		if s.claimVersionUpdate() {
			t.Fatal("winning claim was released before process exit")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if got := restarts.Load(); got != wantRestarts {
			t.Fatalf("restart callbacks=%d, want %d for the winning admission", got, wantRestarts)
		}
	})
}

func TestSubscriptionCleanupAPIPreviewBindsConfiguration(t *testing.T) {
	s := newCleanupAPIFixture(t)
	body := cleanupAPIBody(t, s)
	s.engine.pollMu.Lock()
	s.engine.cfg.Subscriptions[0].Source.Target = "different-synthetic-peer"
	s.engine.pollMu.Unlock()
	rec := cleanupAPIRequest(t, s, http.MethodPost, "/api/subscriptions/cleanup-target/cleanup", body)
	if rec.Code != http.StatusConflict {
		t.Fatalf("changed target accepted: %d %s", rec.Code, rec.Body.String())
	}
}

func TestSubscriptionCleanupAPIQueuesExactlyOnceAndFencesAdmission(t *testing.T) {
	s := newCleanupAPIFixture(t)
	var restarts atomic.Int32
	done := make(chan bool, 2)
	s.SetSubscriptionCleanupRestart(func(resume bool) { restarts.Add(1); done <- resume })
	s.daemonRunning = true
	body := cleanupAPIBody(t, s)
	rec := cleanupAPIRequest(t, s, http.MethodPost, "/api/subscriptions/cleanup-target/cleanup", body)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("submit: %d %s", rec.Code, rec.Body.String())
	}
	var job SubscriptionCleanupJob
	if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	if job.Status != "queued" || job.ShutdownConfirmed || job.ID != body.RequestID || !s.engine.cleanupPending.Load() {
		t.Fatalf("job=%+v pending=%v", job, s.engine.cleanupPending.Load())
	}
	body.PreviewToken = "lost-after-restart"
	rec = cleanupAPIRequest(t, s, http.MethodPost, "/api/subscriptions/cleanup-target/cleanup", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("retry: %d %s", rec.Code, rec.Body.String())
	}
	body.Categories = []string{"memory"}
	if rec = cleanupAPIRequest(t, s, http.MethodPost, "/api/subscriptions/cleanup-target/cleanup", body); rec.Code != http.StatusConflict {
		t.Fatalf("request id reused for other scope: %d", rec.Code)
	}
	t.Run("queued_admission_fence", func(t *testing.T) { assertCleanupAdmissionFenced(t, s) })
	select {
	case resume := <-done:
		if !resume || restarts.Load() != 1 {
			t.Fatalf("restart=%v count=%d", resume, restarts.Load())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("restart not requested")
	}
	rec = cleanupAPIRequest(t, s, http.MethodGet, "/api/subscriptions/cleanup-target/cleanup/"+job.ID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("job lookup: %d %s", rec.Code, rec.Body.String())
	}
	rec = cleanupAPIRequest(t, s, http.MethodGet, "/api/subscriptions/other-subscription/cleanup/"+job.ID, nil)
	if rec.Code == http.StatusOK {
		t.Fatal("job leaked across subscriptions")
	}
	// Abort revokes deletion authority; it cannot revive a partly closed server.
	s.Close()
	if err := s.ConfirmSubscriptionCleanupShutdown(); err != nil {
		t.Fatal(err)
	}
	if sealed, err := s.engine.store.SubscriptionCleanupJob("cleanup-target", job.ID); err != nil || sealed == nil || !sealed.ShutdownConfirmed {
		t.Fatalf("job was not sealed before abort: %+v err=%v", sealed, err)
	}
	const reason = "synthetic restart aborted after shutdown"
	if err := s.AbortSubscriptionCleanup(reason); err != nil {
		t.Fatal(err)
	}
	if aborted, err := s.engine.store.SubscriptionCleanupJob("cleanup-target", job.ID); err != nil || aborted == nil || aborted.Status != "failed" || aborted.ShutdownConfirmed || aborted.RequiresRestart || aborted.Error != reason || len(aborted.Results) != 0 {
		t.Fatalf("abort did not revoke the queued job's deletion authority: %+v err=%v", aborted, err)
	}
	t.Run("aborted_admission_fence", func(t *testing.T) { assertCleanupAdmissionFenced(t, s) })
}

func assertCleanupAdmissionFenced(t *testing.T, s *Server) {
	t.Helper()
	if !s.engine.cleanupPending.Load() || len(s.engine.dreamAgentGate) != 1 {
		t.Fatal("cleanup lost its admission flag or memory-agent token")
	}
	if s.claimVersionUpdate() {
		t.Fatal("version update admitted while cleanup owns the restart boundary")
	}
	sub := s.config.Subscriptions[0]
	if _, _, err := s.engine.runtimeForContext(context.Background(), sub, "proxy"); !errors.Is(err, errNotDelivered) || !strings.Contains(err.Error(), "清理记录") {
		t.Fatalf("runtime was not rejected by the cleanup fence: %v", err)
	}
	if _, err := s.engine.BeginExternalExecute("synthetic-item", "synthetic task"); err == nil || !strings.Contains(err.Error(), "清理记录") {
		t.Fatalf("external execution admitted during cleanup restart: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if release, err := s.engine.acquireDreamAgent(ctx); !errors.Is(err, context.Canceled) {
		if release != nil {
			release()
		}
		t.Fatalf("memory agent was not blocked by the retained token: %v", err)
	}
	for _, path := range []string{"/api/subscriptions/cleanup-target/messages", "/api/poll-once", "/api/internal/reply", "/api/version/update", "/a2a"} {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
			t.Fatalf("%s: status=%d body=%s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestSubscriptionCleanupRuntimeCloseFailureIsVisible(t *testing.T) {
	s := newCleanupAPIFixture(t)
	release := make(chan struct{})
	close(release)
	sess := newHungCloseSession(release, errors.New("synthetic close failure"))
	s.engine.runtimes[sessionKey("cleanup-target", "proxy")] = &agentRuntime{
		agent: &nonRotatableAgent{}, session: sess, role: "proxy", subID: "cleanup-target",
	}
	s.Close()
	if !s.cleanupCloseFailed.Load() {
		t.Fatal("runtime close failure was hidden from cleanup restart")
	}
}

func TestSubscriptionCleanupRestartRequestAllowlist(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		allowed      bool
	}{
		{"GET", "/api/health", true},
		{"GET", "/api/subscriptions/cleanup-target/cleanup/id", true},
		{"POST", "/api/subscriptions/cleanup-target/cleanup", true},
		{"GET", "/api/subscriptions/cleanup-target/messages", false},
		{"POST", "/api/subscriptions/cleanup-target/cleanup/id", false},
		{"POST", "/api/poll-once", false},
		{"POST", "/api/internal/reply", false},
		{"GET", "/a2a", false},
		{"GET", "/assets/app.js", true},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		if got := cleanupRequestAllowedWhileRestarting(req); got != tc.allowed {
			t.Errorf("%s %s=%v", tc.method, tc.path, got)
		}
	}
}
