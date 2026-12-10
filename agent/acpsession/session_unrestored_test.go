package acpsession

import (
	"errors"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/acptest"
)

func TestResumedEmptyRefusalIsUnrestorable(t *testing.T) {
	cfg, record := testConfig(t)
	cfg.Env = append(cfg.Env, "ACP_TEST_RESUME_ONLY=1")
	s, err := NewSession(t.Context(), cfg, "fixed-session")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Send("EMPTY REFUSAL", nil, nil); err != nil {
		t.Fatal(err)
	}
	events := acptest.Turn(t, s)
	last := events[len(events)-1]
	if last.Type != agentruntime.EventError {
		t.Fatalf("terminal event = %#v, want error", last)
	}
	if !errors.Is(last.Error, ErrSessionNotRestored) {
		t.Fatalf("error = %v, want unrestored session", last.Error)
	}
	if !strings.Contains(last.Error.Error(), "acp: prompt") || !strings.Contains(last.Error.Error(), "stop_reason=refusal") {
		t.Fatalf("error = %v, want prompt stage and stop reason", last.Error)
	}
	for _, event := range events {
		if event.Type == agentruntime.EventResult {
			t.Fatal("empty refusal was reported as a completed result")
		}
	}
	sawPrompt := false
	for _, m := range acptest.Read(t, record) {
		if m.Method == "session/prompt" {
			sawPrompt = true
			if m.Params["sessionId"] != "fixed-session" {
				t.Fatalf("prompt session = %#v, want the resumed id", m.Params["sessionId"])
			}
		}
	}
	if !sawPrompt {
		t.Fatal("prompt was not sent")
	}
}

func TestRefusalWithTextStaysACompletedTurn(t *testing.T) {
	cfg, _ := testConfig(t)
	cfg.Env = append(cfg.Env, "ACP_TEST_RESUME_ONLY=1")
	s, err := NewSession(t.Context(), cfg, "fixed-session")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Send("REFUSAL TEXT", nil, nil); err != nil {
		t.Fatal(err)
	}
	events := acptest.Turn(t, s)
	last := events[len(events)-1]
	if last.Type != agentruntime.EventResult || !strings.Contains(last.Content, "refused with text") {
		t.Fatalf("terminal event = %#v, want refusal text", last)
	}
	if last.Error != nil {
		t.Fatal(last.Error)
	}
}

func TestFreshEmptyRefusalIsNotAResumeFailure(t *testing.T) {
	cfg, _ := testConfig(t)
	s, err := NewSession(t.Context(), cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Send("EMPTY REFUSAL", nil, nil); err != nil {
		t.Fatal(err)
	}
	events := acptest.Turn(t, s)
	last := events[len(events)-1]
	if last.Type != agentruntime.EventResult || last.Content != "" {
		t.Fatalf("terminal event = %#v, want empty result", last)
	}
	if errors.Is(last.Error, ErrSessionNotRestored) {
		t.Fatal("fresh session refusal was classified as unrestorable")
	}
}

func TestResumeSetupFailureNamesStageAndSession(t *testing.T) {
	for _, method := range []string{"session/set_model", "session/set_mode"} {
		t.Run(method, func(t *testing.T) {
			cfg, record := testConfig(t)
			cfg.Env = append(cfg.Env, "ACP_TEST_RESUME_ONLY=1", "ACP_TEST_ERROR_METHOD="+method)
			cfg.Model, cfg.SessionMode = "synthetic/model", "plan"
			s, err := NewSession(t.Context(), cfg, "fixed-session")
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			err = s.Send("must not execute", nil, nil)
			if !errors.Is(err, ErrSessionNotRestored) {
				t.Fatalf("error = %v, want unrestored session", err)
			}
			stage := "set model"
			if method == "session/set_mode" {
				stage = "set mode"
			}
			if !strings.Contains(err.Error(), "acp: "+stage) {
				t.Fatalf("error = %v, want stage %s", err, stage)
			}
			for _, m := range acptest.Read(t, record) {
				if m.Method == "session/prompt" {
					t.Fatal("failed setup reached prompt")
				}
			}
		})
	}
}
