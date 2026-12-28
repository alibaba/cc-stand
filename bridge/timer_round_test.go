package bridge

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/bridge/eventinbox"
	"github.com/alibaba/cc-stand/dingconfig"
)

func fireTimer(t *testing.T, e *Engine, rule CCRule, due time.Time) eventinbox.Event {
	t.Helper()
	if err := e.submitTimerEvent(t.Context(), rule, due); err != nil {
		t.Fatal(err)
	}
	key := "timer/" + url.PathEscape(rule.ID) + "/" + due.UTC().Format(time.RFC3339Nano)
	event, found, err := e.store.EventInbox().ByKey(eventSourceCron, key)
	if err != nil || !found || event.Kind != eventKindTimer || event.Status != eventinbox.StatusDone || event.Actor != "system" || event.Scope != rule.Source.Ref {
		t.Fatalf("timer delivery: found=%v event=%+v err=%v", found, event, err)
	}
	return event
}

// 同一个 Stand 同时跟进日历和定时任务，两条规则各有自己的通道、发送策略和作用范围。
func TestTimerAndPluginCCsShareStand(t *testing.T) {
	f := newPluginTriggerFixture(t)
	due := time.Now().Add(time.Hour).Truncate(time.Second)
	timer := storeTimerForScheduler(t, f.standChatFixture, "cc-report", dingconfig.CCSchedule{OnceAt: due.Format(time.RFC3339)})
	plugin := f.rule
	plugin.Boundary = &CCBoundary{SendPolicy: dingconfig.SendPolicyAuto}
	f.putRule(t, plugin)
	f.engine.reloadCCs()

	f.check(t)
	fireTimer(t, f.engine, timer, due)
	rounds := f.store.ListInbox()
	if len(rounds) != 2 {
		t.Fatalf("got %d rounds, want one per CC", len(rounds))
	}
	for _, item := range rounds {
		rule, scope := plugin, standChatScopeID(f.stand.ID)
		if item.isTimer() {
			rule, scope = timer, timer.Source.Ref
		}
		if item.CCID != rule.ID || item.StandID != f.stand.ID || item.SubscriptionID != scope ||
			itemLane(item) != dispatch.CCLane(rule.ID) || item.SendPolicy != rule.EffectiveSendPolicy() {
			t.Fatalf("wrong binding: cc=%s scope=%s lane=%s policy=%s", item.CCID, item.SubscriptionID, itemLane(item), item.SendPolicy)
		}
		if binding, ok := f.engine.ccBindingForItem(item.ID); !ok || binding.rule.Source != rule.Source {
			t.Fatalf("lost binding for %s", rule.ID)
		}
	}
}

// 从共享内核补交漏掉的 Once，经真实 SQLite、派发器和 worker 运行模拟 Agent。
func TestTimerCCEndToEnd(t *testing.T) {
	for _, tc := range []struct {
		name     string
		boundary *CCBoundary
	}{
		{"default", nil},
		{"auto", &CCBoundary{SendPolicy: dingconfig.SendPolicyAuto}},
		{"always", &CCBoundary{SendPolicy: dingconfig.SendPolicyAlways}},
		{"no_actions", &CCBoundary{AllowedActions: []string{}, SendPolicy: dingconfig.SendPolicyAlways}},
	} {
		t.Run(tc.name, func(t *testing.T) { testTimerReport(t, tc.boundary) })
	}
}

func testTimerReport(t *testing.T, boundary *CCBoundary) {
	t.Helper()
	f := newStandChatFixture(t, true)
	f.agent.behaviors = answering("今天的进展")
	due := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	rule, err := f.engine.PutTimerCC(CCRule{ID: "cc_report", StandID: f.stand.ID, Folder: "日报", Prompt: "整理本对话的进展，只向我汇报", Boundary: boundary,
		Source: CCSource{Kind: CCSourceTimer, Ref: "sub-self"},
		When:   CCWhen{Schedule: &dingconfig.CCSchedule{OnceAt: due.Format(time.RFC3339)}}}, "", due.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	stop := f.engine.startHeartbeat(t.Context())
	defer stop()
	var id string
	waitFor(t, roundTestTimeout, func() bool {
		for _, it := range f.store.ListInbox() {
			if it.CCID == rule.ID {
				id = it.ID
				return true
			}
		}
		return false
	}, "timer round")
	item := f.waitItem(t, id, StatusPendingReply)
	if !item.matchesTimer(rule) || !item.TimerDueAt.Equal(due) || item.ChatSession != "" || item.CCVersion != "" || item.SendPolicy != rule.EffectiveSendPolicy() ||
		itemLane(item) != dispatch.CCLane(rule.ID) || item.EventID == 0 || item.ActionPlan != nil || item.ReplyDraft != "今天的进展" || item.Message.Content != rule.Prompt {
		t.Fatalf("incorrect timer round: %+v", item)
	}
	if f.self.promptCount() != 0 || f.agent.promptCount() != 1 || f.dwsSends(t) != 0 {
		t.Fatal("expected one private report from the chosen Stand")
	}
	input, err := parseProxyTurnInput(f.agent.prompts[0])
	if err != nil || input.BridgeState.SendPolicy != rule.EffectiveSendPolicy() || !input.BridgeState.Proactive {
		t.Fatalf("incorrect policy in timer input: %+v err=%v", input.BridgeState, err)
	}
	if sub, ok := f.engine.subscriptionForItem(item); !ok || sub.AgentRole != dingconfig.AgentRoleStandard || sub.OwnerName != "" || sub.IsGlobalAgent() {
		t.Fatal("timer inherited global authority")
	}
	if sub, ok := f.engine.rawSubscription(item.SubscriptionID); !ok || !sub.IsGlobalAgent() {
		t.Fatal("base identity changed")
	}
	if f.engine.proxyRuntimeKey(item.SubscriptionID, id) != ccSessionKey(rule.ID) {
		t.Fatal("timer used conversation session")
	}
	wantReply := boundary == nil || boundary.AllowedActions == nil
	if err := f.engine.ccActionAllowed(item, ActionTypeReply); (err == nil) != wantReply {
		t.Fatalf("reply permission: want=%v err=%v", wantReply, err)
	}
	// 同一个私密结果应当从对话和动态都能找到，不额外向平台发送。
	h := f.server.Handler()
	rec := standAPIRequest(h, http.MethodGet, "/api/subscriptions/sub-self/messages", "", nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	timeline := decodeStandAPIResponse[struct {
		Pending []*InboxItem `json:"pending"`
	}](t, rec)
	if len(timeline.Pending) != 1 || timeline.Pending[0].ID != item.ID || timeline.Pending[0].ReplyDraft != item.ReplyDraft {
		t.Fatal("timer report missing from its conversation")
	}
	rec = standAPIRequest(h, http.MethodGet, "/api/activity?stand_id="+rule.StandID, "", nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), item.ID) {
		t.Fatal("timer report missing from Stand activity")
	}
	event := fireTimer(t, f.engine, rule, due)
	if event.ID != item.EventID || event.Outcome != item.ID || f.agent.promptCount() != 1 {
		t.Fatal("duplicate Once")
	}
	// 建轮后、标记事件完成前崩溃，重放仍返回原轮次。
	if out, err := f.engine.handleTimerEvent(t.Context(), event); err != nil || out.Ref != item.ID {
		t.Fatalf("redelivery: %+v %v", out, err)
	}
}

func TestTimerCCReplayWindow(t *testing.T) {
	p := timerEventPayload{DueAt: time.Now()}
	limit := p.DueAt.Add(6 * time.Hour)
	if p.expired(limit) || !p.expired(limit.Add(time.Nanosecond)) {
		t.Fatal("the six-hour window must include its endpoint")
	}
}

func TestTimerCCGlobalGroupCannotManage(t *testing.T) {
	s, sub, rule, item := timerPromptFixture(t)
	e := s.engine
	e.pollMu.Lock()
	e.cfg.Subscriptions[0].AgentRole = dingconfig.AgentRoleGlobal
	e.pollMu.Unlock()
	if cfg, ok := e.rawSubscription(sub.ID); !ok || !cfg.IsGlobalAgent() {
		t.Fatal("fixture has no global role")
	}
	w := e.workerForItem(sub, item.ID)
	child := w.newExecutionResultRound(sub, w.resultRoundInput(ExecResultEvent{ItemID: item.ID, ExecID: "child", Result: "ok"}))
	child.Status = StatusProcessing
	if err := e.store.UpsertItem(child); err != nil {
		t.Fatal(err)
	}
	for _, it := range []*InboxItem{item, child} {
		b, cap := installContinuationTurn(t, e, it)
		headers := map[string]string{ProxySubscriptionHeader: b, ProxyTurnCapabilityHeader: cap}
		data, err := json.Marshal(rule)
		if err != nil {
			t.Fatal(err)
		}
		requireStandAPIStatus(t, standAPIRequest(s.Handler(), http.MethodPut, "/api/cc/"+rule.ID, string(data), headers), http.StatusForbidden)
	}
}

func TestTimerCCLateAndBusy(t *testing.T) {
	f := newStandChatFixture(t, true)
	e := f.engine
	e.skipProactiveProcessingForTest = true
	due := time.Now().Truncate(time.Minute).Add(-3 * time.Hour)
	cron := storeTimerForScheduler(t, f, "report", dingconfig.CCSchedule{CronExpr: "* * * * *"})
	expired := storeTimerForScheduler(t, f, "late", dingconfig.CCSchedule{OnceAt: due.Add(-4 * time.Hour).Format(time.RFC3339)})
	e.reloadCCs()
	for _, rule := range []CCRule{cron, expired} {
		event := fireTimer(t, e, rule, due.Add(-4*time.Hour))
		if event.Outcome != "skipped:expired" {
			t.Fatal(event.Outcome)
		}
	}
	if got := len(f.store.ListInbox()); got != 0 {
		t.Fatalf("late rounds %d", got)
	}
	first := fireTimer(t, e, cron, due)
	it := f.store.ItemSnapshot(first.Outcome)
	if !it.matchesTimer(cron) {
		t.Fatalf("missing 3h catchup: %+v", first)
	}
	if event := fireTimer(t, e, cron, due.Add(time.Minute)); event.Outcome != "skipped:busy" {
		t.Fatal(event.Outcome)
	}
	if _, err := f.store.MutateItem(it.ID, func(i *InboxItem) { i.Status = StatusDraft; i.ActiveExecIDs = []string{"exec"}; i.AsyncExec = true }); err != nil {
		t.Fatal(err)
	}
	if event := fireTimer(t, e, cron, due.Add(2*time.Minute)); event.Outcome != "skipped:busy" {
		t.Fatal(event.Outcome)
	}
	if _, err := f.store.MutateItem(it.ID, func(i *InboxItem) { i.Status = StatusPendingReply; i.ActiveExecIDs = nil; i.AsyncExec = false }); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 3; i < 10; i++ {
		wg.Go(func() {
			if err := e.submitTimerEvent(t.Context(), cron, due.Add(time.Duration(i)*time.Minute)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := len(f.store.ListInbox()); got != 2 {
		t.Fatalf("expected one new round, got %d total", got)
	}
	if w := e.workerForItem(f.engine.cfg.Subscriptions[0], it.ID); len(w.waiting) != 0 {
		t.Fatal("busy callback queued a round")
	}
}

func TestTimerCCReplaysCurrentRuleAndRechecksBinding(t *testing.T) {
	e, main, side, _ := continuationFixture(t)
	due := time.Now().Truncate(time.Minute)
	rule := mustPutCCRule(t, e.store, CCRule{ID: "timer", Source: CCSource{Kind: CCSourceTimer, Ref: main.Source.Ref}, StandID: main.StandID,
		Folder: "汇总", Prompt: "旧要求", When: CCWhen{Schedule: &dingconfig.CCSchedule{CronExpr: "* * * * *"}}})
	payload, err := json.Marshal(timerEventPayload{CCID: rule.ID, DueAt: due})
	if err != nil {
		t.Fatal(err)
	}
	event, _, err := e.store.EventInbox().Put(eventinbox.Event{Source: eventSourceCron, Kind: eventKindTimer, Scope: rule.Source.Ref, SourceKey: "timer/replay", Payload: payload}, eventinbox.PutOnce)
	if err != nil {
		t.Fatal(err)
	}
	rule.StandID, rule.Prompt = side.StandID, "新要求"
	rule = mustPutCCRule(t, e.store, rule)
	e.reloadCCs()
	e.RecoverEvents(t.Context())
	item := e.roundForEvent(event)
	if !item.matchesTimer(rule) || item.Message.Content != rule.Prompt {
		t.Fatalf("replayed stale binding: %+v", item)
	}
	// 新轮次尚未投递，提前加一条引导不能使它绕过首次执行的检查。
	if _, err := e.store.MutateItem(item.ID, func(i *InboxItem) {
		i.Instructions = []UserInstruction{{Content: "请简短说明", OwnerAuthored: true}}
	}); err != nil {
		t.Fatal(err)
	}
	rule.Prompt = "改成别的要求"
	mustPutCCRule(t, e.store, rule)
	if _, state, _ := e.beginCCRound(item.SubscriptionID, item.ID); state != ccRoundBlocked {
		t.Fatal("queued item mixed old and new prompts")
	}
	rule.Prompt = item.Message.Content
	rule.StandID = main.StandID
	mustPutCCRule(t, e.store, rule)
	if _, state, _ := e.beginCCRound(item.SubscriptionID, item.ID); state != ccRoundBlocked {
		t.Fatal("queued item survived reassignment")
	}
	rule.StandID = side.StandID
	rule.State = CCStatePaused
	mustPutCCRule(t, e.store, rule)
	if _, state, _ := e.beginCCRound(item.SubscriptionID, item.ID); state != ccRoundBlocked {
		t.Fatal("queued item survived pause")
	}
	rule.State = CCStateActive
	rule.When.Schedule = &dingconfig.CCSchedule{OnceAt: due.Add(time.Hour).Format(time.RFC3339)}
	mustPutCCRule(t, e.store, rule)
	if _, state, _ := e.beginCCRound(item.SubscriptionID, item.ID); state != ccRoundBlocked {
		t.Fatal("queued item survived schedule change")
	}
}

func TestTimerCCFollowupKeepsOriginalConversation(t *testing.T) {
	s, _, _, item := timerPromptFixture(t)
	e := s.engine
	// 模拟执行过程中同一个订阅 ID 换了目标。回传不能借用新对话身份。
	e.pollMu.Lock()
	e.cfg.Subscriptions[0].Source.TargetOpenID = "another-account"
	sub := e.cfg.Subscriptions[0]
	e.pollMu.Unlock()
	w := e.workerForItem(sub, item.ID)
	in := w.resultRoundInput(ExecResultEvent{ItemID: item.ID, ExecID: "child", Result: "已整理"})
	result := w.newExecutionResultRound(sub, in)
	if err := e.store.UpsertItem(result); err != nil {
		t.Fatal(err)
	}
	if result.Source != item.Source {
		t.Fatal("execution result switched conversations")
	}
	if _, state, _ := e.beginCCRound(sub.ID, result.ID); state != ccRoundBlocked {
		t.Fatal("old result entered another conversation")
	}
}

func TestTimerCCDeleteStandAndConversation(t *testing.T) {
	f := newStandChatFixture(t, true)
	platform := storeTimerForScheduler(t, f, "platform", dingconfig.CCSchedule{CronExpr: "0 18 * * *"})
	if err := os.RemoveAll(filepath.Join(f.dir, "workspace", "评审")); err != nil {
		t.Fatal(err)
	}
	f.server.reloadCCs()
	if _, found, err := f.store.GetCC(platform.ID); err != nil || !found {
		t.Fatal("platform timer must be retained", err)
	}
	if next, reason := f.engine.timerNextAt(platform, time.Now()); next != nil || !strings.Contains(reason, "Stand") {
		t.Fatalf("missing assignee: %v %q", next, reason)
	}
	requireStandAPIStatus(t, standAPIRequest(f.server.Handler(), http.MethodDelete, "/api/subscriptions/sub-self", "", ownerOrigin), http.StatusOK)
	if _, found, err := f.store.GetCC(platform.ID); err != nil || found {
		t.Fatal("orphan platform timer", err)
	}
}

// 自动发送没有本人的批准，提交计划和认领动作都必须尊重最新规则。
func TestTimerCCRevocationBeforeSend(t *testing.T) {
	for _, stage := range []string{"submit", "claim"} {
		for _, change := range []string{"actions", "paused", "prompt", "time", "conversation", "schedule_off", "deleted", "reassigned", "extended_send_off", "recipient"} {
			t.Run(stage+"/"+change, func(t *testing.T) {
				f := newTimerApprovalFixture(t, dingconfig.SendPolicyAlways)
				f.changeBefore(t, change, stage)
				out, err := f.submit(t)
				if stage == "submit" && change == "extended_send_off" {
					if err != nil || out.Status != "plan_rejected" || len(out.Errors) != 1 || out.Errors[0].Reason != "allow_extended_send_disabled_for_proactive" {
						t.Fatalf("expected proactive plan rejection: result=%+v err=%v", out, err)
					}
				} else if err == nil {
					t.Fatalf("expected automatic send rejection: result=%+v", out)
				}
				if f.dwsSends(t) != 0 {
					t.Fatal("revoked action reached the platform")
				}
				if saved := f.store.ItemSnapshot(f.item.ID); stage == "submit" && saved.ActionPlan == nil {
					if change == "prompt" || change == "time" || change == "paused" {
						t.Fatal("changed timer must keep its unsent plan for review")
					}
					if saved.Status != f.item.Status || len(saved.ActionAttempts) != 0 {
						t.Fatal("rejection before plan commit changed the round")
					}
					return
				}
				f.requirePendingDraft(t)
				if stage == "claim" && change == "paused" {
					// 已提交的计划不能因认领被拒而一直占用通道。
					rule := mustPutCCRule(t, f.store, f.rule)
					f.engine.reloadCCs()
					due := f.item.TimerDueAt.Add(time.Minute)
					event := fireTimer(t, f.engine, rule, due)
					next := f.store.ItemSnapshot(event.Outcome)
					if !next.matchesTimer(rule) || !next.TimerDueAt.Equal(due) || next.ID == f.item.ID {
						t.Fatalf("next timer round blocked after resume: %s", event.Outcome)
					}
					f.requirePendingDraft(t)
				}
			})
		}
	}
}

func TestTimerDraftAfterRuleChange(t *testing.T) {
	for _, change := range []string{"paused", "time", "prompt"} {
		t.Run(change, func(t *testing.T) {
			f := newTimerApprovalFixture(t, dingconfig.SendPolicyApproval)
			f.changeBefore(t, change, "submit")
			id := f.requireDraft(t)
			item := f.store.ItemSnapshot(f.item.ID)
			edited, err := f.engine.ReplacePendingActionPlanReply(t.Context(), item.ID, id, item.ActionPlan.Actions[0].ActionID, timerTestReply+"修订稿")
			if err != nil || edited == id || edited != f.requirePendingDraft(t) {
				t.Fatalf("edit draft: plan=%q err=%v", edited, err)
			}
			f.requireApprovedSend(t, edited)
		})
	}
}

func TestTimerCCValidatesNewPlanBeforeCommit(t *testing.T) {
	s, _, rule, item := timerPromptFixture(t)
	store := s.engine.store
	item.SendPolicy = rule.EffectiveSendPolicy()
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	// 模拟入口检查后、首次提交前已撤回回复权限。原轮次上还没有动作。
	rule.Boundary = &CCBoundary{AllowedActions: []string{}}
	mustPutCCRule(t, store, rule)
	_, err := store.mutateActionItem(item.ID, nil, func(i *InboxItem) {
		i.ActionPlan = &ActionPlan{Actions: []Action{{ActionRequest: ActionRequest{Type: ActionTypeReply}}}}
		i.Status = StatusDraft
	})
	if err == nil || !strings.Contains(err.Error(), "不允许动作") {
		t.Fatalf("expected the new plan to be rejected, got %v", err)
	}
	if saved := store.ItemSnapshot(item.ID); saved.ActionPlan != nil || saved.Status != item.Status {
		t.Fatal("unauthorized plan persisted")
	}
}

func TestTimerPluginOnOwnerFollowup(t *testing.T) {
	s, sub, rule, origin := timerPromptFixture(t)
	e := s.engine
	item := newRoundItem(sub, nil, []UserInstruction{{Content: "把风险建成待办", OwnerAuthored: true}})
	item.ConsoleOrigin, item.Status = true, StatusProcessing
	e.continueStandChat(item, origin)
	if err := e.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	key, capability := installContinuationTurn(t, e, item)
	if _, err := s.pluginManager().Install("todos", []string{"todo.read", "todo.write"}, ""); err != nil {
		t.Fatal(err)
	}
	// 故意不传标题。通过授权后止于参数校验，不执行真实插件写入。
	check := func(want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/plugins/todos/actions/todo_create", strings.NewReader("{}"))
		req.Header.Set(ProxySubscriptionHeader, key)
		req.Header.Set(ProxyTurnCapabilityHeader, capability)
		_, err := s.handlePluginActionExecute(req, "todos", "todo_create")
		var result httpError
		if !errors.As(err, &result) || result.status != want || want == http.StatusBadRequest && !strings.Contains(result.msg, "title") {
			t.Fatalf("plugin: want %d, got %v", want, err)
		}
	}
	rule.Boundary = &CCBoundary{SendPolicy: dingconfig.SendPolicyApproval}
	mustPutCCRule(t, e.store, rule)
	check(http.StatusForbidden)
	rule.Boundary.SendPolicy = dingconfig.SendPolicyAuto
	mustPutCCRule(t, e.store, rule)
	check(http.StatusBadRequest)
	// 继承了控制台标志的执行回传或非本人指令，不得据此跳过原任务校验。
	item.OriginItemID = origin.ID
	if e.timerRoundValid(item, rule) {
		t.Fatal("execution inherited owner permission")
	}
	item.OriginItemID, item.Instructions[0].OwnerAuthored = "", false
	if e.timerRoundValid(item, rule) {
		t.Fatal("unverified instruction accepted")
	}
	rule.State = CCStatePaused
	mustPutCCRule(t, e.store, rule)
	check(http.StatusForbidden)
}

func TestTimerCCPluginUsesVerifiedBinding(t *testing.T) {
	s, _, rule, item := timerPromptFixture(t)
	item.SendPolicy = rule.EffectiveSendPolicy()
	if err := s.engine.store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	key, cap := installContinuationTurn(t, s.engine, item)
	rule.Boundary = &CCBoundary{AllowedActions: []string{}}
	mustPutCCRule(t, s.engine.store, rule)
	for _, body := range []string{`{}`, `{"cc_id":"other"}`, `{"stand_id":"other"}`} {
		req := httptest.NewRequest(http.MethodPost, "/api/plugins/todos/actions/todo_create", strings.NewReader(body))
		req.Header.Set(ProxySubscriptionHeader, key)
		req.Header.Set(ProxyTurnCapabilityHeader, cap)
		_, err := s.handlePluginActionExecute(req, "todos", "todo_create")
		var denied httpError
		if !errors.As(err, &denied) || denied.status != http.StatusForbidden || body == "{}" && !strings.Contains(denied.msg, "动作边界") {
			t.Fatalf("plugin action was not checked against the timer CC: %v", err)
		}
	}
}
