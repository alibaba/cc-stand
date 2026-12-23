package bridge

import (
	"context"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/eventinbox"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// 事件入口（events.go）：事件源只写收件箱，轮次由派发器的处理方开出；
// 进程退出时没落到轮次上的输入，下次启动重新交付，且只处理一次。

func eventCounts(t *testing.T, engine *Engine) map[eventinbox.Status]int {
	t.Helper()
	counts, err := engine.eventDispatcher().Inbox().Counts()
	if err != nil {
		t.Fatal(err)
	}
	return counts
}

func nonDirectRounds(engine *Engine) []*InboxItem {
	var out []*InboxItem
	for _, item := range engine.store.ListInbox() {
		if !item.Direct {
			out = append(out, item)
		}
	}
	return out
}

// 没触发的消息留在对话的上下文里：收件箱里是 held；等触发消息把它一起带进轮次，两条都结束。
func TestMessageEventIsHeldUntilItLandsOnARound(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{behaviors: answering("好的")})
	sub.TriggerKeywords = []string{"处理"}

	engine.EnqueueMessage(sub, testMessage("m1", "先说点背景"))
	if counts := eventCounts(t, engine); counts[eventinbox.StatusHeld] != 1 || len(counts) != 1 {
		t.Fatalf("after a non-trigger message: %v, want one held event", counts)
	}
	time.Sleep(80 * time.Millisecond)
	if rounds := nonDirectRounds(engine); len(rounds) != 0 {
		t.Fatalf("a non-trigger message opened a round: %+v", rounds[0])
	}

	engine.EnqueueMessage(sub, testMessage("m2", "请处理一下"))
	waitFor(t, roundTestTimeout, func() bool {
		rounds := nonDirectRounds(engine)
		return len(rounds) == 1 && len(rounds[0].AllMessages()) == 2
	}, "the trigger message to open one round carrying both messages")
	waitFor(t, roundTestTimeout, func() bool {
		counts := eventCounts(t, engine)
		return counts[eventinbox.StatusHeld] == 0 && counts[eventinbox.StatusPending] == 0 && counts[eventinbox.StatusDone] == 2
	}, "both message events to be settled once they are on the round")
}

// 只读的对话不进 worker：事件直接结束，不留 held。
func TestMessageEventForReadOnlyConversationIsDone(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{behaviors: answering("好的")})
	sub.TriggerScope = dingconfig.TriggerScopeNone
	engine.EnqueueMessage(sub, testMessage("m1", "只同步，不处理"))
	if counts := eventCounts(t, engine); counts[eventinbox.StatusDone] != 1 || len(counts) != 1 {
		t.Fatalf("read-only conversation: %v, want one done event", counts)
	}
}

// 上一个进程接收了一条消息、还没落到轮次上就退出：收件箱里留着 held。启动时重新交付，开出轮次；
// 再重放一次（状态没记上）不会处理第二遍。
func TestUnfinishedMessageEventIsRedeliveredOnceAfterRestart(t *testing.T) {
	agent := &stubAgent{behaviors: answering("好的")}
	engine, sub := newRoundTestEngine(t, agent)
	inbox := engine.eventDispatcher().Inbox()
	msg := testMessage("m1", "帮我看一下")
	payload, err := encodeEventPayload(messageEventPayload{SubscriptionID: sub.ID, Message: msg})
	if err != nil {
		t.Fatal(err)
	}
	left := eventinbox.Event{Source: eventSourceIM, Kind: eventKindMessage, SourceKey: messageEventKey(sub.ID, msg, false), Scope: sub.ID, Payload: payload}
	stored, _, err := inbox.Put(left, eventinbox.PutAgain)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Mark(stored.ID, eventinbox.StatusHeld, "", ""); err != nil {
		t.Fatal(err)
	}

	if n := engine.RecoverEvents(context.Background()); n != 1 {
		t.Fatalf("redelivered %d events, want 1", n)
	}
	waitFor(t, roundTestTimeout, func() bool {
		rounds := nonDirectRounds(engine)
		return len(rounds) == 1 && len(rounds[0].AllMessages()) == 1 && rounds[0].AllMessages()[0].ID == "m1"
	}, "the redelivered message to open a round")
	waitFor(t, roundTestTimeout, func() bool { return agent.promptCount() == 1 }, "the round to reach the agent")
	drainEngine(engine)
	if got, _, _ := inbox.Get(stored.ID); got.Status != eventinbox.StatusDone || got.Outcome == "" {
		t.Fatalf("event after its message landed on a round = %+v", got)
	}

	// 同一条消息的事件又成了未结束（上次交付成功但状态没记上）：重放时被对话的消息索引挡住。
	if _, _, err := inbox.Put(left, eventinbox.PutAgain); err != nil {
		t.Fatal(err)
	}
	if n := engine.RecoverEvents(context.Background()); n != 1 {
		t.Fatalf("second recovery redelivered %d events, want 1", n)
	}
	time.Sleep(100 * time.Millisecond)
	drainEngine(engine)
	if rounds := nonDirectRounds(engine); len(rounds) != 1 || agent.promptCount() != 1 {
		t.Fatalf("replayed message was processed again: %d rounds, %d prompts", len(rounds), agent.promptCount())
	}
	if counts := eventCounts(t, engine); counts[eventinbox.StatusDone] != 1 || len(counts) != 1 {
		t.Fatalf("events after the second recovery = %v", counts)
	}
}

// 重放时对话已经不在了，或事件早于重放窗口：不处理，事件结束。
func TestRecoverEventsDropsGoneConversationsAndStaleEvents(t *testing.T) {
	agent := &stubAgent{behaviors: answering("好的")}
	engine, sub := newRoundTestEngine(t, agent)
	inbox := engine.eventDispatcher().Inbox()
	put := func(subID, msgID string) eventinbox.Event {
		t.Helper()
		msg := testMessage(msgID, "在吗")
		payload, err := encodeEventPayload(messageEventPayload{SubscriptionID: subID, Message: msg})
		if err != nil {
			t.Fatal(err)
		}
		stored, _, err := inbox.Put(eventinbox.Event{Source: eventSourceIM, Kind: eventKindMessage, SourceKey: messageEventKey(subID, msg, false), Scope: subID, Payload: payload}, eventinbox.PutAgain)
		if err != nil {
			t.Fatal(err)
		}
		return stored
	}
	now := time.Now()
	inbox.SetClockForTest(func() time.Time { return now.Add(-eventReplayWindow - time.Hour) })
	stale := put(sub.ID, "m-stale")
	inbox.SetClockForTest(time.Now)
	gone := put("sub_gone", "m-gone")

	if n := engine.RecoverEvents(context.Background()); n != 1 {
		t.Fatalf("redelivered %d events, want only the one inside the replay window", n)
	}
	time.Sleep(80 * time.Millisecond)
	if rounds := nonDirectRounds(engine); len(rounds) != 0 || agent.promptCount() != 0 {
		t.Fatalf("a stale or orphaned event opened a round: %d rounds", len(rounds))
	}
	if got, _, _ := inbox.Get(stale.ID); got.Status != eventinbox.StatusFailed {
		t.Fatalf("stale event = %+v, want expired", got)
	}
	if got, _, _ := inbox.Get(gone.ID); got.Status != eventinbox.StatusDone || got.Outcome == "" {
		t.Fatalf("event of a conversation that is gone = %+v, want done with a reason", got)
	}
}

// 控制台指令：轮次记着开出它的事件；同一事件再交付一次，找回同一个轮次。
func TestConsoleInstructionRoundIsOpenedOncePerEvent(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	engine.skipProactiveProcessingForTest = true
	item, err := engine.StartConsoleInstruction(context.Background(), sub.ID, "整理一下今天的事")
	if err != nil {
		t.Fatal(err)
	}
	if item.EventID == 0 || !item.ConsoleOrigin || item.SubscriptionID != sub.ID {
		t.Fatalf("console round = %+v", item)
	}
	inbox := engine.eventDispatcher().Inbox()
	ev, found, err := inbox.Get(item.EventID)
	if err != nil || !found || ev.Source != eventSourceConsole || ev.Kind != eventKindInstruction || ev.Scope != sub.ID ||
		ev.Status != eventinbox.StatusDone || ev.Outcome != item.ID {
		t.Fatalf("event of the console round = %+v found=%v err=%v", ev, found, err)
	}
	outcome, err := engine.handleInstructionEvent(context.Background(), ev)
	if err != nil {
		t.Fatal(err)
	}
	if again := eventItem(outcome); again == nil || again.ID != item.ID || len(engine.store.ListInbox()) != 1 {
		t.Fatalf("redelivering the event opened another round: %+v", again)
	}
	if _, err := engine.StartConsoleInstruction(context.Background(), "sub_missing", "x"); err == nil {
		t.Fatal("an instruction for an unknown conversation was accepted")
	}
}

// 主动发起：带来源侧标识的（对话里的一条命令消息）只开一轮；定时任务到期记为 cron 来源的事件。
func TestProactiveEventsDeduplicateBySourceKeyAndRecordTheirSource(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	engine.skipProactiveProcessingForTest = true
	command := &OwnerCommand{MessageID: "m-cmd", Content: "做一件事"}
	first, err := engine.submitProactive(context.Background(), eventSourceIM, "owner-command\x00"+sub.ID+"\x00m-cmd", sub, "做一件事", ProactiveOptions{ownerCommand: command})
	if err != nil {
		t.Fatal(err)
	}
	again, err := engine.submitProactive(context.Background(), eventSourceIM, "owner-command\x00"+sub.ID+"\x00m-cmd", sub, "做一件事", ProactiveOptions{ownerCommand: command})
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != first.ID || len(engine.store.ListInbox()) != 1 {
		t.Fatalf("the same command message opened %d rounds", len(engine.store.ListInbox()))
	}
	if first.OwnerCommand == nil || first.OwnerCommand.MessageID != "m-cmd" || first.EventID == 0 {
		t.Fatalf("owner command round = %+v", first)
	}

	scheduled, err := engine.StartProactiveWithOptions(context.Background(), sub.ID, "每天早上整理一下", ProactiveOptions{Source: "schedule", ScheduleID: "job-1", ScheduleDescription: "晨报"})
	if err != nil {
		t.Fatal(err)
	}
	inbox := engine.eventDispatcher().Inbox()
	if ev, _, _ := inbox.Get(scheduled.EventID); ev.Source != eventSourceCron || ev.Kind != eventKindProactive {
		t.Fatalf("schedule event = %+v", ev)
	}
	if len(scheduled.Events) == 0 || scheduled.Events[0].Metadata["schedule_id"] != "job-1" {
		t.Fatalf("scheduled round lost its schedule record: %+v", scheduled.Events)
	}
	manual, err := engine.StartProactive(context.Background(), sub.ID, "手动发起")
	if err != nil {
		t.Fatal(err)
	}
	if ev, _, _ := inbox.Get(manual.EventID); ev.Source != eventSourceConsole {
		t.Fatalf("manual proactive event = %+v", ev)
	}
}

// 没有状态库的引擎（只起引擎的场合）照样能提交事件：不落库，直接交付。
func TestEventsAreDeliveredWithoutAStore(t *testing.T) {
	engine := &Engine{}
	if inbox := engine.eventDispatcher().Inbox(); inbox != nil {
		t.Fatal("an engine without a store must not have an inbox")
	}
	if n := engine.RecoverEvents(context.Background()); n != 0 {
		t.Fatalf("recovered %d events without a store", n)
	}
	engine.PruneEvents(time.Now())
}

func TestEventDeliverySchemaMigration(t *testing.T) {
	for _, version := range []string{sqliteV11SchemaVersion, sqliteV12SchemaVersion} {
		t.Run("v"+version, func(t *testing.T) {
			dir := t.TempDir()
			s, err := NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			stored, _, err := s.EventInbox().Put(eventinbox.Event{Source: "console", Kind: "instruction", Scope: "g1", SourceKey: "old"}, eventinbox.PutOnce)
			if err != nil {
				t.Fatal(err)
			}
			if version == sqliteV11SchemaVersion {
				removeV12ArchiveForLegacyFixture(t, s)
				// 旧 IM 凭证的导入必须在接力字段创建前完成。
				im, _, err := s.EventInbox().Put(eventinbox.Event{Source: eventSourceIM, Kind: eventKindMessage, Scope: "g1", SourceKey: "g1\x00m1"}, eventinbox.PutOnce)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = s.EventInbox().Mark(im.ID, eventinbox.StatusDone, "round", ""); err != nil {
					t.Fatal(err)
				}
			}
			_, err = s.db.db.Exec(`DROP INDEX idx_events_due;
ALTER TABLE events DROP COLUMN request_hash;
ALTER TABLE events DROP COLUMN not_before_ms;
UPDATE meta SET value=? WHERE key='schema_version'`, version)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			got, ok, err := s.EventInbox().Get(stored.ID)
			if err != nil || !ok || got.Status != eventinbox.StatusPending || got.NotBeforeMS != 0 || got.RequestHash != "" {
				t.Fatalf("pending event changed: %+v %v", got, err)
			}
			if mark, _, err := s.db.metaGet(archiveMarker); err != nil || mark != "complete" {
				t.Fatalf("archive not published: %q, %v", mark, err)
			}
			if v, _, err := s.db.metaGet(metaSchemaVersion); err != nil || v != sqliteSchemaVersion {
				t.Fatalf("version %q, %v", v, err)
			}
			if version == sqliteV11SchemaVersion {
				var count int
				if err := s.db.db.QueryRow("SELECT count(*) FROM im_receipts WHERE message_id='m1' AND reason='base'").Scan(&count); err != nil || count != 1 {
					t.Fatalf("old IM receipt count=%d, err=%v", count, err)
				}
			}
			if err := s.db.migrateSQLiteV12ToV13(); err == nil {
				t.Fatal("migration bypassed version fence")
			}
		})
	}
}

func TestEventDeliverySchemaRollbackPreservesArchive(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.db.Exec(`DROP INDEX idx_events_due;
ALTER TABLE events DROP COLUMN request_hash;
ALTER TABLE events DROP COLUMN not_before_ms;
UPDATE meta SET value='12' WHERE key='schema_version';
CREATE TRIGGER reject_delivery_upgrade BEFORE UPDATE ON meta
WHEN OLD.key='schema_version' AND NEW.value='13'
BEGIN SELECT RAISE(ABORT,'reject delivery upgrade'); END;`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if next, err := NewStore(dir); err == nil {
		_ = next.Close()
		t.Fatal("version change unexpectedly succeeded")
	}
	db, err := openSQLiteBackend(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.close() }()
	v, _, err := db.metaGet(metaSchemaVersion)
	if err != nil || v != sqliteV12SchemaVersion {
		t.Fatalf("archive version %q, %v", v, err)
	}
	mark, _, err := db.metaGet(archiveMarker)
	if err != nil || mark != "complete" {
		t.Fatalf("archive marker %q, %v", mark, err)
	}
	var count int
	if err := db.db.QueryRow("SELECT count(*) FROM pragma_table_info('events') WHERE name IN ('not_before_ms','request_hash')").Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial event DDL: %d, %v", count, err)
	}
}

// 消息的事件标识：同一条消息在同一个对话里只有一个；@ 验证后的重投是另一个；没有 id 的消息不去重。
func TestMessageEventKey(t *testing.T) {
	msg := platformapi.Message{ID: "m1"}
	if a, b := messageEventKey("sub_a", msg, false), messageEventKey("sub_a", msg, true); a == "" || a == b {
		t.Fatalf("keys %q / %q", a, b)
	}
	if messageEventKey("sub_a", msg, false) == messageEventKey("sub_b", msg, false) {
		t.Fatal("the same message id in two conversations must not collide")
	}
	if messageEventKey("sub_a", platformapi.Message{OpenMessageID: "o1"}, false) == "" {
		t.Fatal("a message with only an open id still has a key")
	}
	if messageEventKey("sub_a", platformapi.Message{}, false) != "" {
		t.Fatal("a message without any id has no key")
	}
}

// 第 10 版有两条来路：dev/4.0 的插件体系（只有 plugins 表）和本分支 rebase 前的构建
// （只有 events 表）；升到第 11 版时两张表都补齐。
func TestEventInboxSchemaMigrationFromBothV10Lineages(t *testing.T) {
	for _, lineage := range []string{"plugins", "events"} {
		t.Run(lineage, func(t *testing.T) {
			dir := t.TempDir()
			s, err := NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			drop := "DROP TABLE events;"
			if lineage == "events" {
				drop = "DROP TABLE plugins; DROP TABLE plugin_trigger_runs;"
			}
			removeV12ArchiveForLegacyFixture(t, s)
			if _, err := s.db.db.Exec(drop + " UPDATE meta SET value='10' WHERE key='schema_version'"); err != nil {
				t.Fatal(err)
			}
			_ = s.Close()
			if s, err = NewStore(dir); err != nil {
				t.Fatalf("upgrade from the %s lineage: %v", lineage, err)
			}
			defer func() { _ = s.Close() }()
			if v, _, err := s.db.metaGet(metaSchemaVersion); err != nil || v != sqliteSchemaVersion {
				t.Fatalf("schema version after upgrade = %q, %v", v, err)
			}
			if _, _, err := s.EventInbox().Put(eventinbox.Event{Source: "plugin", Kind: "proactive", Scope: "standchat_x"}, eventinbox.PutOnce); err != nil {
				t.Fatalf("event inbox after upgrade: %v", err)
			}
			if _, err := s.db.db.Exec("SELECT COUNT(*) FROM plugins; SELECT COUNT(*) FROM plugin_trigger_runs"); err != nil {
				t.Fatalf("plugin tables after upgrade: %v", err)
			}
		})
	}
}

// 状态库从第 9 版升上来时补上 events 表。
func TestEventInboxSchemaMigration(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.EventInbox().Put(eventinbox.Event{Source: "console", Kind: "instruction", Scope: "sub_a"}, eventinbox.PutOnce); err != nil {
		t.Fatalf("fresh store has no usable event inbox: %v", err)
	}
	removeV12ArchiveForLegacyFixture(t, s)
	if _, err := s.db.db.Exec("DROP TABLE events; UPDATE meta SET value='9' WHERE key='schema_version'"); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if s, err = NewStore(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if v, _, err := s.db.metaGet(metaSchemaVersion); err != nil || v != sqliteSchemaVersion {
		t.Fatalf("schema version after upgrade = %q, %v", v, err)
	}
	if _, _, err := s.EventInbox().Put(eventinbox.Event{Source: "console", Kind: "instruction", Scope: "sub_a"}, eventinbox.PutOnce); err != nil {
		t.Fatalf("event inbox after upgrade: %v", err)
	}
	_ = s.Close()
	if _, err := s.EventInbox().Unfinished(); err == nil {
		t.Fatal("a closed store still served the event inbox")
	}
}
