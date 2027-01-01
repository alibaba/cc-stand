package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/internal/cliresolve"
	"github.com/alibaba/cc-stand/internal/distribution"
	"github.com/alibaba/cc-stand/internal/procgroup"
)

const starEndpoint = "user/starred/" + distribution.DefaultRepoSlug

type starPromptState struct {
	FirstSeenAt     time.Time `json:"first_seen_at,omitzero"`
	Completed       bool      `json:"completed"`
	CompletedReason string    `json:"completed_reason,omitempty"`
	StarredAt       time.Time `json:"starred_at,omitzero"`
	NeverAsk        bool      `json:"never_ask"`
	DeferredUntil   time.Time `json:"deferred_until,omitzero"`
	DismissCount    int       `json:"dismiss_count"`
	BaselineCount   int       `json:"baseline_count"`
	NextThreshold   int       `json:"next_threshold"`
}

type starPromptStatus struct {
	Eligible  bool   `json:"eligible"`
	Mode      string `json:"mode"`
	RepoSlug  string `json:"repo_slug"`
	RepoURL   string `json:"repo_url"`
	Completed bool   `json:"completed"`
	NeverAsk  bool   `json:"never_ask"`
}

// Only prompt requests share this lock. Serialize the bounded gh calls with
// dismissals so a late probe can neither duplicate a PUT nor undo a choice.
type starPromptManager struct {
	mu         sync.Mutex
	path       string
	state      starPromptState
	probeCode  int // 204 = starred, 404 = not starred, 0 = unavailable
	probeUntil time.Time
	now        func() time.Time
	runGH      func(context.Context, ...string) (string, error)
}

func newStarPromptManager(dataDir string) *starPromptManager {
	m := &starPromptManager{path: filepath.Join(dataDir, "star-prompt.json"), now: time.Now}
	if !testing.Testing() {
		m.runGH = runStarPromptGH
	}
	var state starPromptState
	if data, err := os.ReadFile(m.path); err == nil && json.Unmarshal(data, &state) == nil {
		m.state = state
	}
	if m.state.NextThreshold < 3 || m.state.NextThreshold > 48 {
		m.state.NextThreshold = 3
	}
	return m
}

func (m *starPromptManager) saveLocked() {
	data, err := json.Marshal(m.state)
	if err != nil || dingconfig.WriteFileAtomic(m.path, data, 0o600) != nil {
		// Never retry a successful remote action because local persistence failed.
		slog.Warn("GitHub Star 提示状态未保存，本次运行仍保留选择")
	}
}

// Residents and summaries are disjoint under Store.mu, including during eviction.
func (s *Store) starPromptCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.countPurposeReadLocked(InboxReadPurposeAggregate)
	count := 0
	for _, item := range s.state.Inbox {
		if item != nil && item.Status == StatusSent && !item.Direct {
			count++
		}
	}
	for _, summary := range s.inboxSummaries {
		if summary.Status == StatusSent && !summary.Direct {
			count++
		}
	}
	return count
}

func (m *starPromptManager) eligibleLocked(s *Server) bool {
	return m.runGH != nil && os.Getenv("CC_STAND_DISABLE_STAR_PROMPT") != "1" &&
		!m.state.Completed && !m.state.NeverAsk && !m.now().Before(m.state.DeferredUntil) &&
		len(s.configSnapshot().Subscriptions) > 0 &&
		s.engine.store.starPromptCount()-m.state.BaselineCount >= m.state.NextThreshold
}

func runStarPromptGH(ctx context.Context, args ...string) (string, error) {
	bin, err := cliresolve.Resolve("", "gh")
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	procgroup.Prepare(cmd)
	cmd.Cancel = func() error { return procgroup.ForceKill(cmd) }
	cmd.WaitDelay = time.Second
	cmd.Env = append(os.Environ(), "GH_HOST="+hostOf(distribution.DefaultPublicSite),
		"GH_PROMPT_DISABLED=1", "NO_COLOR=1", "GIT_TERMINAL_PROMPT=0")
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		return "", err
	}
	defer func() { _ = devNull.Close() }()
	cmd.Stdin = devNull
	// Discard stderr and retain only the beginning of stdout: gh may exit
	// nonzero even for a definitive 404.
	out := &cappedBuffer{limit: 128}
	cmd.Stdout = out
	err = cmd.Run()
	return out.buf.String(), err
}

func (m *starPromptManager) cacheLocked(code int) {
	ttl := 10 * time.Minute
	if code == 0 {
		ttl = time.Minute
	}
	m.probeCode, m.probeUntil = code, m.now().Add(ttl)
}

func (m *starPromptManager) probeLocked(parent context.Context) int {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	out, err := m.runGH(ctx, "api", "--include", starEndpoint)
	if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return 0
	}
	line, _, _ := strings.Cut(out, "\n")
	fields := strings.Fields(line)
	if len(fields) < 2 || !strings.HasPrefix(fields[0], "HTTP/") {
		return 0
	}
	switch fields[1] {
	case "200", "204":
		if err == nil {
			return http.StatusNoContent
		}
	case "404":
		return http.StatusNotFound
	}
	return 0
}

// OwnerOnly alone admits anonymous requests when idle. In particular, a
// cross-origin POST must never cause gh to act on the user's behalf.
func (s *Server) authorizeStarPrompt(r *http.Request, method string, op checkpoint.Operation) error {
	if r.Method != method {
		return methodNotAllowed()
	}
	if err := s.checkManagement(r, op); err != nil {
		return err
	}
	f := requestFacts{server: s, request: r}
	execution := r.Header.Get(HistoryExecItemHeader) != "" || r.Header.Get(HistoryExecIDHeader) != "" || r.Header.Get(HistoryExecCapabilityHeader) != ""
	// Older WebViews may omit both headers on same-origin GETs.
	headerlessRead := method == http.MethodGet && r.Header.Get("Origin") == "" && r.Header.Get("Sec-Fetch-Site") == ""
	if execution || (!headerlessRead && !f.OwnerCredential() && !f.SameOriginConsole()) {
		return httpError{status: http.StatusForbidden, msg: "请在本人控制台操作 GitHub Star 提示"}
	}
	return nil
}

func (s *Server) handleStarPrompt(w http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.authorizeStarPrompt(r, http.MethodGet, checkpoint.OpStarPromptRead); err != nil {
		return nil, err
	}
	w.Header().Set("Cache-Control", "no-store")
	m := s.starPrompt
	m.mu.Lock()
	defer m.mu.Unlock()
	status := starPromptStatus{
		Mode: "web", RepoSlug: distribution.DefaultRepoSlug, RepoURL: distribution.DefaultPublicSite,
		Completed: m.state.Completed, NeverAsk: m.state.NeverAsk,
	}
	if !m.eligibleLocked(s) {
		return status, nil
	}
	if !m.now().Before(m.probeUntil) {
		m.cacheLocked(m.probeLocked(r.Context()))
	}
	first := m.state.FirstSeenAt.IsZero()
	if first {
		m.state.FirstSeenAt = m.now()
	}
	switch m.probeCode {
	case http.StatusNoContent:
		m.state.Completed, m.state.CompletedReason = true, "already_starred"
		status.Completed = true
	case http.StatusNotFound:
		status.Mode = "gh"
	}
	status.Eligible = !status.Completed
	if first || status.Completed {
		m.saveLocked()
	}
	return status, nil
}

func (s *Server) handleStarPromptStar(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.authorizeStarPrompt(r, http.MethodPost, checkpoint.OpStarPromptStar); err != nil {
		return nil, err
	}
	m := s.starPrompt
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.eligibleLocked(s) {
		return nil, httpError{status: http.StatusConflict, msg: "Star 提示已失效"}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if _, err := m.runGH(ctx, "api", "-X", "PUT", starEndpoint); err != nil || ctx.Err() != nil {
		m.cacheLocked(0)
		return map[string]any{"ok": false, "starred": false, "fallback_to_web": true, "repo_url": distribution.DefaultPublicSite}, nil
	}
	m.state.Completed, m.state.CompletedReason, m.state.StarredAt = true, "starred", m.now()
	m.cacheLocked(http.StatusNoContent)
	m.saveLocked()
	return map[string]any{"ok": true, "starred": true, "mode": "gh", "repo_url": distribution.DefaultPublicSite}, nil
}

func (s *Server) handleStarPromptDismiss(w http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.authorizeStarPrompt(r, http.MethodPost, checkpoint.OpStarPromptDismiss); err != nil {
		return nil, err
	}
	var req struct {
		Action string `json:"action"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := decodeStrictInternalJSON(r, &req); err != nil ||
		(req.Action != "later" && req.Action != "never" && req.Action != "opened_web") {
		return nil, httpError{status: http.StatusBadRequest, msg: "无效的 Star 提示操作"}
	}
	m := s.starPrompt
	m.mu.Lock()
	defer m.mu.Unlock()
	state := &m.state
	if !state.Completed && !state.NeverAsk {
		switch req.Action {
		case "later":
			if !m.now().Before(state.DeferredUntil) {
				state.DismissCount++
				state.DeferredUntil = m.now().Add(72 * time.Hour)
				state.BaselineCount = s.engine.store.starPromptCount()
				state.NextThreshold = min(max(state.NextThreshold*2, 6), 48)
			}
		case "never":
			state.NeverAsk = true
		case "opened_web":
			state.Completed, state.CompletedReason = true, "opened_web"
		}
		m.saveLocked()
	}
	return map[string]bool{"ok": true}, nil
}
