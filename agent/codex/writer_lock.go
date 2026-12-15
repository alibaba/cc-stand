package codex

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/alibaba/cc-stand/agent/runtime"
)

// codexThreadWriterLockHeld inspects Codex's actual advisory lock instead of
// treating the presence of a persistent .lock file as ownership. A successful
// probe is released immediately and does not mutate or remove the lock file.
func codexThreadWriterLockHeld(codexHome, threadID string) (bool, error) {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" || filepath.Base(threadID) != threadID || strings.ContainsAny(threadID, `/\\`) {
		return false, fmt.Errorf("invalid Codex thread id %q", threadID)
	}
	path := filepath.Join(resolveCodexHomeDir(codexHome), "thread-writer-locks", threadID+".lock")
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open Codex thread writer lock: %w", err)
	}
	defer file.Close()
	held, err := tryCodexThreadWriterLock(file)
	if err != nil {
		return false, fmt.Errorf("inspect Codex thread writer lock: %w", err)
	}
	return held, nil
}

// guardCodexSessionWriterOwnership preserves read-only catalog metadata while
// preventing fallback discovery from advertising a session whose writer is
// still owned (or whose ownership cannot be inspected) as resumable.
func guardCodexSessionWriterOwnership(sessions []agentruntime.AgentSessionInfo, codexHome string) {
	for index := range sessions {
		held, err := codexThreadWriterLockHeld(codexHome, sessions[index].ID)
		if held || err != nil {
			sessions[index].Status = agentruntime.AgentSessionStatusUnknown
			sessions[index].Resumable = false
		}
	}
}
