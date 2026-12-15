package bridge

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

func TestLeakPersistenceRoundTrip(t *testing.T) {
	dir := t.TempDir()

	agentruntime.DefaultLeakRegistry().Load(nil)
	t.Cleanup(func() { agentruntime.DefaultLeakRegistry().Load(nil) })

	agentruntime.DefaultLeakRegistry().Record(agentruntime.ProcessLeak{
		Owner:       "opencode",
		PID:         4242,
		Command:     "opencode",
		AbandonedAt: time.Now().Truncate(time.Second),
		Reason:      "test leak",
	})

	if err := PersistLeakedProcesses(dir); err != nil {
		t.Fatalf("PersistLeakedProcesses: %v", err)
	}
	loaded := LoadLeakedProcesses(dir)
	if len(loaded) != 1 {
		t.Fatalf("loaded %d entries, want 1", len(loaded))
	}
	if loaded[0].Owner != "opencode" || loaded[0].PID != 4242 || loaded[0].Reason != "test leak" {
		t.Fatalf("loaded entry = %+v", loaded[0])
	}

	// Missing or corrupt files must degrade to empty history, never an error.
	if got := LoadLeakedProcesses(t.TempDir()); got != nil {
		t.Fatalf("missing file = %+v, want nil", got)
	}
	corrupt := t.TempDir()
	if err := os.WriteFile(filepath.Join(corrupt, leakedProcessesFile), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := LoadLeakedProcesses(corrupt); got != nil {
		t.Fatalf("corrupt file = %+v, want nil", got)
	}
}

func TestStatusExposesLeakedProcesses(t *testing.T) {
	agentruntime.DefaultLeakRegistry().Load(nil)
	t.Cleanup(func() { agentruntime.DefaultLeakRegistry().Load(nil) })
	agentruntime.DefaultLeakRegistry().Record(agentruntime.ProcessLeak{
		Owner:   "synthetic",
		Command: "synthetic-worker",
		Reason:  "visibility test",
	})

	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	server := mustNewServer(t, dir+"/config.yaml", cfg, NewEngine(cfg, store))

	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var got struct {
		Leaked []agentruntime.ProcessLeak `json:"leaked_processes"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(got.Leaked) != 1 || got.Leaked[0].Command != "synthetic-worker" {
		t.Fatalf("leaked_processes = %+v, want the recorded synthetic worker", got.Leaked)
	}

	// The status call persists the registry so doctor can read it offline.
	persisted := LoadLeakedProcesses(dir)
	if len(persisted) != 1 || persisted[0].Owner != "synthetic" {
		t.Fatalf("persisted = %+v, want the recorded entry", persisted)
	}
}
