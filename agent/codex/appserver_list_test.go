package codex

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

func TestMapAppServerListedThread(t *testing.T) {
	cwd := filepath.Clean(t.TempDir())
	name := "修复登录超时"
	thread := appServerListedThread{
		ID:        "thread-1",
		SessionID: "tree-1",
		Name:      &name,
		Preview:   "先检查重试路径",
		CWD:       cwd,
		UpdatedAt: 1_800_000_000,
		Source:    json.RawMessage(`"appServer"`),
	}
	thread.Status.Type = "active"
	info, ok := mapAppServerListedThread(thread, cwd)
	if !ok {
		t.Fatal("thread was filtered")
	}
	if info.ID != "thread-1" || info.Title != name || info.Summary != thread.Preview || info.CWD != canonicalCodexCWD(cwd) {
		t.Fatalf("mapped thread = %#v", info)
	}
	if info.Status != agentruntime.AgentSessionStatusRunning || info.Resumable || info.Source != "appServer" {
		t.Fatalf("mapped status = %#v", info)
	}
	if !info.ModifiedAt.Equal(time.Unix(thread.UpdatedAt, 0)) {
		t.Fatalf("modified_at = %v", info.ModifiedAt)
	}
}

func TestMapAppServerListedThreadRejectsDifferentCWDAndMapsNotLoaded(t *testing.T) {
	cwd := filepath.Clean(t.TempDir())
	thread := appServerListedThread{ID: "thread-2", CWD: cwd, Preview: "继续任务"}
	thread.Status.Type = "notLoaded"
	info, ok := mapAppServerListedThread(thread, cwd)
	if !ok || info.Status != agentruntime.AgentSessionStatusIdle || !info.Resumable || info.Title != "继续任务" {
		t.Fatalf("mapped thread = %#v, ok=%v", info, ok)
	}
	if _, ok := mapAppServerListedThread(thread, filepath.Join(cwd, "other")); ok {
		t.Fatal("thread from another cwd was accepted")
	}
}

func TestMapAppServerListedThreadMatchesCanonicalCWD(t *testing.T) {
	realCWD := t.TempDir()
	linkedCWD := filepath.Join(t.TempDir(), "repo-link")
	if err := os.Symlink(realCWD, linkedCWD); err != nil {
		t.Skipf("cannot create cwd symlink: %v", err)
	}
	thread := appServerListedThread{ID: "thread-canonical", CWD: realCWD, Preview: "canonical cwd"}
	thread.Status.Type = "notLoaded"
	if info, ok := mapAppServerListedThread(thread, linkedCWD); !ok || info.CWD != canonicalCodexCWD(realCWD) {
		t.Fatalf("canonical cwd mapping = %#v, ok=%v", info, ok)
	}
}

func TestCodexThreadWriterLockHeldChecksAdvisoryLock(t *testing.T) {
	codexHome := t.TempDir()
	lockDir := filepath.Join(codexHome, "thread-writer-locks")
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		t.Fatalf("mkdir writer locks: %v", err)
	}
	threadID := "01a06164-e07d-7382-80d2-36d358990102"
	lockFile, err := os.OpenFile(filepath.Join(lockDir, threadID+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("create writer lock: %v", err)
	}
	defer lockFile.Close()

	held, err := codexThreadWriterLockHeld(codexHome, threadID)
	if err != nil || held {
		t.Fatalf("unlocked persistent file: held=%v err=%v", held, err)
	}
	heldByTest, err := tryCodexThreadWriterLock(lockFile)
	if err != nil || heldByTest {
		t.Fatalf("acquire test writer lock: held=%v err=%v", heldByTest, err)
	}
	// tryCodexThreadWriterLock releases a successful probe. Acquire a lock that
	// remains held while the production probe opens a separate file descriptor.
	if err := lockCodexThreadWriterLockForTest(lockFile); err != nil {
		t.Fatalf("hold test writer lock: %v", err)
	}
	defer unlockCodexThreadWriterLockForTest(lockFile)
	held, err = codexThreadWriterLockHeld(codexHome, threadID)
	if err != nil || !held {
		t.Fatalf("held writer lock: held=%v err=%v", held, err)
	}
	sessions := []agentruntime.AgentSessionInfo{{
		ID: threadID, Status: agentruntime.AgentSessionStatusIdle, Resumable: true,
	}}
	guardCodexSessionWriterOwnership(sessions, codexHome)
	if sessions[0].Status != agentruntime.AgentSessionStatusUnknown || sessions[0].Resumable {
		t.Fatalf("writer-owned fallback session was not blocked: %#v", sessions[0])
	}
}

func TestCodexThreadWriterLockHeldRejectsTraversal(t *testing.T) {
	if _, err := codexThreadWriterLockHeld(t.TempDir(), "../thread"); err == nil {
		t.Fatal("path traversal thread id was accepted")
	}
}

func TestIntegrationCodexAppServerListAndResume(t *testing.T) {
	if os.Getenv("CODEX_APP_SERVER_INTEGRATION") == "" {
		t.Skip("set CODEX_APP_SERVER_INTEGRATION=1 to run")
	}
	if _, err := exec.LookPath("codex"); err != nil {
		t.Skip("codex CLI not in PATH")
	}
	workDir := t.TempDir()
	gitInit := exec.Command("git", "init", "-q")
	gitInit.Dir = workDir
	if err := gitInit.Run(); err != nil {
		t.Fatalf("git init: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	open := func(resumeID string) *appServerSession {
		t.Helper()
		session, err := newAppServerSession(
			ctx, "stdio://", "codex", nil, workDir,
			"", "", "suggest", resumeID, "", "",
			"This is an integration check. Do not use tools or modify files.", nil, "",
		)
		if err != nil {
			t.Fatalf("open Codex app-server session %q: %v", resumeID, err)
		}
		return session
	}

	created := open("")
	if err := created.Send("Reply with exactly integration-ok.", nil, nil); err != nil {
		t.Fatalf("Codex app-server first prompt: %v", err)
	}
	waitCodexIntegrationResult(t, created.Events(), 90*time.Second)
	threadID := created.CurrentSessionID()
	if threadID == "" {
		t.Fatal("Codex app-server returned no thread id")
	}
	if err := created.Close(); err != nil {
		t.Fatalf("close created Codex thread: %v", err)
	}

	listed, err := listCodexAppServerSessions(ctx, sessionStartConfig{workDir: workDir, cliBin: "codex"})
	if err != nil {
		t.Fatalf("Codex app-server thread/list: %v", err)
	}
	found := false
	for _, session := range listed {
		if session.ID == threadID {
			found = true
			if session.CWD != canonicalCodexCWD(workDir) || !session.Resumable {
				t.Fatalf("listed Codex thread = %#v", session)
			}
			break
		}
	}
	if !found {
		t.Fatalf("created Codex thread %q was not returned by thread/list", threadID)
	}

	resumed := open(threadID)
	if err := resumed.Send("Reply with exactly resumed-ok.", nil, nil); err != nil {
		t.Fatalf("Codex app-server resumed prompt: %v", err)
	}
	waitCodexIntegrationResult(t, resumed.Events(), 90*time.Second)
	if resumed.CurrentSessionID() != threadID {
		t.Fatalf("resumed Codex thread id = %q, want %q", resumed.CurrentSessionID(), threadID)
	}
	if err := resumed.Close(); err != nil {
		t.Fatalf("close resumed Codex thread: %v", err)
	}
}

func waitCodexIntegrationResult(t *testing.T, events <-chan agentruntime.Event, timeout time.Duration) agentruntime.Event {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case event, ok := <-events:
			if !ok {
				t.Fatal("Codex app-server event stream closed before result")
			}
			if event.Type == agentruntime.EventError {
				t.Fatalf("Codex app-server error: %v", event.Error)
			}
			if event.Type == agentruntime.EventResult && event.Done {
				return event
			}
		case <-timer.C:
			t.Fatal("timeout waiting for Codex app-server result")
		}
	}
}
