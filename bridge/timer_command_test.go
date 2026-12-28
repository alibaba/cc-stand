package bridge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

const dailyTimerRequest = `{"cron":"0 18 * * *","prompt":"汇总本群今天的进展，只向我汇报"}`

const scriptDraftRequest = `{"prompt":"监测流水线 812，结束时向我汇报","script":{"language":"sh","code":"printf '%s' '{\"status\":\"waiting\"}'"}}`

// 从本人点名开始，经真实 Worker 和 Proxy 的轮次凭据创建。模拟 Agent 不持有控制台权限。
func TestTimerCommandDirectedStand(t *testing.T) {
	const agentType = "synthetic-timer-creation"
	agent := &stubAgent{}
	registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) { return agent, nil })
	s, store, ws := newCCEnsureServer(t, "", func(cfg *dingconfig.Config, _ tree.Workspace, _ *Store) {
		cfg.Runtime.ScheduleEnabled = true
		cfg.Agents = map[string]dingconfig.AgentConfig{"subscription_proxy": {Type: agentType}, "execution": {Type: agentType}}
		cfg.Subscriptions = []dingconfig.SubscriptionConfig{ccTestSubscription("g1", "Group", "group")}
	})
	e := s.engine
	t.Cleanup(func() { drainEngine(e) })
	e.skipProactiveProcessingForTest = true
	sub, _ := e.subscription("g1")
	stand, err := ws.CreateStand("", "研发", "# 研发")
	if err != nil {
		t.Fatal(err)
	}
	source := mustPutCCRule(t, store, CCRule{ID: "cc_dev", StandID: stand.ID, Folder: "研发", Source: CCSource{Kind: CCSourceConversation, Ref: sub.ID}, When: CCWhen{TriggerScope: "none"}})
	e.reloadCCs()
	key := dispatch.ProcessingKey(sub.ID, dispatch.CCLane(source.ID))
	handler := s.Handler()
	var headers map[string]string
	var response *httptest.ResponseRecorder
	agent.behaviors = []stubBehavior{{respond: func(string) string {
		turn, err := e.ResolveProxyTurnContext(key)
		if err != nil {
			t.Error(err)
			return "无法创建"
		}
		headers = map[string]string{ProxySubscriptionHeader: key, ProxyTurnCapabilityHeader: turn.Capability}
		response = standAPIRequest(handler, http.MethodPost, "/api/internal/timer/create", dailyTimerRequest, headers)
		return "仅在控制台显示"
	}}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	item, err := e.targetedConsoleRound(ctx, sub.ID, consoleSubmission{Content: "每天18点汇总本群进展给我", Target: &consoleTarget{CCID: source.ID, StandID: stand.ID, Version: ccVersion(source)}})
	if err != nil {
		t.Fatal(err)
	}
	if err = e.ProcessRound(ctx, sub, item.ID); err != nil {
		t.Fatal(err)
	}
	if response == nil {
		t.Fatal("missing timer call")
	}
	requireStandAPIStatus(t, response, 200)
	got := decodeStandAPIResponse[TimerReceipt](t, response)
	rule, found, err := store.GetCC(got.ID)
	if err != nil || !found || got.NextAt == nil || got.NextAt.In(time.Local).Hour() != 18 || rule.StandID != stand.ID ||
		rule.Source != (CCSource{Kind: CCSourceTimer, Ref: sub.ID}) || rule.CreatedBy != "stand:"+stand.ID ||
		rule.Boundary == nil || !slices.Equal(rule.Boundary.AllowedActions, []string{"reply"}) ||
		rule.Boundary.SendPolicy != dingconfig.SendPolicyApproval {
		t.Fatalf("receipt=%+v rule=%+v err=%v", got, rule, err)
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/internal/timer/create", dailyTimerRequest, headers), 403)
}

func timerCommandTurn(t *testing.T, s *Server, source CCRule, item *InboxItem, msgEnd, instrEnd int) map[string]string {
	t.Helper()
	item.Status = StatusProcessing
	item.CCID, item.StandID, item.CCStacked = source.ID, source.StandID, !source.Takeover
	if err := s.engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	key, capability := installContinuationTurn(t, s.engine, item)
	live, _ := s.engine.subscriptionForItem(item)
	s.engine.workerFor(live).setActiveProxy(item.ID, item.CurrentRevision(), msgEnd, instrEnd, 0)
	return map[string]string{ProxySubscriptionHeader: key, ProxyTurnCapabilityHeader: capability}
}

func TestTimerCommandScriptDraft(t *testing.T) {
	s, store, sub, source := consoleTargetFixture(t)
	item := newRoundItem(sub, nil, []UserInstruction{{OwnerAuthored: true, Content: "跟进流水线 812"}})
	h := timerCommandTurn(t, s, source, item, 0, 1)
	handler := s.Handler()
	call := func(op, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		rec := standAPIRequest(handler, http.MethodPost, "/api/internal/timer/"+op, body, h)
		requireStandAPIStatus(t, rec, want)
		if strings.Contains(rec.Body.String(), "printf") {
			t.Fatal("script code in command response")
		}
		return rec
	}
	for _, extra := range []string{`"send":"invalid"`, `"interval_seconds":59`, `"cron":"0 18 * * *"`, `"id":"other"`, `"state":"active"`} {
		call("create", "{"+extra+","+scriptDraftRequest[1:], 400)
	}
	call("create", strings.Replace(scriptDraftRequest, `"sh"`, `"invalid"`, 1), 400)
	call("create", strings.Replace(scriptDraftRequest, "printf", strings.Repeat("x", MaxScriptCodeBytes), 1), 400)
	draft := decodeStandAPIResponse[TimerReceipt](t, call("create", scriptDraftRequest, 200))
	rule, ok, err := store.GetCC(draft.ID)
	if err != nil || !ok || draft.ScriptStatus != "pending" || draft.NextAt != nil || draft.DisabledReason == "" ||
		rule.Source != (CCSource{Kind: CCSourceScript, Ref: sub.ID}) || rule.State != CCStatePaused || rule.ScriptRun != nil ||
		rule.StandID != source.StandID || rule.CreatedBy != "stand:"+source.StandID ||
		rule.Boundary == nil || !slices.Equal(rule.Boundary.AllowedActions, []string{"reply"}) ||
		rule.Boundary.SendPolicy != dingconfig.SendPolicyApproval || rule.When.Schedule.IntervalSeconds != 60 ||
		rule.When.Script == nil || rule.When.Script.Language != "sh" || !strings.HasPrefix(rule.When.Script.Code, "printf") {
		t.Fatalf("invalid script draft receipt %+v: %v", draft, err)
	}
	type timerList struct {
		Timers []TimerReceipt `json:"timers"`
	}
	list := decodeStandAPIResponse[timerList](t, call("list", "{}", 200))
	if len(list.Timers) != 1 || list.Timers[0].ID != draft.ID || list.Timers[0].ScriptStatus != "pending" {
		t.Fatalf("wrong script list %+v", list)
	}
	for _, op := range []string{"pause", "resume", "delete"} {
		call(op, `{"id":"`+draft.ID+`"}`, 403)
	}
	call("update", `{"id":"`+draft.ID+`","prompt":"不能改"}`, 403)
	call("update", `{"id":"`+draft.ID+`",`+scriptDraftRequest[1:], 400)

	// 仅登记，不启动调度线程。面板和命令应显示同一计划点，不能从查询时刻推算。
	enable := `{"action":"enable","binding_version":"` + ccVersion(rule) + `"}`
	enabled := scriptRequest(s, "POST", "/api/cc/"+rule.ID+"/script", enable, false)
	requireStandAPIStatus(t, enabled, 200)
	if got := decodeStandAPIResponse[ccChoice](t, enabled); got.NextAt != nil {
		t.Fatalf("unregistered script has a next check: %v", got.NextAt)
	}
	hb := newEngineHeartbeat()
	s.engine.heartbeat.Store(hb)
	defer s.engine.heartbeat.Store(nil)
	hb.Sync(CCSourceTimer, s.engine.timerCCEntries(time.Now()))
	st := hb.Status()
	if len(st) != 1 || st[0].Key != draft.ID {
		t.Fatalf("missing script entry: %+v", st)
	}
	panel := decodeStandAPIResponse[ccChoice](t, scriptRequest(s, "GET", "/api/cc/"+draft.ID, "", false))
	list = decodeStandAPIResponse[timerList](t, call("list", "{}", 200))
	if len(list.Timers) != 1 || list.Timers[0].NextAt == nil || panel.NextAt == nil ||
		!panel.NextAt.Equal(st[0].NextDue) || !list.Timers[0].NextAt.Equal(st[0].NextDue) {
		t.Fatalf("panel %v, list %+v, scheduler %v", panel.NextAt, list.Timers, st[0].NextDue)
	}
}

func TestTimerCommandManagement(t *testing.T) {
	s, store, _, _ := consoleTargetFixture(t)
	sub, _ := s.engine.rawSubscription("d1")
	source := mustTakeoverCC(t, store, sub.ID)
	source.Boundary = &CCBoundary{AllowedActions: []string{}}
	source = mustPutCCRule(t, store, source)
	s.engine.reloadCCs()
	item := newRoundItem(sub, nil, []UserInstruction{{OwnerAuthored: true, Content: "调整提醒"}})
	h := timerCommandTurn(t, s, source, item, 0, 1)
	handler := s.Handler()
	call := func(op, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		rec := standAPIRequest(handler, http.MethodPost, "/api/internal/timer/"+op, body, h)
		requireStandAPIStatus(t, rec, want)
		return rec
	}
	rule := timerAPIRule(source.StandID)
	rule.Source.Ref, rule.CreatedBy = sub.ID, "user"
	rule = mustPutCCRule(t, store, rule)
	id := `{"id":"` + rule.ID + `"}`
	for _, other := range []CCRule{timerAPIRule(source.StandID), timerAPIRule("another-stand")} {
		other.ID = "cc_other_" + other.StandID
		if other.StandID != source.StandID {
			other.Source.Ref = sub.ID
		}
		mustPutCCRule(t, store, other)
		call("delete", `{"id":"`+other.ID+`"}`, 404)
	}
	list := decodeStandAPIResponse[struct {
		Timers []TimerReceipt `json:"timers"`
	}](t, call("list", "{}", 200))
	if len(list.Timers) != 1 || list.Timers[0].ID != rule.ID {
		t.Fatalf("wrong scope: %+v", list)
	}
	call("create", `{"at":"invalid","prompt":"提醒"}`, 400)
	call("create", `{"interval_seconds":0,"prompt":"提醒"}`, 400)
	call("update", `{"id":"`+rule.ID+`","interval_seconds":60,"cron":"0 18 * * *"}`, 400)
	interval := decodeStandAPIResponse[TimerReceipt](t, call("create", `{"interval_seconds":7200,"prompt":"提醒"}`, 200))
	created, ok, err := store.GetCC(interval.ID)
	if err != nil || !ok || interval.NextAt == nil || !interval.NextAt.Equal(time.UnixMilli(created.CreatedAt).Add(2*time.Hour)) {
		t.Fatalf("interval receipt=%+v err=%v", interval, err)
	}
	changed := decodeStandAPIResponse[TimerReceipt](t, call("update", `{"id":"`+interval.ID+`","interval_seconds":90}`, 200))
	if changed.Schedule == nil || changed.Schedule.IntervalSeconds != 90 || changed.NextAt == nil || !changed.NextAt.Equal(time.UnixMilli(created.CreatedAt).Add(90*time.Second)) {
		t.Fatalf("updated interval=%+v", changed)
	}
	call("create", `{"cron":"0 18 * * *","prompt":"提醒","stand_id":"other"}`, 400)
	call("delete", `{"id":"`+source.ID+`"}`, 404)
	outbound := decodeStandAPIResponse[TimerReceipt](t, call("create", `{"cron":"0 18 * * *","prompt":"发送进展到本对话","send":"auto"}`, 200))
	if outbound.Boundary == nil || outbound.Boundary.SendPolicy != "auto" || len(outbound.Boundary.AllowedActions) != 1 || outbound.Boundary.AllowedActions[0] != "reply" {
		t.Fatalf("auto-send scope: %+v", outbound)
	}
	script := decodeStandAPIResponse[TimerReceipt](t, call("create", `{"send":"auto",`+scriptDraftRequest[1:], 200))
	if script.ScriptStatus != "pending" || script.Boundary == nil || script.Boundary.SendPolicy != outbound.Boundary.SendPolicy ||
		len(script.Boundary.AllowedActions) != 1 || script.Boundary.AllowedActions[0] != "reply" {
		t.Fatalf("script must keep its own policy and wait for owner review: %+v", script)
	}
	call("pause", id, 200)
	call("resume", id, 200)
	updated := decodeStandAPIResponse[TimerReceipt](t, call("update", `{"id":"`+rule.ID+`","send":"always"}`, 200))
	if updated.Boundary == nil || updated.Boundary.SendPolicy != "always" || updated.Boundary.AllowedActions != nil {
		t.Fatalf("timer unexpectedly inherited the message CC policy: %+v", updated)
	}
	at := time.Now().Add(24 * time.Hour).Format(time.RFC3339)
	call("update", `{"id":"`+rule.ID+`","at":"`+at+`","prompt":"提醒我开会","send":"auto"}`, 200)
	got := decodeStandAPIResponse[TimerReceipt](t, call("resume", id, 200))
	live, _, _ := store.GetCC(rule.ID)
	if got.State != CCStateActive || live.CreatedBy != "user" || got.Schedule.OnceAt != at || got.Schedule.CronExpr != "" ||
		got.Prompt != "提醒我开会" || !live.allows(ActionTypeReply) || !live.allows(ActionTypeTodoCreate) || live.EffectiveSendPolicy() != "auto" {
		t.Fatalf("updated %+v", got)
	}
	call("update", `{"id":"`+rule.ID+`","send":"off"}`, 400)
	// 只有面板能改变动作。禁用全部动作和只允许插件的规则均不能通过改策略获得回复权限。
	for _, actions := range [][]string{{}, {"plugin:todos:todo_create"}} {
		live.Boundary = &CCBoundary{AllowedActions: actions, SendPolicy: "approval"}
		live = mustPutCCRule(t, store, live)
		call("update", `{"id":"`+rule.ID+`","send":"auto"}`, 200)
		call("update", `{"id":"`+rule.ID+`","prompt":"只向我汇报"}`, 200)
		live, _, _ = store.GetCC(rule.ID)
		if live.allows(ActionTypeReply) || live.EffectiveSendPolicy() != "auto" || !slices.Equal(live.Boundary.AllowedActions, actions) {
			t.Fatalf("changed panel permissions: got %+v, want actions %v", live.Boundary, actions)
		}
	}
	call("delete", id, 200)
	call("delete", id, 404)

	rule.State = CCStatePaused
	rule.Boundary = &CCBoundary{AllowedActions: []string{}}
	rule.When.Schedule = &dingconfig.CCSchedule{OnceAt: time.Now().Add(-time.Hour).Format(time.RFC3339)}
	mustPutCCRule(t, store, rule)
	if rec := call("resume", id, 400); !strings.Contains(rec.Body.String(), "重新选择执行时间") {
		t.Fatal("missing guidance for expired Once")
	}
}

func TestTimerCommandOwnerEvidence(t *testing.T) {
	s, _, sub, source := consoleTargetFixture(t)
	handler := s.Handler()
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/internal/timer/create", dailyTimerRequest, nil), 403)
	now := time.Now()
	for _, tc := range []struct {
		name   string
		modify func(*InboxItem)
		end    int
	}{
		{"member", func(i *InboxItem) { i.Instructions[0].OwnerAuthored = false }, 1},
		{"already delivered", func(i *InboxItem) { i.DeliveredInstrCount = 1 }, 1},
		{"queued only", func(i *InboxItem) {}, 0},
		{"timer", func(i *InboxItem) { i.TimerDueAt = &now }, 1},
		{"execution alone", func(i *InboxItem) { i.OriginItemID = "original"; i.Instructions = nil }, 0},
		{"timer execution", func(i *InboxItem) { i.OriginItemID = "original"; i.TimerDueAt = &now }, 1},
		{"stale binding", func(i *InboxItem) { i.CCVersion = "changed" }, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := newRoundItem(sub, nil, []UserInstruction{{OwnerAuthored: true, Content: "每天汇总"}})
			tc.modify(item)
			h := timerCommandTurn(t, s, source, item, 0, tc.end)
			requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/internal/timer/create", dailyTimerRequest, h), 403)
			requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/internal/timer/create", scriptDraftRequest, h), 403)
		})
	}
	// 普通执行结果回到 Proxy 时，本人仍可以追加新的要求。
	t.Run("owner steers result", func(t *testing.T) {
		steered := newRoundItem(sub, nil, []UserInstruction{{OwnerAuthored: true, Content: "每天汇总"}})
		steered.OriginItemID = "original"
		headers := timerCommandTurn(t, s, source, steered, 0, 1)
		requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/internal/timer/create", dailyTimerRequest, headers), 200)
	})
	command := &OwnerCommand{MessageID: "original", Content: "每天汇总"}
	item := newRoundItem(sub, []platformapi.Message{{ID: "proactive-1", Content: withCCStandDingTalkCommandSource(command.Content)}}, nil)
	item.OwnerCommand = command
	h := timerCommandTurn(t, s, source, item, 1, 0)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/internal/timer/create", dailyTimerRequest, h), 200)
	restricted := source
	restricted.Boundary = &CCBoundary{AllowedActions: []string{}}
	mustPutCCRule(t, s.engine.store, restricted)
	s.engine.reloadCCs()
	// 来源禁止动作并不影响新 CC 的审批默认值。
	for _, body := range []string{dailyTimerRequest, scriptDraftRequest} {
		path := "/api/internal/timer/create"
		requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, path, `{"send":"off",`+body[1:], h), 400)
		rec := standAPIRequest(handler, http.MethodPost, path, body, h)
		requireStandAPIStatus(t, rec, 200)
		got := decodeStandAPIResponse[TimerReceipt](t, rec)
		rule, ok, err := s.engine.store.GetCC(got.ID)
		if err != nil || !ok || !rule.allows(ActionTypeReply) || rule.allows(ActionTypeTodoCreate) ||
			rule.EffectiveSendPolicy() != dingconfig.SendPolicyApproval {
			t.Fatalf("boundary=%+v err=%v", rule.Boundary, err)
		}
	}
}

func TestTimerCommandRecheckBeforeWrite(t *testing.T) {
	s, store, sub, source := consoleTargetFixture(t)
	item := newRoundItem(sub, nil, []UserInstruction{{OwnerAuthored: true, Content: "删除提醒"}})
	timerCommandTurn(t, s, source, item, 0, 1)
	turn := ProxyTurnContext{ItemID: item.ID, Revision: item.CurrentRevision()}
	original := mustPutCCRule(t, store, timerAPIRule(source.StandID))
	changed := original
	changed.StandID = "another-stand"
	changed = mustPutCCRule(t, store, changed)
	if _, err := store.commitStandTimer(turn, source, original, original, true, time.Now()); err == nil {
		t.Fatal("deleted a reassigned timer")
	}
	if got, ok, err := store.GetCC(original.ID); err != nil || !ok || got.StandID != changed.StandID {
		t.Fatal("reassignment lost")
	}
	source2 := source
	source2.Boundary = &CCBoundary{AllowedActions: []string{}}
	source2.Prompt = "禁止外发"
	mustPutCCRule(t, store, source2)
	created := timerAPIRule(source.StandID)
	created.ID = "cc_new"
	if _, err := store.commitStandTimer(turn, source, CCRule{}, created, false, time.Now()); err == nil {
		t.Fatal("created after source changed")
	}
}
