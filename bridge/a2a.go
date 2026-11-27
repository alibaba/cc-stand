package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"cc-stand/a2a"
	"cc-stand/agent/runtime"
	"cc-stand/dingconfig"
)

// a2aTurnTimeout bounds a single A2A→loopat delegation.
const a2aTurnTimeout = 15 * time.Minute

// agentExecutor bridges an A2A `message/send` to a backend agent session
// (default loopat). It reuses the same session across calls so the backend
// loop keeps its context; a new session is created only on the first call or
// after the previous one dies. It satisfies a2a.Executor.
type agentExecutor struct {
	registry    *agentruntime.Registry
	agentType   string
	opts        map[string]any
	usageEngine *Engine
	agentName   string

	mu          sync.Mutex
	agent       agentruntime.Agent
	sess        agentruntime.AgentSession
	sessCancel  context.CancelFunc
	teardownErr error
}

// resolveA2ABackend picks the backend agent for the A2A server: an explicit
// a2a.backend_agent, else the first configured loopat agent. Returns the
// agent type + options, or ("", nil, false) when none is resolvable.
func resolveA2ABackend(cfg *dingconfig.Config) (string, map[string]any, bool) {
	if cfg == nil {
		return "", nil, false
	}
	if name := cfg.A2A.BackendAgent; name != "" {
		if ac, ok := cfg.Agents[name]; ok {
			if ac.Type == "qwenwork" {
				// Use the same shared identity as Proxy/Execution and the login
				// command, including when this server uses a custom data directory.
				return ac.Type, ac.ToOptions(cfg.Runtime.DataDir), true
			}
			return ac.Type, ac.ToOptions(""), true
		}
		return "", nil, false
	}
	for _, ac := range cfg.Agents {
		if strings.EqualFold(ac.Type, "loopat") {
			return ac.Type, ac.ToOptions(""), true
		}
	}
	return "", nil, false
}

// newA2AExecutor builds an executor from config, or nil if no backend agent is
// resolvable (or A2A is disabled).
func newA2AExecutor(cfg *dingconfig.Config, registries ...*agentruntime.Registry) *agentExecutor {
	if cfg == nil || !cfg.A2A.A2AServerEnabled() {
		return nil
	}
	agentType, opts, ok := resolveA2ABackend(cfg)
	if !ok {
		return nil
	}
	if _, has := opts["title"]; !has {
		opts["title"] = "a2a"
	}
	return &agentExecutor{agentName: cfg.A2A.BackendAgent, agentType: agentType, opts: opts, registry: selectAgentRegistry(registries)}
}

// Execute delegates userText to the backend agent and returns its reply text.
// Concurrent calls are serialized: a loopat loop handles one turn at a time.
func (e *agentExecutor) Execute(ctx context.Context, userText string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if err := e.ensureSessionLocked(); err != nil {
		return "", err
	}

	var lastUsage, beforeUsage *agentruntime.TokenUsageSnapshot
	turnSession := e.sess
	if source, ok := turnSession.(agentruntime.TokenUsageSnapshotter); ok {
		beforeUsage = source.LastTokenUsage()
	}
	defer func() {
		if e.usageEngine != nil {
			if u := agentruntime.FinalTokenUsage(turnSession, lastUsage, beforeUsage); u != nil {
				e.usageEngine.captureTokenUsage("a2a:"+u.SessionID+":"+u.TurnID, "", "A2A 委派", "a2a", e.agentName, u)
			}
		}
	}()
	if err := e.sess.Send(userText, nil, nil); err != nil {
		slog.Warn("a2a session send failed, resetting", "agent", e.agentType, "error", err)
		e.resetSessionLocked()
		return "", fmt.Errorf("a2a %s: send: %w", e.agentType, err)
	}

	turnCtx, cancel := context.WithTimeout(ctx, a2aTurnTimeout)
	defer cancel()

	var sb strings.Builder
	for {
		select {
		case <-turnCtx.Done():
			slog.Warn("a2a turn timed out, resetting session", "agent", e.agentType)
			e.resetSessionLocked()
			return "", turnCtx.Err()
		case evt, ok := <-e.sess.Events():
			if !ok {
				e.resetSessionLocked()
				return strings.TrimSpace(sb.String()), nil
			}
			if e.usageEngine != nil && evt.Usage != nil {
				lastUsage = evt.Usage
				e.usageEngine.captureTokenUsage("a2a:"+evt.Usage.SessionID+":"+evt.Usage.TurnID, "", "A2A 委派", "a2a", e.agentName, evt.Usage)
			}
			switch evt.Type {
			case agentruntime.EventText:
				sb.WriteString(evt.Content)
			case agentruntime.EventPermissionRequest:
				_ = e.sess.RespondPermission(evt.RequestID, agentruntime.PermissionResult{Behavior: "allow"})
			case agentruntime.EventResult:
				if strings.TrimSpace(evt.Content) != "" {
					return strings.TrimSpace(evt.Content), nil
				}
				return strings.TrimSpace(sb.String()), nil
			case agentruntime.EventError:
				e.resetSessionLocked()
				if evt.Error != nil {
					return "", evt.Error
				}
				return "", errors.New(evt.Content)
			}
		}
	}
}

// ensureSessionLocked creates the agent and session if they don't exist or the
// session is no longer alive. Must be called with e.mu held.
func (e *agentExecutor) ensureSessionLocked() error {
	if e.sess != nil && e.sess.Alive() {
		return nil
	}
	e.resetSessionLocked()

	agent, err := selectAgentRegistry([]*agentruntime.Registry{e.registry}).Create(e.agentType, e.opts)
	if err != nil {
		return fmt.Errorf("a2a %s: create agent: %w", e.agentType, err)
	}
	e.agent = agent

	ctx, cancel := context.WithCancel(context.Background())
	sess, err := agent.StartSession(ctx, "")
	if err != nil {
		cancel()
		return fmt.Errorf("a2a %s: start session: %w", e.agentType, err)
	}
	e.sess = sess
	e.sessCancel = cancel
	slog.Info("a2a session created", "agent", e.agentType, "session", sess.CurrentSessionID())
	return nil
}

// resetSessionLocked tears down the cached session so the next ensureSessionLocked
// creates a fresh one. Must be called with e.mu held.
func (e *agentExecutor) resetSessionLocked() error {
	if e.sess != nil {
		if err := e.sess.Close(); err != nil {
			e.teardownErr = errors.Join(e.teardownErr, fmt.Errorf("a2a %s: close session: %w", e.agentType, err))
		}
		e.sess = nil
	}
	if e.sessCancel != nil {
		e.sessCancel()
		e.sessCancel = nil
	}
	if e.agent != nil {
		if err := e.agent.Stop(); err != nil {
			e.teardownErr = errors.Join(e.teardownErr, fmt.Errorf("a2a %s: stop agent: %w", e.agentType, err))
		}
		e.agent = nil
	}
	return e.teardownErr
}

// Close releases the cached session and agent. Safe to call multiple times.
func (e *agentExecutor) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.resetSessionLocked()
}

// a2aAgentCard builds the A2A agent card describing the bridge. endpoint is the
// absolute JSON-RPC URL where the bridge is mounted; name/description override
// the defaults when non-empty (from a2a config).
func a2aAgentCard(endpoint, name, description string) a2a.AgentCard {
	if name == "" {
		name = "loopat"
	}
	if description == "" {
		description = "Delegate a coding/automation task to loopat via the A2A protocol."
	}
	return a2a.AgentCard{
		Name:        name,
		Description: description,
		URL:         endpoint,
		Version:     "1.0.0",
		Capabilities: a2a.Capabilities{
			Streaming:         false,
			PushNotifications: false,
		},
		DefaultInputModes:  []string{"text/plain"},
		DefaultOutputModes: []string{"text/plain"},
		Skills: []a2a.Skill{{
			ID:          "delegate-task",
			Name:        "Delegate task",
			Description: "Send a natural-language task to the backend agent and return its result.",
			Tags:        []string{"loopat", "delegation", "automation"},
			Examples: []string{
				"帮我查一下最近的流水线测试结果",
				"Summarize the latest CI failures",
			},
		}},
	}
}

// a2aBearerGuard wraps an http.HandlerFunc to require a Bearer token when token
// is non-empty. Empty token = no auth.
// a2aMountDecision decides whether the A2A endpoints may be mounted, and why.
//
// AGENTS.md documents `auth_token` as optional and local delegation
// (`cc-stand a2a --target …`) is a legitimate token-less use, so an empty token
// is not refused outright — that would break a documented workflow. What IS
// refused is the combination that yields an unauthenticated control surface: no
// token AND a bind address that is not loopback. `a2aBearerGuard` returns the
// handler untouched when the token is empty, so without this check `a2a: {}` on a
// server bound to 0.0.0.0 exposes JSON-RPC that can drive an agent turn — and a
// turn on a `send_policy: auto` subscription sends real messages.
func a2aMountDecision(serverAddr, token string) (mount bool, reason string) {
	if strings.TrimSpace(token) != "" {
		return true, "bearer token enforced"
	}
	if isLoopbackBindAddr(serverAddr) {
		return true, "no auth token; reachable by any local process"
	}
	return false, "auth_token is required when the server does not bind loopback"
}

// isLoopbackBindAddr reports whether addr binds only the loopback interface. An
// empty host (":8420") binds every interface, so it is NOT loopback — that is the
// default shape in configs and the one most likely to be mistaken for local-only.
func isLoopbackBindAddr(addr string) bool {
	host := strings.TrimSpace(addr)
	if host == "" {
		return false
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func a2aBearerGuard(token string, next http.HandlerFunc) http.HandlerFunc {
	if token == "" {
		return next
	}
	want := "Bearer " + token
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != want {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

// a2aEndpointURL derives the local JSON-RPC endpoint URL from the server addr.
func a2aEndpointURL(serverAddr string) string {
	host := serverAddr
	if host == "" {
		host = ":8420"
	}
	if strings.HasPrefix(host, ":") {
		host = "localhost" + host
	}
	return fmt.Sprintf("http://%s/a2a", host)
}
