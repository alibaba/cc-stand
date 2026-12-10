package codex

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

func TestIsCodexTransientStreamError(t *testing.T) {
	cases := []struct {
		msg  string
		want bool
	}{
		{"stream disconnected before completion: stream closed before response.completed", true},
		{"Stream Closed Before Response.Completed", true},
		{"connection reset by peer", true},
		{"unexpected EOF while reading stream", true},
		{"", false},
		{"api error: 429 too many requests", false},
		{"turn failed (no details)", false},
	}
	for _, c := range cases {
		if got := isCodexTransientStreamError(c.msg); got != c.want {
			t.Errorf("isCodexTransientStreamError(%q) = %v, want %v", c.msg, got, c.want)
		}
	}
}

func TestFriendlyCodexError(t *testing.T) {
	if got := friendlyCodexError("stream disconnected before completion: stream closed before response.completed"); !strings.Contains(got, "SSE 流意外中断") {
		t.Errorf("transient friendly message missing hint, got %q", got)
	}
	if got := friendlyCodexError("api error: 401 unauthorized"); got != "api error: 401 unauthorized" {
		t.Errorf("non-transient message should be passthrough, got %q", got)
	}
}

// TestSend_SnapshotsRawPromptBeforeFileRefsAppended is a regression test
// for a real bug: if `lastPrompt` was captured after `agentruntime.AppendFileRefs`
// baked file paths into the prompt, an auto-resume with the same non-empty
// `lastFiles` would re-invoke AppendFileRefs and append the file references
// a second time, polluting the retry prompt. The fix stores the raw payload
// before any transformation.
func TestSend_SnapshotsRawPromptBeforeFileRefsAppended(t *testing.T) {
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}

	script := "#!/bin/sh\nprintf '%s\\n' '{\"type\":\"turn.completed\"}'\n"
	powershellScript := `[Console]::Out.WriteLine('{"type":"turn.completed"}')`
	writeFakeCodexScript(t, binDir, script, powershellScript)

	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	cs, err := newCodexSession(context.Background(), "codex", nil, workDir, "", "", "", "", "", nil, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}
	defer cs.Close()

	original := "please summarize the attached notes"
	file := agentruntime.FileAttachment{
		MimeType: "text/plain",
		Data:     []byte("hello world"),
		FileName: "notes.txt",
	}
	if err := cs.Send(original, nil, []agentruntime.FileAttachment{file}); err != nil {
		t.Fatalf("Send: %v", err)
	}

	cs.lastMu.Lock()
	snap := cs.lastPrompt
	cs.lastMu.Unlock()

	if snap != original {
		t.Fatalf("lastPrompt = %q, want raw prompt %q (file refs would be double-appended on retry)", snap, original)
	}
}

// TestAutoResume_OnTransientStreamDisconnect verifies that codex session,
// upon receiving a transient stream-disconnect turn.failed, silently spawns
// a resume subprocess and surfaces only the successful terminal event.
func TestAutoResume_OnTransientStreamDisconnect(t *testing.T) {
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}

	// Fake codex: first invocation emits thread.started + transient turn.failed,
	// subsequent invocations emit turn.completed. The counter file tracks state.
	counterFile := filepath.Join(workDir, "invocations.count")
	script := "#!/bin/sh\n" +
		"count_file=\"" + counterFile + "\"\n" +
		"if [ -f \"$count_file\" ]; then\n" +
		"  printf '2' > \"$count_file\"\n" +
		"  printf '%s\\n' '{\"type\":\"turn.completed\"}'\n" +
		"else\n" +
		"  printf '1' > \"$count_file\"\n" +
		"  printf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"thread-resumable\"}'\n" +
		"  printf '%s\\n' '{\"type\":\"turn.failed\",\"error\":{\"message\":\"stream disconnected before completion: stream closed before response.completed\"}}'\n" +
		"fi\n"
	powershellScript := `
$countFile = "` + counterFile + `"
if (Test-Path $countFile) {
  Set-Content -Path $countFile -Value '2'
  [Console]::Out.WriteLine('{"type":"turn.completed"}')
} else {
  Set-Content -Path $countFile -Value '1'
  [Console]::Out.WriteLine('{"type":"thread.started","thread_id":"thread-resumable"}')
  [Console]::Out.WriteLine('{"type":"turn.failed","error":{"message":"stream disconnected before completion: stream closed before response.completed"}}')
}
`
	writeFakeCodexScript(t, binDir, script, powershellScript)

	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	cs, err := newCodexSession(context.Background(), "codex", nil, workDir, "", "", "", "", "", nil, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}
	defer cs.Close()

	if err := cs.Send("hello", nil, nil); err != nil {
		t.Fatalf("Send: %v", err)
	}

	timeout := time.After(5 * time.Second)
	var gotResult bool
	for !gotResult {
		select {
		case evt := <-cs.Events():
			if evt.Type == agentruntime.EventError {
				t.Fatalf("unexpected EventError during auto-resume: %v", evt.Error)
			}
			if evt.Type == agentruntime.EventResult && evt.Done {
				gotResult = true
			}
		case <-timeout:
			t.Fatal("timed out waiting for successful turn.completed after auto-resume")
		}
	}

	countRaw, err := os.ReadFile(counterFile)
	if err != nil {
		t.Fatalf("read counter: %v", err)
	}
	if got := string(countRaw); got != "2" {
		t.Fatalf("codex invocation counter = %q, want 2 (first fail + auto-resume)", got)
	}
	if got := cs.CurrentSessionID(); got != "thread-resumable" {
		t.Fatalf("CurrentSessionID() = %q, want thread-resumable (preserved across resume)", got)
	}
}

// TestAutoResume_ExhaustedFallsThroughToError verifies that when the resume
// attempt itself also emits a transient failure, the session surfaces a
// friendly EventError instead of silently retrying forever.
func TestAutoResume_ExhaustedFallsThroughToError(t *testing.T) {
	workDir := t.TempDir()
	binDir := filepath.Join(workDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}

	// Fake codex always emits transient turn.failed. Session should retry once
	// then surface a friendly EventError.
	script := "#!/bin/sh\n" +
		"printf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"thread-broken\"}'\n" +
		"printf '%s\\n' '{\"type\":\"turn.failed\",\"error\":{\"message\":\"stream disconnected before completion: stream closed before response.completed\"}}'\n"
	powershellScript := `
[Console]::Out.WriteLine('{"type":"thread.started","thread_id":"thread-broken"}')
[Console]::Out.WriteLine('{"type":"turn.failed","error":{"message":"stream disconnected before completion: stream closed before response.completed"}}')
`
	writeFakeCodexScript(t, binDir, script, powershellScript)

	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	cs, err := newCodexSession(context.Background(), "codex", nil, workDir, "", "", "", "", "", nil, "")
	if err != nil {
		t.Fatalf("newCodexSession: %v", err)
	}
	defer cs.Close()

	if err := cs.Send("hello", nil, nil); err != nil {
		t.Fatalf("Send: %v", err)
	}

	timeout := time.After(5 * time.Second)
	var gotErr bool
	for !gotErr {
		select {
		case evt := <-cs.Events():
			if evt.Type == agentruntime.EventError {
				if !strings.Contains(evt.Error.Error(), "SSE 流意外中断") {
					t.Fatalf("EventError should carry friendly text, got: %v", evt.Error)
				}
				gotErr = true
			}
			if evt.Type == agentruntime.EventResult && evt.Done {
				t.Fatal("unexpected successful EventResult when both attempts fail")
			}
		case <-timeout:
			t.Fatal("timed out waiting for EventError after exhausted auto-resume")
		}
	}
}
