package deepseek

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/acptest"
)

func TestACPServer(t *testing.T) {
	if os.Getenv("ACP_TEST_CAPTURE_ENV") == "1" && strings.Contains(strings.Join(os.Args, " "), acptest.Marker) {
		values := map[string]any{}
		for _, key := range []string{"DSH_HOME", "ACP_SNAPSHOT_BASE", "ACP_REMOVE_ME", "ACP_EMPTY", "ACP_TEST_ENV", "CC_STAND_SUBSCRIPTION_ID"} {
			if value, present := os.LookupEnv(key); present {
				values[key] = value
			}
		}
		f, err := os.OpenFile(os.Getenv("CC_STAND_ACP_RECORD"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		err = json.NewEncoder(f).Encode(acptest.Message{Method: "snapshot", Params: values})
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			t.Fatalf("record synthetic environment: %v/%v", err, closeErr)
		}
	}
	acptest.Run()
}

func testAgent(t *testing.T, opts map[string]any) (agentruntime.Agent, string) {
	t.Helper()
	root := t.TempDir()
	record := filepath.Join(root, "requests.jsonl")
	options := map[string]any{"dsh_bin": acptest.Binary(t, root, "dsh"), "work_dir": root}
	for key, value := range opts {
		options[key] = value
	}
	a, err := agentruntime.DefaultRegistry.Create("deepseek", options)
	if err != nil {
		t.Fatal(err)
	}
	a.(agentruntime.SessionEnvInjector).SetSessionEnv([]string{"CC_STAND_ACP_RECORD=" + record, "DEEPSEEK_API_KEY"})
	return a, record
}

func startSession(t *testing.T, a agentruntime.Agent, id string) agentruntime.AgentSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	session, err := a.StartSession(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := session.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return session
}

func turn(t *testing.T, session agentruntime.AgentSession, prompt string) []agentruntime.Event {
	t.Helper()
	if err := session.Send(prompt, nil, nil); err != nil {
		t.Fatal(err)
	}
	events := acptest.Turn(t, session)
	last := events[len(events)-1]
	if last.Type != agentruntime.EventResult || !last.Done {
		t.Fatalf("terminal event = %#v", last)
	}
	return events
}

func script(t *testing.T, responses map[string]any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "responses.json")
	data, err := json.Marshal(responses)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func modelReply(id, current, opaque string) map[string]any {
	return map[string]any{"sessionId": id, "configOptions": []any{map[string]any{
		"id": "model", "name": "Model", "type": "select", "category": "model", "currentValue": current,
		"options": []any{map[string]any{"group": "official", "name": "Official", "options": []any{
			map[string]any{"value": "default", "name": "Native default"},
			map[string]any{"value": opaque, "name": "DeepSeek opaque"},
		}}},
	}}}
}

func requestsFor(t *testing.T, record, method string) []acptest.Message {
	t.Helper()
	var requests []acptest.Message
	for _, request := range acptest.Read(t, record) {
		if request.Method == method {
			requests = append(requests, request)
		}
	}
	return requests
}

func assertNativeArgs(t *testing.T, record string) {
	t.Helper()
	for _, request := range requestsFor(t, record, "launch") {
		args := request.Params["args"].([]any)
		for index, arg := range args {
			if arg == acptest.Marker {
				if !reflect.DeepEqual(args[index+1:], []any{"--profile", "acp"}) {
					t.Fatalf("native argv = %v", args[index+1:])
				}
				break
			}
		}
	}
}

func TestSessionIdentityAndBridgePromptPerConnection(t *testing.T) {
	const opaque = ` ["deepseek-official", "opaque/model"] `
	for _, restore := range []string{"session/resume", "session/load"} {
		t.Run(restore, func(t *testing.T) {
			root := t.TempDir()
			canonical, err := filepath.EvalSymlinks(root)
			if err != nil {
				t.Fatal(err)
			}
			alias := filepath.Join(t.TempDir(), "workspace-link")
			if err := os.Symlink(root, alias); err != nil {
				t.Fatal(err)
			}
			a, record := testAgent(t, map[string]any{"work_dir": alias, "model": opaque, "system_prompt": "BRIDGE CONTRACT\nraw"})
			responses := script(t, map[string]any{
				"session/new":               []any{modelReply("acp-test-session", "default", opaque)},
				restore:                     []any{modelReply("acp-test-session", "default", opaque)},
				"session/set_config_option": []any{modelReply("acp-test-session", opaque, opaque)},
			})
			env := []string{"CC_STAND_ACP_RECORD=" + record, "ACP_TEST_RESPONSES_FILE=" + responses, "DEEPSEEK_API_KEY"}
			if restore == "session/resume" {
				env = append(env, "ACP_TEST_RESUME_SUPPORTED=1")
			}
			a.(agentruntime.SessionEnvInjector).SetSessionEnv(env)
			session := startSession(t, a, "")
			for _, prompt := range []string{"first", "second"} {
				turn(t, session, prompt)
			}
			id := session.CurrentSessionID()
			if id != "acp-test-session" {
				t.Fatalf("native identity = %q", id)
			}
			if err := session.Close(); err != nil {
				t.Fatal(err)
			}
			resumed := startSession(t, a, id)
			for _, prompt := range []string{"third", "fourth"} {
				turn(t, resumed, prompt)
			}
			if resumed.CurrentSessionID() != id {
				t.Fatal("resume replaced native identity")
			}
			assertNativeArgs(t, record)
			if len(requestsFor(t, record, "launch")) != 2 || len(requestsFor(t, record, "session/new")) != 1 || len(requestsFor(t, record, restore)) != 1 {
				t.Fatal("multi-turn sessions did not reuse the connection and native ID")
			}
			var prompts []string
			modelReady := false
			for _, request := range acptest.Read(t, record) {
				switch request.Method {
				case "launch":
					modelReady = false
					if request.Params["cwd"] != canonical {
						t.Fatalf("child cwd = %v, want %s", request.Params["cwd"], canonical)
					}
				case "initialize":
					caps := request.Params["clientCapabilities"].(map[string]any)
					if _, exists := caps["_meta"]; exists {
						t.Fatal("provider-specific client metadata was added")
					}
				case "session/new", "session/resume", "session/load":
					if request.Params["cwd"] != canonical || request.Params["_meta"] != nil {
						t.Fatalf("session setup = %#v", request.Params)
					}
					if request.Method != "session/new" && request.Params["sessionId"] != id {
						t.Fatal("restore did not use the stored native ID")
					}
				case "session/set_config_option":
					if request.Params["configId"] != "model" || request.Params["value"] != opaque || request.Params["sessionId"] != id {
						t.Fatalf("raw model config = %#v", request.Params)
					}
					modelReady = true
				case "session/set_model", "session/set_mode":
					t.Fatalf("unexpected legacy/provider setting: %s", request.Method)
				case "session/prompt":
					if !modelReady || request.Params["sessionId"] != id || request.Params["_meta"] != nil {
						t.Fatalf("prompt before raw model selection or wrong identity: %#v", request.Params)
					}
					prompts = append(prompts, request.Params["prompt"].([]any)[0].(map[string]any)["text"].(string))
				}
			}
			want := []string{"BRIDGE CONTRACT\nraw\n\nfirst", "second", "BRIDGE CONTRACT\nraw\n\nthird", "fourth"}
			if !reflect.DeepEqual(prompts, want) || len(requestsFor(t, record, "session/set_config_option")) != 2 {
				t.Fatalf("bridge prompt carriage = %q", prompts)
			}
		})
	}
}

func TestPermissionPolicyIsConservativeUnlessExplicitBypass(t *testing.T) {
	for _, mode := range []string{"", "default", "auto", "unknown", "  DEFAULT  ", "yolo", " YOLO ", "bypass", "bypassPermissions", "dangerously-skip-permissions", "force"} {
		t.Run(fmt.Sprintf("mode=%q", mode), func(t *testing.T) {
			a, record := testAgent(t, map[string]any{"mode": mode})
			session := startSession(t, a, "")
			if err := session.Send("PERMISSION", nil, nil); err != nil {
				t.Fatal(err)
			}
			explicitBypass := mode == "yolo" || mode == " YOLO " || mode == "bypass" || mode == "bypassPermissions" || mode == "dangerously-skip-permissions" || mode == "force"
			if explicitBypass {
				events := acptest.Turn(t, session)
				if events[len(events)-1].Content != "once" {
					t.Fatal("bypass did not prefer allow_once over earlier allow_always")
				}
				for _, event := range events {
					if event.Type == agentruntime.EventPermissionRequest {
						t.Fatal("explicit bypass unexpectedly waited for permission")
					}
				}
			} else {
				event := nextEvent(t, session)
				if event.Type != agentruntime.EventPermissionRequest || event.RequestID == "" {
					t.Fatalf("default mode auto-approved instead of requesting permission: %#v", event)
				}
				select {
				case event := <-session.Events():
					t.Fatalf("turn continued before permission response: %#v", event)
				default:
				}
				if err := session.RespondPermission(event.RequestID, agentruntime.PermissionResult{Behavior: "deny"}); err != nil {
					t.Fatal(err)
				}
				acptest.Turn(t, session)
				responses := requestsFor(t, record, "")
				if len(responses) != 1 || responses[0].Result["outcome"].(map[string]any)["outcome"] != "cancelled" {
					t.Fatalf("denied permission outcome = %#v", responses)
				}
			}
			if len(requestsFor(t, record, "session/set_mode")) != 0 {
				t.Fatal("local permission policy invoked provider set_mode")
			}
		})
	}
}

func nextEvent(t *testing.T, session agentruntime.AgentSession) agentruntime.Event {
	t.Helper()
	select {
	case event, ok := <-session.Events():
		if !ok {
			t.Fatal("events closed unexpectedly")
		}
		return event
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for ACP event")
		return agentruntime.Event{}
	}
}

func TestToolPairSurvivesProviderErrors(t *testing.T) {
	for _, failure := range []bool{false, true} {
		t.Run(fmt.Sprint("failure=", failure), func(t *testing.T) {
			a, record := testAgent(t, nil)
			if failure {
				faults := script(t, map[string]any{"session/prompt": []acptest.Fault{{Code: 500, ToolStatus: "failed"}}})
				a.(agentruntime.SessionEnvInjector).SetSessionEnv([]string{"CC_STAND_ACP_RECORD=" + record, "ACP_TEST_FAULTS_FILE=" + faults, "DEEPSEEK_API_KEY"})
			}
			session := startSession(t, a, "")
			if err := session.Send("TOOLS", nil, nil); err != nil {
				t.Fatal(err)
			}
			events := acptest.Turn(t, session)
			var uses, results []agentruntime.Event
			for _, event := range events {
				if event.Type == agentruntime.EventToolUse {
					uses = append(uses, event)
				}
				if event.Type == agentruntime.EventToolResult {
					results = append(results, event)
				}
			}
			if len(uses) != 1 || len(results) != 1 || uses[0].ToolCallID == "" || uses[0].ToolCallID != results[0].ToolCallID {
				t.Fatalf("tool pair = %#v/%#v", uses, results)
			}
			last := events[len(events)-1]
			if failure {
				if results[0].ToolStatus != "failed" || last.Type != agentruntime.EventError || last.Error == nil {
					t.Fatalf("failed tool and terminal = %#v/%#v", results[0], last)
				}
				if strings.Contains(last.Error.Error(), "synthetic-private") {
					t.Fatal("raw provider error escaped to runtime")
				}
			} else if uses[0].ToolInputRaw["command"] != "go test" || results[0].ToolResult != "passed" || last.Type != agentruntime.EventResult {
				t.Fatalf("successful tool pair = %#v/%#v", uses[0], results[0])
			}
		})
	}
}

func TestCancelPreservesSameSessionForNextTurnAndClose(t *testing.T) {
	a, record := testAgent(t, map[string]any{"system_prompt": "BRIDGE CONTRACT"})
	session := startSession(t, a, "")
	if err := session.Send("WAIT", nil, nil); err != nil {
		t.Fatal(err)
	}
	if event := nextEvent(t, session); event.Type != agentruntime.EventText || event.Content != "waiting" {
		t.Fatalf("waiting turn = %#v", event)
	}
	id := session.CurrentSessionID()
	if err := session.(agentruntime.Interruptible).Interrupt(); err != nil {
		t.Fatal(err)
	}
	events := acptest.Turn(t, session)
	last := events[len(events)-1]
	if last.Type != agentruntime.EventError || last.Error == nil || last.SessionID != id {
		t.Fatalf("cancel terminal = %#v", last)
	}
	if err := a.Stop(); err != nil || !session.Alive() {
		t.Fatal("agent Stop must not tear down caller-owned sessions")
	}
	events = turn(t, session, "after cancel")
	if session.CurrentSessionID() != id || events[len(events)-1].Content != "answer:after cancel" {
		t.Fatal("cancelled turn contaminated or replaced the next turn")
	}
	if len(requestsFor(t, record, "launch")) != 1 || len(requestsFor(t, record, "session/cancel")) != 1 {
		t.Fatal("responsive cancel unexpectedly rebuilt the connection")
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	if session.Alive() || session.Send("closed", nil, nil) == nil {
		t.Fatal("closed session still accepts turns")
	}
	select {
	case event, ok := <-session.Events():
		if ok {
			t.Fatalf("extra event after terminal and Close: %#v", event)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not close events")
	}
}

func TestSessionListPaginatesExactCwdAndKeepsUnknown(t *testing.T) {
	root := t.TempDir()
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	a, record := testAgent(t, map[string]any{"work_dir": root})
	responses := script(t, map[string]any{"session/list": []any{
		map[string]any{"sessions": []any{
			map[string]any{"sessionId": "first", "cwd": canonical},
			map[string]any{"sessionId": "wrong", "cwd": filepath.Join(canonical, "nested")},
			map[string]any{"sessionId": "missing", "cwd": ""},
		}, "nextCursor": "page-two"},
		map[string]any{"sessions": []any{
			map[string]any{"sessionId": "first", "cwd": canonical},
			map[string]any{"sessionId": "second", "cwd": canonical},
		}},
	}})
	a.(agentruntime.SessionEnvInjector).SetSessionEnv([]string{"CC_STAND_ACP_RECORD=" + record, "ACP_TEST_RESPONSES_FILE=" + responses, "DEEPSEEK_API_KEY"})
	sessions, err := a.ListSessions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 || sessions[0].ID != "first" || sessions[1].ID != "second" {
		t.Fatalf("scoped catalog = %#v", sessions)
	}
	for _, session := range sessions {
		if session.CWD != canonical || session.Status != agentruntime.AgentSessionStatusUnknown || !session.Resumable {
			t.Fatalf("catalog invented runtime state: %#v", session)
		}
	}
	pages := requestsFor(t, record, "session/list")
	if len(pages) != 2 || pages[0].Params["cwd"] != canonical || pages[1].Params["cursor"] != "page-two" {
		t.Fatalf("pagination = %#v", pages)
	}
	assertNativeArgs(t, record)
	if len(requestsFor(t, record, "session/new")) != 0 || len(requestsFor(t, record, "session/prompt")) != 0 {
		t.Fatal("session discovery created or prompted a session")
	}
}

func TestUnverifiedCapabilitiesAreNotAdvertised(t *testing.T) {
	a, _ := testAgent(t, nil)
	if _, ok := a.(agentruntime.StartBoundSessionEnv); !ok {
		t.Fatal("bridge cannot identify start-bound environment")
	}
	for _, capability := range []any{
		(*agentruntime.ExternalSessionDiscoverer)(nil), (*agentruntime.SessionForker)(nil),
		(*agentruntime.ToollessSessionStarter)(nil), (*agentruntime.StructuredToollessSessionStarter)(nil),
		(*agentruntime.SessionRotatable)(nil), (*agentruntime.SessionDeleter)(nil),
		(*interface{ ProjectMemoryFile() string })(nil),
	} {
		if reflect.TypeOf(a).Implements(reflect.TypeOf(capability).Elem()) {
			t.Fatalf("agent advertises unverified %T", capability)
		}
	}
	session := startSession(t, a, "")
	for _, capability := range []any{
		(*agentruntime.TurnSteerer)(nil), (*agentruntime.TurnSteerCapturer)(nil),
		(*agentruntime.SessionNamer)(nil), (*agentruntime.ContextUsageReporter)(nil),
		(*agentruntime.StatelessTurnSession)(nil), (*agentruntime.TokenUsageSnapshotter)(nil),
	} {
		if reflect.TypeOf(session).Implements(reflect.TypeOf(capability).Elem()) {
			t.Fatalf("session advertises unverified %T", capability)
		}
	}
}
