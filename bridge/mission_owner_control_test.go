package bridge

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func TestRequireLocalOwnerControl(t *testing.T) {
	const token = "owner-token"
	for _, remote := range []string{"127.0.0.1:1234", "[::1]:4321"} {
		request := httptest.NewRequest("POST", "/api/internal/mission/list", nil)
		request.RemoteAddr = remote
		request.Header.Set(OwnerControlTokenHeader, token)
		if err := requireLocalOwnerControl(request, token); err != nil {
			t.Fatalf("loopback %q rejected: %v", remote, err)
		}
	}
	for _, remote := range []string{"192.0.2.1:1234", "", "not-an-address"} {
		request := httptest.NewRequest("POST", "/api/internal/mission/list", nil)
		request.RemoteAddr = remote
		request.Header.Set(OwnerControlTokenHeader, token)
		if err := requireLocalOwnerControl(request, token); err == nil {
			t.Fatalf("non-local %q accepted", remote)
		}
	}
	request := httptest.NewRequest("POST", "/api/internal/mission/list", nil)
	request.RemoteAddr = "127.0.0.1:1234"
	if err := requireLocalOwnerControl(request, token); err == nil {
		t.Fatal("loopback request without independent owner authority was accepted")
	}
}

func TestProactiveServerAuthorizationRejectsProxiesAndPreservesOwner(t *testing.T) {
	engine, source, _, _, originID := newMissionFlowTestEngine(t)
	global := dingconfig.SubscriptionConfig{
		ID: "global-control", Name: "cc-stand 全局控制群", Platform: "dingtalkdws", AgentRole: dingconfig.AgentRoleGlobal,
		Source: dingconfig.SourceConfig{Type: "group", Target: "global-conversation", Profile: "corp-test"},
	}
	engine.pollMu.Lock()
	engine.cfg.Subscriptions = append(engine.cfg.Subscriptions, global)
	engine.pollMu.Unlock()
	globalItem := newRoundItem(global, []platformapi.Message{{ID: "global-message", Content: "推进事项"}}, nil)
	if err := engine.store.UpsertItem(globalItem); err != nil {
		t.Fatal(err)
	}
	server, err := NewServer("", engine.cfg, engine)
	if err != nil {
		t.Fatal(err)
	}
	server.ownerControlToken = strings.Repeat("o", 32)

	standardCapability := installMissionTestTurn(t, engine, source.ID, originID)
	standard := httptest.NewRequest(http.MethodPost, "/api/subscriptions/target/proactive", nil)
	standard.Header.Set(ProxyTurnCapabilityHeader, standardCapability)
	standard.Header.Set(ProxySubscriptionHeader, source.ID)
	if err := server.authorizeProactiveRequest(standard); err == nil {
		t.Fatal("standard subscription Proxy received legacy proactive authority")
	}

	globalCapability := installMissionTestTurn(t, engine, global.ID, globalItem.ID)
	globalRequest := httptest.NewRequest(http.MethodPost, "/api/subscriptions/target/proactive", nil)
	globalRequest.Header.Set(ProxyTurnCapabilityHeader, globalCapability)
	globalRequest.Header.Set(ProxySubscriptionHeader, global.ID)
	if err := server.authorizeProactiveRequest(globalRequest); err == nil {
		t.Fatal("global Proxy retained proactive authority")
	}

	anonymous := httptest.NewRequest(http.MethodPost, "/api/subscriptions/target/proactive", nil)
	if err := server.authorizeProactiveRequest(anonymous); err == nil {
		t.Fatal("headerless request escaped an active standard Proxy Turn")
	}

	owner := httptest.NewRequest(http.MethodPost, "/api/subscriptions/target/proactive", nil)
	owner.RemoteAddr = "127.0.0.1:1234"
	owner.Header.Set(OwnerControlTokenHeader, server.ownerControlToken)
	if err := server.authorizeProactiveRequest(owner); err != nil {
		t.Fatalf("manual owner proactive rejected: %v", err)
	}

	browser := httptest.NewRequest(http.MethodPost, "/api/subscriptions/target/proactive", nil)
	browser.Host = "127.0.0.1:8420"
	browser.Header.Set("Origin", "http://127.0.0.1:8420")
	if err := server.authorizeProactiveRequest(browser); err != nil {
		t.Fatalf("same-origin Web control rejected: %v", err)
	}
	crossOrigin := httptest.NewRequest(http.MethodPost, "/api/subscriptions/target/proactive", nil)
	crossOrigin.Host = "127.0.0.1:8420"
	crossOrigin.Header.Set("Origin", "https://example.invalid")
	if err := server.authorizeProactiveRequest(crossOrigin); err == nil {
		t.Fatal("cross-origin request escaped an active standard Proxy Turn")
	}
}

func TestSubscriptionControlRejectsProxiesAndPreservesManual(t *testing.T) {
	engine, source, _, _, originID := newMissionFlowTestEngine(t)
	global := dingconfig.SubscriptionConfig{
		ID: "global-control", Name: "cc-stand 全局控制群", Platform: "dingtalkdws", AgentRole: dingconfig.AgentRoleGlobal,
		Source: dingconfig.SourceConfig{Type: "group", Target: "global-conversation", Profile: "corp-test"},
	}
	engine.pollMu.Lock()
	engine.cfg.Subscriptions = append(engine.cfg.Subscriptions, global)
	engine.pollMu.Unlock()
	globalItem := newRoundItem(global, []platformapi.Message{{ID: "global-message", Content: "推进事项"}}, nil)
	if err := engine.store.UpsertItem(globalItem); err != nil {
		t.Fatal(err)
	}
	server, err := NewServer("", engine.cfg, engine)
	if err != nil {
		t.Fatal(err)
	}
	server.ownerControlToken = strings.Repeat("o", 32)

	standardCapability := installMissionTestTurn(t, engine, source.ID, originID)
	standard := httptest.NewRequest(http.MethodPost, "/api/subscriptions/target/send", nil)
	standard.Header.Set(ProxyTurnCapabilityHeader, standardCapability)
	standard.Header.Set(ProxySubscriptionHeader, source.ID)
	if err := server.authorizeManualSubscriptionControl(standard); err == nil {
		t.Fatal("standard subscription Proxy received legacy send/agent authority")
	}

	globalCapability := installMissionTestTurn(t, engine, global.ID, globalItem.ID)
	globalRequest := httptest.NewRequest(http.MethodPost, "/api/subscriptions/target/agent", nil)
	globalRequest.Header.Set(ProxyTurnCapabilityHeader, globalCapability)
	globalRequest.Header.Set(ProxySubscriptionHeader, global.ID)
	if err := server.authorizeManualSubscriptionControl(globalRequest); err == nil {
		t.Fatal("global Proxy retained console input authority")
	}

	anonymous := httptest.NewRequest(http.MethodPost, "/api/subscriptions/target/send", nil)
	if err := server.authorizeManualSubscriptionControl(anonymous); err == nil {
		t.Fatal("headerless request escaped an active standard Proxy Turn")
	}

	manual := httptest.NewRequest(http.MethodPost, "/api/subscriptions/target/send", nil)
	manual.RemoteAddr = "127.0.0.1:1234"
	manual.Header.Set(OwnerControlTokenHeader, server.ownerControlToken)
	if err := server.authorizeManualSubscriptionControl(manual); err != nil {
		t.Fatalf("manual console control rejected: %v", err)
	}
}

func TestStandardProxyCannotMutateConfigOrSubscriptionsThroughControlPlane(t *testing.T) {
	engine, source, target, _, originID := newMissionFlowTestEngine(t)
	server, err := NewServer("", engine.cfg, engine)
	if err != nil {
		t.Fatal(err)
	}
	existingSchedule, err := server.schedules.Create(ScheduleCreateRequest{
		CronExpr: "0 9 * * *", TargetType: ScheduleTargetSubscription, TargetID: target.ID, Prompt: "existing schedule",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Manual run intentionally remains possible while schedules are globally
	// paused, so keep this regression on the most dangerous execution path.
	if err := engine.withConfigMutation(func() error {
		engine.cfg.Runtime.SetScheduleEnabled(false)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	beforeSchedule, err := json.Marshal(server.schedules.store.GetJob(existingSchedule.ID))
	if err != nil {
		t.Fatal(err)
	}
	capability := installMissionTestTurn(t, engine, source.ID, originID)
	inboxCount := len(engine.store.ListInbox())
	scheduleEnabled := engine.Config().Runtime.ScheduleEnabled
	nextConfig := engine.Config()
	nextConfig.Runtime.AllowCrossSubscriptionCoordination = true
	global := dingconfig.SubscriptionConfig{
		ID: "self-promoted", Name: "cc-stand global", Platform: "dingtalkdws", AgentRole: dingconfig.AgentRoleGlobal,
		Source: dingconfig.SourceConfig{Type: "group", Target: "global-conversation", Profile: "corp-test"},
	}
	promotedSource := source
	promotedSource.AgentRole = dingconfig.AgentRoleGlobal
	promotedSource.Source.Type = "group"
	requests := []struct {
		method string
		path   string
		body   any
	}{
		{method: http.MethodPut, path: "/api/config", body: nextConfig},
		{method: http.MethodPatch, path: "/api/v1/settings", body: map[string]string{"global_reply_rules": "bypass"}},
		{method: http.MethodPost, path: "/api/subscriptions", body: global},
		{method: http.MethodPost, path: "/api/subscriptions/" + source.ID + "/fork", body: SubscriptionForkRequest{Type: "user", Target: "fork-user", TargetOpenID: "fork-open", Name: "fork target"}},
		{method: http.MethodPut, path: "/api/subscriptions/" + source.ID, body: promotedSource},
		{method: http.MethodPatch, path: "/api/subscriptions/" + source.ID + "/prompt-profile", body: map[string]string{"source": "bypass"}},
		{method: http.MethodDelete, path: "/api/subscriptions/" + source.ID},
		{method: http.MethodPost, path: "/api/subscriptions/" + target.ID + "/proactive", body: map[string]string{"content": "bypass"}},
		{method: http.MethodPost, path: "/api/subscriptions/" + target.ID + "/agent", body: map[string]string{"content": "bypass"}},
		{method: http.MethodPost, path: "/api/subscriptions/" + target.ID + "/send", body: map[string]string{"content": "bypass"}},
		{method: http.MethodPost, path: "/api/schedules", body: ScheduleCreateRequest{CronExpr: "0 9 * * *", TargetType: ScheduleTargetSubscription, TargetID: target.ID, Prompt: "bypass"}},
		{method: http.MethodPatch, path: "/api/schedules/" + existingSchedule.ID, body: SchedulePatchRequest{Prompt: stringPointer("bypass patch")}},
		{method: http.MethodPost, path: "/api/schedules/" + existingSchedule.ID + "/run"},
		{method: http.MethodDelete, path: "/api/schedules/" + existingSchedule.ID},
		{method: http.MethodPost, path: "/api/schedules/pause"},
		{method: http.MethodPost, path: "/api/schedules/resume"},
	}
	for _, withHeaders := range []bool{true, false} {
		for _, tc := range requests {
			var body []byte
			if tc.body != nil {
				body, err = json.Marshal(tc.body)
				if err != nil {
					t.Fatal(err)
				}
			}
			req := httptest.NewRequest(tc.method, tc.path, bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			if withHeaders {
				req.Header.Set(ProxyTurnCapabilityHeader, capability)
				req.Header.Set(ProxySubscriptionHeader, source.ID)
			}
			recorder := httptest.NewRecorder()
			server.Handler().ServeHTTP(recorder, req)
			if recorder.Code != http.StatusForbidden {
				t.Fatalf("headers=%v %s %s status = %d body=%s", withHeaders, tc.method, tc.path, recorder.Code, recorder.Body.String())
			}
		}
	}
	current := engine.Config()
	if len(current.Subscriptions) != 3 || current.Subscriptions[0].ID != source.ID || current.Subscriptions[0].EffectiveAgentRole() != dingconfig.AgentRoleStandard {
		t.Fatalf("rejected control-plane mutation changed subscriptions: %#v", current.Subscriptions)
	}
	if current.Runtime.AllowCrossSubscriptionCoordination || current.GlobalReplyRules == "bypass" || current.Runtime.ScheduleEnabled != scheduleEnabled || len(engine.store.ListInbox()) != inboxCount {
		t.Fatalf("rejected control-plane request left side effects: config=%#v inbox=%d want=%d", current.Runtime, len(engine.store.ListInbox()), inboxCount)
	}
	afterSchedule, err := json.Marshal(server.schedules.store.GetJob(existingSchedule.ID))
	if err != nil {
		t.Fatal(err)
	}
	if string(afterSchedule) != string(beforeSchedule) || len(server.schedules.ListViews()) != 1 || len(server.schedules.store.ListRuns(existingSchedule.ID, 10)) != 0 {
		t.Fatalf("rejected control-plane request changed schedule state: before=%s after=%s views=%#v runs=%#v", beforeSchedule, afterSchedule, server.schedules.ListViews(), server.schedules.store.ListRuns(existingSchedule.ID, 10))
	}
}

func stringPointer(value string) *string { return &value }

func TestStandardProxyCannotMutateInboxThroughControlPlane(t *testing.T) {
	engine, source, target, _, originID := newMissionFlowTestEngine(t)
	sourceID := source.ID
	unknownItem := newRoundItem(target, nil, nil)
	unknownItem.Status = StatusDraft
	unknownItem.ActionPlan = &ActionPlan{PlanID: "p"}
	unknownItem.ActionAttempts = []ActionAttempt{{Status: ActionDeliveryUnknown}}
	if err := engine.store.UpsertItem(unknownItem); err != nil {
		t.Fatal(err)
	}
	unknownItemID := unknownItem.ID
	source, ok := engine.subscription(sourceID)
	if !ok {
		t.Fatalf("source subscription %q not found", sourceID)
	}
	manualItem := newRoundItem(source, []platformapi.Message{{
		ID: "manual-control-message", Sender: "原请求人", SenderUserID: source.Source.Target, SenderOpenID: source.Source.TargetOpenID,
		Content: "待人工处理",
	}}, nil)
	manualItem.ID = "manual-control-item"
	manualItem.Status = StatusDraft
	if err := engine.store.UpsertItem(manualItem); err != nil {
		t.Fatal(err)
	}
	server, err := NewServer("", engine.cfg, engine)
	if err != nil {
		t.Fatal(err)
	}
	capability := installMissionTestTurn(t, engine, sourceID, originID)
	snapshot := func(value any) string {
		t.Helper()
		data, marshalErr := json.Marshal(value)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		return string(data)
	}
	beforeInbox := snapshot(engine.store.ListInbox())

	requests := []struct {
		path string
		body any
	}{
		{path: "/api/inbox/" + manualItem.ID + "/reply", body: map[string]string{"content": "越权发送"}},
		{path: "/api/inbox/" + unknownItemID + "/action-plan/reconcile", body: map[string]bool{"executed": true}},
		{path: "/api/inbox/" + manualItem.ID + "/reprocess"},
		{path: "/api/inbox/dismiss-all"},
		{path: "/api/subscriptions/" + sourceID + "/dismiss-all"},
	}
	for _, withHeaders := range []bool{true, false} {
		for _, tc := range requests {
			body, marshalErr := json.Marshal(tc.body)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			if withHeaders {
				req.Header.Set(ProxyTurnCapabilityHeader, capability)
				req.Header.Set(ProxySubscriptionHeader, sourceID)
			}
			recorder := httptest.NewRecorder()
			server.Handler().ServeHTTP(recorder, req)
			if recorder.Code != http.StatusForbidden {
				t.Fatalf("headers=%v POST %s status = %d body=%s", withHeaders, tc.path, recorder.Code, recorder.Body.String())
			}
		}
	}

	if after := snapshot(engine.store.ListInbox()); after != beforeInbox {
		t.Fatalf("rejected Inbox control changed Inbox state\nbefore=%s\nafter=%s", beforeInbox, after)
	}
}

func TestInboxManualMutationPreservesAuthorizedControlCallers(t *testing.T) {
	for _, authority := range []string{"global", "owner", "browser"} {
		t.Run(authority, func(t *testing.T) {
			engine, source, target, _, originID := newMissionFlowTestEngine(t)
			server, err := NewServer("", engine.cfg, engine)
			if err != nil {
				t.Fatal(err)
			}
			server.ownerControlToken = strings.Repeat("o", 32)
			item := newRoundItem(target, nil, nil)
			item.ID = "authorized-manual-item"
			item.Status = StatusDraft
			if err := engine.store.UpsertItem(item); err != nil {
				t.Fatal(err)
			}

			req := httptest.NewRequest(http.MethodPost, "/api/inbox/"+item.ID+"/interrupt", nil)
			switch authority {
			case "global":
				global := dingconfig.SubscriptionConfig{
					ID: "global-control", Name: "cc-stand 全局控制群", Platform: "dingtalkdws", AgentRole: dingconfig.AgentRoleGlobal,
					Source: dingconfig.SourceConfig{Type: "group", Target: "global-conversation", Profile: "corp-test"},
				}
				engine.pollMu.Lock()
				engine.cfg.Subscriptions = append(engine.cfg.Subscriptions, global)
				engine.pollMu.Unlock()
				globalItem := newRoundItem(global, []platformapi.Message{{ID: "global-message", Content: "人工处理"}}, nil)
				if err := engine.store.UpsertItem(globalItem); err != nil {
					t.Fatal(err)
				}
				capability := installMissionTestTurn(t, engine, global.ID, globalItem.ID)
				req.Header.Set(ProxyTurnCapabilityHeader, capability)
				req.Header.Set(ProxySubscriptionHeader, global.ID)
			case "owner":
				_ = installMissionTestTurn(t, engine, source.ID, originID)
				req.RemoteAddr = "127.0.0.1:1234"
				req.Header.Set(OwnerControlTokenHeader, server.ownerControlToken)
			case "browser":
				_ = installMissionTestTurn(t, engine, source.ID, originID)
				req.Host = "127.0.0.1:8420"
				req.Header.Set("Origin", "http://127.0.0.1:8420")
			}

			recorder := httptest.NewRecorder()
			server.Handler().ServeHTTP(recorder, req)
			if recorder.Code != http.StatusOK {
				t.Fatalf("authorized %s Inbox mutation status = %d body=%s", authority, recorder.Code, recorder.Body.String())
			}
			if updated := engine.store.ItemSnapshot(item.ID); updated == nil || !updated.UserInterrupted {
				t.Fatalf("authorized %s Inbox mutation was not applied: %#v", authority, updated)
			}
		})
	}
}
