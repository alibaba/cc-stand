package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

const (
	appServerThreadListPageSize = 100
	appServerThreadListMaxPages = 100
)

type appServerThreadListResponse struct {
	Data       []appServerListedThread `json:"data"`
	NextCursor *string                 `json:"nextCursor"`
}

type appServerListedThread struct {
	ID        string          `json:"id"`
	SessionID string          `json:"sessionId"`
	Name      *string         `json:"name"`
	Preview   string          `json:"preview"`
	CWD       string          `json:"cwd"`
	UpdatedAt int64           `json:"updatedAt"`
	Source    json.RawMessage `json:"source"`
	Status    struct {
		Type string `json:"type"`
	} `json:"status"`
}

func listCodexAppServerSessions(ctx context.Context, cfg sessionStartConfig) ([]agentruntime.AgentSessionInfo, error) {
	absWorkDir := canonicalCodexCWD(cfg.workDir)
	if absWorkDir == "" {
		return nil, fmt.Errorf("codex app-server list: work dir is required")
	}
	s, err := newAppServerListConnection(ctx, cfg, absWorkDir)
	if err != nil {
		return nil, err
	}
	defer s.Close()

	var (
		cursor   *string
		result   []agentruntime.AgentSessionInfo
		seen     = map[string]bool{}
		lastPage string
	)
	for page := 0; page < appServerThreadListMaxPages; page++ {
		params := map[string]any{
			"cwd":   absWorkDir,
			"limit": appServerThreadListPageSize,
			// Keep every top-level, resumable Codex surface. "exec" covers
			// `codex exec --json` sessions and "unknown" covers older/custom
			// app-server clients. Sub-agent source kinds are intentionally
			// excluded: they are children of an Execution, not user-owned
			// Execution sessions themselves.
			"sourceKinds": []string{"cli", "vscode", "exec", "appServer", "unknown"},
			"archived":    false,
		}
		if cursor != nil && strings.TrimSpace(*cursor) != "" {
			params["cursor"] = *cursor
		}
		var response appServerThreadListResponse
		if err := s.request("thread/list", params, &response); err != nil {
			return nil, fmt.Errorf("codex app-server thread/list: %w", err)
		}
		for _, thread := range response.Data {
			if info, ok := mapAppServerListedThread(thread, absWorkDir); ok && !seen[info.ID] {
				// A standalone app-server reports threads owned by another Codex
				// process as notLoaded. That does not mean they are idle: Desktop,
				// VS Code, or a TUI may still hold Codex's per-thread OS writer lock.
				// Fail closed until an owner transport (for example Desktop IPC)
				// overlays an authoritative runtime status.
				if strings.TrimSpace(thread.Status.Type) == "notLoaded" {
					held, inspectErr := codexThreadWriterLockHeld(cfg.codexHome, info.ID)
					if held || inspectErr != nil {
						info.Status = agentruntime.AgentSessionStatusUnknown
						info.Resumable = false
					}
				}
				seen[info.ID] = true
				result = append(result, info)
			}
		}
		if response.NextCursor == nil || strings.TrimSpace(*response.NextCursor) == "" {
			return result, nil
		}
		next := strings.TrimSpace(*response.NextCursor)
		if next == lastPage {
			return nil, fmt.Errorf("codex app-server thread/list returned a repeated cursor")
		}
		lastPage = next
		cursor = &next
	}
	return nil, fmt.Errorf("codex app-server thread/list exceeded %d pages", appServerThreadListMaxPages)
}

func newAppServerListConnection(ctx context.Context, cfg sessionStartConfig, workDir string) (*appServerSession, error) {
	sessionCtx, cancel := context.WithCancel(ctx)
	s := &appServerSession{
		url:              "stdio://",
		cliBin:           cfg.cliBin,
		cliExtraArgs:     append([]string(nil), cfg.cliExtraArgs...),
		workDir:          workDir,
		extraEnv:         append([]string(nil), cfg.extraEnv...),
		codexHome:        strings.TrimSpace(cfg.codexHome),
		events:           make(chan agentruntime.Event, 8),
		ctx:              sessionCtx,
		cancel:           cancel,
		pending:          make(map[int64]chan rpcResponseEnvelope),
		pendingApprovals: make(map[string]chan agentruntime.PermissionResult),
	}
	s.alive.Store(true)
	if err := s.connect(); err != nil {
		cancel()
		return nil, err
	}
	if err := s.initialize(); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

func mapAppServerListedThread(thread appServerListedThread, filterCWD string) (agentruntime.AgentSessionInfo, bool) {
	id := strings.TrimSpace(thread.ID)
	if id == "" {
		id = strings.TrimSpace(thread.SessionID)
	}
	cwd := canonicalCodexCWD(thread.CWD)
	if id == "" || cwd == "" || cwd != canonicalCodexCWD(filterCWD) {
		return agentruntime.AgentSessionInfo{}, false
	}
	title := ""
	if thread.Name != nil {
		title = strings.TrimSpace(*thread.Name)
	}
	preview := strings.TrimSpace(thread.Preview)
	if title == "" {
		title = preview
	}
	status := agentruntime.AgentSessionStatusUnknown
	switch strings.TrimSpace(thread.Status.Type) {
	case "active":
		status = agentruntime.AgentSessionStatusRunning
	case "idle", "notLoaded":
		status = agentruntime.AgentSessionStatusIdle
	case "systemError":
		status = agentruntime.AgentSessionStatusFailed
	}
	modified := time.Time{}
	if thread.UpdatedAt > 0 {
		modified = time.Unix(thread.UpdatedAt, 0)
	}
	return agentruntime.AgentSessionInfo{
		ID:         id,
		Title:      title,
		Summary:    preview,
		ModifiedAt: modified,
		CWD:        cwd,
		Status:     status,
		Resumable:  status != agentruntime.AgentSessionStatusRunning,
		Source:     appServerThreadSource(thread.Source),
	}, true
}

func appServerThreadSource(raw json.RawMessage) string {
	var source string
	if json.Unmarshal(raw, &source) == nil {
		return strings.TrimSpace(source)
	}
	var object map[string]any
	if json.Unmarshal(raw, &object) == nil {
		if custom, ok := object["custom"].(string); ok {
			return strings.TrimSpace(custom)
		}
		if _, ok := object["subAgent"]; ok {
			return "subAgent"
		}
	}
	return "unknown"
}
