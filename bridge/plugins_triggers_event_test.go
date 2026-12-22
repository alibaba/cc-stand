package bridge

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/bridge/eventinbox"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// 插件触发器走事件收件箱：命中 → plugin/proactive 事件落库 → 派发器为触发它的那条 CC 开轮次，
// 带插件触发的来源记录；不记在「我自己」名下，同一个去重键只开一轮。

func pluginTriggerFixture(t *testing.T) (*standChatFixture, []PluginTriggerMatch) {
	t.Helper()
	f := newStandChatFixture(t, true)
	f.engine.skipProactiveProcessingForTest = true
	pm := NewPluginManager(f.dir, f.store)
	if _, err := pm.Install("calendar", []string{"calendar.read", "calendar.write"}, ""); err != nil {
		t.Fatalf("Install calendar: %v", err)
	}
	rule := CCRule{
		ID:      "cc-cal-prep",
		StandID: f.stand.ID,
		Folder:  "meeting-prep",
		State:   CCStateActive,
		Source:  CCSource{Kind: CCSourcePlugin, Ref: "calendar:before_event"},
		When: dingconfig.CCWhen{PluginParams: map[string]any{
			"lead_minutes":   30,
			"title_keywords": []string{"评审"},
		}},
		Prompt: "准备评审材料",
	}
	if _, err := f.store.PutCC(rule, time.Now()); err != nil {
		t.Fatalf("PutCC: %v", err)
	}
	now := time.Date(2026, 12, 18, 17, 10, 0, 0, time.FixedZone("CST", 8*3600))
	deps := PluginTriggerDependencies{
		ListCalendarEvents: func(_ context.Context, _, _ string) ([]platformapi.CalendarEvent, error) {
			return []platformapi.CalendarEvent{
				{ID: "ev-1", Title: "产品评审会", Start: "2026-12-18T17:30:00+08:00", End: "2026-12-18T18:30:00+08:00"},
			}, nil
		},
	}
	watches, err := ResolveActivePluginWatches(f.store, pm)
	if err != nil {
		t.Fatalf("resolve watches: %v", err)
	}
	matches, err := matchPluginWatches(context.Background(), f.store, pm, deps, watches, now)
	if err != nil || len(matches) != 1 {
		t.Fatalf("match = %+v, %v, want one match", matches, err)
	}
	return f, matches
}

// 收件箱收下之后才记「已触发」：没收下的那次不记，留给下次检查重试。
func TestPluginTriggerIsRecordedOnlyAfterTheInboxAcceptsIt(t *testing.T) {
	f, matches := pluginTriggerFixture(t)
	fired := func() bool {
		t.Helper()
		ok, err := f.store.HasPluginTriggerFired(matches[0].DedupKey)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if fired() {
		t.Fatal("matching alone must not record the trigger as fired")
	}
	broken := matches[0]
	broken.CC.StandID = "stand_gone"
	f.server.dispatchPluginTriggerMatches(context.Background(), []PluginTriggerMatch{broken})
	if fired() || len(f.store.ListInbox()) != 0 {
		t.Fatal("a trigger the inbox never accepted was recorded as fired")
	}
	f.server.dispatchPluginTriggerMatches(context.Background(), matches)
	if !fired() || len(f.store.ListInbox()) != 1 {
		t.Fatalf("retry: fired=%v rounds=%d, want one recorded round", fired(), len(f.store.ListInbox()))
	}
}

func TestPluginTriggerGoesThroughEventInbox(t *testing.T) {
	f, matches := pluginTriggerFixture(t)
	f.server.dispatchPluginTriggerMatches(context.Background(), matches)

	scope := standChatScopeID(f.stand.ID)
	rounds := f.store.ListInbox()
	if len(rounds) != 1 {
		t.Fatalf("plugin trigger opened %d rounds, want 1", len(rounds))
	}
	item := rounds[0]
	if item.SubscriptionID != scope {
		t.Fatalf("plugin trigger round lives under %q, want the Stand chat scope %q", item.SubscriptionID, scope)
	}
	if item.EventID == 0 || item.ChatSession != "" {
		t.Fatalf("plugin trigger round = event %d, chat session %q; want an event-backed proactive round outside any chat session", item.EventID, item.ChatSession)
	}
	if item.CCID != "cc-cal-prep" || item.StandID != f.stand.ID || itemLane(item) == "" {
		t.Fatalf("plugin trigger round belongs to cc %q stand %q lane %q, want the triggering cc on its own lane", item.CCID, item.StandID, itemLane(item))
	}
	// 正文只有插件给的内容；本人写的要求在 CC 的交办说明里，不和它拼在一起。
	if !isPluginEventMessage(item.Message) || !strings.Contains(item.Message.Content, "产品评审会") || strings.Contains(item.Message.Content, "准备评审材料") {
		t.Fatalf("plugin trigger message = %q %q", item.Message.ID, item.Message.Content)
	}
	if len(item.Events) == 0 || item.Events[0].Metadata["plugin_id"] != "calendar" ||
		item.Events[0].Metadata["trigger_id"] != "before_event" || item.Events[0].Metadata["entity_id"] != "ev-1" ||
		item.Events[0].Metadata["cc_id"] != "cc-cal-prep" {
		t.Fatalf("plugin trigger round lost its source record: %+v", item.Events)
	}

	ev, found, err := f.engine.eventDispatcher().Inbox().Get(item.EventID)
	if err != nil || !found || ev.Source != eventSourcePlugin || ev.Kind != eventKindProactive ||
		ev.Scope != scope || ev.SourceKey != matches[0].DedupKey || ev.Status != eventinbox.StatusDone || ev.Outcome != item.ID {
		t.Fatalf("event of the plugin trigger round = %+v found=%v err=%v", ev, found, err)
	}

	// 同一次命中再提交：去重键挡住，不开第二轮。
	f.server.dispatchPluginTriggerMatches(context.Background(), matches)
	if len(f.store.ListInbox()) != 1 {
		t.Fatalf("the same trigger match opened %d rounds", len(f.store.ListInbox()))
	}
	// 同一行事件再交付：按轮次上记的事件 id 找回同一个轮次。
	outcome, err := f.engine.handleProactiveEvent(context.Background(), ev)
	if err != nil {
		t.Fatal(err)
	}
	if again := eventItem(outcome); again == nil || again.ID != item.ID || len(f.store.ListInbox()) != 1 {
		t.Fatalf("redelivering the event opened another round: %+v", again)
	}
}

// 跑完整一轮：由触发 CC 选的 Stand 处理，带它的规则、工作子目录和边界；外部正文不是本人指令；
// 不另建 Stand 或接管 CC。
func TestPluginTriggerRoundRunsUnderTheTriggeringCC(t *testing.T) {
	f, matches := pluginTriggerFixture(t)
	f.engine.skipProactiveProcessingForTest = false
	rule := matches[0].CC
	rule.Boundary = &CCBoundary{AllowedActions: []string{}, SendPolicy: dingconfig.SendPolicyAuto}
	if _, err := f.store.PutCC(rule, time.Now()); err != nil {
		t.Fatal(err)
	}
	scope := standChatScopeID(f.stand.ID)
	binding := dispatch.ProcessingKey(scope, dispatch.CCLane(rule.ID))
	var replyErr error
	f.agent.behaviors = []stubBehavior{{respond: func(string) string {
		turn, err := f.engine.ResolveProxyTurnContext(binding)
		if err != nil {
			t.Errorf("resolve the plugin round on its own lane: %v", err)
			return "失败"
		}
		_, replyErr = f.engine.InternalReply(context.Background(), turn.ItemID, "直接发出去", false, nil)
		return "评审要点"
	}}}
	f.server.dispatchPluginTriggerMatches(context.Background(), matches)
	rounds := f.store.ListInbox()
	if len(rounds) != 1 {
		t.Fatalf("plugin trigger opened %d rounds, want 1", len(rounds))
	}
	item := f.waitItem(t, rounds[0].ID, StatusPendingReply)
	if item.CCID != rule.ID || item.StandID != f.stand.ID || item.ReplyDraft != "评审要点" {
		t.Fatalf("round = cc %q stand %q draft %q", item.CCID, item.StandID, item.ReplyDraft)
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

// 上一个进程落库了插件事件、还没开轮次就退出：启动重交付在同一个范围上开出轮次。
func TestUnfinishedPluginTriggerEventIsRedeliveredAfterRestart(t *testing.T) {
	f, matches := pluginTriggerFixture(t)
	scope := standChatScopeID(f.stand.ID)
	payload, err := encodeEventPayload(proactiveEventPayload{
		SubscriptionID: scope, Content: "日程即将开始：「产品评审会」", Source: "plugin",
		PluginTrigger: &PluginTriggerSource{
			StandID: f.stand.ID, CCID: matches[0].CC.ID, PluginID: "calendar", TriggerID: "before_event",
			EntityID: "ev-1", OccurrenceTime: matches[0].OccurrenceTime,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	inbox := f.engine.eventDispatcher().Inbox()
	stored, _, err := inbox.Put(eventinbox.Event{
		Source: eventSourcePlugin, Kind: eventKindProactive, SourceKey: matches[0].DedupKey, Scope: scope, Payload: payload,
	}, eventinbox.PutOnce)
	if err != nil {
		t.Fatal(err)
	}

	if n := f.engine.RecoverEvents(context.Background()); n != 1 {
		t.Fatalf("redelivered %d events, want 1", n)
	}
	rounds := f.store.ListInbox()
	if len(rounds) != 1 || rounds[0].SubscriptionID != scope || rounds[0].EventID != stored.ID {
		t.Fatalf("redelivered plugin event rounds = %+v, want one round in %q backed by event %d", rounds, scope, stored.ID)
	}
	if got, _, _ := inbox.Get(stored.ID); got.Status != eventinbox.StatusDone || got.Outcome != rounds[0].ID {
		t.Fatalf("event after redelivery = %+v", got)
	}
}

// Watch 登记清单随 CC 暂停与插件停用实时收缩；重放时已暂停的插件 CC 不再补开轮次。
func TestPluginWatchRegistryAndPausedReplayDropped(t *testing.T) {
	f, matches := pluginTriggerFixture(t)
	watches, err := ResolveActivePluginWatches(f.store, f.server.pluginManager())
	if err != nil || len(watches) != 1 || watches[0].CCID != "cc-cal-prep" || watches[0].PluginID != "calendar" {
		t.Fatalf("active watches = %+v, %v", watches, err)
	}

	// 暂停该 CC：Watch 清单立即清空，且滞留事件重放时直接丢弃不开新轮次。
	rule, ok, err := f.store.GetCC("cc-cal-prep")
	if err != nil || !ok {
		t.Fatalf("GetCC: ok=%v err=%v", ok, err)
	}
	rule.State = CCStatePaused
	if _, err := f.store.PutCC(rule, time.Now()); err != nil {
		t.Fatalf("pause cc: %v", err)
	}
	watchesAfterPause, err := ResolveActivePluginWatches(f.store, f.server.pluginManager())
	if err != nil || len(watchesAfterPause) != 0 {
		t.Fatalf("expected 0 active watches after pause, got %+v err=%v", watchesAfterPause, err)
	}

	scope := standChatScopeID(f.stand.ID)
	payload, err := encodeEventPayload(proactiveEventPayload{
		SubscriptionID: scope, Content: "日程即将开始：「已暂停」", Source: "plugin",
		PluginTrigger: &PluginTriggerSource{
			StandID: f.stand.ID, CCID: matches[0].CC.ID, PluginID: "calendar", TriggerID: "before_event",
			EntityID: "ev-paused", OccurrenceTime: matches[0].OccurrenceTime,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ev, _, err := f.engine.eventDispatcher().Inbox().Put(eventinbox.Event{
		Source: eventSourcePlugin, Kind: eventKindProactive, SourceKey: matches[0].DedupKey + "|paused", Scope: scope, Payload: payload,
	}, eventinbox.PutOnce)
	if err != nil {
		t.Fatal(err)
	}
	if n := f.engine.RecoverEvents(context.Background()); n != 1 {
		t.Fatalf("RecoverEvents redelivered %d, want 1", n)
	}
	if len(f.store.ListInbox()) != 0 {
		t.Fatalf("paused plugin cc replay should not open a round, got %d", len(f.store.ListInbox()))
	}
	if got, _, _ := f.engine.eventDispatcher().Inbox().Get(ev.ID); got.Status != eventinbox.StatusDone {
		t.Fatalf("dropped plugin event status = %+v", got)
	}
}
