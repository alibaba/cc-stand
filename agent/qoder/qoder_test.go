package qoder

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

func TestAgentStartSessionWorkDirRace(t *testing.T) {
	agent := &Agent{workDir: t.TempDir()}
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			agent.SetWorkDir(fmt.Sprintf("%s/path-%d", t.TempDir(), i))
		}(i)
		go func() {
			defer wg.Done()
			session, err := agent.StartSession(context.Background(), "")
			if err != nil {
				t.Errorf("StartSession: %v", err)
				return
			}
			_ = session.Close()
		}()
	}
	wg.Wait()
}

func TestQoderSessionIntegration(t *testing.T) {
	if os.Getenv("QODER_INTEGRATION") == "" {
		t.Skip("set QODER_INTEGRATION=1 to run")
	}
	agent, err := New(map[string]any{"work_dir": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	session, err := agent.StartSession(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Send("say hello in one word", nil, nil); err != nil {
		t.Fatal(err)
	}
	waitQoderIntegrationResult(t, session.Events(), 60*time.Second)
	sessionID := session.CurrentSessionID()
	if sessionID == "" {
		t.Fatal("Qoder ACP returned no session id")
	}
	activeSessions, err := agent.ListSessions(context.Background())
	if err != nil {
		t.Fatalf("list active Qoder ACP sessions: %v", err)
	}
	t.Logf("active Qoder ACP session/list returned %d sessions", len(activeSessions))
	if err := session.Close(); err != nil {
		t.Fatalf("close new Qoder ACP session: %v", err)
	}
	sessions, err := agent.ListSessions(context.Background())
	if err != nil {
		t.Fatalf("list Qoder ACP sessions: %v", err)
	}
	found := false
	for _, listed := range sessions {
		if listed.ID == sessionID {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("new Qoder ACP session %q was not returned by session/list", sessionID)
	}
	resumed, err := agent.StartSession(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("prepare Qoder ACP resume: %v", err)
	}
	if err := resumed.Send("say resumed in one word", nil, nil); err != nil {
		t.Fatalf("resume Qoder ACP session: %v", err)
	}
	if resumedResult := waitQoderIntegrationResult(t, resumed.Events(), 60*time.Second); resumedResult.SessionID != sessionID {
		t.Fatalf("resumed Qoder ACP session id = %q, want %q", resumedResult.SessionID, sessionID)
	}
	if err := resumed.Close(); err != nil {
		t.Fatalf("close resumed Qoder ACP session: %v", err)
	}
}

func TestQoderSessionPWDIntegration(t *testing.T) {
	if os.Getenv("QODER_INTEGRATION") == "" {
		t.Skip("set QODER_INTEGRATION=1 to run")
	}
	workDir := t.TempDir()
	agent, err := New(map[string]any{"work_dir": workDir, "mode": "bypassPermissions"})
	if err != nil {
		t.Fatal(err)
	}
	session, err := agent.StartSession(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if namer, ok := session.(agentruntime.SessionNamer); ok {
		if err := namer.SetSessionName("cc-stand Qoder cwd verification"); err != nil {
			t.Fatal(err)
		}
	}
	if err := session.Send("Run the pwd shell command once and return only its absolute output. Do not modify files.", nil, nil); err != nil {
		t.Fatal(err)
	}
	result := waitQoderIntegrationResult(t, session.Events(), 90*time.Second)
	want, err := canonicalQoderWorkDir(workDir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Content, want) {
		t.Fatalf("Qoder tool cwd result = %q, want canonical target %q", result.Content, want)
	}
}

func TestQoderSessionListMetadataIntegration(t *testing.T) {
	if os.Getenv("QODER_LIST_INTEGRATION") == "" {
		t.Skip("set QODER_LIST_INTEGRATION=1 to run")
	}
	workDir := strings.TrimSpace(os.Getenv("QODER_LIST_WORK_DIR"))
	if workDir == "" {
		t.Fatal("QODER_LIST_WORK_DIR is required")
	}
	agent, err := New(map[string]any{"work_dir": workDir})
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := agent.ListSessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	expectedTitle := strings.TrimSpace(os.Getenv("QODER_LIST_EXPECT_TITLE"))
	proxyCount := 0
	externalCount := 0
	expectedTitleFound := expectedTitle == ""
	for _, session := range sessions {
		if len([]rune(session.Title)) > qoderSessionTitleMaxRunes || len([]rune(session.Summary)) > qoderSessionSummaryMaxRunes {
			t.Fatalf("Qoder session metadata exceeded display bounds: id=%q title=%d summary=%d", session.ID, len([]rune(session.Title)), len([]rune(session.Summary)))
		}
		if session.Source == qoderCCStandProxySessionSource {
			proxyCount++
			continue
		}
		externalCount++
		if session.Title == expectedTitle {
			expectedTitleFound = true
		}
	}
	if !expectedTitleFound {
		t.Fatalf("expected Qoder external title was not found (sessions=%d proxy=%d external=%d)", len(sessions), proxyCount, externalCount)
	}
	t.Logf("Qoder metadata: sessions=%d proxy=%d external=%d", len(sessions), proxyCount, externalCount)
}

func waitQoderIntegrationResult(t *testing.T, events <-chan agentruntime.Event, timeout time.Duration) agentruntime.Event {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case event, ok := <-events:
			if !ok {
				t.Fatal("Qoder ACP event stream closed before result")
			}
			if event.Type == agentruntime.EventError {
				t.Fatalf("Qoder ACP error: %v", event.Error)
			}
			if event.Type == agentruntime.EventResult {
				return event
			}
		case <-timer.C:
			t.Fatal("timeout waiting for Qoder ACP result")
		}
	}
}

func TestNormalizeMode(t *testing.T) {
	tests := map[string]string{
		"yolo": "yolo", "YOLO": "yolo", "bypass": "yolo",
		"bypassPermissions": "yolo", "dangerously-skip-permissions": "yolo",
		"default": "default", "": "default", "unknown": "default",
	}
	for input, want := range tests {
		if got := normalizeMode(input); got != want {
			t.Errorf("normalizeMode(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestAgentIdentityAndSettings(t *testing.T) {
	agent := &Agent{}
	if agent.Name() != "qoder" || agent.CLIBinaryName() != "qodercli" || agent.CLIDisplayName() != "Qoder" {
		t.Fatalf("unexpected Qoder identity: %q %q %q", agent.Name(), agent.CLIBinaryName(), agent.CLIDisplayName())
	}
	agent.SetWorkDir("/tmp/test")
	if agent.GetWorkDir() != "/tmp/test" {
		t.Fatalf("work dir = %q", agent.GetWorkDir())
	}
	agent.SetModel("ultimate")
	if agent.GetModel() != "ultimate" {
		t.Fatalf("model = %q", agent.GetModel())
	}
}

var _ agentruntime.Agent = (*Agent)(nil)
