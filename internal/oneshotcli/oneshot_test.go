//go:build !windows

package oneshotcli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
)

func TestBaseAgentLargeStdinPromptAndResumeChain(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-cli")
	script := `#!/bin/sh
set -eu
stdin_bytes=$(wc -c | tr -d ' ')
resume=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --resume)
      resume="$2"
      shift 2
      ;;
    *)
      shift
      ;;
  esac
done
if [ -z "$resume" ]; then
  sid="sess-100"
else
  sid="$resume"
fi
printf '{"session_id":"%s","bytes":%s}\n' "$sid" "$stdin_bytes"
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	var observedInputs []TurnInput
	desc := Descriptor{
		ID:                           "fake",
		DisplayName:                  "Fake CLI",
		DefaultBinary:                "fake-cli",
		SystemPromptPrependFirstTurn: true,
		PrepareTurn: func(_ context.Context, _ string, in TurnInput) (*TurnPlan, error) {
			observedInputs = append(observedInputs, in)
			var args []string
			if in.IsResume {
				args = append(args, "--resume", in.SessionID)
			}
			prompt := in.Prompt
			var lastLine string
			return &TurnPlan{
				Args:      args,
				StdinText: &prompt,
				OnLine: func(line string, emit func(agentruntime.Event)) bool {
					lastLine = line
					emit(agentruntime.Event{Type: agentruntime.EventText, Content: line, SessionID: "sess-100"})
					return false
				},
				Finalize: func(exitErr error, cancelled bool, stderr string, _ func(agentruntime.Event)) TurnOutcome {
					if exitErr != nil {
						return TurnOutcome{Err: exitErr}
					}
					return TurnOutcome{SessionID: "sess-100", Content: lastLine}
				},
			}, nil
		},
	}

	ag, err := NewBaseAgent(desc, map[string]any{
		"bin_path":      bin,
		"work_dir":      dir,
		"system_prompt": "SYS_HDR",
	})
	if err != nil {
		t.Fatal(err)
	}

	sess, err := ag.StartSession(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	// The fake CLI must receive the complete prompt across the pipe on both turns.
	huge := strings.Repeat("x", 140*1024)
	if err := sess.Send(huge, nil, nil); err != nil {
		t.Fatal(err)
	}
	waitResult := func() agentruntime.Event {
		deadline := time.After(5 * time.Second)
		for {
			select {
			case ev := <-sess.Events():
				if ev.Type == agentruntime.EventError {
					t.Fatalf("unexpected error: %v", ev.Error)
				}
				if ev.Type == agentruntime.EventResult {
					return ev
				}
			case <-deadline:
				t.Fatal("timed out waiting for turn result")
			}
		}
	}
	res1 := waitResult()
	if res1.SessionID != "sess-100" {
		t.Fatalf("turn 1 sessionID = %q, want sess-100", res1.SessionID)
	}
	checkStdin := func(result agentruntime.Event, sessionID, prompt string) {
		t.Helper()
		var received struct {
			SessionID string `json:"session_id"`
			Bytes     int    `json:"bytes"`
		}
		if err := json.Unmarshal([]byte(result.Content), &received); err != nil {
			t.Fatal(err)
		}
		if received.SessionID != sessionID || received.Bytes != len(prompt) {
			t.Fatalf("CLI received %+v, want session %q and %d bytes", received, sessionID, len(prompt))
		}
	}
	checkStdin(res1, "sess-100", observedInputs[0].Prompt)
	if !strings.Contains(observedInputs[0].Prompt, "SYS_HDR") {
		t.Fatal("expected turn 1 prompt to contain prepended system prompt")
	}

	if err := sess.Send("second turn", nil, nil); err != nil {
		t.Fatal(err)
	}
	checkStdin(waitResult(), "sess-100", "second turn")
	if !observedInputs[1].IsResume || observedInputs[1].SessionID != "sess-100" {
		t.Fatalf("turn 2 did not resume sess-100: %+v", observedInputs[1])
	}
	if strings.Contains(observedInputs[1].Prompt, "SYS_HDR") {
		t.Fatal("turn 2 should not re-prepend system prompt on resumed session")
	}
}

func TestCapturedInterruptOnlyStopsItsOwnTurn(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "fixture")
	// The release file keeps the new turn active while the old handle is invoked.
	script := `#!/bin/sh
if [ "$1" = first ]; then exec sleep 30; fi
while [ ! -f release ]; do sleep 0.05; done
printf '%s\n' "$TURN_FIXTURE_ENV"
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	desc := Descriptor{ID: "fixture", PrepareTurn: func(_ context.Context, _ string, in TurnInput) (*TurnPlan, error) {
		var reply string
		return &TurnPlan{
			Args: []string{in.Prompt},
			OnLine: func(line string, _ func(agentruntime.Event)) bool {
				reply = line
				return false
			},
			Finalize: func(exitErr error, cancelled bool, _ string, _ func(agentruntime.Event)) TurnOutcome {
				if cancelled {
					return TurnOutcome{Err: context.Canceled}
				}
				return TurnOutcome{Content: reply, Err: exitErr}
			},
		}, nil
	}}
	ag, err := NewBaseAgent(desc, map[string]any{"work_dir": dir, "bin_path": bin})
	if err != nil {
		t.Fatal(err)
	}
	ag.SetSessionEnv([]string{"TURN_FIXTURE_ENV=original"})
	session, err := ag.StartSession(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	ag.SetSessionEnv([]string{"TURN_FIXTURE_ENV=reconfigured"})
	capturer := session.(agentruntime.TurnInterruptCapturer)
	if _, ok := capturer.CaptureTurnInterrupt(); ok {
		t.Fatal("idle session returned an interrupt handle")
	}
	if err := session.Send("first", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := session.Send("overlap", nil, nil); err == nil {
		t.Fatal("concurrent Send succeeded")
	}
	interrupt, ok := capturer.CaptureTurnInterrupt()
	if !ok {
		t.Fatal("running turn has no interrupt handle")
	}
	if err := interrupt(); err != nil {
		t.Fatal(err)
	}
	nextEvent := func() agentruntime.Event {
		t.Helper()
		select {
		case ev := <-session.Events():
			return ev
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for terminal event")
			return agentruntime.Event{}
		}
	}
	if ev := nextEvent(); ev.Type != agentruntime.EventError || !errors.Is(ev.Error, context.Canceled) {
		t.Fatalf("interrupted turn = %+v", ev)
	}
	if err := session.Send("second", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := interrupt(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if ev := nextEvent(); ev.Type != agentruntime.EventResult || !ev.Done || ev.Content != "original" {
		t.Fatalf("next turn after stale interrupt = %+v", ev)
	}
}

func TestSendCanRetryAfterLaunchFailureWithAttachments(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "fixture")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var input TurnInput
	cleaned := make(chan struct{}, 2)
	desc := Descriptor{ID: "fixture", PrepareTurn: func(_ context.Context, _ string, in TurnInput) (*TurnPlan, error) {
		input = in
		return &TurnPlan{StdinText: &in.Prompt, Cleanup: func() { cleaned <- struct{}{} }}, nil
	}}
	ag, err := NewBaseAgent(desc, map[string]any{"work_dir": dir, "bin_path": bin})
	if err != nil {
		t.Fatal(err)
	}
	session, err := ag.StartSession(t.Context(), agentruntime.ContinueSession)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
	if err := session.Send("first", nil, nil); err == nil {
		t.Fatal("expected start error after removing CLI")
	}
	select {
	case <-cleaned:
	default:
		t.Fatal("failed start did not release turn resources")
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ncat >/dev/null\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	images := []agentruntime.ImageAttachment{
		{MimeType: "image/jpeg", Data: []byte("jpeg")},
		{MimeType: "image/webp", Data: []byte("webp")},
	}
	files := []agentruntime.FileAttachment{{FileName: "note.txt", Data: []byte("note")}}
	if err := session.Send("read fixtures", images, files); err != nil {
		t.Fatal(err)
	}
	if input.IsResume || input.SessionID != "" || len(input.ImagePaths) != len(images) {
		t.Fatalf("unexpected retry input: %+v", input)
	}
	for i, path := range input.ImagePaths {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != string(images[i].Data) || !strings.Contains(input.Prompt, path) {
			t.Errorf("image %d not delivered: path=%q data=%q err=%v", i, path, data, err)
		}
	}
	if !strings.Contains(input.Prompt, "note.txt") {
		t.Errorf("missing file reference in %q", input.Prompt)
	}
	select {
	case ev := <-session.Events():
		if ev.Type != agentruntime.EventResult || !ev.Done {
			t.Fatalf("unexpected retry outcome: %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for retry")
	}
	if err := session.Close(); err != nil || session.Alive() {
		t.Fatalf("Close returned %v, alive=%v", err, session.Alive())
	}
	if err := session.Send("after close", nil, nil); err == nil {
		t.Fatal("closed session accepted a turn")
	}
}
