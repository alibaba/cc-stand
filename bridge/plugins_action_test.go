package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// Stand 在自己的轮次里调用插件动作：身份取自轮次，不能借用别的 CC；需要批准的 CC 不能直接写外部系统。
func TestPluginActionFollowsTheTurnAndSendPolicy(t *testing.T) {
	const create = `"params":{"title":"评审会","start":"2026-12-30T10:00:00+08:00","end":"2026-12-30T11:00:00+08:00"}`
	cases := map[string]struct {
		policy  string
		allowed []string
		body    string
		denied  string // 空表示应当执行
	}{
		"auto runs":                 {dingconfig.SendPolicyAuto, nil, `{` + create + `}`, ""},
		"always runs":               {dingconfig.SendPolicyAlways, nil, `{` + create + `}`, ""},
		"own ids are fine":          {dingconfig.SendPolicyAuto, nil, `{"cc_id":"cc-cal-prep",` + create + `}`, ""},
		"approval is refused":       {dingconfig.SendPolicyApproval, nil, `{` + create + `}`, "要求本人批准"},
		"unset means approval":      {"", nil, `{` + create + `}`, "要求本人批准"},
		"cannot borrow another cc":  {dingconfig.SendPolicyApproval, nil, `{"cc_id":"cc-open",` + create + `}`, "必须是当前轮次的"},
		"cannot borrow another one": {dingconfig.SendPolicyApproval, nil, `{"item_id":"other",` + create + `}`, "必须是当前轮次的"},
		"omitting cc keeps limits":  {dingconfig.SendPolicyAuto, []string{"reply"}, `{` + create + `}`, "动作边界未允许"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newPluginTriggerFixture(t)
			rule := f.rule
			rule.Boundary = &CCBoundary{AllowedActions: tc.allowed, SendPolicy: tc.policy}
			f.putRule(t, rule)
			open := rule
			open.ID, open.Boundary = "cc-open", &CCBoundary{SendPolicy: dingconfig.SendPolicyAlways}
			if _, err := f.store.PutCC(open, time.Now()); err != nil {
				t.Fatal(err)
			}
			f.check(t)
			f.engine.reloadCCs()
			var item *InboxItem
			for _, round := range f.store.ListInbox() {
				if round.CCID == rule.ID {
					item = round
				}
			}
			if item == nil {
				t.Fatal("the trigger opened no round")
			}
			key, capability := installContinuationTurn(t, f.engine, item)
			req := httptest.NewRequest(http.MethodPost, "/api/plugins/calendar/actions/event_create", strings.NewReader(tc.body))
			req.Header.Set(ProxySubscriptionHeader, key)
			req.Header.Set(ProxyTurnCapabilityHeader, capability)
			_, err := f.server.handlePluginActionExecute(req, "calendar", "event_create")

			calls, _ := os.ReadFile(f.dwsCalls)
			wrote := strings.Contains(string(calls), "calendar event create")
			if tc.denied == "" {
				if !wrote {
					t.Fatalf("the action did not reach the calendar: %v", err)
				}
				return
			}
			var denied httpError
			if !errors.As(err, &denied) || denied.status != http.StatusForbidden || !strings.Contains(denied.msg, tc.denied) || wrote {
				t.Fatalf("err = %v, wrote = %v; want a refusal mentioning %q", err, wrote, tc.denied)
			}
		})
	}
}

func TestPluginActionWritesExternally(t *testing.T) {
	manifest := PluginManifest{Permissions: []PluginPermission{{ID: "look", Risk: "read"}, {ID: "ext", Risk: "external_write"}}}
	for _, tc := range []struct {
		effect, permission string
		want               bool
	}{
		{"external_write", "look", true}, {"", "look", true}, {"read", "ext", true},
		{"read", "look", false}, {"local_write", "look", false}, {"read", "", false},
	} {
		if got := pluginActionWritesExternally(manifest, PluginAction{SideEffect: tc.effect, RequiresPermission: tc.permission}); got != tc.want {
			t.Errorf("side_effect %q with %q = %v, want %v", tc.effect, tc.permission, got, tc.want)
		}
	}
}

// 活动 Agent 轮次期间，不带轮次头的匿名 POST 和带执行轮次头的请求都必须被拒绝，防止绕过 CC 边界、stand_ids 与 send_policy。
func TestPluginActionAnonymousAndExecBlockedWhileAgentTurnActive(t *testing.T) {
	const create = `{"params":{"title":"评审会","start":"2026-12-30T10:00:00+08:00","end":"2026-12-30T11:00:00+08:00"}}`
	f := newPluginTriggerFixture(t)
	rule := f.rule
	rule.Boundary = &CCBoundary{AllowedActions: []string{"reply"}, SendPolicy: dingconfig.SendPolicyApproval}
	f.putRule(t, rule)
	f.check(t)
	f.engine.reloadCCs()
	var item *InboxItem
	for _, round := range f.store.ListInbox() {
		if round.CCID == rule.ID {
			item = round
		}
	}
	if item == nil {
		t.Fatal("the trigger opened no round")
	}
	// 安装一个活动 Proxy 轮次，并配置本机 owner 凭据。
	_, _ = installContinuationTurn(t, f.engine, item)
	f.server.ownerControlToken = "owner-secret-token-for-plugin-action-test-123456"

	// 1. 匿名 POST（剥离轮次头、不填 cc_id/stand_id）必须被 OwnerOnly 检查点拒绝。
	anonReq := httptest.NewRequest(http.MethodPost, "/api/plugins/calendar/actions/event_create", strings.NewReader(create))
	_, err := f.server.handlePluginActionExecute(anonReq, "calendar", "event_create")
	var denied httpError
	if !errors.As(err, &denied) || denied.status != http.StatusForbidden {
		t.Fatalf("anonymous POST while agent active: err = %v, want 403", err)
	}
	if calls, _ := os.ReadFile(f.dwsCalls); strings.Contains(string(calls), "calendar event create") {
		t.Fatalf("anonymous POST reached calendar platform: %s", string(calls))
	}

	// 2. 携带 Execution 头时必须被拒绝（即使没有活动 Proxy 轮次或带 owner 凭据）。
	execReq := httptest.NewRequest(http.MethodPost, "/api/plugins/calendar/actions/event_create", strings.NewReader(create))
	execReq.Header.Set(HistoryExecIDHeader, "exec-1")
	execReq.Header.Set(OwnerControlTokenHeader, f.server.ownerControlToken)
	_, err = f.server.handlePluginActionExecute(execReq, "calendar", "event_create")
	if !errors.As(err, &denied) || denied.status != http.StatusForbidden || !strings.Contains(denied.msg, "执行轮次") {
		t.Fatalf("execution header POST: err = %v, want 403 execution refusal", err)
	}
	if calls, _ := os.ReadFile(f.dwsCalls); strings.Contains(string(calls), "calendar event create") {
		t.Fatalf("execution header POST reached calendar platform: %s", string(calls))
	}

	// 3. 出示有效本机 owner 凭据的非轮次调用应当放行。
	ownerReq := httptest.NewRequest(http.MethodPost, "/api/plugins/calendar/actions/event_create", strings.NewReader(create))
	ownerReq.RemoteAddr = "127.0.0.1:12345"
	ownerReq.Header.Set(OwnerControlTokenHeader, f.server.ownerControlToken)
	if _, err := f.server.handlePluginActionExecute(ownerReq, "calendar", "event_create"); err != nil {
		t.Fatalf("owner POST while agent active failed: %v", err)
	}
	if calls, _ := os.ReadFile(f.dwsCalls); !strings.Contains(string(calls), "calendar event create") {
		t.Fatalf("owner POST did not reach calendar platform: %s", string(calls))
	}
}

// 平台返回不明写入错误（platform.IsUnknownMutation）时返回 504 与明确 outcome=unknown，确定失败返回 502 与 outcome=failed。
func TestPluginActionUnknownMutationAndDefiniteFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	f := newStandChatFixture(t, true)
	dwsPath := filepath.Join(t.TempDir(), "dws")
	script := `#!/bin/sh
case "$*" in
*timeout_case*) echo 'transport timeout waiting response' >&2; exit 1;;
*reject_case*) echo 'rejected by platform' >&2; exit 1;;
*) echo '{"result":{"id":"ev-1"}}';;
esac
`
	if err := os.WriteFile(dwsPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	f.engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"discover_profiles": false, "dws_bin": dwsPath})
	if _, err := f.server.pluginManager().Install("calendar", []string{"calendar.read", "calendar.write"}, ""); err != nil {
		t.Fatal(err)
	}
	handler := f.server.json(f.server.handlePluginRoute)
	const times = `"start":"2026-12-30T10:00:00+08:00","end":"2026-12-30T11:00:00+08:00"`

	// 1. action 入口：ambiguous error -> 504 + outcome=unknown + retryable=false
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/calendar/actions/event_create", strings.NewReader(`{"params":{"title":"timeout_case",`+times+`}}`))
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("unknown mutation status = %d, want 504; body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode unknown response: %v", err)
	}
	if payload["outcome"] != "unknown" || payload["retryable"] != false || payload["ok"] != false {
		t.Fatalf("unknown response payload = %+v, want outcome=unknown retryable=false ok=false", payload)
	}
	if msg, _ := payload["error"].(string); !strings.Contains(msg, "执行结果不明") {
		t.Fatalf("unknown error message = %q, want 执行结果不明", msg)
	}

	// 2. action 入口：definite rejection -> 502 + outcome=failed
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/plugins/calendar/actions/event_create", strings.NewReader(`{"params":{"title":"reject_case",`+times+`}}`))
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("definite failure status = %d, want 502; body=%s", rec.Code, rec.Body.String())
	}
	payload = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode failed response: %v", err)
	}
	if payload["outcome"] != "failed" || payload["ok"] != false {
		t.Fatalf("failed response payload = %+v, want outcome=failed ok=false", payload)
	}

	// 3. page 入口：ambiguous error -> 504 + outcome=unknown
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/plugins/calendar/events", strings.NewReader(`{"title":"timeout_case",`+times+`}`))
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("page unknown mutation status = %d, want 504; body=%s", rec.Code, rec.Body.String())
	}
	payload = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode page unknown response: %v", err)
	}
	if payload["outcome"] != "unknown" || payload["retryable"] != false {
		t.Fatalf("page unknown response payload = %+v, want outcome=unknown retryable=false", payload)
	}
}

// 运行时按 plugin.yaml 声明的 params[].type 拦截类型不符的必填与可选参数，不触发外部平台调用。
func TestPluginActionRejectsWrongDeclaredParamType(t *testing.T) {
	f := newStandChatFixture(t, true)
	calls := filepath.Join(t.TempDir(), "calls.log")
	if runtime.GOOS != "windows" {
		f.engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"discover_profiles": false, "dws_bin": fakePluginDWS(t, calls)})
	}
	if _, err := f.server.pluginManager().Install("todos", []string{"todo.read", "todo.write"}, ""); err != nil {
		t.Fatal(err)
	}
	handler := f.server.json(f.server.handlePluginRoute)
	for name, tc := range map[string]struct {
		body string
		want string
	}{
		"required param wrong type": {`{"params":{"title":123}}`, "params.title must be string"},
		"optional param wrong type": {`{"params":{"title":"写周报","due_at":12345}}`, "params.due_at must be string"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/plugins/todos/actions/todo_create", strings.NewReader(tc.body))
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("wrong param type status = %d, want 400; body=%s", rec.Code, rec.Body.String())
			}
			var payload map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if payload["outcome"] != "rejected" || !strings.Contains(payload["error"].(string), tc.want) {
				t.Fatalf("unexpected payload: %+v, want %q", payload, tc.want)
			}
		})
	}
	if raw, _ := os.ReadFile(calls); len(raw) != 0 {
		t.Fatalf("wrong param type should not call platform, got: %s", string(raw))
	}
}

type fakePluginPlatform struct{}

func (*fakePluginPlatform) Read(context.Context, platformapi.ReadRequest, func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
	return platformapi.ReadResult{}, nil
}
func (*fakePluginPlatform) Prepare(_ context.Context, out platformapi.Outbound) (platformapi.Outbound, error) {
	return out, nil
}
func (*fakePluginPlatform) Deliver(context.Context, platformapi.Outbound) (platformapi.Delivery, error) {
	return platformapi.Delivery{}, nil
}
func (*fakePluginPlatform) ListCalendarEvents(context.Context, string, string, string, int) ([]platformapi.CalendarEvent, error) {
	return nil, nil
}
func (*fakePluginPlatform) CreateCalendarEvent(context.Context, string, platformapi.CalendarEventCreateInput) (platformapi.CalendarEvent, error) {
	return platformapi.CalendarEvent{}, nil
}
func (*fakePluginPlatform) UpdateCalendarEvent(context.Context, string, string, platformapi.CalendarEventUpdateInput) (platformapi.CalendarEvent, error) {
	return platformapi.CalendarEvent{}, nil
}
func (*fakePluginPlatform) DeleteCalendarEvent(context.Context, string, string) error { return nil }

func TestPluginEnvSupportsExplicitPlatformAndProfile(t *testing.T) {
	f := newStandChatFixture(t, true)
	custom := &fakePluginPlatform{}
	f.engine.platforms["customplat"] = custom

	env := f.engine.pluginEnv(context.Background(), "customplat", "corp-b")
	if env.Profile != "corp-b" {
		t.Fatalf("Profile = %q, want corp-b", env.Profile)
	}
	if env.Calendar != custom {
		t.Fatalf("Calendar capability did not bind to custom platform")
	}
	if env.Tasks != nil {
		t.Fatalf("Tasks capability should be nil for calendar-only platform")
	}

	// 默认空参数兼容现有 dingtalkdws 与默认账号。
	defEnv := f.engine.pluginEnv(context.Background(), "", "")
	if defEnv.Profile != "" {
		t.Fatalf("default Profile = %q, want empty", defEnv.Profile)
	}
}
