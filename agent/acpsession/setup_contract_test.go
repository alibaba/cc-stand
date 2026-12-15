package acpsession

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/acptest"
	acp "github.com/coder/acp-go-sdk"
)

func scriptedConfig(t *testing.T, responses map[string][]any) (Config, string) {
	t.Helper()
	cfg, record := testConfig(t)
	return withScriptedResponses(t, cfg, responses), record
}

func withScriptedResponses(t *testing.T, cfg Config, responses map[string][]any) Config {
	t.Helper()
	data, err := json.Marshal(responses)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(cfg.WorkDir, "responses.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	cfg.Env = append(cfg.Env, "ACP_TEST_RESPONSES_FILE="+path)
	return cfg
}

const opaqueModelConfigValue = `["synthetic-private-provider","synthetic-private-model"]`

func modelConfigSelectFixture(id, current string, grouped bool, values ...string) map[string]any {
	entries := make([]any, 0, len(values))
	for _, value := range values {
		entries = append(entries, map[string]any{"value": value, "name": "synthetic-private-model-label"})
	}
	var options any = entries
	if grouped {
		options = []any{
			map[string]any{"group": "empty", "name": "Empty", "options": []any{}},
			map[string]any{"group": "synthetic-private-provider", "name": "Provider", "options": entries},
		}
	}
	return map[string]any{"id": id, "type": "select", "name": "Model", "currentValue": current, "options": options}
}

func modelConfigOpenFixture(method string, catalog []any) map[string][]any {
	response := map[string]any{"configOptions": catalog}
	if method == "session/new" {
		response["sessionId"] = "new-config-session"
	}
	responses := map[string][]any{method: {response}}
	if method == "session/resume" {
		responses["initialize"] = []any{map[string]any{
			"protocolVersion": 1, "agentCapabilities": map[string]any{
				"loadSession": true, "sessionCapabilities": map[string]any{"resume": map[string]any{}},
			},
		}}
	}
	return responses
}

func modelConfigSession(t *testing.T, cfg Config, method string) *Session {
	t.Helper()
	resume := ""
	if method != "session/new" {
		resume = "restored-config-session"
	}
	s, err := NewSession(t.Context(), cfg, resume)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func assertModelConfigFailure(t *testing.T, err error, cfg Config, method string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "acp: set model") {
		t.Fatalf("model setup error = %v", err)
	}
	if got, want := errors.Is(err, ErrSessionNotRestored), method != "session/new"; got != want {
		t.Fatalf("unrestored = %t, want %t: %v", got, want, err)
	}
	for _, secret := range []string{cfg.Model, cfg.WorkDir, "synthetic-private"} {
		if secret != "" && strings.Contains(err.Error(), secret) {
			t.Fatal("model setup error exposed sensitive fixture payload")
		}
	}
	var raw *acp.RequestError
	if errors.As(err, &raw) {
		t.Fatal("model setup error retained raw RPC payload")
	}
}

func TestSessionModelConfigOptInUsesExactSessionCatalog(t *testing.T) {
	for _, method := range []string{"session/new", "session/resume", "session/load"} {
		for _, layout := range []struct {
			name, id, value string
			grouped         bool
		}{
			{"grouped", "model", opaqueModelConfigValue, true},
			{"ungrouped", "_model-choice", ` [ "synthetic-private-provider", "synthetic-private-model" ] `, false},
		} {
			t.Run(method+"/"+layout.name, func(t *testing.T) {
				other := modelConfigSelectFixture("mode", "native", false, layout.value)
				selector := modelConfigSelectFixture(layout.id, "native", layout.grouped, "native", layout.value)
				responses := modelConfigOpenFixture(method, []any{other, selector})
				responses["session/set_config_option"] = []any{map[string]any{"configOptions": []any{
					other, modelConfigSelectFixture(layout.id, layout.value, layout.grouped, "native", layout.value),
				}}}
				cfg, record := scriptedConfig(t, responses)
				cfg.Model, cfg.ModelConfigID = layout.value, layout.id
				cfg.SessionMode = "plan"
				s := modelConfigSession(t, cfg, method)
				if err := s.Send("configured task", nil, nil); err != nil {
					t.Fatal(err)
				}
				events := acptest.Turn(t, s)
				last := events[len(events)-1]
				if last.Type != agentruntime.EventResult || last.Content != "answer:configured task" {
					t.Fatalf("configured turn = %#v", last)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				sid := "new-config-session"
				if method != "session/new" {
					sid = "restored-config-session"
				}
				if s.CurrentSessionID() != sid {
					t.Fatalf("session ID = %q, want %q", s.CurrentSessionID(), sid)
				}
				counts := requestCounts(t, record)
				if counts[method] != 1 || counts["session/set_config_option"] != 1 || counts["session/set_model"] != 0 || counts["session/prompt"] != 1 || counts["session/set_mode"] != 1 {
					t.Fatalf("model config requests = %v", counts)
				}
				for _, otherMethod := range []string{"session/new", "session/resume", "session/load"} {
					if otherMethod != method && counts[otherMethod] != 0 {
						t.Fatalf("used another session's catalog: %v", counts)
					}
				}
				configured, modeSet := false, false
				for _, message := range acptest.Read(t, record) {
					switch message.Method {
					case "session/set_config_option":
						want := map[string]any{"configId": layout.id, "sessionId": sid, "value": layout.value}
						if !reflect.DeepEqual(message.Params, want) {
							t.Fatalf("config request = %#v, want %#v", message.Params, want)
						}
						configured = true
					case "session/set_mode":
						if !configured || message.Params["sessionId"] != sid || message.Params["modeId"] != "plan" {
							t.Fatalf("independent mode request = %#v", message.Params)
						}
						modeSet = true
					case "session/prompt":
						if !configured || !modeSet || message.Params["sessionId"] != sid {
							t.Fatal("prompt preceded model/mode setup or used another session")
						}
					}
				}
			})
		}
	}
}

func TestSessionModelConfigEmptyModelPreservesSelection(t *testing.T) {
	for _, method := range []string{"session/new", "session/resume", "session/load"} {
		for _, configID := range []string{"", "model"} {
			t.Run(method+"/config="+configID, func(t *testing.T) {
				cfg, record := scriptedConfig(t, modelConfigOpenFixture(method, []any{
					map[string]any{"id": "model", "type": "boolean", "name": "Not a selector", "currentValue": true},
				}))
				cfg.ModelConfigID, cfg.SessionMode = configID, "plan"
				s := modelConfigSession(t, cfg, method)
				if err := s.Send("native selection", nil, nil); err != nil {
					t.Fatal(err)
				}
				acptest.Turn(t, s)
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				counts := requestCounts(t, record)
				if counts["session/set_model"] != 0 || counts["session/set_config_option"] != 0 || counts["session/set_mode"] != 1 || counts["session/prompt"] != 1 {
					t.Fatalf("empty model altered selection or blocked mode: %v", counts)
				}
			})
		}
	}
}

func TestSessionModelConfigEmptyOptInKeepsLegacyModelCall(t *testing.T) {
	for _, method := range []string{"session/new", "session/resume", "session/load"} {
		t.Run(method, func(t *testing.T) {
			cfg, record := scriptedConfig(t, modelConfigOpenFixture(method, nil))
			cfg.Model = opaqueModelConfigValue
			s := modelConfigSession(t, cfg, method)
			if err := s.Send("legacy task", nil, nil); err != nil {
				t.Fatal(err)
			}
			acptest.Turn(t, s)
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			counts := requestCounts(t, record)
			if counts["session/set_model"] != 1 || counts["session/set_config_option"] != 0 || counts["session/prompt"] != 1 {
				t.Fatalf("legacy model requests = %v", counts)
			}
			for _, message := range acptest.Read(t, record) {
				if message.Method == "session/set_model" {
					if message.Params["sessionId"] != s.CurrentSessionID() || message.Params["modelId"] != opaqueModelConfigValue {
						t.Fatalf("legacy model request = %#v", message.Params)
					}
				}
			}
		})
	}
}

func TestSessionModelConfigRejectsInvalidSetupBeforePrompt(t *testing.T) {
	valid := modelConfigSelectFixture("model", "native", true, opaqueModelConfigValue)
	confirmed := modelConfigSelectFixture("model", opaqueModelConfigValue, false, opaqueModelConfigValue)
	boolean := map[string]any{"id": "model", "type": "boolean", "name": "synthetic-private-toggle", "currentValue": true}
	unsupported := modelConfigSelectFixture("model", opaqueModelConfigValue, false, opaqueModelConfigValue)
	unsupported["type"] = "text"
	other := modelConfigSelectFixture("mode", opaqueModelConfigValue, false, opaqueModelConfigValue)
	for _, method := range []string{"session/new", "session/resume", "session/load"} {
		for _, tc := range []struct {
			name      string
			catalog   []any
			requested string
			returned  any
			setCalls  int
			code      int
		}{
			{name: "missing catalog"},
			{name: "missing target", catalog: []any{other}},
			{name: "duplicate target", catalog: []any{valid, other, confirmed}},
			{name: "duplicate mixed target", catalog: []any{valid, boolean}},
			{name: "nonselect target", catalog: []any{boolean}},
			{name: "unknown target type", catalog: []any{unsupported}},
			{name: "unadvertised value", catalog: []any{modelConfigSelectFixture("model", "native", false, "native")}},
			{name: "bare alias", catalog: []any{valid}, requested: "synthetic-private-model"},
			{name: "whitespace alias", catalog: []any{valid}, requested: " " + opaqueModelConfigValue + " "},
			{name: "reencoded alias", catalog: []any{valid}, requested: `["synthetic-private-provider", "synthetic-private-model"]`},
			{name: "trimmed alias", catalog: []any{modelConfigSelectFixture("model", "native", false, " "+opaqueModelConfigValue+" ")}},
			{name: "RPC rejection", catalog: []any{valid}, setCalls: 1, code: -32602},
			{name: "null response", catalog: []any{valid}, setCalls: 1},
			{name: "missing returned catalog", catalog: []any{valid}, setCalls: 1, returned: map[string]any{}},
			{name: "missing returned target", catalog: []any{valid}, setCalls: 1, returned: map[string]any{"configOptions": []any{other}}},
			{name: "mismatched returned value", catalog: []any{valid}, setCalls: 1, returned: map[string]any{"configOptions": []any{valid}}},
			{name: "reencoded returned value", catalog: []any{valid}, setCalls: 1, returned: map[string]any{"configOptions": []any{modelConfigSelectFixture("model", `["synthetic-private-provider", "synthetic-private-model"]`, false, opaqueModelConfigValue)}}},
			{name: "whitespace returned value", catalog: []any{valid}, setCalls: 1, returned: map[string]any{"configOptions": []any{modelConfigSelectFixture("model", " "+opaqueModelConfigValue+" ", false, opaqueModelConfigValue)}}},
			{name: "duplicate returned target", catalog: []any{valid}, setCalls: 1, returned: map[string]any{"configOptions": []any{confirmed, other, valid}}},
			{name: "duplicate mixed returned target", catalog: []any{valid}, setCalls: 1, returned: map[string]any{"configOptions": []any{confirmed, boolean}}},
			{name: "nonselect returned target", catalog: []any{valid}, setCalls: 1, returned: map[string]any{"configOptions": []any{boolean}}},
			{name: "unknown returned target type", catalog: []any{valid}, setCalls: 1, returned: map[string]any{"configOptions": []any{unsupported}}},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				faults := map[string][]acptest.Fault{}
				if tc.code != 0 {
					faults["session/set_config_option"] = []acptest.Fault{{Code: tc.code}}
				}
				cfg, record := faultConfig(t, faults)
				responses := modelConfigOpenFixture(method, tc.catalog)
				responses["session/set_config_option"] = []any{tc.returned}
				cfg = withScriptedResponses(t, cfg, responses)
				cfg.Model, cfg.ModelConfigID, cfg.SessionMode = opaqueModelConfigValue, "model", "plan"
				if tc.requested != "" {
					cfg.Model = tc.requested
				}
				s := modelConfigSession(t, cfg, method)
				err := s.Send("must not execute", nil, nil)
				if err == nil {
					acptest.Turn(t, s)
				}
				assertModelConfigFailure(t, err, cfg, method)
				if tc.code != 0 {
					var safe *RequestError
					if !errors.As(err, &safe) || safe.Method != "session/set_config_option" || safe.Code != tc.code || safe.Kind != "rejected" {
						t.Fatalf("RPC rejection = %v", err)
					}
				}
				counts := requestCounts(t, record)
				if counts["launch"] != 1 || counts["initialize"] != 1 || counts[method] != 1 || counts["session/set_config_option"] != tc.setCalls || counts["session/set_model"] != 0 || counts["session/set_mode"] != 0 || counts["session/prompt"] != 0 {
					t.Fatalf("failed model setup requests = %v", counts)
				}
			})
		}
	}
}

func TestSessionModelConfigTimeoutUsesCallerContext(t *testing.T) {
	for _, method := range []string{"session/new", "session/resume", "session/load"} {
		t.Run(method, func(t *testing.T) {
			cfg, record := faultConfig(t, map[string][]acptest.Fault{"session/set_config_option": {{DelayMS: 5000}}})
			cfg = withScriptedResponses(t, cfg, modelConfigOpenFixture(method, []any{
				modelConfigSelectFixture("model", "native", true, opaqueModelConfigValue),
			}))
			cfg.Model, cfg.ModelConfigID = opaqueModelConfigValue, "model"
			s := modelConfigSession(t, cfg, method)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			started := time.Now()
			err := s.SendWithProgress(ctx, "must not execute", nil, nil, nil)
			if err == nil {
				acptest.Turn(t, s)
			}
			assertModelConfigFailure(t, err, cfg, method)
			var safe *RequestError
			if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &safe) || safe.Kind != "timeout" || safe.Method != "session/set_config_option" {
				t.Fatalf("model config timeout = %v", err)
			}
			if elapsed := time.Since(started); elapsed > 3*time.Second {
				t.Fatalf("caller timeout was not bounded: %v", elapsed)
			}
			counts := requestCounts(t, record)
			if counts["initialize"] != 1 || counts[method] != 1 || counts["session/set_config_option"] != 1 || counts["session/set_model"] != 0 || counts["session/prompt"] != 0 {
				t.Fatalf("timed out setup requests = %v", counts)
			}
		})
	}
}

func TestSessionSetupErrorsNeverReachPrompt(t *testing.T) {
	for _, method := range []string{"initialize", "session/new", "session/load", "session/resume", "session/set_model", "session/set_mode"} {
		t.Run(method, func(t *testing.T) {
			cfg, record := testConfig(t)
			cfg.Env = append(cfg.Env, "ACP_TEST_ERROR_METHOD="+method)
			cfg.Model, cfg.SessionMode = "synthetic/model", "plan"
			resume := ""
			if method == "session/load" || method == "session/resume" {
				resume = "existing"
			}
			if method == "session/resume" {
				cfg.Env = append(cfg.Env, "ACP_TEST_RESUME_ONLY=1")
			}
			s, err := NewSession(t.Context(), cfg, resume)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			err = s.Send("must not execute", nil, nil)
			if err == nil || strings.Contains(err.Error(), "synthetic-private") {
				t.Fatalf("setup error = %v", err)
			}
			for _, m := range acptest.Read(t, record) {
				if m.Method == "session/prompt" {
					t.Fatal("failed setup reached prompt")
				}
			}
		})
	}
}

func TestSessionRejectsMissingCapabilitiesAndIdentity(t *testing.T) {
	for _, test := range []struct {
		name, resume string
		responses    map[string][]any
	}{
		{"unsupported restore", "existing", map[string][]any{"initialize": {map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{}}}}},
		{"empty identity", "", map[string][]any{"session/new": {map[string]any{"sessionId": ""}}}},
		{"wrong protocol", "", map[string][]any{"initialize": {map[string]any{"protocolVersion": 999, "agentCapabilities": map[string]any{}}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg, record := scriptedConfig(t, test.responses)
			s, err := NewSession(t.Context(), cfg, test.resume)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := s.Send("must not execute", nil, nil); err == nil {
				t.Fatal("invalid session accepted")
			}
			for _, m := range acptest.Read(t, record) {
				if m.Method == "session/prompt" {
					t.Fatal("invalid session executed")
				}
			}
		})
	}
}

func TestSessionAttachmentUsageAndControlContract(t *testing.T) {
	cfg, record := scriptedConfig(t, map[string][]any{
		"initialize":     {map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{"promptCapabilities": map[string]any{"image": true}, "sessionCapabilities": map[string]any{"close": map[string]any{}}}}},
		"session/prompt": {map[string]any{"stopReason": "end_turn", "usage": map[string]any{"inputTokens": 30, "outputTokens": 7, "totalTokens": 37, "cachedReadTokens": 11, "cachedWriteTokens": 5}}},
	})
	cfg.SystemPrompt = "BRIDGE CONTRACT"
	cfg.Model, cfg.SessionMode = "synthetic/model", "plan"
	s, err := NewSession(nil, cfg, agentruntime.ContinueSession)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.PID() != 0 {
		t.Fatal("session eagerly started")
	}
	if err := s.Interrupt(); err != nil {
		t.Fatal(err)
	}
	if _, active := s.CaptureTurnInterrupt(); active {
		t.Fatal("new session has active turn")
	}
	if err := s.RespondPermission("missing", agentruntime.PermissionResult{}); err == nil {
		t.Fatal("unstarted permission accepted")
	}
	if err := s.SetLaunchName("synthetic"); err != nil {
		t.Fatal(err)
	}
	for _, image := range []agentruntime.ImageAttachment{{MimeType: "image/png"}, {Data: []byte{1}}} {
		if err := s.Send("invalid", []agentruntime.ImageAttachment{image}, nil); err == nil {
			t.Fatal("invalid image accepted")
		}
	}
	if err := s.Send("request", []agentruntime.ImageAttachment{{Data: []byte{1}, MimeType: "image/png"}}, []agentruntime.FileAttachment{{FileName: "input.txt", Data: []byte("attachment fact")}}); err != nil {
		t.Fatal(err)
	}
	events := acptest.Turn(t, s)
	last := events[len(events)-1]
	if last.Type != agentruntime.EventResult || last.CacheReadInputTokens != 11 || last.CacheCreationInputTokens != 5 {
		t.Fatalf("usage = %#v", last)
	}
	if s.PID() <= 0 {
		t.Fatal("running process has no PID")
	}
	if err := s.SetLaunchName("too late"); err == nil {
		t.Fatal("renamed started session")
	}
	if err := s.RespondPermission("missing", agentruntime.PermissionResult{}); err == nil {
		t.Fatal("unknown permission accepted")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	prompts, closed := 0, 0
	for _, m := range acptest.Read(t, record) {
		if m.Method == "session/close" {
			closed++
		}
		if m.Method == "session/prompt" {
			prompts++
			blocks := m.Params["prompt"].([]any)
			text := blocks[0].(map[string]any)["text"].(string)
			if !strings.Contains(text, "BRIDGE CONTRACT") || !strings.Contains(text, "input.txt") || len(blocks) != 2 {
				t.Fatalf("attachment prompt = %#v", blocks)
			}
		}
	}
	if prompts != 1 || closed != 1 {
		t.Fatalf("prompt/close counts = %d/%d", prompts, closed)
	}
}

func TestSessionRejectsInvalidStartupAndUnsupportedImages(t *testing.T) {
	cfg, _ := testConfig(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := NewSession(ctx, cfg, ""); err == nil {
		t.Fatal("canceled owner accepted")
	}
	if _, err := NewSession(t.Context(), Config{}, ""); err == nil {
		t.Fatal("missing command accepted")
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg.WorkDir = filepath.Join(file, "child")
	if _, err := NewSession(t.Context(), cfg, ""); err == nil {
		t.Fatal("invalid directory accepted")
	}
	cfg, _ = scriptedConfig(t, map[string][]any{"initialize": {map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{}}}})
	s, err := NewSession(t.Context(), cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Send("image", []agentruntime.ImageAttachment{{Data: []byte{1}, MimeType: "image/png"}}, nil); err == nil {
		t.Fatal("unsupported image accepted")
	}
}

func TestListSessionsPaginationAndInvalidProviders(t *testing.T) {
	for _, scenario := range []string{"pages", "repeated cursor", "page limit", "unsupported", "rpc failure", "missing command"} {
		t.Run(scenario, func(t *testing.T) {
			cfg, record := testConfig(t)
			responses := map[string][]any{}
			cwd, err := CanonicalWorkDir(cfg.WorkDir)
			if err != nil {
				t.Fatal(err)
			}
			row := map[string]any{"sessionId": "listed", "cwd": cwd, "title": " Synthetic ", "updatedAt": "2026-09-09T00:00:00Z"}
			page := func(cursor string) any { return map[string]any{"sessions": []any{row}, "nextCursor": cursor} }
			switch scenario {
			case "pages":
				responses["session/list"] = []any{page("second"), page("")}
			case "repeated cursor":
				responses["session/list"] = []any{page("same"), page("same")}
			case "page limit":
				for i := range maxSessionPages {
					responses["session/list"] = append(responses["session/list"], page(time.Unix(int64(i), 0).String()))
				}
			case "unsupported":
				responses["initialize"] = []any{map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{}}}
			case "rpc failure":
				cfg.Env = append(cfg.Env, "ACP_TEST_ERROR_METHOD=session/list")
			case "missing command":
				cfg.Command = filepath.Join(t.TempDir(), "missing")
			}
			data, err := json.Marshal(responses)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(cfg.WorkDir, "responses.json")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			cfg.Env = append(cfg.Env, "ACP_TEST_RESPONSES_FILE="+path)
			sessions, err := ListSessions(t.Context(), cfg)
			if scenario == "pages" {
				if err != nil || len(sessions) != 1 || sessions[0].Title != "Synthetic" || sessions[0].ModifiedAt.IsZero() {
					t.Fatalf("pagination = %#v, %v", sessions, err)
				}
			} else if err == nil {
				t.Fatal("invalid listing accepted")
			}
			if scenario != "missing command" {
				for _, m := range acptest.Read(t, record) {
					if m.Method == "session/prompt" || m.Method == "session/new" {
						t.Fatal("listing created/executed session")
					}
				}
			}
		})
	}
}
