package qoder

import (
	"github.com/alibaba/cc-stand/agent/acpsession"
	"github.com/alibaba/cc-stand/agent/runtime"
	"context"
)

func listQoderACPSessions(ctx context.Context, cfg qoderACPConfig) ([]agentruntime.AgentSessionInfo, error) {
	sessions, err := acpsession.ListSessions(ctx, cfg.shared(true))
	if err != nil {
		return nil, err
	}
	access := &qoderTranscriptAccess{ctx: ctx}
	for i, session := range sessions {
		sessions[i] = enrichQoderSessionInfoWithAccess(session, session.CWD, access)
	}
	return sessions, nil
}
