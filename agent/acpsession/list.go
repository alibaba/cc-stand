package acpsession

import (
	"context"
	"fmt"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/alibaba/cc-stand/agent/runtime"
)

const maxSessionPages = 100

func ListSessions(ctx context.Context, cfg Config) ([]agentruntime.AgentSessionInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	workDir, err := CanonicalWorkDir(cfg.WorkDir)
	if err != nil {
		return nil, fmt.Errorf("acp list: resolve cwd: %w", err)
	}
	cfg.WorkDir = workDir
	cfg.neutralLaunch = true
	client := newClient(ctx, cfg.WorkDir, "default", cfg.Env, nil)
	proc, err := startProcess(ctx, cfg, client)
	if err != nil {
		return nil, err
	}
	defer proc.Close()
	if proc.init.AgentCapabilities.SessionCapabilities.List == nil {
		return nil, fmt.Errorf("acp: agent does not advertise session/list")
	}
	resumable := proc.init.AgentCapabilities.SessionCapabilities.Resume != nil || proc.init.AgentCapabilities.LoadSession
	var (
		cursor *string
		out    []agentruntime.AgentSessionInfo
		seen   = map[string]bool{}
	)
	for page := 0; page < maxSessionPages; page++ {
		response, err := acp.SendRequest[acp.ListSessionsResponse](proc.conn, ctx, "session/list", acp.ListSessionsRequest{Cwd: &cfg.WorkDir, Cursor: cursor})
		if err != nil {
			return nil, fmt.Errorf("acp: session/list: %w", publicError(err))
		}
		for _, session := range response.Sessions {
			id := strings.TrimSpace(string(session.SessionId))
			cwd := strings.TrimSpace(session.Cwd)
			// Keep an adapter-side exact-cwd guard even though the provider receives
			// the same filter. Provider session data is not trusted as bridge scope.
			canonicalCWD, canonicalErr := CanonicalWorkDir(cwd)
			if id == "" || cwd == "" || canonicalErr != nil || canonicalCWD != cfg.WorkDir || seen[id+"\x00"+canonicalCWD] {
				continue
			}
			seen[id+"\x00"+canonicalCWD] = true
			title := ""
			if session.Title != nil {
				title = strings.TrimSpace(*session.Title)
			}
			modified := time.Time{}
			if session.UpdatedAt != nil {
				modified, _ = time.Parse(time.RFC3339Nano, strings.TrimSpace(*session.UpdatedAt))
			}
			info := agentruntime.AgentSessionInfo{
				ID: id, Title: title, Summary: title, ModifiedAt: modified, CWD: canonicalCWD,
				Status: agentruntime.AgentSessionStatusUnknown, Resumable: resumable, Source: "acp",
			}
			out = append(out, info)
		}
		if response.NextCursor == nil || strings.TrimSpace(*response.NextCursor) == "" {
			return out, nil
		}
		next := strings.TrimSpace(*response.NextCursor)
		if cursor != nil && next == *cursor {
			return nil, fmt.Errorf("acp: session/list repeated cursor")
		}
		cursor = &next
	}
	return nil, fmt.Errorf("acp: session/list exceeded %d pages", maxSessionPages)
}
