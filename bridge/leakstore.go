package bridge

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/alibaba/cc-stand/agent/runtime"
)

// leakedProcessesFile persists abandoned-teardown records under the data dir
// so doctor and /api/status keep showing them across daemon restarts.
const leakedProcessesFile = "leaked-processes.json"

// LoadLeakedProcesses restores persisted leak entries into the registry.
// Missing or corrupt files are treated as an empty history: diagnostics must
// never fail startup.
func LoadLeakedProcesses(dataDir string) []agentruntime.ProcessLeak {
	data, err := os.ReadFile(filepath.Join(dataDir, leakedProcessesFile))
	if err != nil {
		return nil
	}
	var entries []agentruntime.ProcessLeak
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil
	}
	return entries
}

// PersistLeakedProcesses atomically writes the current registry snapshot.
func PersistLeakedProcesses(dataDir string) error {
	entries := agentruntime.DefaultLeakRegistry().Snapshot()
	if entries == nil {
		entries = []agentruntime.ProcessLeak{}
	}
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	return agentruntime.AtomicWriteFile(filepath.Join(dataDir, leakedProcessesFile), data, 0o644)
}
