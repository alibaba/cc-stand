package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

type testServerCloser func()

func (f testServerCloser) Close() { f() }

func TestRegisteredAgentWorkspacePaths(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		agent, binary, projectSkills, userSkills, projectMemory, userMemory string
	}{
		{"kimi", "kimi", ".kimi/skills", ".kimi/skills", "AGENTS.md", ".kimi/AGENTS.md"},
		{"traecli", "traecli", ".traecli/skills", ".traecli/skills", "AGENTS.md", ".traecli/AGENTS.md"},
		{"qoderclicn", "qoderclicn", ".claude/skills", ".claude/skills", "AGENTS.md", ".qoderclicn/AGENTS.md"},
		{"qwen", "qwen", ".qwen/skills", ".qwen/skills", "QWEN.md", ".qwen/QWEN.md"},
		{"antigravity", "agy", ".agents/skills", ".gemini/antigravity/skills", "AGENTS.md", ".gemini/AGENTS.md"},
	} {
		t.Run(tc.agent, func(t *testing.T) {
			ag, err := agentruntime.CreateAgent(tc.agent, map[string]any{tc.agent + "_bin": bin})
			if err != nil {
				t.Fatal(err)
			}
			defer ag.Stop()
			workspace, ok := ag.(interface {
				SetWorkDir(string)
				SkillDirs() []string
				ProjectMemoryFile() string
				GlobalMemoryFile() string
			})
			if !ok {
				t.Fatal("adapter does not expose workspace paths")
			}
			workspace.SetWorkDir(dir)
			wantSkills := []string{filepath.Join(dir, tc.projectSkills), filepath.Join(home, tc.userSkills)}
			if got := workspace.SkillDirs(); !slices.Equal(got, wantSkills) {
				t.Errorf("skill directories = %v, want %v", got, wantSkills)
			}
			if got, want := workspace.ProjectMemoryFile(), filepath.Join(dir, tc.projectMemory); got != want {
				t.Errorf("project memory = %q, want %q", got, want)
			}
			if got, want := workspace.GlobalMemoryFile(), filepath.Join(home, tc.userMemory); got != want {
				t.Errorf("user memory = %q, want %q", got, want)
			}
			info, ok := ag.(agentruntime.AgentDoctorInfo)
			if !ok || info.CLIBinaryName() != tc.binary || ag.Name() != tc.agent {
				t.Errorf("doctor identity mismatch for %s (%s)", tc.agent, tc.binary)
			}
		})
	}
}

func TestServeHTTPUntilContextStopsOnCancellation(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- serveHTTPUntilContext(ctx, listener, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
	}()

	response, err := http.Get("http://" + listener.Addr().String()) //nolint:gosec -- loopback test server.
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusNoContent)
	}
	cancel()
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("serve shutdown: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("serve did not stop after context cancellation")
	}
}

func TestSubscriptionCleanupHTTPShutdownCancelsEventStream(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	handlerDone := make(chan struct{})
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- serveHTTPUntilContext(ctx, listener, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(handlerDone)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}))
	}()
	client := &http.Client{Timeout: 3 * time.Second}
	response, err := client.Get("http://" + listener.Addr().String() + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("event stream: %d", response.StatusCode)
	}
	cancel()
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("event stream prevented graceful shutdown: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("event stream did not exit before the shutdown deadline")
	}
	select {
	case <-handlerDone:
	default:
		t.Fatal("shutdown returned before event handler exited")
	}
}

func TestSubscriptionCleanupHTTPShutdownWaitsForHandlers(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	release := make(chan struct{})
	defer close(release)
	cancelObserved := make(chan struct{})
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- serveHTTPUntilContext(ctx, listener, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			close(cancelObserved)
			<-release
		}))
	}()
	client := &http.Client{Timeout: 3 * time.Second}
	response, err := client.Get("http://" + listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	cancel()
	select {
	case <-cancelObserved:
	case <-time.After(time.Second):
		t.Fatal("handler did not observe cancellation")
	}
	select {
	case err := <-serveDone:
		t.Fatalf("shutdown returned before handler exited: %v", err)
	default:
	}
	release <- struct{}{}
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown did not finish after handler exited")
	}
}

func TestCloseServerWithinIsBounded(t *testing.T) {
	closed := make(chan struct{})
	if !closeServerWithin(testServerCloser(func() { close(closed) }), time.Second) {
		t.Fatal("completed close reported a timeout")
	}
	select {
	case <-closed:
	default:
		t.Fatal("completed close was not called")
	}

	release := make(chan struct{})
	started := make(chan struct{})
	if closeServerWithin(testServerCloser(func() {
		close(started)
		<-release
	}), 20*time.Millisecond) {
		t.Fatal("blocked close did not report its timeout")
	}
	select {
	case <-started:
	default:
		t.Fatal("blocked close was not started")
	}
	close(release)
}

func TestServerPathsUseDataDirWhenConfigNotExplicit(t *testing.T) {
	dataDir := t.TempDir()

	paths := resolveServerPaths("", dataDir)

	if paths.ConfigPath != filepath.Join(dataDir, "config.yaml") {
		t.Fatalf("ConfigPath = %q, want config in data dir", paths.ConfigPath)
	}
	if paths.DataDir != dataDir {
		t.Fatalf("DataDir = %q, want provided data dir", paths.DataDir)
	}
}

func TestServerPathsKeepExplicitConfigWithDataDirOverride(t *testing.T) {
	dataDir := t.TempDir()
	configPath := filepath.Join(t.TempDir(), "custom.yaml")

	paths := resolveServerPaths(configPath, dataDir)

	if paths.ConfigPath != configPath {
		t.Fatalf("ConfigPath = %q, want explicit config", paths.ConfigPath)
	}
	if paths.DataDir != dataDir {
		t.Fatalf("DataDir = %q, want provided data dir", paths.DataDir)
	}
}

func TestCCStandRegistersCodexAgent(t *testing.T) {
	for _, name := range agentruntime.ListRegisteredAgents() {
		if name == "codex" {
			return
		}
	}
	t.Fatalf("codex agent is not registered in cmd/cc-stand; registered agents: %v", agentruntime.ListRegisteredAgents())
}

func TestCCStandRegistersQoderAgent(t *testing.T) {
	if err := validateDefaultAgentType("qoder"); err != nil {
		t.Fatal(err)
	}
}

func TestCCStandRegistersPiAgent(t *testing.T) {
	definition, ok := agentruntime.DefaultRegistry.Lookup("pi")
	if !ok {
		t.Fatalf("pi agent is not registered in cmd/cc-stand; registered agents: %v", agentruntime.ListRegisteredAgents())
	}
	if definition.DisplayName != "Pi" {
		t.Fatalf("pi display name = %q, want Pi", definition.DisplayName)
	}
	if err := validateDefaultAgentType("pi"); err != nil {
		t.Fatal(err)
	}
}

func TestCCStandRegistersOpencodeAgent(t *testing.T) {
	for _, name := range agentruntime.ListRegisteredAgents() {
		if name == "opencode" {
			return
		}
	}
	t.Fatalf("opencode agent is not registered in cmd/cc-stand; registered agents: %v", agentruntime.ListRegisteredAgents())
}

func TestCCStandRegistersHermesAgent(t *testing.T) {
	for _, name := range agentruntime.ListRegisteredAgents() {
		if name == "hermes" {
			return
		}
	}
	t.Fatalf("hermes agent is not registered in cmd/cc-stand; registered agents: %v", agentruntime.ListRegisteredAgents())
}

func TestCCStandRegistersOpenClawForBothRoles(t *testing.T) {
	if err := validateDefaultAgentType("openclaw"); err != nil {
		t.Fatal(err)
	}
}

func TestCCStandRegistersDeepSeekForBothRoles(t *testing.T) {
	if err := validateDefaultAgentType("deepseek"); err != nil {
		t.Fatal(err)
	}
}

func TestCCStandRegistersMulticaAlignedCLIAgents(t *testing.T) {
	for _, agentType := range []string{"antigravity", "kimi", "qoderclicn", "qwen", "traecli"} {
		if err := validateDefaultAgentType(agentType); err != nil {
			t.Fatalf("validateDefaultAgentType(%s): %v", agentType, err)
		}
	}
}

func TestValidateDefaultAgentTypeRejectsUnknownAgent(t *testing.T) {
	err := validateDefaultAgentType("not-an-agent")
	if err == nil {
		t.Fatal("expected unknown agent error")
	}
	if got := err.Error(); got == "" {
		t.Fatal("expected actionable error")
	}
}

// set-default writes subscription_proxy and execution together, so a
// registered but proxy-unsuitable adapter must be refused here rather than
// producing a config that Config.Validate later rejects with no hint about
// which role is still available. The rejection mechanics stay covered by
// dingconfig's synthetic-blocked-type tests; after the 2026-08-27 L2 lift
// (specs/epic-fixed-hermes-proxy.md appendix C) there is no real entry left,
// and hermes itself must now be accepted as the default agent.
func TestValidateDefaultAgentTypeAllowsHermesAfterLift(t *testing.T) {
	if err := validateDefaultAgentType("hermes"); err != nil {
		t.Fatalf("validateDefaultAgentType(hermes) = %v, want hermes allowed as the default agent after the 2026-08-27 L2 lift", err)
	}
}

func TestSetDefaultAgentUpdatesBothLiveTemplates(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	var updated dingconfig.Config
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(cfg)
		case http.MethodPut:
			if err := json.NewDecoder(r.Body).Decode(&updated); err != nil {
				t.Errorf("decode config: %v", err)
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(&updated)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()

	configPath := filepath.Join(t.TempDir(), "config.yaml")
	cfg.Runtime.ServerAddr = strings.TrimPrefix(server.URL, "http://")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	if err := setDefaultAgent(configPath, "qoder"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"subscription_proxy", "execution"} {
		if got := updated.Agents[name].Type; got != "qoder" {
			t.Fatalf("updated agent %q type = %q, want qoder", name, got)
		}
	}
}
