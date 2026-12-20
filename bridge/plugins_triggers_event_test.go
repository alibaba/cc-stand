package bridge

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/eventinbox"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// 插件触发器走事件收件箱：命中 → plugin/proactive 事件落库 → 派发器在 Stand 对话的范围上
// 开主动发起轮次，带插件触发的来源记录；不记在「我自己」名下，同一个去重键只开一轮。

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
	matches, err := ReconcilePluginTriggers(context.Background(), f.store, pm, deps, now)
	if err != nil || len(matches) != 1 {
		t.Fatalf("reconcile = %+v, %v, want one match", matches, err)
	}
	return f, matches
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
	if !strings.Contains(item.Message.Content, "产品评审会") || !strings.Contains(item.Message.Content, "准备评审材料") {
		t.Fatalf("plugin trigger round lost its prompt: %q", item.Message.Content)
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