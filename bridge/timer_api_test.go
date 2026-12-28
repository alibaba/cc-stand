package bridge

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func timerAPIRule(stand string) CCRule {
	return CCRule{
		ID: "cc_timer_api", StandID: stand, Folder: "定时汇报", Prompt: "汇总本群当天的消息",
		Source: CCSource{Kind: CCSourceTimer, Ref: "g1"},
		When:   CCWhen{Schedule: &dingconfig.CCSchedule{CronExpr: "0 18 * * *"}},
	}
}

func TestTimerScheduleStrictNext(t *testing.T) {
	c := timerAPIRule("s")
	plan, err := timerSchedule(c)
	if err != nil {
		t.Fatal(err)
	}
	local := time.Date(2026, 3, 20, 18, 0, 0, 0, time.Local)
	if got := plan.Next(local.UTC()); !got.Equal(local.AddDate(0, 0, 1)) {
		t.Fatalf("cron next=%v", got)
	}
	c.When.Schedule = &dingconfig.CCSchedule{OnceAt: "2024-03-01T09:00:00+08:00"}
	once, err := timerSchedule(c)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2024, 3, 1, 1, 0, 0, 0, time.UTC)
	if !once.Next(time.Time{}).Equal(at) || !once.Next(at).IsZero() || !once.Next(at.Add(-time.Second)).Equal(at) {
		t.Fatal("once plan depended on prior calls or returned an expired time")
	}
	c.When.Schedule.OnceAt = at.Format(time.RFC3339)
	equivalent, err := timerSchedule(c)
	if err != nil || equivalent.String() != once.String() {
		t.Fatalf("unstable once identity: %v", err)
	}
}

func TestTimerIntervalNextAndPreview(t *testing.T) {
	s, _, _, own := consoleTargetFixture(t)
	rule := timerAPIRule(own.StandID)
	rule.When.Schedule = &dingconfig.CCSchedule{IntervalSeconds: 7200}
	now := time.Now().Truncate(time.Millisecond)
	// 新建预览从现在算，已保存的规则从原创建时间算。
	if next, err := nextTimerDate(rule, now); err != nil || !next.Equal(now.Add(2*time.Hour)) {
		t.Fatalf("new interval preview = %v, err %v", next, err)
	}
	start := now.Add(-5 * time.Hour)
	saved, err := s.engine.PutTimerCC(rule, "", start)
	if err != nil {
		t.Fatal(err)
	}
	want := start.Add(6 * time.Hour)
	for _, at := range []time.Time{now, now.Add(time.Minute), want.Add(-time.Nanosecond)} {
		if next, reason := s.engine.timerNextAt(saved, at); next == nil || !next.Equal(want) {
			t.Fatalf("next after %v = %v (%s), want %v", at, next, reason, want)
		}
	}
	if next, err := nextTimerDate(saved, want); err != nil || !next.Equal(want.Add(2*time.Hour)) {
		t.Fatalf("due not advanced: %v, err %v", next, err)
	}
	rec := standAPIRequest(s.Handler(), http.MethodPost, "/api/cc/timer/preview?cc_id="+saved.ID, `{"interval_seconds":14400}`, nil)
	requireStandAPIStatus(t, rec, 200)
	if next := decodeStandAPIResponse[ccChoice](t, rec).NextAt; next == nil || !next.Equal(start.Add(8*time.Hour)) {
		t.Fatalf("edited interval preview = %v", next)
	}
}

func TestTimerCCRejectsMixedRules(t *testing.T) {
	bad := map[string]func(*CCRule){
		"missing schedule": func(c *CCRule) { c.When.Schedule = nil },
		"empty schedule":   func(c *CCRule) { c.When.Schedule = &dingconfig.CCSchedule{} },
		"two schedules":    func(c *CCRule) { c.When.Schedule.OnceAt = "2035-03-01T09:00:00Z" },
		"cron + interval":  func(c *CCRule) { c.When.Schedule.IntervalSeconds = 30 },
		"once + interval": func(c *CCRule) {
			c.When.Schedule = &dingconfig.CCSchedule{OnceAt: "2035-03-01T09:00:00Z", IntervalSeconds: 30}
		},
		"negative interval": func(c *CCRule) { c.When.Schedule = &dingconfig.CCSchedule{IntervalSeconds: -1} },
		"interval overflow": func(c *CCRule) { c.When.Schedule = &dingconfig.CCSchedule{IntervalSeconds: 1 << 34} },
		"no timezone":       func(c *CCRule) { c.When.Schedule = &dingconfig.CCSchedule{OnceAt: "2035-03-01T09:00:00"} },
		"six fields":        func(c *CCRule) { c.When.Schedule.CronExpr = "0 0 18 * * *" },
		"descriptor":        func(c *CCRule) { c.When.Schedule.CronExpr = "@every 1m" },
		"out of range":      func(c *CCRule) { c.When.Schedule.CronExpr = "0 28 * * *" },
		"empty prompt":      func(c *CCRule) { c.Prompt = "  " },
		"long prompt":       func(c *CCRule) { c.Prompt = strings.Repeat("a", maxSchedulePromptBytes+1) },
		"takeover":          func(c *CCRule) { c.Takeover = true },
		"scope":             func(c *CCRule) { c.When.TriggerScope = "me" },
		"semantic":          func(c *CCRule) { c.When.Semantic = &dingconfig.SemanticTrigger{Description: "待办"} },
		"keywords":          func(c *CCRule) { c.When.TriggerKeywords = []string{"hello"} },
		"reaction":          func(c *CCRule) { c.When.ReactionEmoji = "OK" },
		"plugin params":     func(c *CCRule) { c.When.PluginParams = map[string]any{"k": "v"} },
		"conversation":      func(c *CCRule) { c.Source.Kind = CCSourceConversation },
		"plugin":            func(c *CCRule) { c.Source.Kind = CCSourcePlugin },
	}
	for name, mutate := range bad {
		rule := timerAPIRule("s")
		mutate(&rule)
		if err := normalizeCC(&rule); !errors.Is(err, ErrCCInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTimerCCAPI(t *testing.T) {
	s, store, _, own := consoleTargetFixture(t)
	h := s.Handler()
	rule := timerAPIRule(own.StandID)
	rule.CreatedBy = "stand:spoof"
	due := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	rule.When.Schedule = &dingconfig.CCSchedule{OnceAt: due.Format(time.RFC3339)}
	send := func(method, path string, in any, want int) ccChoice {
		t.Helper()
		data, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		rec := standAPIRequest(h, method, path, string(data), nil)
		requireStandAPIStatus(t, rec, want)
		if want != http.StatusOK {
			return ccChoice{}
		}
		return decodeStandAPIResponse[ccChoice](t, rec)
	}
	path := "/api/cc/" + rule.ID
	preview := send(http.MethodPost, "/api/cc/timer/preview", rule.When.Schedule, http.StatusOK)
	if preview.NextAt == nil || !preview.NextAt.Equal(due) {
		t.Fatalf("preview=%+v", preview)
	}
	for _, spec := range []dingconfig.CCSchedule{{OnceAt: time.Now().Add(-time.Hour).Format(time.RFC3339)}, {CronExpr: "0 12 30 2 *"}} {
		send(http.MethodPost, "/api/cc/timer/preview", spec, http.StatusBadRequest)
	}
	for _, ref := range []string{"missing", standChatScopeID(own.StandID)} {
		bad := rule
		bad.Source.Ref = ref
		send(http.MethodPut, path, bad, http.StatusBadRequest)
	}
	saved := send(http.MethodPut, path, rule, http.StatusOK)
	read := send(http.MethodGet, path, nil, http.StatusOK)
	list := standAPIRequest(h, http.MethodGet, "/api/cc?source_kind=timer&source_ref=g1", "", nil)
	requireStandAPIStatus(t, list, http.StatusOK)
	rows := decodeStandAPIResponse[struct {
		CC []ccChoice `json:"cc"`
	}](t, list).CC
	if len(rows) != 1 {
		t.Fatalf("timer list=%+v", rows)
	}
	for _, got := range []ccChoice{saved, read, rows[0]} {
		if got.CreatedBy != CCCreatedByUser || got.Boundary != nil || !got.allows(ActionTypeReply) || got.EffectiveSendPolicy() != dingconfig.SendPolicyApproval || got.NextAt == nil || !got.NextAt.Equal(due) {
			t.Fatalf("timer view=%+v", got)
		}
	}
	if _, err := s.engine.consoleBinding("g1", consoleTarget{CCID: saved.ID, StandID: saved.StandID, Version: saved.Version}); err == nil {
		t.Fatal("timer selectable as @Stand target")
	}
	if got := mustTakeoverCC(t, store, "g1"); got.ID != own.ID {
		t.Fatal("timer replaced takeover")
	}
	s.engine.ccs.mu.RLock()
	matched := len(s.engine.ccs.stacked["g1"]) + len(s.engine.ccs.semantic["g1"])
	s.engine.ccs.mu.RUnlock()
	if matched != 0 {
		t.Fatal("timer joined message routing")
	}
	// 与消息 CC 一样，存储和回读必须区分未限制、禁止全部和只允许指定动作。
	for _, tc := range []struct {
		actions       []string
		reply, plugin bool
	}{
		{[]string{}, false, false},
		{[]string{"reply"}, true, false},
		{[]string{"plugin:todos:todo_create"}, false, true},
		{nil, true, true},
	} {
		edited := saved
		edited.Boundary = &CCBoundary{AllowedActions: tc.actions, SendPolicy: dingconfig.SendPolicyAuto}
		saved = send(http.MethodPut, path, edited, http.StatusOK)
		got := send(http.MethodGet, path, nil, http.StatusOK)
		if got.EffectiveSendPolicy() != dingconfig.SendPolicyAuto || got.allows(ActionTypeReply) != tc.reply ||
			pluginActionAllowedByCCBoundary("todos", "todo_create", got.Boundary) != tc.plugin {
			t.Fatalf("actions=%v read back as %+v", tc.actions, got.Boundary)
		}
	}
	for _, invalid := range []*CCBoundary{{AllowedActions: []string{"unknown"}}, {SendPolicy: "unknown"}} {
		bad := rule
		bad.Boundary = invalid
		send(http.MethodPut, path, bad, http.StatusBadRequest)
	}
	send(http.MethodPut, path, own, http.StatusBadRequest)
	send(http.MethodPut, "/api/cc/"+own.ID, rule, http.StatusBadRequest)
	moved := rule
	moved.Source.Ref = "d1"
	send(http.MethodPut, path, moved, http.StatusBadRequest)
	stale := saved
	saved.State = CCStatePaused
	saved.Boundary = &CCBoundary{AllowedActions: []string{}}
	paused := send(http.MethodPut, path, saved, http.StatusOK)
	if paused.NextAt != nil || paused.DisabledReason == "" {
		t.Fatal("paused timer shows a pending trigger")
	}
	stale.Prompt = "旧页面修改要求"
	send(http.MethodPut, path, stale, http.StatusConflict)
	send(http.MethodPut, path, stale.CCRule, http.StatusConflict)
	if got := send(http.MethodGet, path, nil, http.StatusOK); got.Version != paused.Version || got.State != CCStatePaused || got.allows(ActionTypeReply) {
		t.Fatal("stale save restored revoked actions or resumed the timer")
	}
	paused.State = CCStateActive
	if active := send(http.MethodPut, path, paused, http.StatusOK); active.NextAt == nil {
		t.Fatal("timer did not resume")
	}
	send(http.MethodDelete, path, nil, http.StatusOK)
	send(http.MethodPut, path, stale, http.StatusConflict)
	send(http.MethodGet, path, nil, http.StatusNotFound)
}

func TestTimerCCEngineCreateAndReschedule(t *testing.T) {
	s, _, _, own := consoleTargetFixture(t)
	rule := timerAPIRule(own.StandID)
	now := time.Now()
	rule.Source.Ref = "d1"
	rule.CreatedBy = "stand:" + own.StandID
	sourceBoundary := &CCBoundary{}
	rule.Boundary = sourceBoundary
	rule.When.Schedule = &dingconfig.CCSchedule{OnceAt: now.Add(-time.Hour).Format(time.RFC3339)}
	if _, err := s.engine.PutTimerCC(rule, "", now); !errors.Is(err, ErrCCInvalid) {
		t.Fatalf("past once accepted: %v", err)
	}
	rule.When.Schedule.OnceAt = now.Add(time.Hour).Format(time.RFC3339)
	saved, err := s.engine.PutTimerCC(rule, "", now)
	if err != nil {
		t.Fatal(err)
	}
	if sourceBoundary.AllowedActions != nil || sourceBoundary.SendPolicy != "" {
		t.Fatal("creating timer modified the source boundary")
	}
	if _, ok := s.engine.ccBinding(rule.ID); !ok {
		t.Fatal("timer not loaded")
	}
	later := now.Add(2 * time.Hour)
	rule.Prompt = "更新要求"
	rule.CreatedBy = CCCreatedByUser
	edited, err := s.engine.PutTimerCC(rule, ccVersion(saved), later)
	if err != nil || edited.CreatedBy != saved.CreatedBy || edited.CreatedAt != saved.CreatedAt {
		t.Fatalf("edited=%+v err=%v", edited, err)
	}
	rule.When.Schedule.OnceAt = now.Format(time.RFC3339)
	if _, err := s.engine.PutTimerCC(rule, ccVersion(edited), later); !errors.Is(err, ErrCCInvalid) {
		t.Fatalf("past reschedule accepted: %v", err)
	}
}

func TestTimerExpiredOnceNeedsRescheduleOnResume(t *testing.T) {
	f := newStandChatFixture(t, true)
	now := time.Now()
	rule := timerAPIRule(f.stand.ID)
	rule.Source.Ref, rule.State = "sub-self", CCStatePaused
	rule.When.Schedule = &dingconfig.CCSchedule{OnceAt: now.Add(-time.Hour).Format(time.RFC3339)}
	paused, err := f.engine.PutTimerCC(rule, "", now.Add(-2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	version := ccVersion(paused)
	rule.State = CCStateActive
	if _, err := f.engine.PutTimerCC(rule, version, now); !errors.Is(err, ErrCCInvalid) {
		t.Fatalf("expired Once resumed: %v", err)
	}
	if len(f.engine.timerCCEntries(now)) != 0 {
		t.Fatal("expired Once registered for catch-up after manual resume")
	}
	rule.When.Schedule.OnceAt = now.Add(time.Hour).Format(time.RFC3339)
	if _, err := f.engine.PutTimerCC(rule, version, now); err != nil {
		t.Fatal(err)
	}
}

func TestTimerCCWriteUsesTurnAuthority(t *testing.T) {
	s, store, sub, own := consoleTargetFixture(t)
	h := s.Handler()
	rule := timerAPIRule(own.StandID)
	data, err := json.Marshal(rule)
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/cc/" + rule.ID
	headers := map[string]string{ProxySubscriptionHeader: sub.ID}
	requireStandAPIStatus(t, standAPIRequest(h, http.MethodPut, path, string(data), headers), http.StatusForbidden)
	s.engine.pollMu.Lock()
	s.engine.cfg.Subscriptions[0].AgentRole = dingconfig.AgentRoleGlobal
	s.engine.pollMu.Unlock()
	item := newRoundItem(sub, []platformapi.Message{{ID: "m1", Content: "创建定时任务"}}, nil)
	item.StandID = own.StandID
	item.CCID = own.ID
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	headers[ProxyTurnCapabilityHeader] = installMissionTestTurn(t, s.engine, sub.ID, item.ID)
	rec := standAPIRequest(h, http.MethodPut, path, string(data), headers)
	requireStandAPIStatus(t, rec, http.StatusOK)
	if got := decodeStandAPIResponse[CCRule](t, rec); got.CreatedBy != "stand:"+own.StandID {
		t.Fatalf("creator=%s", got.CreatedBy)
	}
}
