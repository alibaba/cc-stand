package main

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/bridge"
)

func TestTimerCLIProxy(t *testing.T) {
	resetMissionTestCapability(t)
	t.Setenv(bridge.ExecIDEnv, "")
	t.Setenv(bridge.ProxySubscriptionEnv, "group~cc:review")
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "private")
	t.Setenv(bridge.OwnerControlTokenEnv, strings.Repeat("x", 32))
	const at = "2031-05-12T18:00:00+08:00"
	const ack = `{"id":"daily","next_at":"2031-05-12T18:00:00+08:00","turn_capability":"private"}`
	for _, tc := range []struct {
		args              []string
		body, reply, want string
	}{
		{[]string{"create", "--cron", "0 18 * * *", "--stdin"}, `{"cron":"0 18 * * *","prompt":"汇总本群"}`, ack, at},
		{[]string{"create", "--interval-seconds", "7200", "--stdin"}, `{"interval_seconds":7200,"prompt":"汇总本群"}`, ack, at},
		{[]string{"create", "--at", at, "--send", "auto", "--stdin"}, `{"at":"2031-05-12T18:00:00+08:00","prompt":"汇总本群","send":"auto"}`, `{"id":"once","disabled_reason":"已停用"}`, "已停用"},
		{[]string{"list"}, `{}`, `{"timers":[` + ack + `]}`, at},
		{[]string{"update", "--id", "daily", "--stdin"}, `{"id":"daily","prompt":"汇总本群"}`, ack, at},
		{[]string{"update", "--id", "daily", "--interval-seconds", "90"}, `{"id":"daily","interval_seconds":90}`, ack, at},
		{[]string{"update", "--id", "daily", "--send", "approval"}, `{"id":"daily","send":"approval"}`, ack, at},
		{[]string{"pause", "--id", "daily"}, `{"id":"daily"}`, `{"id":"daily","state":"paused"}`, "paused"},
		{[]string{"resume", "--id", "daily"}, `{"id":"daily"}`, ack, at},
		{[]string{"delete", "--id", "daily"}, `{"id":"daily"}`, `{"id":"daily","status":"deleted"}`, "deleted"},
	} {
		t.Run(tc.args[0], func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/internal/proxy/context" {
					if r.Header.Get(bridge.ProxyTurnCapabilityHeader) != "private" || r.Header.Get(bridge.ProxySubscriptionHeader) != "group~cc:review" {
						t.Error("missing current Proxy binding")
					}
					_, _ = io.WriteString(w, `{"item_id":"hidden","revision":1,"turn_capability":"private"}`)
					return
				}
				if r.Method != http.MethodPost || r.URL.Path != "/api/internal/timer/"+tc.args[0] ||
					r.Header.Get(bridge.ProxyTurnCapabilityHeader) != "private" || r.Header.Get(bridge.ProxySubscriptionHeader) != "group~cc:review" ||
					r.Header.Get(bridge.OwnerControlTokenHeader) != "" {
					t.Error("unexpected command or authority")
				}
				var got, want map[string]any
				if json.NewDecoder(r.Body).Decode(&got) != nil || json.Unmarshal([]byte(tc.body), &want) != nil || !maps.Equal(got, want) {
					t.Error("unexpected timer command body")
				}
				_, _ = io.WriteString(w, tc.reply)
			}))
			defer srv.Close()
			t.Setenv(serverAddrEnv, srv.URL)
			var out bytes.Buffer
			err := runTimerCommand(tc.args, strings.NewReader("\ufeff 汇总本群\n"), &out)
			if err != nil || !json.Valid(out.Bytes()) || !strings.Contains(out.String(), tc.want) || strings.Contains(out.String(), "private") {
				t.Fatalf("invalid receipt: %v", err)
			}
		})
	}
}

func TestTimerCLIScriptDraft(t *testing.T) {
	resetMissionTestCapability(t)
	t.Setenv(bridge.ExecIDEnv, "")
	t.Setenv(bridge.ProxySubscriptionEnv, "group")
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "private")
	const script = "printf '%s' '{\"status\":\"waiting\"}'\n"
	const input = "监测文件变更\n" + script
	const pending = `{"id":"watch","state":"paused","script_status":"pending","disabled_reason":"待本人确认"}`
	for _, tc := range []struct{ reply, send string }{
		{pending, ""}, {pending, "approval"}, {pending, "auto"}, {pending, "always"},
		{`{"id":"watch","next_at":"2031-05-12T18:00:00+08:00"}`, ""},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/internal/proxy/context" {
				_, _ = io.WriteString(w, `{"item_id":"hidden","revision":1,"turn_capability":"private"}`)
				return
			}
			var req bridge.TimerRequest
			if r.URL.Path != "/api/internal/timer/create" || json.NewDecoder(r.Body).Decode(&req) != nil ||
				req.Prompt != "监测文件变更" || req.IntervalSeconds != 60 || req.Script == nil ||
				req.Script.Language != "sh" || req.Script.Code != script || req.Send != tc.send {
				t.Error("invalid script draft request")
			}
			_, _ = io.WriteString(w, tc.reply)
		}))
		t.Setenv(serverAddrEnv, srv.URL)
		var out bytes.Buffer
		args := []string{"create", "--script-language", "sh", "--stdin"}
		if tc.send != "" {
			args = append(args, "--send", tc.send)
		}
		err := runTimerCommand(args, strings.NewReader(input), &out)
		srv.Close()
		if tc.reply == pending {
			if err != nil || !strings.Contains(out.String(), "pending") || strings.Contains(out.String(), "printf") {
				t.Fatalf("script acknowledgement: %v", err)
			}
		} else if err == nil || out.Len() != 0 {
			t.Fatal("accepted normal timer response for a script")
		}
	}
	for _, send := range []string{"off", "invalid"} {
		badSend := []string{"create", "--script-language", "sh", "--stdin", "--send", send}
		if err := runTimerCommand(badSend, strings.NewReader(input), io.Discard); err == nil || !strings.Contains(err.Error(), "--send") {
			t.Errorf("invalid send policy %q not rejected locally: %v", send, err)
		}
	}
	for _, args := range [][]string{
		{"create", "--script-language", "bash", "--stdin", "--interval-seconds", "15"},
		{"create", "--script-language", "sh", "--stdin", "--interval-seconds", "86401"},
		{"create", "--script-language", "python3", "--stdin", "--cron", "0 18 * * *"},
		{"create", "--script-language", "unsupported", "--stdin"},
		{"create", "--script-language", "sh"},
		{"update", "--id", "watch", "--script-language", "sh", "--stdin"},
	} {
		if err := runTimerCommand(args, strings.NewReader(input), io.Discard); err == nil {
			t.Errorf("accepted script options %v", args)
		}
	}
	for _, bad := range []string{"监测文件变更", "监测\n" + strings.Repeat("x", bridge.MaxScriptCodeBytes+1)} {
		if err := runTimerCommand([]string{"create", "--script-language", "sh", "--stdin"}, strings.NewReader(bad), io.Discard); err == nil || !strings.Contains(err.Error(), "32 KiB") {
			t.Errorf("invalid script input accepted or unhelpful error: %v", err)
		}
	}
}

func TestTimerCLIRequiresReceipt(t *testing.T) {
	resetMissionTestCapability(t)
	t.Setenv(bridge.ExecIDEnv, "")
	t.Setenv(bridge.ProxySubscriptionEnv, "group")
	t.Setenv(bridge.ProxyTurnCapabilityEnv, "private")
	for _, tc := range []struct {
		code        int
		reply, want string
	}{
		{200, `{"id":"daily"}`, "timer list"},
		{403, `{"error":"定时 CC：请让本人确认"}`, "请让本人确认"},
		{500, `{"error":"private"}`, ""},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/internal/proxy/context" {
				_, _ = io.WriteString(w, `{"item_id":"hidden","revision":1,"turn_capability":"private"}`)
				return
			}
			w.WriteHeader(tc.code)
			_, _ = io.WriteString(w, tc.reply)
		}))
		t.Setenv(serverAddrEnv, srv.URL)
		var out bytes.Buffer
		err := runTimerCommand([]string{"create", "--cron", "0 18 * * *", "--stdin"}, strings.NewReader("汇总"), &out)
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private") || out.Len() != 0 {
			t.Errorf("unexpected error for status %d", tc.code)
		}
	}
}

func TestTimerCLIUsage(t *testing.T) {
	t.Setenv(bridge.ProxySubscriptionEnv, "")
	t.Setenv(bridge.ExecIDEnv, "")
	t.Setenv(serverAddrEnv, "127.0.0.1:0")
	var out bytes.Buffer
	if err := runTimerCommand([]string{"--help"}, nil, &out); err != nil {
		t.Fatalf("help must work outside Proxy: %v", err)
	}
	for _, want := range []string{
		"continuation wake", "--interval-seconds", "--script-language", "仅供本人排查", "auth_required", "script_status=pending",
		"检查报错只提醒本人", "脚本 CC 命中后的执行和发送权限与普通定时 CC 相同", "监测无总时限", `{"status":"blocked","reason":"unavailable"}`, "reason=timeout", "自动退避重试", "--send approval|auto|always",
		"timer resume --id", "script_status=watching", "命中条件已解除",
		"默认仅允许回复，外发请求批准", "省略 --send", "--send 只设置外发策略", "动作权限由本人在 CC 面板调整",
		"必须读取环境变量 CC_STAND_BASELINE", "不要预读文件", "baseline、reason、message", "256 个字符",
		"不能用 waiting 改动已有基准", "成功恢复后才生效", "不另写进度文件", "本次命中位置即可恢复",
		`{"status":"waiting","baseline":`, `{"status":"succeeded","message":`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("timer help missing %q", want)
		}
	}
	if err := runTimerCommand([]string{"list"}, nil, io.Discard); err == nil || !strings.Contains(err.Error(), "Proxy") {
		t.Fatal("non-Proxy caller not rejected")
	}
	t.Setenv(bridge.ProxySubscriptionEnv, "group")
	t.Setenv(bridge.ExecIDEnv, "exec")
	if err := runTimerCommand([]string{"list"}, nil, io.Discard); err == nil || !strings.Contains(err.Error(), "Execution") {
		t.Fatal("Execution not rejected")
	}
	t.Setenv(bridge.ExecIDEnv, "")
	for _, args := range [][]string{
		{"create", "--interval-seconds", "-1", "--stdin"},
		{"create", "--interval-seconds", "1.5", "--stdin"},
		{"create", "--interval-seconds", "60", "--at", "later", "--stdin"},
		{"update", "--id", "daily", "--interval-seconds", "0", "--send", "approval"},
		{"update", "--id", "daily", "--interval-seconds", "60", "--cron", "0 18 * * *"},
	} {
		if err := runTimerCommand(args, strings.NewReader("汇总本群"), io.Discard); err == nil || !strings.Contains(err.Error(), "interval-seconds") {
			t.Errorf("invalid interval flags %v: %v", args, err)
		}
	}
	for _, args := range [][]string{
		{"create", "--at", "later", "--cron", "0 18 * * *", "--stdin"},
		{"create", "--at", "later"}, {"create", "--stdin"}, {"create", "--at", "later", "--stdin"},
		{"create", "--stand", "other", "--at", "later", "--stdin"}, {"list", "--from-cc", "other"},
		{"update", "--id", "daily"}, {"pause"}, {"resume", "--id", "daily", "extra"}, {"delete", "--id", "  "},
	} {
		if err := runTimerCommand(args, strings.NewReader(" "), io.Discard); err == nil || strings.Contains(err.Error(), "implicit_turn") {
			t.Errorf("invalid args reached server: %v", args)
		}
	}
}
