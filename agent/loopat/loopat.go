package loopat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"cc-stand/agent/runtime"
)

func init() {
	agentruntime.DefaultRegistry.MustRegister(Definition())
}

// Agent drives a loopat server (https://loopat.dev) via its v1 HTTP API.
// Each StartSession creates a new Loop; messages are sent as SSE-streamed turns.
//
// Config options (all optional):
//
//	base_url             – loopat server URL (default: http://localhost:10001)
//	api_key              – Bearer token (la_… prefix)
//	title                – default Loop title (default: "cc-stand-session")
//	mode                 – loopat permission mode (default: "bypassPermissions" = yolo)
//	auto_resolve_choices – auto-answer loopat choices so the loop never asks the
//	                       DingTalk user a question (default: true)
type Agent struct {
	baseURL string
	apiKey  string
	title   string
	// permissionMode is sent with every message; default "bypassPermissions"
	// (yolo) so delegated loops never stop for a tool-permission prompt.
	permissionMode string
	// autoResolve makes the session auto-answer any requires_choice (permission
	// or question) so loopat never blocks waiting on the DingTalk user.
	autoResolve bool
	mu          sync.RWMutex
}

func New(opts map[string]any) (agentruntime.Agent, error) {
	a := &Agent{
		baseURL: "http://localhost:10001",
		title:   "cc-stand-session",
		// Default to yolo + never-ask: cc-stand delegates whole tasks to loopat
		// and must get a result back, not a question or a permission prompt.
		permissionMode: "bypassPermissions",
		autoResolve:    true,
	}
	if v, _ := opts["base_url"].(string); v != "" {
		a.baseURL = strings.TrimRight(v, "/")
	}
	if v, _ := opts["api_key"].(string); v != "" {
		a.apiKey = v
	}
	if v, _ := opts["title"].(string); v != "" {
		a.title = v
	}
	// cc-stand maps the agent's permission_mode onto opts["mode"] (see
	// dingconfig.AgentConfig.ToOptions). Honor it when set to a real mode.
	if v, _ := opts["mode"].(string); v != "" {
		a.permissionMode = v
	}
	if v, ok := opts["auto_resolve_choices"].(bool); ok {
		a.autoResolve = v
	}
	return a, nil
}

func (a *Agent) Name() string { return "loopat" }

func (a *Agent) StartSession(ctx context.Context, sessionID string) (agentruntime.AgentSession, error) {
	loopID := sessionID
	if loopID != "" && !a.loopExists(ctx, loopID) {
		loopID = ""
	}
	if loopID == "" {
		var err error
		loopID, err = a.createLoop(ctx)
		if err != nil {
			return nil, fmt.Errorf("loopat: create loop: %w", err)
		}
	}
	return newLoopSession(ctx, a.baseURL, a.apiKey, loopID, a.permissionMode, a.autoResolve), nil
}

func (a *Agent) loopExists(ctx context.Context, loopID string) bool {
	url := fmt.Sprintf("%s/api/v1/loops/%s", a.baseURL, loopID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	a.setAuth(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode < 300
}

func (a *Agent) ListSessions(ctx context.Context) ([]agentruntime.AgentSessionInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		a.baseURL+"/api/v1/loops?limit=50&archived=false", nil)
	if err != nil {
		return nil, fmt.Errorf("loopat: list loops: %w", err)
	}
	a.setAuth(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("loopat: list loops: %w", err)
	}
	defer resp.Body.Close()

	var result struct {
		Data []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("loopat: list loops decode: %w", err)
	}
	sessions := make([]agentruntime.AgentSessionInfo, 0, len(result.Data))
	for _, l := range result.Data {
		sessions = append(sessions, agentruntime.AgentSessionInfo{ID: l.ID, Summary: l.Title})
	}
	return sessions, nil
}

func (a *Agent) Stop() error { return nil }

func (a *Agent) createLoop(ctx context.Context) (string, error) {
	body, _ := json.Marshal(map[string]any{"title": a.title})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		a.baseURL+"/api/v1/loops", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	a.setAuth(req)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("loopat: create loop: HTTP %d: %s", resp.StatusCode, string(b))
	}
	var loop struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&loop); err != nil {
		return "", fmt.Errorf("loopat: create loop decode: %w", err)
	}
	if loop.ID == "" {
		return "", fmt.Errorf("loopat: create loop: empty id in response")
	}
	return loop.ID, nil
}

func (a *Agent) setAuth(req *http.Request) {
	if a.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+a.apiKey)
	}
}

// Definition describes this compiled adapter without starting a process.
func Definition() agentruntime.Definition {
	return agentruntime.Definition{Type: "loopat", DisplayName: "Loopat", New: New,
		Prompt: agentruntime.PromptDelivery{SystemPrompt: false, Contract: "", ExecutionContract: ""}}
}
