package qoder

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

func TestEnrichQoderSessionInfoUsesTranscriptForGenericMetadata(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	workDir := t.TempDir()
	sessionID := "qoder-external-session"
	writeQoderTranscriptForTest(t, workDir, sessionID,
		map[string]any{
			"type": "user", "sessionId": sessionID, "cwd": workDir, "gitBranch": "feature/runtime",
			"humanInput": map[string]any{"mode": "prompt", "text": "  Fix   the login bug\nand add tests  "},
			"message":    map[string]any{"role": "user", "content": []map[string]any{{"type": "text", "text": "ignored duplicate"}}},
		},
		map[string]any{
			"type": "assistant", "sessionId": sessionID, "cwd": workDir,
			"message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "thinking", "thinking": "hidden"}}},
		},
		map[string]any{
			"type": "assistant", "sessionId": sessionID, "cwd": workDir,
			"message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "done"}}},
		},
		map[string]any{
			"type": "user", "sessionId": sessionID, "cwd": workDir,
			"humanInput": map[string]any{"mode": "prompt", "text": " Run the focused tests "},
			"message":    map[string]any{"role": "user", "content": []map[string]any{{"type": "text", "text": "ignored duplicate"}}},
		},
	)

	before := time.Now().Add(-time.Hour)
	got := enrichQoderSessionInfo(agentruntime.AgentSessionInfo{
		ID: sessionID, Title: qoderGenericSessionTitle, Summary: qoderGenericSessionTitle,
		ModifiedAt: before, CWD: workDir, Source: "acp",
	}, workDir)
	if got.Title != "Fix the login bug and add tests" {
		t.Fatalf("Qoder transcript title = %q", got.Title)
	}
	if got.Summary != "Run the focused tests" {
		t.Fatalf("Qoder transcript summary = %q", got.Summary)
	}
	if got.MessageCount != 3 || got.GitBranch != "feature/runtime" {
		t.Fatalf("Qoder transcript metadata = %#v", got)
	}
	if !got.ModifiedAt.After(before) || got.Source != "acp+transcript" {
		t.Fatalf("Qoder transcript provenance = %#v", got)
	}
}

func TestEnrichQoderSessionInfoMarksCCStandProxyTranscripts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	workDir := t.TempDir()
	tests := []struct {
		name   string
		prompt string
		proxy  bool
	}{
		{name: "json v3", prompt: `{"protocol":"cc-stand/turn-input-v3","bridge_state":{},"internal_message":{"content":"private context"}}`, proxy: true},
		{name: "json v2", prompt: `{"protocol":"cc-stand/turn-input-v2","bridge_state":{}}`, proxy: true},
		{name: "json unknown version", prompt: `{"protocol":"cc-stand/turn-input-v9","bridge_state":{}}`, proxy: false},
		{name: "json v3 missing state", prompt: `{"protocol":"cc-stand/turn-input-v3"}`, proxy: false},
		{name: "json v3 null state", prompt: `{"protocol":"cc-stand/turn-input-v3","bridge_state":null}`, proxy: false},
		{name: "legacy xml v1", prompt: `<cc_stand_turn_input protocol="cc-stand/turn-input-v1"><bridge_state /></cc_stand_turn_input>`, proxy: true},
		{name: "lookalike version", prompt: `<cc_stand_turn_input protocol="cc-stand/turn-input-v9"></cc_stand_turn_input>`, proxy: false},
		{name: "ordinary task", prompt: "Please inspect the session manager", proxy: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sessionID := "qoder-" + strings.ReplaceAll(tt.name, " ", "-")
			writeQoderTranscriptForTest(t, workDir, sessionID, map[string]any{
				"type": "user", "sessionId": sessionID, "cwd": workDir,
				"humanInput": map[string]any{"mode": "prompt", "text": tt.prompt},
			})
			got := enrichQoderSessionInfo(agentruntime.AgentSessionInfo{
				ID: sessionID, Title: qoderGenericSessionTitle, Summary: qoderGenericSessionTitle,
				CWD: workDir, Source: "acp",
			}, workDir)
			if (got.Source == qoderCCStandProxySessionSource) != tt.proxy {
				t.Fatalf("Qoder source = %q, want proxy=%v", got.Source, tt.proxy)
			}
			if tt.proxy && got.Summary != "" {
				t.Fatalf("Proxy transcript summary leaked into discovery metadata: %q", got.Summary)
			}
		})
	}
}

func TestEnrichQoderSessionInfoMarksProviderPromptWithoutTranscript(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, version := range []string{"v2", "v3"} {
		t.Run(version, func(t *testing.T) {
			providerPrompt := `{"protocol":"cc-stand/turn-input-` + version + `","bridge_state":{"command_mode":"turn_context"}}`
			got := enrichQoderSessionInfo(agentruntime.AgentSessionInfo{
				ID: "qoder-provider-title", Title: providerPrompt, Summary: providerPrompt,
				CWD: t.TempDir(), Source: "acp",
			}, t.TempDir())
			if got.Source != qoderCCStandProxySessionSource || got.Summary != "" {
				t.Fatalf("provider Prompt proxy metadata = %#v", got)
			}
		})
	}
}

func TestReadQoderTranscriptMetadataRejectsMismatchedIdentity(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	workDir := t.TempDir()
	otherDir := t.TempDir()
	sessionID := "qoder-session"
	writeQoderTranscriptForTest(t, workDir, sessionID, map[string]any{
		"type": "user", "sessionId": "different-session", "cwd": otherDir,
		"humanInput": map[string]any{"mode": "prompt", "text": "must not be used"},
	})
	if _, ok := readQoderTranscriptMetadata(workDir, sessionID); ok {
		t.Fatal("mismatched Qoder transcript identity was accepted")
	}
	if path := qoderTranscriptPath(workDir, "../escape"); path != "" {
		t.Fatalf("unsafe Qoder transcript id resolved to %q", path)
	}
}

func TestReadQoderTranscriptMetadataFindsProviderOwnedProjectSpelling(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	workDir := t.TempDir()
	sessionID := "qoder-provider-project-key"
	path := filepath.Join(homeDir, ".qoder", "projects", "provider-owned-alias", sessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	line, err := json.Marshal(map[string]any{
		"type": "user", "sessionId": sessionID, "cwd": workDir,
		"humanInput": map[string]any{"mode": "prompt", "text": "Inspect the external task"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	metadata, ok := readQoderTranscriptMetadata(workDir, sessionID)
	if !ok || metadata.firstPrompt != "Inspect the external task" {
		t.Fatalf("Qoder provider-owned project path metadata = %#v, ok=%v", metadata, ok)
	}
}

func TestReadQoderTranscriptMetadataStopsFallbackOnPermissionDenied(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	workDir := t.TempDir()
	sessionID := "qoder-protected-direct"
	direct := qoderTranscriptPath(workDir, sessionID)
	if err := os.MkdirAll(filepath.Dir(direct), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(direct, []byte("protected"), 0o000); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Open(direct); err == nil {
		_ = f.Close()
		t.Skip("filesystem does not enforce mode-based read denial for this test user")
	} else if !os.IsPermission(err) {
		t.Fatalf("direct transcript open error = %v, want permission denied", err)
	}

	alias := filepath.Join(homeDir, ".qoder", "projects", "provider-owned-alias", sessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(alias), 0o755); err != nil {
		t.Fatal(err)
	}
	line, err := json.Marshal(map[string]any{
		"type": "user", "sessionId": sessionID, "cwd": workDir,
		"humanInput": map[string]any{"mode": "prompt", "text": "must not cross the permission boundary"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(alias, append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	access := &qoderTranscriptAccess{}
	got := enrichQoderSessionInfoWithAccess(agentruntime.AgentSessionInfo{
		ID: sessionID, Title: qoderGenericSessionTitle, Summary: qoderGenericSessionTitle,
		CWD: workDir, Source: "acp",
	}, workDir, access)
	if !access.unavailable || got.Title != qoderGenericSessionTitle {
		t.Fatalf("permission-denied transcript access = %#v, metadata = %#v", access, got)
	}

	secondID := "qoder-readable-after-denial"
	writeQoderTranscriptForTest(t, workDir, secondID, map[string]any{
		"type": "user", "sessionId": secondID, "cwd": workDir,
		"humanInput": map[string]any{"mode": "prompt", "text": "must be skipped after list-level denial"},
	})
	second := enrichQoderSessionInfoWithAccess(agentruntime.AgentSessionInfo{
		ID: secondID, Title: qoderGenericSessionTitle, Summary: qoderGenericSessionTitle,
		CWD: workDir, Source: "acp",
	}, workDir, access)
	if second.Title != qoderGenericSessionTitle || second.Source != "acp" {
		t.Fatalf("transcript enrichment continued after list-level denial: %#v", second)
	}
}

func TestReadQoderTranscriptMetadataBoundedHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	started := time.Now()
	metadata, ok, unavailable := readQoderTranscriptMetadataBounded(ctx, t.TempDir(), "qoder-canceled-read")
	if ok || !unavailable || metadata != (qoderTranscriptMetadata{}) {
		t.Fatalf("canceled transcript read = (%#v, %v, %v)", metadata, ok, unavailable)
	}
	if elapsed := time.Since(started); elapsed > 100*time.Millisecond {
		t.Fatalf("canceled transcript read took %s", elapsed)
	}
}

func TestCompactQoderSessionTextIsSingleLineAndBounded(t *testing.T) {
	got := compactQoderSessionText("  one\n two\tthree four  ", 13)
	if got != "one two thre…" || len([]rune(got)) != 13 {
		t.Fatalf("compact Qoder text = %q (%d runes)", got, len([]rune(got)))
	}
}

func writeQoderTranscriptForTest(t *testing.T, workDir, sessionID string, entries ...map[string]any) {
	t.Helper()
	path := qoderTranscriptPath(workDir, sessionID)
	if path == "" {
		t.Fatal("Qoder transcript path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var data strings.Builder
	for _, entry := range entries {
		line, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		data.Write(line)
		data.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(data.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}
