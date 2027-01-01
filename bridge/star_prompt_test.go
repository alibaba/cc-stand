package bridge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/internal/distribution"
)

type starFixture struct {
	s       *Server
	store   *Store
	handler http.Handler
	now     time.Time
	seq     int
}

func newStarFixture(t *testing.T, sent int) *starFixture {
	t.Helper()
	t.Setenv("CC_STAND_DISABLE_STAR_PROMPT", "")
	s, store, _ := newStandAPIFixture(t, false)
	f := &starFixture{s: s, store: store, handler: s.Handler(), now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	s.starPrompt.now = func() time.Time { return f.now }
	f.add(t, sent, StatusSent, false)
	return f
}

func (f *starFixture) add(t *testing.T, n int, status InboxStatus, direct bool) {
	t.Helper()
	for range n {
		f.seq++
		item := &InboxItem{ID: fmt.Sprint(f.seq), SubscriptionID: "sub-1", CreatedAt: f.now, Status: status, Direct: direct}
		if ok, err := f.store.InsertItem(item); !ok || err != nil {
			t.Fatalf("insert %s: %v", item.ID, err)
		}
	}
}

func (f *starFixture) get(t *testing.T) starPromptStatus {
	t.Helper()
	rec := standAPIRequest(f.handler, "GET", "/api/star-prompt", "", nil)
	requireStandAPIStatus(t, rec, 200)
	return decodeStandAPIResponse[starPromptStatus](t, rec)
}

func (f *starFixture) post(t *testing.T, path, body string, code int) *httptest.ResponseRecorder {
	t.Helper()
	rec := standAPIRequest(f.handler, "POST", "/api/star-prompt/"+path, body, map[string]string{"Origin": "http://example.com"})
	requireStandAPIStatus(t, rec, code)
	return rec
}

func TestStarPromptEligibility(t *testing.T) {
	f := newStarFixture(t, 2)
	f.add(t, 1, StatusSent, true)
	f.add(t, 1, StatusIgnored, false)
	f.add(t, 1, StatusDraft, false)
	if n, err := f.store.EvictTerminalInbox(f.now.Add(time.Hour)); err != nil || n != 4 {
		t.Fatalf("evicted %d: %v", n, err)
	}
	f.add(t, 1, StatusSent, true)
	if count := f.store.starPromptCount(); count != 2 {
		t.Fatalf("count with direct replies and archived rounds: %d", count)
	}
	calls := 0
	probe := func(_ context.Context, args ...string) (string, error) {
		calls++
		return "HTTP/2.0 404 Not Found", errors.New("exit status 1")
	}
	m := f.s.starPrompt
	if m.runGH != nil {
		t.Fatal("real gh must be disabled by default in tests")
	}
	m.runGH = probe
	if f.get(t).Eligible {
		t.Fatal("eligible too early")
	}
	f.add(t, 1, StatusSent, false)
	requireStandAPIStatus(t, standAPIRequest(f.handler, "GET", "/api/status", "", nil), 200)
	m.runGH = nil
	if f.get(t).Eligible {
		t.Fatal("no real gh in tests")
	}
	m.runGH = probe
	t.Setenv("CC_STAND_DISABLE_STAR_PROMPT", "1")
	f.post(t, "star", "", 409)
	if f.get(t).Eligible || calls != 0 {
		t.Fatal("probed before eligible or when disabled")
	}
	t.Setenv("CC_STAND_DISABLE_STAR_PROMPT", "")
	if got := f.get(t); !got.Eligible || got.Mode != "gh" || calls != 1 ||
		got.RepoSlug != distribution.DefaultRepoSlug || got.RepoURL != distribution.DefaultPublicSite {
		t.Fatalf("at threshold: %+v calls=%d", got, calls)
	}
	_, _, err := f.s.engine.UpdateConfig(func(c *dingconfig.Config) error {
		c.Subscriptions = nil
		return nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(time.Hour)
	if f.get(t).Eligible || calls != 1 {
		t.Fatal("prompt during onboarding")
	}
}

func TestStarPromptProbe(t *testing.T) {
	for _, tc := range []struct {
		name, out string
		err       error
		completed bool
	}{
		{"200", "HTTP/1.1 200 OK\r\n", nil, true},
		{"204", "HTTP/2.0 204 No Content\r\n", nil, true},
		{"timeout", "HTTP/2 404", context.DeadlineExceeded, false},
		{"missing", "", os.ErrNotExist, false},
		{"unauthorized", "HTTP/2 401\nHTTP/2 404", errors.New("exit status 1"), false},
		{"malformed", "error 404", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStarFixture(t, 3)
			calls := 0
			f.s.starPrompt.runGH = func(ctx context.Context, args ...string) (string, error) {
				calls++
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 5*time.Second ||
					strings.Join(args, " ") != "api --include "+starEndpoint {
					t.Errorf("unexpected probe: %v deadline=%v", args, deadline)
				}
				return tc.out, tc.err
			}
			got := f.get(t)
			if got.Eligible == tc.completed || got.Completed != tc.completed || got.Mode != "web" {
				t.Fatalf("probe: %+v", got)
			}
			state := newStarPromptManager(f.store.dataDir).state
			if !state.FirstSeenAt.Equal(f.now) || state.Completed != tc.completed || (state.CompletedReason == "already_starred") != tc.completed {
				t.Fatalf("persisted: %+v", state)
			}
			f.now = f.now.Add(59 * time.Second)
			f.get(t)
			if calls != 1 {
				t.Fatal("cache missed")
			}
			f.now = f.now.Add(time.Second)
			f.get(t)
			if (calls == 1) != tc.completed {
				t.Fatalf("calls at expiry: %d", calls)
			}
		})
	}
}

func TestStarPromptConcurrentProbe(t *testing.T) {
	f := newStarFixture(t, 3)
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	f.s.starPrompt.runGH = func(context.Context, ...string) (string, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return "HTTP/2.0 404 Not Found", errors.New("exit status 1")
	}
	results := make(chan *httptest.ResponseRecorder, 12)
	for range cap(results) {
		go func() { results <- standAPIRequest(f.handler, "GET", "/api/star-prompt", "", nil) }()
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("probe never started")
	}
	close(release)
	for range cap(results) {
		rec := <-results
		requireStandAPIStatus(t, rec, 200)
		if got := decodeStandAPIResponse[starPromptStatus](t, rec); !got.Eligible || got.Mode != "gh" {
			t.Errorf("unexpected status %+v", got)
		}
	}
	f.now = f.now.Add(10*time.Minute - time.Second)
	f.get(t)
	if calls.Load() != 1 {
		t.Fatalf("duplicate probes: %d", calls.Load())
	}
	f.now = f.now.Add(time.Second)
	f.get(t)
	if calls.Load() != 2 {
		t.Fatal("confirmed result not refreshed at 10m")
	}
}

func TestStarPromptStar(t *testing.T) {
	f := newStarFixture(t, 3)
	m := f.s.starPrompt
	calls := 0
	m.runGH = func(ctx context.Context, args ...string) (string, error) {
		calls++
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 10*time.Second ||
			strings.Join(args, " ") != "api -X PUT "+starEndpoint {
			t.Fatalf("unexpected star: %v deadline=%v", args, deadline)
		}
		if calls == 1 {
			return "private-output", errors.New("private-error")
		}
		return "", nil
	}
	rec := f.post(t, "star", "", 200)
	fail := decodeStandAPIResponse[map[string]any](t, rec)
	if fail["ok"] != false || fail["starred"] != false || fail["fallback_to_web"] != true ||
		fail["repo_url"] != distribution.DefaultPublicSite || strings.Contains(rec.Body.String(), "private-") {
		t.Fatalf("unsafe error response: %s", rec.Body.String())
	}
	if got := f.get(t); got.Completed || !got.Eligible || got.Mode != "web" || calls != 1 {
		t.Fatalf("failed PUT must cache unavailable: %+v", got)
	}
	data, err := os.ReadFile(m.path)
	if err != nil || strings.Contains(string(data), "private-") {
		t.Fatalf("unexpected persisted data: %v", err)
	}
	ok := decodeStandAPIResponse[map[string]any](t, f.post(t, "star", "", 200))
	state := newStarPromptManager(f.store.dataDir).state
	if ok["ok"] != true || ok["starred"] != true || ok["mode"] != "gh" || ok["repo_url"] != distribution.DefaultPublicSite ||
		!state.Completed || state.CompletedReason != "starred" || !state.StarredAt.Equal(f.now) || m.probeCode != 204 {
		t.Fatalf("star: %v state=%+v", ok, state)
	}
	f.post(t, "star", "", 409)
	if f.get(t).Eligible || calls != 2 {
		t.Fatal("repeated successful PUT")
	}
}

func TestStarPromptLater(t *testing.T) {
	f := newStarFixture(t, 3)
	f.s.starPrompt.runGH = func(context.Context, ...string) (string, error) { return "", os.ErrNotExist }
	for i, threshold := range []int{6, 12, 24, 48, 48} {
		if !f.get(t).Eligible {
			t.Fatalf("not eligible at step %d", i)
		}
		f.post(t, "dismiss", `{"action":"later"}`, 200)
		f.post(t, "dismiss", `{"action":"later"}`, 200)
		state := newStarPromptManager(f.store.dataDir).state
		if !state.DeferredUntil.Equal(f.now.Add(72*time.Hour)) || state.BaselineCount != f.seq ||
			state.NextThreshold != threshold || state.DismissCount != i+1 {
			t.Fatalf("wrong backoff: %+v", state)
		}
		f.add(t, threshold-1, StatusSent, false)
		f.now = state.DeferredUntil
		if f.get(t).Eligible {
			t.Fatal("cooldown alone must not qualify")
		}
		f.now = state.DeferredUntil.Add(-time.Second)
		f.add(t, 1, StatusSent, false)
		if f.get(t).Eligible {
			t.Fatal("threshold alone must not qualify")
		}
		f.now = state.DeferredUntil
	}
}

func TestStarPromptPersistence(t *testing.T) {
	for _, action := range []string{"never", "opened_web"} {
		t.Run(action, func(t *testing.T) {
			f := newStarFixture(t, 3)
			path := f.s.starPrompt.path
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("unexpected startup file: %v", err)
			}
			if err := os.WriteFile(path, []byte(`{"never_ask":true,"next_threshold":"bad"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			f.s.starPrompt = newStarPromptManager(f.store.dataDir)
			f.s.starPrompt.runGH = func(context.Context, ...string) (string, error) { return "", os.ErrNotExist }
			if !f.get(t).Eligible {
				t.Fatal("corrupt state not reset")
			}
			f.post(t, "dismiss", `{"action":"bad"}`, 400)
			f.post(t, "dismiss", `{"action":"never"}{}`, 400)
			f.post(t, "dismiss", `{"action":"`+action+`"}`, 200)
			f.s.starPrompt = newStarPromptManager(f.store.dataDir)
			f.s.starPrompt.runGH = func(context.Context, ...string) (string, error) {
				t.Fatal("probed after permanent dismissal")
				return "", nil
			}
			got := f.get(t)
			state := f.s.starPrompt.state
			if got.Eligible || got.NeverAsk != (action == "never") || got.Completed != (action == "opened_web") ||
				(got.Completed && state.CompletedReason != action) || !state.StarredAt.IsZero() {
				t.Fatalf("reload: %+v", state)
			}
			if info, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
				t.Fatalf("state permissions: %v %v", info, err)
			}
		})
	}
}

func TestStarPromptOwnerOnly(t *testing.T) {
	f := newStarFixture(t, 3)
	f.s.starPrompt.runGH = func(context.Context, ...string) (string, error) {
		t.Fatal("unauthorized gh")
		return "", nil
	}
	requireStandAPIStatus(t, standAPIRequest(f.handler, "GET", "/api/star-prompt", "", map[string]string{"Origin": "https://other.invalid"}), 403)
	f.post(t, "dismiss", `{"action":"invalid"}`, 400)
	worker := f.s.engine.workerFor(f.s.configSnapshot().Subscriptions[0])
	worker.mu.Lock()
	worker.activeProxy = "active"
	worker.mu.Unlock()
	for path, op := range map[string]checkpoint.Operation{"star": checkpoint.OpStarPromptStar, "dismiss": checkpoint.OpStarPromptDismiss} {
		if policy, ok := checkpoint.PolicyOf(op); !ok || policy != checkpoint.OwnerOnly {
			t.Fatalf("wrong policy for %s", op)
		}
		url := "/api/star-prompt/" + path
		requireStandAPIStatus(t, standAPIRequest(f.handler, "GET", url, "", nil), 405)
		for _, headers := range []map[string]string{
			nil, {"Origin": "https://other.invalid"},
			{"Origin": "http://example.com", ProxyTurnCapabilityHeader: "synthetic"},
			{"Origin": "http://example.com", ProxySubscriptionHeader: "sub-1"},
			{"Origin": "http://example.com", HistoryExecIDHeader: "synthetic"},
		} {
			requireStandAPIStatus(t, standAPIRequest(f.handler, "POST", url, `{"action":"never"}`, headers), 403)
		}
	}
	if f.s.starPrompt.state.NeverAsk {
		t.Fatal("unauthorized dismissal")
	}
}

func TestStarPromptGHCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake gh")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("GH_HOST", "other.invalid")
	script := `#!/bin/sh
test "$GH_HOST" = "` + hostOf(distribution.DefaultPublicSite) + `" || exit 2
test "$GH_PROMPT_DISABLED:$NO_COLOR:$GIT_TERMINAL_PROMPT" = "1:1:0" || exit 2
if read -r input; then exit 2; fi
echo "private error" >&2
echo "HTTP/2.0 404 Not Found"
exit 1
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	m := &starPromptManager{runGH: runStarPromptGH}
	if got := m.probeLocked(t.Context()); got != http.StatusNotFound {
		t.Fatalf("fake gh failed to confirm 404: %d", got)
	}
}
