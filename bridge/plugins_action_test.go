package bridge

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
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
