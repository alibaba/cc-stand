// Package acptest supplies a subprocess fake for ACP adapter contract tests.
package acptest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

const Marker = "cc-stand-acp-test-server"

// Broken fixtures must fail the subprocess, not imitate successful agent work.
func require(err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "acptest: %v\n", err)
		os.Exit(2)
	}
}

type Message struct {
	ID     any            `json:"id"`
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
	Result map[string]any `json:"result"`
}

// Fault is a synthetic response fault, indexed across child restarts using the
// request record. It never reads or records real provider configuration.
type Fault struct {
	Code       int    `json:"code,omitempty"`
	Disconnect bool   `json:"disconnect,omitempty"`
	DelayMS    int    `json:"delay_ms,omitempty"`
	ToolStatus string `json:"tool_status,omitempty"`
	Bare       bool   `json:"bare,omitempty"`
	RawLine    string `json:"raw_line,omitempty"`
}

// Run is called from a TestACPServer function in each adapter package. The
// ordinary test invocation returns immediately; the helper subprocess serves
// JSON-RPC over its real stdin/stdout pipes.
func Run() {
	if !strings.Contains(strings.Join(os.Args, " "), Marker) {
		return
	}
	defer os.Exit(0)
	record := func(m Message) {
		if path := os.Getenv("CC_STAND_ACP_RECORD"); path != "" {
			f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			require(err)
			require(json.NewEncoder(f).Encode(m))
			require(f.Close())
		}
	}
	cwd, err := os.Getwd()
	require(err)
	record(Message{Method: "launch", Params: map[string]any{"cwd": cwd, "args": os.Args, "testEnv": os.Getenv("ACP_TEST_ENV")}})
	if serveGatewayCLI(record) {
		return
	}
	if path := os.Getenv("HERMES_ENV_FILE"); path != "" {
		// Only synthetic probe values, never an inherited environment dump.
		data := "HERMES_ENV_FILE=" + path + "\n"
		if value, ok := os.LookupEnv("HERMES_TEST_SECRET"); ok {
			data += "HERMES_TEST_SECRET=" + value
		}
		require(os.WriteFile(path, []byte(data), 0o600))
	}
	// Optional scripted responses exercise negative/paginated protocol replies.
	responses := map[string][]json.RawMessage{}
	if path := os.Getenv("ACP_TEST_RESPONSES_FILE"); path != "" {
		data, err := os.ReadFile(path)
		require(err)
		require(json.Unmarshal(data, &responses))
	}
	faults := map[string][]Fault{}
	counts := map[string]int{}
	if path := os.Getenv("ACP_TEST_FAULTS_FILE"); path != "" {
		data, err := os.ReadFile(path)
		require(err)
		require(json.Unmarshal(data, &faults))
		f, err := os.Open(os.Getenv("CC_STAND_ACP_RECORD"))
		require(err)
		dec := json.NewDecoder(f)
		for {
			var previous Message
			err := dec.Decode(&previous)
			if err == io.EOF {
				break
			}
			require(err)
			counts[previous.Method]++
		}
		require(f.Close())
	}
	encoder, decoder := json.NewEncoder(os.Stdout), json.NewDecoder(os.Stdin)
	result := func(id any, value any) {
		_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": value})
	}
	update := func(sid string, value map[string]any) {
		_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": value}})
	}
	text := func(sid, value string) {
		update(sid, map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": value}})
	}
	finish := func(id any, reason string) {
		result(id, map[string]any{"stopReason": reason, "usage": map[string]any{"inputTokens": 30, "outputTokens": 7, "totalTokens": 37}})
	}
	var waiting any
	for {
		var m Message
		if decoder.Decode(&m) != nil {
			return
		}
		record(m)
		sid, _ := m.Params["sessionId"].(string)
		index := counts[m.Method]
		counts[m.Method]++
		if sequence := faults[m.Method]; index < len(sequence) {
			fault := sequence[index]
			if fault.RawLine != "" {
				_, err := fmt.Fprintln(os.Stdout, fault.RawLine)
				require(err)
				continue
			}
			if fault.DelayMS > 0 {
				time.Sleep(time.Duration(fault.DelayMS) * time.Millisecond)
			}
			if fault.ToolStatus != "" {
				update(sid, map[string]any{"sessionUpdate": "tool_call", "toolCallId": "before-error", "title": "todo list", "status": "pending"})
				update(sid, map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "before-error", "status": fault.ToolStatus, "rawOutput": "synthetic existing tool result"})
			}
			if fault.Disconnect {
				return
			}
			if fault.Code != 0 {
				payload := map[string]any{"code": fault.Code}
				if !fault.Bare {
					payload["message"] = "synthetic-private-error"
					payload["data"] = map[string]any{"token": "synthetic-private-token"}
				}
				require(encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": payload}))
				continue
			}
		}
		if method := os.Getenv("ACP_TEST_ERROR_METHOD"); method != "" && m.Method == method {
			_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32603, "message": "synthetic-private-provider-error", "data": map[string]any{"token": "synthetic-private-provider-token"}}})
			continue
		}
		if replies := responses[m.Method]; len(replies) > 0 {
			result(m.ID, replies[0])
			responses[m.Method] = replies[1:]
			continue
		}
		switch m.Method {
		case "initialize":
			if os.Getenv("ACP_TEST_INIT_TIMEOUT_ONCE") == "1" {
				f, err := os.OpenFile(os.Getenv("CC_STAND_ACP_RECORD")+".once", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
				if err == nil {
					_ = f.Close()
					time.Sleep(time.Second)
				}
			}
			caps := map[string]any{"loadSession": true, "sessionCapabilities": map[string]any{"list": map[string]any{}}, "promptCapabilities": map[string]any{"image": true}}
			if os.Getenv("ACP_TEST_RESUME_ONLY") == "1" || os.Getenv("ACP_TEST_RESUME_SUPPORTED") == "1" {
				caps["sessionCapabilities"].(map[string]any)["resume"] = map[string]any{}
				if os.Getenv("ACP_TEST_RESUME_ONLY") == "1" {
					caps["loadSession"] = false
				}
			}
			if os.Getenv("ACP_TEST_FORK_SUPPORTED") == "1" {
				caps["sessionCapabilities"].(map[string]any)["fork"] = map[string]any{}
			}
			result(m.ID, map[string]any{"protocolVersion": 1, "agentCapabilities": caps})
		case "session/new":
			result(m.ID, map[string]any{"sessionId": "acp-test-session"})
		case "session/fork":
			result(m.ID, map[string]any{"sessionId": "acp-test-forked-session"})
		case "session/load", "session/resume":
			text(sid, "historical replay must be discarded")
			if os.Getenv("ACP_TEST_NULL_RESTORE") == "1" {
				result(m.ID, nil)
			} else {
				result(m.ID, map[string]any{})
			}
		case "session/set_model", "session/set_mode", "session/close":
			result(m.ID, map[string]any{})
		case "session/list":
			result(m.ID, map[string]any{"sessions": []any{
				map[string]any{"sessionId": "listed", "cwd": m.Params["cwd"], "title": "ACP test"},
				map[string]any{"sessionId": "wrong-cwd", "cwd": filepath.Dir(cwd)},
				map[string]any{"sessionId": "no-cwd", "cwd": ""},
			}})
		case "session/prompt":
			blocks, _ := m.Params["prompt"].([]any)
			prompt := ""
			for _, block := range blocks {
				if b, ok := block.(map[string]any); ok {
					if s, ok := b["text"].(string); ok {
						prompt += s
					}
				}
			}
			switch {
			case strings.Contains(prompt, "FLOOD DISCONNECT"):
				for range 129 {
					text(sid, "queued update")
				}
				os.Exit(3)
			case strings.Contains(prompt, "WAIT"):
				waiting = m.ID
				text(sid, "waiting")
			case strings.Contains(prompt, "DISCONNECT"):
				os.Exit(3)
			case strings.Contains(prompt, "EMPTY REFUSAL"):
				finish(m.ID, "refusal")
			case strings.Contains(prompt, "REFUSAL TEXT"):
				text(sid, "refused with text")
				finish(m.ID, "refusal")
			case strings.Contains(prompt, "PERMISSION"):
				waiting = m.ID
				_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": "permission-1", "method": "session/request_permission", "params": map[string]any{
					"sessionId": sid, "toolCall": map[string]any{"toolCallId": "tool-1", "title": "Run tests"},
					"options": []any{map[string]any{"optionId": "always", "kind": "allow_always", "name": "Always"}, map[string]any{"optionId": "once", "kind": "allow_once", "name": "Once"}},
				}})
			default:
				if strings.Contains(prompt, "TOOLS") {
					update(sid, map[string]any{"sessionUpdate": "tool_call", "toolCallId": "tool-1", "title": "Run tests", "status": "pending", "rawInput": map[string]any{"command": "go test"}})
					update(sid, map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "tool-1", "status": "in_progress", "rawOutput": "partial"})
					for i := 0; i < 2; i++ {
						update(sid, map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "tool-1", "status": "completed", "rawOutput": "passed"})
					}
				}
				text(sid, "answer:"+prompt)
				finish(m.ID, "end_turn")
			}
		case "session/cancel":
			if waiting != nil {
				text(sid, "cancel tail")
				finish(waiting, "cancelled")
				waiting = nil
			}
		case "":
			if m.ID == "permission-1" && waiting != nil {
				outcome, _ := m.Result["outcome"].(map[string]any)
				text("acp-test-session", fmt.Sprint(outcome["optionId"]))
				finish(waiting, "end_turn")
				waiting = nil
			}
		default:
			_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32601, "message": "Method not found"}})
		}
	}
}

// The OpenClaw fake models an existing Gateway separately from each ACP
// subprocess. Stopping an ACP client must leave these durable sessions intact.
func serveGatewayCLI(record func(Message)) bool {
	for _, arg := range os.Args {
		if arg == "--version" {
			version := os.Getenv("ACP_TEST_CLI_VERSION")
			if version == "" {
				version = "2026.9.2"
			}
			fmt.Println("OpenClaw " + version)
			return true
		}
	}
	method := ""
	params := map[string]any{}
	for i, arg := range os.Args {
		if arg == "gateway" && i+2 < len(os.Args) && os.Args[i+1] == "call" {
			method = os.Args[i+2]
		}
		if arg == "--params" && i+1 < len(os.Args) {
			require(json.Unmarshal([]byte(os.Args[i+1]), &params))
		}
	}
	if method == "" {
		return false
	}
	record(Message{Method: "gateway/" + method, Params: params})
	statePath := os.Getenv("ACP_TEST_GATEWAY_STATE")
	state := map[string]map[string]any{}
	if data, err := os.ReadFile(statePath); err == nil {
		require(json.Unmarshal(data, &state))
		if state == nil {
			require(errors.New("Gateway state must be an object"))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		require(err)
	}
	var response any
	switch method {
	case "system-presence":
		version := os.Getenv("ACP_TEST_GATEWAY_VERSION")
		if version == "" {
			version = "2026.9.2"
		}
		response = []any{map[string]any{"mode": "gateway", "reason": "self", "version": version}}
	case "sessions.create":
		key := "agent:main:" + fmt.Sprint(params["key"])
		cwd := params["cwd"]
		if override := os.Getenv("ACP_TEST_GATEWAY_CWD"); override != "" {
			cwd = override
		}
		entry := map[string]any{"key": key, "spawnedCwd": cwd}
		state[key] = entry
		data, err := json.Marshal(state)
		require(err)
		require(os.WriteFile(statePath, data, 0o600))
		response = map[string]any{"ok": true, "key": key, "entry": entry, "runStarted": false}
	case "sessions.list":
		rows := []any{}
		for _, entry := range state {
			rows = append(rows, entry)
		}
		response = map[string]any{"sessions": rows}
	case "sessions.patch":
		response = map[string]any{"ok": true}
	default:
		os.Exit(2)
	}
	_ = json.NewEncoder(os.Stdout).Encode(response)
	return true
}

// Binary wraps the current Go test executable with a provider-shaped command.
func Binary(t *testing.T, dir, name string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("subprocess wrapper requires POSIX sh")
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	path := filepath.Join(dir, name)
	script := "#!/bin/sh\nexec " + quote(os.Args[0]) + " -test.run=^TestACPServer$ -- " + Marker + " \"$@\"\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func Read(t *testing.T, path string) []Message {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	decoder := json.NewDecoder(f)
	var out []Message
	for {
		var m Message
		if err := decoder.Decode(&m); err != nil {
			if !errors.Is(err, io.EOF) {
				t.Fatalf("read ACP evidence: %v", err)
			}
			return out
		}
		out = append(out, m)
	}
}

func Turn(t *testing.T, session agentruntime.AgentSession) []agentruntime.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var events []agentruntime.Event
	for {
		select {
		case event, ok := <-session.Events():
			if !ok {
				t.Fatal("ACP events closed before the terminal event")
			}
			events = append(events, event)
			if event.Type == agentruntime.EventResult || event.Type == agentruntime.EventError {
				return events
			}
		case <-ctx.Done():
			t.Fatal("timeout waiting for ACP terminal event")
		}
	}
}
