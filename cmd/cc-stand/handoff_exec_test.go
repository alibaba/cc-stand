package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/bridge"
)

type handoffCall struct {
	Op   string
	Body map[string]any
}

// handoffServer 记下收到的请求，按次序给回答；不够时重复最后一个。
func handoffServer(t *testing.T, responses ...string) (config string, calls *[]handoffCall) {
	t.Helper()
	resetMissionTestCapability(t)
	for _, name := range []string{bridge.ProxySubscriptionEnv, bridge.ProxyTurnCapabilityEnv, bridge.ExecIDEnv, handoffIDEnv, handoffRunEnv} {
		t.Setenv(name, "")
	}
	calls = &[]handoffCall{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		call := handoffCall{Op: strings.TrimPrefix(r.URL.Path, "/api/internal/handoff/")}
		if err := json.Unmarshal(raw, &call.Body); err != nil {
			t.Error(err)
		}
		response := responses[min(len(*calls), len(responses)-1)]
		*calls = append(*calls, call)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(response, "503") {
			w.WriteHeader(http.StatusServiceUnavailable)
			response = strings.TrimPrefix(response, "503")
		}
		_, _ = io.WriteString(w, response)
	}))
	t.Cleanup(srv.Close)
	return writeExecuteTestConfig(t, srv.URL), calls
}

func handoffRun(t *testing.T, config, stdin string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	args = append([]string{args[0], "--config", config}, args[1:]...)
	err := runHandoffCommand(args, strings.NewReader(stdin), &out)
	return out.String(), err
}

func TestHandoffExecutorCommands(t *testing.T) {
	config, calls := handoffServer(t, `{"status":"accepted"}`)
	t.Setenv(handoffIDEnv, "h1")
	t.Setenv(handoffRunEnv, "run_1")
	for _, tc := range []struct {
		args  []string
		stdin string
		want  map[string]any
	}{
		{args: []string{"show"}, want: map[string]any{"handoff": "h1", "run_id": "run_1"}},
		{args: []string{"show", "--after", "0"}, want: map[string]any{"handoff": "h1", "run_id": "run_1", "after": 0.0}},
		{args: []string{"ask", "--stdin", "--event", "e1"}, stdin: "三位字母？", want: map[string]any{"text": "三位字母？", "event": "e1", "run_id": "run_1"}},
		{args: []string{"report", "--kind", "effect-intent", "--effect", "推送", "--stdin", "--event", "e2"}, stdin: "推到远端", want: map[string]any{"kind": "effect-intent", "effect": "推送"}},
		{args: []string{"done", "--stdin", "--event", "e3"}, stdin: "做完了", want: map[string]any{"text": "做完了"}},
		{args: []string{"wait", "--timeout", "2h"}, want: map[string]any{"timeout_ms": 60000.0}},
	} {
		if _, err := handoffRun(t, config, tc.stdin, tc.args...); err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		call := (*calls)[len(*calls)-1]
		if call.Op != tc.args[0] {
			t.Fatalf("%v called %s", tc.args, call.Op)
		}
		for key, want := range tc.want {
			if call.Body[key] != want {
				t.Errorf("%v sent %s = %v, want %v", tc.args, key, call.Body[key], want)
			}
		}
	}
	// 接手时按当前目录核对授权，环境里别的交接不掺进来。
	if _, err := handoffRun(t, config, "", "claim", "code-1"); err != nil {
		t.Fatal(err)
	}
	if body := (*calls)[len(*calls)-1].Body; body["code"] != "code-1" || body["dir"] == "" || body["handoff"] != nil || body["run_id"] != nil {
		t.Fatalf("claim = %v", body)
	}

	sent := len(*calls)
	for _, args := range [][]string{
		{"claim"}, {"show", "extra"}, {"ask"}, {"done"}, {"show", "--stdin"}, {"claim", "a", "b"}, {"finish"},
	} {
		if _, err := handoffRun(t, config, "正文", args...); err == nil {
			t.Errorf("%v should be refused", args)
		}
	}
	t.Setenv(handoffIDEnv, "")
	if _, err := handoffRun(t, config, "", "show"); err == nil || !strings.Contains(err.Error(), "--handoff") {
		t.Errorf("show without a handoff = %v", err)
	}
	if len(*calls) != sent {
		t.Fatal("a malformed command reached cc-stand")
	}
}

// Stand 轮次和委托执行里不能冒充接手的执行体；值守起的回合里不能再起值守。
func TestHandoffCommandsRefuseOtherIdentities(t *testing.T) {
	config, calls := handoffServer(t, `{"status":"accepted"}`)
	for _, name := range []string{bridge.ProxySubscriptionEnv, bridge.ProxyTurnCapabilityEnv, bridge.ExecIDEnv} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "someone")
			for _, args := range [][]string{{"claim", "code"}, {"show", "--handoff", "h1"}, {"watch", "code", "--", "true"}} {
				if _, err := handoffRun(t, config, "", args...); err == nil || !strings.Contains(err.Error(), "executor_required") {
					t.Errorf("%v = %v", args, err)
				}
			}
		})
	}
	t.Setenv(handoffRunEnv, "run_1")
	if _, err := handoffRun(t, config, "", "watch", "code", "--", "true"); err == nil {
		t.Error("a watcher inside a run should be refused")
	}
	if len(*calls) != 0 {
		t.Fatalf("calls = %v", *calls)
	}
}

// 重启的那一会儿用同一个事件 ID 重试；最后没成也把事件 ID 告诉执行体。
func TestHandoffRetriesKeepTheEventID(t *testing.T) {
	config, calls := handoffServer(t, `503{"error":"unavailable"}`, `{"status":"accepted"}`)
	if _, err := handoffRun(t, config, "三位字母？", "ask", "--handoff", "h1", "--stdin"); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 || (*calls)[0].Body["event"] == "" || (*calls)[0].Body["event"] != (*calls)[1].Body["event"] {
		t.Fatalf("calls = %v", *calls)
	}
}

func TestHandoffOutputAndExitStatus(t *testing.T) {
	for _, tc := range []struct {
		response string
		args     []string
		text     string
		failed   bool
	}{
		{response: `{"status":"accepted"}`, args: []string{"ask", "--stdin"}, text: "已记下"},
		{response: `{"status":"accepted","control":"reload"}`, args: []string{"ask", "--stdin"}, text: "有新的内容"},
		{response: `{"status":"duplicate"}`, args: []string{"done", "--stdin"}, text: "已经记过了"},
		{response: `{"status":"stale","control":"reload"}`, args: []string{"done", "--stdin"}, text: "没有收", failed: true},
		{response: `{"status":"checkpoint_required"}`, args: []string{"ask", "--stdin"}, text: "先存一个检查点", failed: true},
		{response: `{"status":"throttled"}`, args: []string{"report", "--kind", "progress", "--stdin"}, text: "不会马上转告"},
		{response: `{"status":"throttled"}`, args: []string{"ask", "--stdin"}, text: "提问没有收", failed: true},
		{response: `{"status":"timeout"}`, args: []string{"wait"}, text: "还没有新内容"},
		{response: `{"status":"fenced","control":"stop","message":"这次交接已经结束"}`, args: []string{"show"}, text: "立刻停下", failed: true},
		{response: `{"status":"run_closed","control":"stop","message":"这个回合已经结束"}`, args: []string{"report", "--kind", "progress", "--stdin"}, text: "立刻停下", failed: true},
	} {
		config, _ := handoffServer(t, tc.response)
		out, err := handoffRun(t, config, "正文", append([]string{tc.args[0], "--handoff", "h1"}, tc.args[1:]...)...)
		if (err != nil) != tc.failed || !strings.Contains(out, tc.text) {
			t.Errorf("%v with %s: %q, %v", tc.args, tc.response, out, err)
		}
		if strings.Contains(tc.response, "stale") && strings.Contains(out, "请运行 cc-stand handoff show 重新读") {
			t.Errorf("told twice to read again: %q", out)
		}
	}
}

func TestHandoffWatchArguments(t *testing.T) {
	config, calls := handoffServer(t, `{"status":"refused","reason":"watch_off"}`)
	for _, args := range [][]string{
		{"watch"}, {"watch", "code"}, {"watch", "code", "--"}, {"watch", "--", "true"}, {"watch", "a", "b", "--", "true"},
		{"watch", "code", "--handoff", "h1", "--", "true"}, {"watch", "code", "--run-timeout", "0", "--", "true"},
	} {
		if _, err := handoffRun(t, config, "", args...); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("%v = %v", args, err)
		}
	}
	if len(*calls) != 0 {
		t.Fatal("a malformed command reached cc-stand")
	}
	// 值守关着时不起子进程，退出码不为 0，接手码只出现在请求正文里。
	_, err := handoffRun(t, config, "", "watch", "code-1", "--min-interval", "0s", "--", "false", "--flag", "值")
	if err == nil || !strings.Contains(err.Error(), "watch_off") {
		t.Fatalf("watch while it is off = %v", err)
	}
	raw, _ := json.Marshal((*calls)[0].Body)
	if (*calls)[0].Op != "lease" || (*calls)[0].Body["code"] != "code-1" || strings.Contains(string(raw), "--flag") {
		t.Fatalf("lease = %s", raw)
	}
}

// 回合的环境里只有它自己的两个标识，没有本人的控制令牌，也没有别的轮次身份。
func TestHandoffRunEnviron(t *testing.T) {
	env := handoffRunEnviron([]string{
		"PATH=/bin", bridge.OwnerControlTokenEnv + "=secret", bridge.ProxySubscriptionEnv + "=sub", bridge.ProxyTurnCapabilityEnv + "=cap",
		bridge.ExecIDEnv + "=x", bridge.ExecHistoryCapabilityEnv + "=y", handoffIDEnv + "=old", handoffRunEnv + "=old", "CC_STAND_CONFIG=/other", "CC_STAND_CONFIG_NOTE=kept",
	}, "/tmp/config.yaml", "h1", "run_1")
	want := []string{"PATH=/bin", "CC_STAND_CONFIG_NOTE=kept", handoffIDEnv + "=h1", handoffRunEnv + "=run_1", "CC_STAND_CONFIG=/tmp/config.yaml"}
	if !slices.Equal(env, want) {
		t.Fatalf("env = %q", env)
	}
}
