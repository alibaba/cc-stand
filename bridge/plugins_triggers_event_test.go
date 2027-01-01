package bridge

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/bridge/eventinbox"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/plugins/runtime"
)

// 插件触发的全程：真实的日历来源 → 调度衔接 → 事件收件箱 → 处理方为触发它的那条 CC 开轮次。
// 框架自己的行为（条目、重试、限量）由 trigger_scheduler_test.go 用假来源覆盖。

type pluginTriggerFixture struct {
	*standChatFixture
	sched *triggerScheduler
	rule  CCRule
	event platformapi.CalendarEvent
}

func newPluginTriggerFixture(t *testing.T) *pluginTriggerFixture {
	t.Helper()
	start := time.Now().Add(20 * time.Minute).Truncate(time.Second)
	f := &pluginTriggerFixture{standChatFixture: newStandChatFixture(t, true), event: platformapi.CalendarEvent{
		ID: "ev-1", Title: "产品评审会", Start: start.Format(time.RFC3339), End: start.Add(time.Hour).Format(time.RFC3339),
	}}
	f.engine.skipProactiveProcessingForTest = true
	pm := f.server.pluginManager()
	if _, err := pm.Install("calendar", []string{"calendar.read", "calendar.write"}, ""); err != nil {
		t.Fatal(err)
	}
	f.putRule(t, CCRule{
		ID: "cc-cal-prep", StandID: f.stand.ID, Folder: "meeting-prep", State: CCStateActive, Prompt: "准备评审材料",
		Source: CCSource{Kind: CCSourcePlugin, Ref: "calendar:before_event"},
		When:   dingconfig.CCWhen{PluginParams: map[string]any{"lead_minutes": 30, "title_keywords": []string{"评审"}}},
	})
	calendar, _ := pluginruntime.DefaultRegistry.Lookup("calendar")
	source := calendar.Triggers(func(context.Context) pluginruntime.Env {
		return pluginruntime.Env{Calendar: fixtureCalendar{event: &f.event}}
	})["before_event"]
	f.engine.heartbeat.Store(newEngineHeartbeat())
	f.sched = newTriggerScheduler(f.engine, pm, func(PluginManifest, PluginTrigger) (TriggerBinding, bool) {
		return TriggerBinding{Source: source, Interval: time.Minute, Timeout: 30 * time.Second}, true
	})
	return f
}

// fixtureCalendar 是只有一条日程的日历。
type fixtureCalendar struct {
	platformapi.Calendar
	event *platformapi.CalendarEvent
}

func (c fixtureCalendar) ListCalendarEvents(context.Context, string, string, string, int) ([]platformapi.CalendarEvent, error) {
	return []platformapi.CalendarEvent{*c.event}, nil
}

func (f *pluginTriggerFixture) putRule(t *testing.T, rule CCRule) {
	t.Helper()
	stored, err := f.store.PutCC(rule, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f.rule = stored
}

func (f *pluginTriggerFixture) check(t *testing.T) {
	t.Helper()
	if err := f.sched.check(context.Background(), "calendar", checkScope{pluginID: "calendar"}); err != nil {
		t.Fatal(err)
	}
}

// storeEvent 写入一条上一个进程留下的、还没开轮次的插件事件。
func (f *pluginTriggerFixture) storeEvent(t *testing.T) eventinbox.Event {
	t.Helper()
	scope := standChatScopeID(f.stand.ID)
	payload, err := encodeEventPayload(proactiveEventPayload{
		SubscriptionID: scope, Content: "日程即将开始：「产品评审会」", Source: "plugin",
		PluginTrigger: &PluginTriggerSource{StandID: f.stand.ID, CCID: f.rule.ID, PluginID: "calendar", TriggerID: "before_event", EntityID: "ev-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ev, _, err := f.engine.eventDispatcher().Inbox().Put(eventinbox.Event{
		Source: eventSourcePlugin, Kind: eventKindProactive, SourceKey: "left-over", Scope: scope, Payload: payload,
	}, eventinbox.PutOnce)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func TestPluginTriggerOpensOneRoundPerOccurrence(t *testing.T) {
	f := newPluginTriggerFixture(t)
	f.check(t)
	f.check(t) // 同一次命中再报告：不开第二轮
	rounds := f.store.ListInbox()
	if len(rounds) != 1 {
		t.Fatalf("plugin trigger opened %d rounds, want 1", len(rounds))
	}
	item, scope := rounds[0], standChatScopeID(f.stand.ID)
	if item.SubscriptionID != scope || item.EventID == 0 || item.ChatSession != "" {
		t.Fatalf("round = scope %q, event %d, chat session %q", item.SubscriptionID, item.EventID, item.ChatSession)
	}
	if item.CCID != f.rule.ID || item.StandID != f.stand.ID || itemLane(item) == "" {
		t.Fatalf("round belongs to cc %q stand %q lane %q, want the triggering cc on its own lane", item.CCID, item.StandID, itemLane(item))
	}
	// 正文只有外部内容；本人写的要求在 CC 的交办说明里，不和它拼在一起。
	if !isPluginEventMessage(item.Message) || !strings.Contains(item.Message.Content, "产品评审会") || strings.Contains(item.Message.Content, "准备评审材料") {
		t.Fatalf("plugin trigger message = %q %q", item.Message.ID, item.Message.Content)
	}
	if len(item.Events) == 0 || item.Events[0].Metadata["cc_id"] != f.rule.ID || item.Events[0].Metadata["entity_id"] != "ev-1" {
		t.Fatalf("round lost its source record: %+v", item.Events)
	}

	// 改期后是另一次变化，重新触发。
	start := time.Now().Add(10 * time.Minute)
	f.event.Start, f.event.End = start.Format(time.RFC3339), start.Add(time.Hour).Format(time.RFC3339)
	f.check(t)
	if got := len(f.store.ListInbox()); got != 2 {
		t.Fatalf("rescheduled event left %d rounds, want 2", got)
	}
}

// 跑完整一轮：由触发 CC 选的 Stand 处理，带它的规则、工作子目录和边界；外部正文不是本人指令。
func TestPluginTriggerRoundRunsUnderTheTriggeringCC(t *testing.T) {
	f := newPluginTriggerFixture(t)
	f.engine.skipProactiveProcessingForTest = false
	rule := f.rule
	rule.Boundary = &CCBoundary{AllowedActions: []string{}, SendPolicy: dingconfig.SendPolicyAuto}
	f.putRule(t, rule)
	scope := standChatScopeID(f.stand.ID)
	var replyErr error
	f.agent.behaviors = []stubBehavior{{respond: func(string) string {
		turn, err := f.engine.ResolveProxyTurnContext(dispatch.ProcessingKey(scope, dispatch.CCLane(rule.ID)))
		if err != nil {
			t.Errorf("resolve the plugin round on its own lane: %v", err)
			return "失败"
		}
		_, replyErr = f.engine.InternalReply(context.Background(), turn.ItemID, "直接发出去", false, nil)
		return "评审要点"
	}}}
	f.check(t)
	rounds := f.store.ListInbox()
	if len(rounds) != 1 {
		t.Fatalf("plugin trigger opened %d rounds, want 1", len(rounds))
	}
	item := f.waitItem(t, rounds[0].ID, StatusPendingReply)
	if item.CCID != rule.ID || item.ReplyDraft != "评审要点" {
		t.Fatalf("round = cc %q draft %q", item.CCID, item.ReplyDraft)
	}
	if replyErr == nil || !strings.Contains(replyErr.Error(), "does not allow action") {
		t.Fatalf("reply outside the cc boundary = %v, want it denied", replyErr)
	}
	if f.agent.promptCount() != 1 || f.self.promptCount() != 0 {
		t.Fatalf("prompts: stand %d self %d", f.agent.promptCount(), f.self.promptCount())
	}

	realDir, _ := filepath.EvalSymlinks(f.dir)
	opts := f.captured.last()
	if want := filepath.Join(realDir, "workspace", "评审", rule.Folder); opts["work_dir"] != want {
		t.Fatalf("work_dir = %v, want %s", opts["work_dir"], want)
	}
	system, _ := opts["system_prompt"].(string)
	for _, want := range []string{"Stand：评审", "只看评审相关的事", "插件触发器交给", "准备评审材料", "只整理信息"} {
		if !strings.Contains(system, want) {
			t.Fatalf("system prompt missing %q", want)
		}
	}
	if prompt := f.agent.prompts[0]; !strings.Contains(prompt, "产品评审会") || !strings.Contains(prompt, "plugin_event") || strings.Contains(prompt, "owner_instruction") {
		t.Fatalf("external text must reach the agent as plugin_event, not owner_instruction:\n%s", prompt)
	}

	if _, found, err := f.store.TakeoverCC(scope); err != nil || found {
		t.Fatalf("the plugin round created a takeover cc: found=%v err=%v", found, err)
	}
	f.engine.reloadCCs()
	if b, ok := f.engine.ccBinding(rule.ID); !ok || b.broken != "" {
		t.Fatalf("plugin cc after a reload = %+v ok=%v", b, ok)
	}
}

// 上一个进程写了事件、还没开轮次就退出：重启后开出轮次；期间停用、改了归属或条件的，丢弃。
func TestLeftOverPluginEventIsCheckedAgainOnReplay(t *testing.T) {
	cases := map[string]struct {
		change func(t *testing.T, f *pluginTriggerFixture)
		opened int
	}{
		"unchanged": {func(*testing.T, *pluginTriggerFixture) {}, 1},
		"paused": {func(t *testing.T, f *pluginTriggerFixture) {
			rule := f.rule
			rule.State = CCStatePaused
			f.putRule(t, rule)
		}, 0},
		"moved to another stand": {func(t *testing.T, f *pluginTriggerFixture) {
			other, err := f.ws.CreateStand("", "另一个", "")
			if err != nil {
				t.Fatal(err)
			}
			rule := f.rule
			rule.StandID = other.ID
			f.putRule(t, rule)
		}, 0},
		"another trigger": {func(t *testing.T, f *pluginTriggerFixture) {
			rule := f.rule
			rule.Source.Ref = "calendar:after_event"
			f.putRule(t, rule)
		}, 0},
		"plugin disabled": {func(t *testing.T, f *pluginTriggerFixture) {
			off := false
			if _, err := f.server.pluginManager().Update("calendar", PluginPatch{Enabled: &off}); err != nil {
				t.Fatal(err)
			}
		}, 0},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newPluginTriggerFixture(t)
			stored := f.storeEvent(t)
			tc.change(t, f)
			if n := f.engine.RecoverEvents(context.Background()); n != 1 {
				t.Fatalf("redelivered %d events, want 1", n)
			}
			if got := len(f.store.ListInbox()); got != tc.opened {
				t.Fatalf("opened %d rounds, want %d", got, tc.opened)
			}
			ev, _, err := f.engine.eventDispatcher().Inbox().Get(stored.ID)
			if err != nil || ev.Status != eventinbox.StatusDone || strings.HasPrefix(ev.Outcome, eventDroppedPrefix) != (tc.opened == 0) {
				t.Fatalf("event after replay = %+v, %v", ev, err)
			}
		})
	}
}

// 状态暂时读不到时不丢事件，留着下次再交付。
func TestPluginEventWaitsWhenStateIsUnavailable(t *testing.T) {
	f := newPluginTriggerFixture(t)
	stored := f.storeEvent(t)
	f.engine.plugins.Store(nil)
	if _, err := f.engine.handleProactiveEvent(context.Background(), stored); !errors.Is(err, dispatch.ErrDeferred) {
		t.Fatalf("handle without plugin state = %v, want deferred", err)
	}
}

// daemon 自己接上调度：新建 CC 后不等下一轮对账就开始检查，状态在接口上可见；停止后撤销。
func TestDaemonChecksPluginTriggers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	f := newStandChatFixture(t, true)
	f.engine.skipProactiveProcessingForTest = true
	writeScriptPlugin(t, f.server.pluginManager(), `echo '{"events":[{"entity_id":"e1","title":"流水线失败"}]}'`)
	handler := f.server.Handler()
	watches := func() []TriggerStatus {
		t.Helper()
		rec := standAPIRequest(handler, http.MethodGet, "/api/plugins/watches", "", nil)
		requireStandAPIStatus(t, rec, http.StatusOK)
		return decodeStandAPIResponse[struct{ Watches []TriggerStatus }](t, rec).Watches
	}
	if got := watches(); got == nil || len(got) != 0 {
		t.Fatalf("watches without a daemon = %+v, want an empty list", got)
	}
	if _, err := f.server.StartDaemon(); err != nil {
		t.Fatal(err)
	}
	defer f.server.stopDaemon()
	rec := standAPIRequest(handler, http.MethodPut, "/api/cc/cc-script",
		`{"stand_id":"`+f.stand.ID+`","folder":"ci","state":"active","source":{"kind":"plugin","ref":"probe:check"}}`, ownerOrigin)
	requireStandAPIStatus(t, rec, http.StatusOK)
	waitFor(t, 10*time.Second, func() bool {
		got := watches()
		return len(got) == 1 && !got[0].LastSuccess.IsZero() && len(f.store.ListInbox()) == 1
	}, "the new cc to be checked and its hit to open a round")
	f.server.stopDaemon()
	if got := watches(); len(got) != 0 {
		t.Fatalf("watches after the daemon stopped = %+v", got)
	}
}
