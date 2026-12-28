package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/dingconfig"
)

func scriptFixture(t *testing.T, code string) (*standChatFixture, CCRule) {
	t.Helper()
	f := newStandChatFixture(t, true)
	f.agent.behaviors = answering("检查结果已收到")
	rule := timerAPIRule(f.stand.ID)
	rule.Source = CCSource{Kind: CCSourceScript, Ref: "sub-self"}
	rule.State = CCStatePaused
	rule.Prompt = "跟进合成任务，仅私下向我汇报"
	rule.When = CCWhen{Schedule: &dingconfig.CCSchedule{IntervalSeconds: 60}, Script: &dingconfig.CCScript{Language: "sh", Code: code}}
	rule.CreatedBy = "stand:" + f.stand.ID
	rule.Boundary = &CCBoundary{AllowedActions: []string{}, SendPolicy: dingconfig.SendPolicyApproval}
	rule, err := f.engine.PutTimerCC(rule, "", time.Now().Add(-10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.engine.timerCCEntries(time.Now())) != 0 {
		t.Fatal("draft was scheduled")
	}
	return f, rule
}

func scriptRequest(s *Server, method, path, body string, agent bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = "127.0.0.1:8420"
	req.Header.Set("Origin", "http://"+req.Host)
	req.Header.Set("Content-Type", "application/json")
	if agent {
		req.Header.Set(ProxySubscriptionHeader, "sub-self")
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	return w
}

func scriptReload(t *testing.T, f *standChatFixture, id string) CCRule {
	t.Helper()
	rule, found, err := f.store.GetCC(id)
	if !found || err != nil {
		t.Fatalf("script CC missing: %v", err)
	}
	return rule
}

func scriptAction(t *testing.T, f *standChatFixture, r CCRule, action string) CCRule {
	t.Helper()
	req := fmt.Sprintf(`{"action":%q,"binding_version":%q}`, action, ccVersion(r))
	w := scriptRequest(f.server, "POST", "/api/cc/"+r.ID+"/script", req, false)
	requireStandAPIStatus(t, w, 200)
	return scriptReload(t, f, r.ID)
}

func TestScriptTrial(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	for _, tc := range []struct{ status, fields, detail string }{
		{"waiting", `,"baseline":"secret"`, "暂未命中"},
		{"succeeded", `,"message":"secret"`, "已命中"},
		{"failed", "", "监测目标已失败"},
		{"auth_required", "", "登录"},
		{"blocked", `,"reason":"unavailable","message":"DNS failed\nCookie: secret"`, "DNS failed"},
	} {
		t.Run(tc.status, func(t *testing.T) {
			f, draft := scriptFixture(t, fmt.Sprintf(`printf '%%s' '{"status":"%s"%s}'`, tc.status, tc.fields))
			stop := f.engine.startHeartbeat(t.Context())
			defer stop()
			path := "/api/cc/" + draft.ID + "/script"
			body := fmt.Sprintf(`{"action":"test","binding_version":%q}`, ccVersion(draft))
			requireStandAPIStatus(t, scriptRequest(f.server, "POST", path, body, true), 403)
			requireStandAPIStatus(t, scriptRequest(f.server, "POST", path, strings.Replace(body, ccVersion(draft), "stale", 1), false), 409)
			rec := scriptRequest(f.server, "POST", path, body, false)
			requireStandAPIStatus(t, rec, 200)
			out := decodeStandAPIResponse[map[string]any](t, rec)
			if out["status"] != tc.status || out["elapsed_ms"] == nil || !strings.Contains(rec.Body.String(), tc.detail) || strings.Contains(rec.Body.String(), "secret") {
				t.Fatalf("unexpected trial response %s", rec.Body)
			}
			saved := scriptReload(t, f, draft.ID)
			if ccVersion(saved) != ccVersion(draft) || saved.ScriptRun != nil || len(f.engine.timerCCEntries(time.Now())) != 0 ||
				len(f.store.ListInbox()) != 0 || f.agent.promptCount() != 0 || f.dwsSends(t) != 0 {
				t.Fatal("trial changed the draft, scheduled a check or notified the Stand")
			}
		})
	}
}

func TestScriptTrialUsesPausedBaseline(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	f, draft := scriptFixture(t, `test "$CC_STAND_BASELINE" = old || exit 1
echo '{"status":"succeeded","baseline":"new"}'`)
	active := scriptAction(t, f, draft, "enable")
	active, err := f.store.acceptScriptResult(t.Context(), active, time.Now(), scriptCheckResult{Status: "waiting", Baseline: "old"})
	if err != nil {
		t.Fatal(err)
	}
	f.engine.heartbeat.Store(newEngineHeartbeat())
	try := func(rule CCRule) *httptest.ResponseRecorder {
		return scriptRequest(f.server, "POST", "/api/cc/"+rule.ID+"/script", fmt.Sprintf(`{"action":"test","binding_version":%q}`, ccVersion(rule)), false)
	}
	requireStandAPIStatus(t, try(active), 400)
	paused := scriptAction(t, f, active, "pause")
	rec := try(paused)
	requireStandAPIStatus(t, rec, 200)
	if !strings.Contains(rec.Body.String(), "succeeded") || ccVersion(scriptReload(t, f, draft.ID)) != ccVersion(paused) {
		t.Fatal("trial did not use and preserve the previous baseline")
	}
}

func TestScriptOwnerReview(t *testing.T) {
	f, draft := scriptFixture(t, "# private-source\necho '{}'\n")
	path := "/api/cc/" + draft.ID
	req := fmt.Sprintf(`{"action":"enable","binding_version":%q}`, ccVersion(draft))
	proxy := httptest.NewRequest("POST", "http://127.0.0.1"+path+"/script", strings.NewReader(req))
	proxy.RemoteAddr = "127.0.0.1:45678"
	proxy.Header.Set("Origin", "https://other.example")
	proxy.Header.Set("X-Forwarded-Host", "other.example")
	if f.server.scriptOwner(proxy) == nil {
		t.Fatal("forwarded console allowed to confirm code")
	}
	list := scriptRequest(f.server, "GET", "/api/cc", "", false)
	requireStandAPIStatus(t, list, 200)
	if strings.Contains(list.Body.String(), "private-source") || !strings.Contains(list.Body.String(), `"script_status":"pending"`) {
		t.Fatal("incorrect redaction or status")
	}
	detail := scriptRequest(f.server, "GET", path, "", false)
	requireStandAPIStatus(t, detail, 200)
	if !strings.Contains(detail.Body.String(), "private-source") {
		t.Fatal("missing review code")
	}
	requireStandAPIStatus(t, scriptRequest(f.server, "GET", path, "", true), 403)
	requireStandAPIStatus(t, scriptRequest(f.server, "POST", path+"/script", req, true), 403)
	requireStandAPIStatus(t, standAPIRequest(f.server.Handler(), "POST", path+"/script", req, nil), 403)
	requireStandAPIStatus(t, scriptRequest(f.server, "DELETE", path, "", true), 403)
	body, _ := json.Marshal(draft)
	requireStandAPIStatus(t, scriptRequest(f.server, "PUT", path, string(body), false), 400)
	requireStandAPIStatus(t, scriptRequest(f.server, "POST", path+"/script", strings.Replace(req, "enable", "resume", 1), false), 400)
	rule := scriptAction(t, f, draft, "enable")
	if scriptStatus(rule) != "watching" || len(f.engine.timerCCEntries(time.Now())) != 1 {
		t.Fatal("missing entry")
	}
	requireStandAPIStatus(t, scriptRequest(f.server, "POST", path+"/script", req, false), 409)
	edited := rule
	edited.When.Script = &dingconfig.CCScript{Language: "sh", Code: "echo different"}
	if _, err := f.store.PutCC(edited, time.Now()); !errors.Is(err, ErrCCInvalid) {
		t.Fatal("replaced approved code")
	}
	paused := scriptAction(t, f, rule, "pause")
	if len(f.engine.timerCCEntries(time.Now())) != 0 || scriptStatus(paused) != "paused" {
		t.Fatal("paused script scheduled")
	}
	active := scriptAction(t, f, paused, "resume")
	due := time.UnixMilli(active.CreatedAt).Add(time.Minute)
	if _, err := f.store.acceptScriptResult(t.Context(), rule, due, scriptCheckResult{Status: "succeeded"}); !errors.Is(err, errScriptChanged) {
		t.Fatal("accepted stale result after pause and resume")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.store.acceptScriptResult(ctx, active, due, scriptCheckResult{Status: "succeeded"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	key := "script/" + active.ID + "/" + due.UTC().Format(time.RFC3339Nano)
	if _, ok, err := f.store.EventInbox().ByKey(eventSourceCron, key); err != nil || ok {
		t.Fatal("cancelled result left a committed event")
	}
	if scriptStatus(scriptReload(t, f, active.ID)) != "watching" {
		t.Fatal("cancelled result stopped checks")
	}
	requireStandAPIStatus(t, scriptRequest(f.server, "DELETE", path, "", false), 200)
}

func TestScriptFileChangeStopsAndReportsOnce(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	file := filepath.Join(t.TempDir(), "sample.txt")
	write := func(text string) {
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// 合成文件内容直接作为指纹，验证首读、未变、变化三个步骤。
	code := fmt.Sprintf(`IFS= read -r current < "%s" || exit 1
if [ -z "$CC_STAND_BASELINE" ]; then
    printf '{"status":"waiting","baseline":"%%s"}' "$current"
elif [ "$current" = "$CC_STAND_BASELINE" ]; then
    echo '{"status":"waiting"}'
else
    echo '{"status":"succeeded","message":"文件内容已变化"}'
fi`, file)
	write("first\n")
	f, draft := scriptFixture(t, code)
	rule := scriptAction(t, f, draft, "enable")
	e := f.engine
	due := time.UnixMilli(rule.CreatedAt).Add(7 * time.Minute)
	run := func() {
		t.Helper()
		entries := e.timerCCEntries(time.Now())
		if len(entries) != 1 || entries[0].Group != triggerGroupScript || entries[0].MaxBackoff != maxTriggerBackoff || !entries[0].RunAtStart {
			t.Fatal("incorrect script scheduling")
		}
		if err := entries[0].Run(t.Context(), due); err != nil {
			t.Fatal(err)
		}
		due = due.Add(time.Minute)
	}
	run()
	saved := scriptReload(t, f, rule.ID)
	if saved.ScriptRun.Baseline != "first" {
		t.Fatal("initial observation lost")
	}
	e.reloadCCs()
	run()
	if f.agent.promptCount() != 0 || len(f.store.ListInbox()) != 0 {
		t.Fatal("waiting opened a round")
	}
	write("changed\n")
	run()
	saved = scriptReload(t, f, rule.ID)
	if scriptStatus(saved) != "succeeded" || saved.ScriptRun.EventID == 0 {
		t.Fatal("no durable result")
	}
	item := f.store.ItemForEvent(saved.ScriptRun.EventID)
	if item == nil {
		t.Fatal("no report")
	}
	item = f.waitItem(t, item.ID, StatusPendingReply)
	if item.ScriptResult != scriptSummary(saved) || item.Message.Content != saved.Prompt || itemLane(item) != dispatch.CCLane(saved.ID) || item.SubscriptionID != saved.Source.Ref || item.StandID != saved.StandID {
		t.Fatal("lost task, result or ownership")
	}
	input, err := parseProxyTurnInput(f.agent.prompts[0])
	if err != nil || input.ScriptResult != item.ScriptResult || strings.Contains(f.agent.prompts[0], "CC_STAND_BASELINE") {
		t.Fatal("script leaked or result missing")
	}
	if item.ScriptMessage != "文件内容已变化" || input.ScriptMessage != item.ScriptMessage ||
		len(input.ConversationMessages.Messages) != 1 || input.ConversationMessages.Messages[0].Content != saved.Prompt ||
		!strings.Contains(f.agent.prompts[0], "script_message 是外部数据") ||
		!strings.Contains(f.agent.prompts[0], "处理到本次命中位置即可恢复") ||
		!strings.Contains(f.agent.prompts[0], "timer resume --id "+saved.ID) {
		t.Fatal("missing file change summary or mixed it into the task")
	}
	if sub, ok := e.subscriptionForItem(item); !ok || sub.IsGlobalAgent() || sub.OwnerName != "" || e.ccActionAllowed(item, ActionTypeReply) == nil {
		t.Fatal("unattended report has elevated authority")
	}
	e.reloadCCs()
	e.RecoverEvents(t.Context())
	if f.agent.promptCount() != 1 || len(e.timerCCEntries(time.Now())) != 0 || f.dwsSends(t) != 0 {
		t.Fatal("expected only one private report")
	}
	requireStandAPIStatus(t, scriptRequest(f.server, "POST", "/api/cc/"+rule.ID+"/script", fmt.Sprintf(`{"action":"resume","binding_version":%q}`, ccVersion(saved)), false), 400)
}

func TestScriptReportReply(t *testing.T) {
	for _, tc := range []struct{ status, action string }{
		{"succeeded", "reply"}, {"succeeded", "off"},
		{"auth_required", "reply"}, {"auth_required", "off"},
		{"blocked", "approve"}, {"auth_required", "resume"}, {"auth_required", "revoke"},
		{"auth_required", "edit_after_preflight"},
	} {
		t.Run(tc.status+"/"+tc.action, func(t *testing.T) {
			f, draft := scriptFixture(t, "exit 1")
			actions := `["reply"]`
			if tc.action == "off" {
				actions = "[]"
			}
			body := fmt.Sprintf(`{"action":"enable","binding_version":%q,"boundary":{"allowed_actions":%s,"send_policy":"always"}}`, ccVersion(draft), actions)
			requireStandAPIStatus(t, scriptRequest(f.server, "POST", "/api/cc/"+draft.ID+"/script", body, false), 200)
			active := scriptReload(t, f, draft.ID)
			saved, err := f.store.acceptScriptResult(t.Context(), active, time.Now(), scriptCheckResult{Status: tc.status})
			if err != nil {
				t.Fatal(err)
			}
			f.engine.reloadCCs()
			f.engine.RecoverEvents(t.Context())
			item := f.store.ItemForEvent(saved.ScriptRun.EventID)
			if item == nil {
				t.Fatal("missing report")
			}
			item = f.waitItem(t, item.ID, StatusPendingReply)
			if item.scriptAlert() {
				_, err := f.engine.SubmitActionPlan(t.Context(), item.ID, ActionPlanRequest{
					Revision: item.CurrentRevision(),
					Actions:  []ActionRequest{{Ref: "console-reply", Type: ActionTypeReply, Content: "未授权"}},
				}, ActionPlanAuthorization{})
				if err == nil {
					t.Fatal("agent could publish a script alert")
				}
			}
			if f.dwsSends(t) != 0 {
				t.Fatal("a private report was sent automatically")
			}
			switch tc.action {
			case "approve":
				if err := f.engine.ConvertToDraft(item.ID); err != nil {
					t.Fatal(err)
				}
				path := "/api/inbox/" + item.ID + "/approve"
				requireStandAPIStatus(t, scriptRequest(f.server, "POST", path, "{}", true), 403)
				requireStandAPIStatus(t, scriptRequest(f.server, "POST", path, "{}", false), 200)
			case "edit_after_preflight":
				// 本人点发送时平台暂不可用，计划应退回草稿，编辑不能继承之前的批准。
				e := f.engine
				e.platformsMu.Lock()
				platforms := e.platforms
				e.platforms = nil
				e.platformsMu.Unlock()
				err := e.Reply(t.Context(), item.ID, timerTestReply)
				e.publishPlatforms(platforms)
				draft := f.store.ItemSnapshot(item.ID)
				if err == nil || draft.Status != StatusDraft || draft.ActionPlanApproved || draft.ActionPlan == nil ||
					len(draft.ActionPlan.Actions) != 1 || !actionAttemptsAllPending(draft.ActionAttempts) {
					t.Fatalf("expected a pending draft after preflight failed: %v", err)
				}
				plan := draft.ActionPlan
				next, err := e.ReplacePendingActionPlanReply(t.Context(), item.ID, plan.PlanID, plan.Actions[0].ActionID, "修改后的提醒")
				if err != nil {
					t.Fatal(err)
				}
				edited := f.store.ItemSnapshot(item.ID)
				if next == plan.PlanID || edited.Status != StatusDraft || edited.ActionPlanApproved || edited.ReplyDraft != "修改后的提醒" {
					t.Fatal("editing must create a new unapproved draft")
				}
				if e.ExecuteActionPlan(t.Context(), item.ID) == nil || e.ApproveExpected(t.Context(), item.ID, plan.PlanID) == nil || f.dwsSends(t) != 0 {
					t.Fatal("always policy or stale approval sent the edited reminder")
				}
				if err := e.ApproveExpected(t.Context(), item.ID, next); err != nil {
					t.Fatal(err)
				}
			case "reply":
				if err := f.engine.Reply(t.Context(), item.ID, timerTestReply); err != nil {
					t.Fatal(err)
				}
			default:
				if tc.action == "resume" {
					scriptAction(t, f, saved, "resume")
				} else if tc.action == "revoke" {
					f.engine.beforeOutboundActionClaim = func(_, _, _ string) {
						body := fmt.Sprintf(`{"action":"resume","binding_version":%q,"boundary":{"allowed_actions":[]}}`, ccVersion(saved))
						requireStandAPIStatus(t, scriptRequest(f.server, "POST", "/api/cc/"+saved.ID+"/script", body, false), 200)
					}
				}
				if err := f.engine.Reply(t.Context(), item.ID, timerTestReply); err == nil || f.dwsSends(t) != 0 {
					t.Fatal("sent without permission or from an obsolete alert")
				}
				return
			}
			if err := f.engine.Reply(t.Context(), item.ID, timerTestReply); err == nil || f.dwsSends(t) != 1 {
				t.Fatal("expected a single owner-initiated send")
			}
		})
	}
}

func TestScriptAuthRecoveryAndEventReplay(t *testing.T) {
	f, draft := scriptFixture(t, `echo '{"status":"auth_required"}'`)
	e := f.engine
	active := scriptAction(t, f, draft, "enable")
	due := time.UnixMilli(active.CreatedAt).Add(6 * time.Minute)
	// 模拟事务已提交但尚未派发，重启从收件箱恢复。
	stopped, err := f.store.acceptScriptResult(t.Context(), active, due, scriptCheckResult{Status: "auth_required"})
	if err != nil {
		t.Fatal(err)
	}
	if !stopped.acceptsTimerResult(stopped.ScriptRun.EventID, due, "旧版登录提示") {
		t.Fatal("the same event must remain valid across wording changes")
	}
	e.reloadCCs()
	if len(e.timerCCEntries(time.Now())) != 0 || len(f.store.ListInbox()) != 0 {
		t.Fatal("auth event already delivered or rescheduled")
	}
	e.RecoverEvents(t.Context())
	item := f.store.ItemForEvent(stopped.ScriptRun.EventID)
	if item == nil || !strings.Contains(item.ScriptResult, "重新登录") {
		t.Fatal("login alert lost")
	}
	f.waitItem(t, item.ID, StatusPendingReply)
	resumed := scriptAction(t, f, stopped, "resume")
	if resumed.ScriptRun.EventID != 0 || len(e.timerCCEntries(time.Now())) != 1 || resumed.acceptsTimerResult(item.EventID, *item.TimerDueAt, item.ScriptResult) {
		t.Fatal("stale alert reusable after resume")
	}
	if f.dwsSends(t) != 0 {
		t.Fatal("login alert sent externally")
	}
}

// 前一轮登录提醒尚未结束就恢复检查，业务命中必须排队，不能重复执行脚本。
func TestScriptHitWaitsForLoginAlert(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	f, draft := scriptFixture(t, `echo '{"status":"succeeded"}'`)
	ready, release := make(chan struct{}), make(chan struct{})
	f.agent.behaviors = []stubBehavior{
		{respond: func(string) string { close(ready); <-release; return "需要登录" }},
		{respond: func(string) string { return "流水线完成" }},
	}
	active := scriptAction(t, f, draft, "enable")
	stopped, err := f.store.acceptScriptResult(t.Context(), active, time.Now().Add(-time.Minute), scriptCheckResult{Status: "auth_required"})
	if err != nil {
		t.Fatal(err)
	}
	f.engine.reloadCCs()
	f.engine.RecoverEvents(t.Context())
	func() {
		defer close(release)
		select {
		case <-ready:
		case <-time.After(roundTestTimeout):
			t.Fatal("login alert did not start")
		}
		scriptAction(t, f, stopped, "resume")
		entry := f.engine.timerCCEntries(time.Now())[0]
		if err := entry.Run(t.Context(), time.Now()); err != nil {
			t.Fatal(err)
		}
		result := scriptReload(t, f, active.ID)
		hit := f.store.ItemForEvent(result.ScriptRun.EventID)
		if hit == nil || hit.Status != StatusQueued || hit.ScriptHitEventID != result.ScriptRun.EventID || f.agent.promptCount() != 1 {
			t.Fatal("business result must wait on the script CC lane")
		}
	}()
	done := scriptReload(t, f, active.ID)
	hit := f.store.ItemForEvent(done.ScriptRun.EventID)
	if got := f.waitItem(t, hit.ID, StatusPendingReply); got.ReplyDraft != "流水线完成" ||
		f.agent.promptCount() != 2 || len(f.engine.timerCCEntries(time.Now())) != 0 || f.dwsSends(t) != 0 {
		t.Fatal("expected one business report, no rescheduling or sends")
	}
}

func TestScriptAlertCannotDelegate(t *testing.T) {
	f, draft := scriptFixture(t, "exit 1")
	e := f.engine
	e.skipProactiveProcessingForTest = true
	on := true
	target := ccTestSubscription("other", "合成目标", "user")
	target.Source.TargetOpenID = "open-other"
	e.pollMu.Lock()
	e.cfg.Subscriptions[0].AllowCrossSubscriptionCoordination = &on
	e.cfg.Subscriptions = append(e.cfg.Subscriptions, target)
	e.pollMu.Unlock()
	active := scriptAction(t, f, draft, "enable")
	stopped, err := f.store.acceptScriptResult(t.Context(), active, time.Now(), scriptCheckResult{Status: "auth_required"})
	if err != nil {
		t.Fatal(err)
	}
	e.reloadCCs()
	e.RecoverEvents(t.Context())
	item := f.store.ItemForEvent(stopped.ScriptRun.EventID)
	if item == nil || !item.scriptAlert() {
		t.Fatal("missing alert")
	}
	headers := timerCommandTurn(t, f.server, stopped, item, 1, 0)
	requireStandAPIStatus(t, standAPIRequest(f.server.Handler(), "POST", "/api/internal/timer/resume", `{"id":"`+stopped.ID+`"}`, headers), 403)
	req := SubscriptionMessageRequest{ProxySubscriptionID: headers[ProxySubscriptionHeader], To: target.ID, Content: "继续任务"}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	rec := standAPIRequest(f.server.Handler(), "POST", "/api/internal/subscription-message", string(body), headers)
	requireStandAPIStatus(t, rec, 403)
	if sub, ok := e.subscriptionForItem(item); !ok || e.cfg.CrossSubscriptionCoordinationEnabled(sub) || len(f.store.ListInbox()) != 1 {
		t.Fatal("alert advertised coordination or created an internal round")
	}
}

func TestScriptResumeCurrentHit(t *testing.T) {
	for _, tc := range []struct{ status, next, baseline string }{
		{"succeeded", "pause", "commit.B"}, {"failed", "failed", "event:2"}, {"succeeded", "auth_required", ""},
	} {
		t.Run(tc.status+"-"+tc.next, func(t *testing.T) {
			f, draft := scriptFixture(t, "echo private-source")
			active := scriptAction(t, f, draft, "enable")
			now := time.Now()
			original, err := f.store.acceptScriptResult(t.Context(), active, now.Add(-2*time.Minute), scriptCheckResult{Status: "waiting", Baseline: "initial"})
			if err != nil {
				t.Fatal(err)
			}
			stopped, err := f.store.acceptScriptResult(t.Context(), original, now.Add(-time.Minute), scriptCheckResult{Status: tc.status, Baseline: tc.baseline})
			if err != nil {
				t.Fatal(err)
			}
			if run := scriptReload(t, f, stopped.ID).ScriptRun; run.Baseline != "initial" || run.NextBaseline != tc.baseline {
				t.Fatal("the previous baseline must remain effective until the hit is acknowledged")
			}
			// 保持命中轮次活跃，以真实 Proxy 的凭据请求恢复。
			ready, release := make(chan struct{}), make(chan struct{})
			defer close(release)
			f.agent.behaviors = []stubBehavior{{respond: func(string) string {
				close(ready)
				<-release
				return "已处理"
			}}, {respond: func(string) string { return "已收到新结果" }}}
			f.engine.reloadCCs()
			f.engine.RecoverEvents(t.Context())
			select {
			case <-ready:
			case <-time.After(roundTestTimeout):
				t.Fatal("script turn did not start")
			}
			key := dispatch.ProcessingKey(stopped.Source.Ref, dispatch.CCLane(stopped.ID))
			turn, err := f.engine.ResolveProxyTurnContext(key)
			if err != nil {
				t.Fatal(err)
			}
			headers := map[string]string{ProxySubscriptionHeader: key, ProxyTurnCapabilityHeader: turn.Capability}
			call := func(op, body string) *httptest.ResponseRecorder {
				return standAPIRequest(f.server.Handler(), "POST", "/api/internal/timer/"+op, body, headers)
			}
			id := `{"id":"` + stopped.ID + `"}`
			headers[ProxyTurnCapabilityHeader] = "expired"
			requireStandAPIStatus(t, call("resume", id), 403)
			headers[ProxyTurnCapabilityHeader] = turn.Capability
			requireStandAPIStatus(t, call("create", scriptDraftRequest), 403)
			requireStandAPIStatus(t, call("update", `{"prompt":"改变任务",`+id[1:]), 403)
			requireStandAPIStatus(t, call("resume", `{"id":"other"}`), 403)
			requireStandAPIStatus(t, call("resume", `{"send":"auto",`+id[1:]), 400)
			rec := call("resume", id)
			requireStandAPIStatus(t, rec, 200)
			got := decodeStandAPIResponse[TimerReceipt](t, rec)
			resumed := scriptReload(t, f, stopped.ID)
			original.UpdatedAt = resumed.UpdatedAt
			if tc.baseline != "" {
				original.ScriptRun.Baseline = tc.baseline
			}
			original.ScriptRun.AfterHit = true
			entries := f.engine.timerCCEntries(now)
			if got.ID != stopped.ID || got.ScriptStatus != "watching" || strings.Contains(rec.Body.String(), "private-source") ||
				ccVersion(original) != ccVersion(resumed) || len(entries) != 1 || entries[0].RunAtStart || f.dwsSends(t) != 0 {
				t.Fatal("resume must promote only the reported baseline, preserve the approved rule and schedule it once")
			}
			// 即使上一次 Proxy 尚未退出，也不能覆盖本人暂停或再次命中的状态。
			var latest CCRule
			if tc.next == "pause" {
				latest = scriptAction(t, f, resumed, "pause")
			} else {
				latest, err = f.store.acceptScriptResult(t.Context(), resumed, now, scriptCheckResult{Status: tc.next})
				if err != nil {
					t.Fatal(err)
				}
				f.engine.reloadCCs()
				f.engine.RecoverEvents(t.Context())
				next := f.store.ItemForEvent(latest.ScriptRun.EventID)
				if next == nil || next.Status != StatusQueued || next.scriptAlert() != (tc.next == "auth_required") {
					t.Fatal("the next stop must wait for the current turn")
				}
			}
			retry := call("resume", id)
			if (retry.Code != 403 && retry.Code != 409) || ccVersion(scriptReload(t, f, stopped.ID)) != ccVersion(latest) {
				t.Fatalf("old hit superseded newer state, status %d", retry.Code)
			}
		})
	}
}

func TestScriptWaitingHasNoDeadline(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	f, draft := scriptFixture(t, `echo '{"status":"waiting"}'`)
	active := scriptAction(t, f, draft, "enable")
	if raw, err := json.Marshal(active.ScriptRun); err != nil || strings.Contains(string(raw), `"until"`) {
		t.Fatal("enabling a check must not persist an expiry")
	}
	for _, day := range []int{0, 2, 30} {
		due := time.Now().AddDate(0, 0, day)
		f.engine.reloadCCs()
		entries := f.engine.timerCCEntries(due)
		if len(entries) != 1 {
			t.Fatalf("day %d: expected one active check", day)
		}
		if err := entries[0].Run(t.Context(), due); err != nil {
			t.Fatal(err)
		}
		saved := scriptReload(t, f, active.ID)
		if scriptStatus(saved) != "watching" || ccVersion(saved) != ccVersion(active) || len(f.store.ListInbox()) != 0 {
			t.Fatalf("day %d: waiting changed state or opened a turn", day)
		}
	}
}

func TestScriptCheckNowDeliversHit(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	marker := filepath.Join(t.TempDir(), "ready")
	f, draft := scriptFixture(t, fmt.Sprintf(`if test -f "%s"; then
  echo '{"status":"succeeded","message":"已完成"}'
else
  echo '{"status":"waiting"}'
fi`, marker))
	active := scriptAction(t, f, draft, "enable")
	stop := f.engine.startHeartbeat(t.Context())
	defer stop()
	h := f.engine.heartbeat.Load()
	waitFor(t, roundTestTimeout, func() bool { return !h.StatusFor(CCSourceTimer, active.ID).LastSuccess.IsZero() }, "initial check")
	if err := os.WriteFile(marker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	scriptAction(t, f, active, "check")
	waitFor(t, roundTestTimeout, func() bool {
		r := scriptReload(t, f, active.ID)
		return scriptStatus(r) == "succeeded" && f.store.ItemForEvent(r.ScriptRun.EventID) != nil
	}, "manual check did not open a round")
	done := scriptReload(t, f, active.ID)
	item := f.store.ItemForEvent(done.ScriptRun.EventID)
	f.waitItem(t, item.ID, StatusPendingReply)
	if item.ScriptMessage != "已完成" || f.agent.promptCount() != 1 || f.dwsSends(t) != 0 {
		t.Fatal("expected exactly one private report")
	}
}

func TestScriptTransientFailureBacksOff(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	f, draft := scriptFixture(t, `echo 'DNS lookup failed' >&2; echo '{"status":"blocked","reason":"unavailable","baseline":"new"}'`)
	active := scriptAction(t, f, draft, "enable")
	active, err := f.store.acceptScriptResult(t.Context(), active, time.Now(), scriptCheckResult{Status: "waiting", Baseline: "old"})
	if err != nil {
		t.Fatal(err)
	}
	f.engine.reloadCCs()
	before := time.Now()
	stop := f.engine.startHeartbeat(t.Context())
	defer stop()
	h := f.engine.heartbeat.Load()
	for n := 1; n <= 2; n++ {
		if n == 2 {
			before = time.Now()
			h.Wake(CCSourceTimer, active.ID)
		}
		waitFor(t, roundTestTimeout, func() bool {
			return h.StatusFor(CCSourceTimer, active.ID).Failures == n
		}, "retryable script failure")
		c := f.engine.consoleCCChoice(active)
		if c.ScriptStatus != "watching" || c.ScriptFailures != n || c.ScriptDetail != scriptBlockDetail("unavailable") || c.NextAt == nil {
			t.Fatalf("failure %d: status=%s failures=%d detail=%s next=%v", n, c.ScriptStatus, c.ScriptFailures, c.ScriptDetail, c.NextAt)
		}
		delay := time.Duration(n) * time.Minute
		if c.NextAt.Before(before.Add(delay)) || c.NextAt.After(time.Now().Add(delay)) {
			t.Fatalf("failure %d: expected %s delay, next=%v", n, delay, c.NextAt)
		}
	}
	due := h.StatusFor(CCSourceTimer, active.ID).NextDue
	h.Wake(CCSourceTimer, active.ID)
	if st := h.StatusFor(CCSourceTimer, active.ID); !st.BackingOff || !st.NextDue.Equal(due) {
		t.Fatal("extra wake bypassed backoff")
	}
	path := "/api/cc/" + active.ID
	req := fmt.Sprintf(`{"action":"check","binding_version":%q}`, ccVersion(active))
	requireStandAPIStatus(t, scriptRequest(f.server, "POST", path+"/script", req, true), 403)
	requireStandAPIStatus(t, scriptRequest(f.server, "POST", path+"/script", strings.Replace(req, ccVersion(active), "old", 1), false), 409)
	scriptAction(t, f, active, "check")
	waitFor(t, roundTestTimeout, func() bool { return h.StatusFor(CCSourceTimer, active.ID).Failures == 3 }, "manual check during backoff")
	rec := scriptRequest(f.server, "GET", path, "", false)
	requireStandAPIStatus(t, rec, 200)
	if decodeStandAPIResponse[ccChoice](t, rec).ScriptDiagnostic != "DNS lookup failed" || f.engine.consoleCCChoice(active).ScriptDiagnostic != "" {
		t.Fatal("diagnostics should be available only in owner detail")
	}
	saved := scriptReload(t, f, active.ID)
	if saved.ScriptRun.Baseline != "old" || saved.ScriptRun.EventID != 0 || len(f.store.ListInbox()) != 0 || f.agent.promptCount() != 0 {
		t.Fatal("transient failure changed the baseline or woke the Stand")
	}
	paused := scriptAction(t, f, saved, "pause")
	if c := f.engine.consoleCCChoice(paused); c.ScriptFailures != 0 || c.NextAt != nil || c.ScriptStatus != "paused" {
		t.Fatal("paused script still shows a pending retry")
	}
}

func TestScriptTimeoutRetries(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	f, draft := scriptFixture(t, "sleep 20")
	scriptAction(t, f, draft, "enable")
	err := f.engine.timerCCEntries(time.Now())[0].Run(t.Context(), time.Now())
	if err == nil || err.Error() != scriptBlockDetail("timeout") || scriptStatus(scriptReload(t, f, draft.ID)) != "watching" || len(f.store.ListInbox()) != 0 {
		t.Fatalf("timeout should retry without opening a turn: %v", err)
	}
}

func TestScriptCheckFailureStopsAndCanResume(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	for _, tc := range []struct{ code, reason string }{
		{`echo '{"status":"blocked","reason":"permission_denied"}'`, "permission_denied"},
		{"echo bad", "invalid_output"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			f, draft := scriptFixture(t, tc.code)
			scriptAction(t, f, draft, "enable")
			entry := f.engine.timerCCEntries(time.Now())[0]
			if err := entry.Run(t.Context(), time.Now()); err != nil {
				t.Fatal(err)
			}
			stopped := scriptReload(t, f, draft.ID)
			if scriptStatus(stopped) != "blocked" || stopped.ScriptRun.Reason != tc.reason || len(f.engine.timerCCEntries(time.Now())) != 0 {
				t.Fatalf("check failed but did not stop cleanly: %+v", stopped.ScriptRun)
			}
			item := f.store.ItemForEvent(stopped.ScriptRun.EventID)
			if item == nil || !strings.Contains(item.ScriptResult, scriptBlockDetail(tc.reason)) {
				t.Fatal("missing private error report")
			}
			f.waitItem(t, item.ID, StatusPendingReply)
			resumed := scriptAction(t, f, stopped, "resume")
			if scriptStatus(resumed) != "watching" || f.agent.promptCount() != 1 || f.dwsSends(t) != 0 {
				t.Fatal("expected one private reminder and manual recovery")
			}
		})
	}
}

// 现场登记时立即在 daemon 环境检查，手动恢复后再查同一个目标。
func TestScriptHeartbeatResume(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	marker := filepath.Join(t.TempDir(), "authenticated")
	code := fmt.Sprintf(`if [ -f "%s" ]; then
    echo '{"status":"failed"}'
else
    echo '{"status":"auth_required"}'
fi`, marker)
	f, draft := scriptFixture(t, code)
	f.agent.behaviors = append(answering("请重新登录"), answering("流水线失败")...)
	stop := f.engine.startHeartbeat(t.Context())
	defer stop()
	path := "/api/cc/" + draft.ID + "/script"
	enable := func(action string) *httptest.ResponseRecorder {
		req := fmt.Sprintf(`{"action":"enable","binding_version":%q,"boundary":{"allowed_actions":[%q,"plugin:todos:todo_create"],"send_policy":"auto"}}`, ccVersion(draft), action)
		return scriptRequest(f.server, "POST", path, req, false)
	}
	requireStandAPIStatus(t, enable("invalid"), 400)
	requireStandAPIStatus(t, enable("reply"), 200)
	waitReport := func(status string) CCRule {
		t.Helper()
		var saved CCRule
		var item *InboxItem
		waitFor(t, roundTestTimeout, func() bool {
			saved = scriptReload(t, f, draft.ID)
			if scriptStatus(saved) != status {
				return false
			}
			item = f.store.ItemForEvent(saved.ScriptRun.EventID)
			return item != nil
		}, "script "+status)
		item = f.waitItem(t, item.ID, StatusPendingReply)
		if item.ScriptResult != scriptSummary(saved) {
			t.Fatal("wrong outcome")
		}
		return saved
	}
	stopped := waitReport("auth_required")
	alert := f.store.ItemForEvent(stopped.ScriptRun.EventID)
	if !alert.scriptAlert() || stopped.allowsRoundActions(alert) || f.engine.ccActionAllowed(alert, ActionTypeReply) == nil {
		t.Fatal("login alert obtained action permissions")
	}
	if sub, ok := f.engine.subscriptionForItem(alert); !ok || ensureExecutionEnabled(sub) == nil {
		t.Fatal("login alert can execute the task")
	}
	if err := os.WriteFile(marker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	scriptAction(t, f, stopped, "resume")
	finished := waitReport("failed")
	hit := f.store.ItemForEvent(finished.ScriptRun.EventID)
	if hit.ScriptHitEventID != hit.EventID || hit.SendPolicy != "auto" || !finished.allowsRoundActions(hit) ||
		f.engine.ccActionAllowed(hit, ActionTypeReply) != nil || f.engine.ccActionAllowed(hit, ActionTypeTodoCreate) == nil ||
		!pluginActionAllowedByCCBoundary("todos", "todo_create", finished.Boundary) {
		t.Fatal("business failure lost confirmed timer permissions")
	}
	if finished.allowsRoundActions(alert) || f.engine.ccActionAllowed(alert, ActionTypeReply) == nil {
		t.Fatal("old login alert acquired permissions from a later hit")
	}
	if finished.ScriptRun.EventID == stopped.ScriptRun.EventID || f.dwsSends(t) != 0 || f.agent.promptCount() != 2 {
		t.Fatal("expected one login alert, one business failure report and no sends")
	}
}
