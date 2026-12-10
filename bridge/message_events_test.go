package bridge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func messageEventFixture(t *testing.T, ready bool) (*Engine, *Store, *messageEventLifecycle, messageEventTarget, *time.Time, string, string) {
	t.Helper()
	dir := t.TempDir()
	bin, calls, payload := filepath.Join(dir, "dws"), filepath.Join(dir, "calls"), filepath.Join(dir, "payload")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"chat message list --group"*)
    if [ -f %q ]; then cat %q; else echo '{"result":{"messages":[]}}'; fi ;;
  *) echo '{"result":{"conversations":[],"conversationMessagesList":[],"hasMore":false}}' ;;
esac
`, calls, payload, payload)
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	e, store := newConversationScanTestEngine(t, bin, dingconfig.SubscriptionConfig{
		ID: "one", Platform: "dingtalkdws", TriggerScope: "none", Source: dingconfig.SourceConfig{Type: "group", Target: "cid-one"},
	})
	now := time.Date(2026, 10, 23, 8, 0, 0, 0, time.UTC)
	e.pollNow = func() time.Time { return now }
	e.SetSelfInfo(&dingtalkdws.SelfInfo{Name: "Owner", UserID: "owner"})
	target := messageEventTarget{platform: "dingtalkdws", adapter: e.dwsAdapterFor("dingtalkdws")}
	ctx, cancel := context.WithCancel(context.Background())
	l := &messageEventLifecycle{ctx: ctx, cancel: cancel, entries: map[string]*messageEventConsumer{
		target.key(): {target: target, wanted: true, ready: ready, cancel: func() {}, pending: map[string]pendingMessageEvent{}},
	}}
	e.messageEvents.Store(l)
	t.Cleanup(func() { e.stopMessageEvents(l) })
	return e, store, l, target, &now, calls, payload
}

func queueMessageHint(l *messageEventLifecycle, target messageEventTarget, event dingtalkdws.MessageEvent) {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry := l.entries[target.key()]
	entry.revision++
	entry.pending[event.ConversationID] = pendingMessageEvent{event: event, revision: entry.revision}
}

func TestMessageEventsNoPollingPlatformsPreserveTalkCountAndStopConsumers(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	f.cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	f.cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	status := f.start(t)
	f.approve(t, f.startItem(t, status.TalkID).ID)
	f.transport.add(f.peerMessage("talk-without-subscriptions", "synthetic reply"))
	if got := f.engine.profilePollingPlatforms(f.engine.beginPollCycle()); len(got) != 0 {
		t.Fatalf("fixture unexpectedly has polling platforms: %v", got)
	}
	l := f.engine.startMessageEvents(context.Background(), t.TempDir())
	t.Cleanup(func() { f.engine.stopMessageEvents(l) })
	consumerCtx, cancel := context.WithCancel(context.Background())
	target := messageEventTarget{platform: "dingtalkdws", profile: talkEngineProfile}
	l.entries[target.key()] = &messageEventConsumer{
		target: target, wanted: true, ready: true, cancel: cancel,
		pending: map[string]pendingMessageEvent{"old-conversation": {revision: 1}},
	}
	if n, err := f.engine.PollOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("talk-only poll = %d, %v; want one ingested reply", n, err)
	}
	ready, hints, _ := l.snapshot(target)
	if ready || len(hints) != 0 || consumerCtx.Err() != context.Canceled {
		t.Fatal("no-platform exit retained the obsolete event consumer or hints")
	}
	if n, err := f.engine.PollOnce(context.Background()); err != nil || n != 0 || len(f.app.deliveries()) != 1 {
		t.Fatalf("talk-only replay = %d, %v, deliveries=%d", n, err, len(f.app.deliveries()))
	}
}

func TestMessageEventsReduceIdleUnreadCommands(t *testing.T) {
	for _, tc := range []struct {
		name           string
		ready, enabled bool
		want           int
	}{
		{"connected", true, true, 1}, {"fallback", false, true, 12}, {"disabled", false, false, 60},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _, _, target, now, calls, _ := messageEventFixture(t, tc.ready)
			target.adapter.MessageEvents = tc.enabled
			for i := 0; i < 60; i++ {
				if _, err := e.PollOnce(context.Background()); err != nil {
					t.Fatal(err)
				}
				*now = now.Add(time.Second)
			}
			data, _ := os.ReadFile(calls)
			if got := strings.Count(string(data), "list-unread-conversations"); got != tc.want {
				t.Fatalf("unread calls = %d, want %d", got, tc.want)
			}
			if strings.Contains(string(data), "event consume") {
				t.Fatal("fixture started a real stream")
			}
		})
	}
}

func TestMessageEventsReadHistoryForAlreadyReadMessageAndDeduplicate(t *testing.T) {
	e, store, l, target, now, calls, payload := messageEventFixture(t, true)
	if _, err := e.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	created := now.Add(time.Second)
	*now = now.Add(2 * time.Second)
	if err := os.WriteFile(payload, []byte(fmt.Sprintf(`{"result":{"messages":[{"openMessageId":"m-one","openConversationId":"cid-one","content":"synthetic","timestamp":%d}]}}`, created.UnixMilli())), 0600); err != nil {
		t.Fatal(err)
	}
	hint := dingtalkdws.MessageEvent{ConversationID: "cid-one", MessageID: "m-one", CreatedAt: created}
	queueMessageHint(l, target, hint)
	if n, err := e.PollOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("event poll = %d, %v", n, err)
	}
	data, err := os.ReadFile(calls)
	if err != nil || strings.Count(string(data), "list-unread-conversations") != 1 {
		t.Fatalf("hint must ingest before the next unread check: %s, %v", data, err)
	}
	queueMessageHint(l, target, hint)
	*now = now.Add(time.Second)
	if n, err := e.PollOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("duplicate event = %d, %v", n, err)
	}
	if got := len(store.LoadMessages("one", 0, 0, 10)); got != 1 {
		t.Fatalf("stored messages = %d", got)
	}
	_, pending, _ := l.snapshot(target)
	if len(pending) != 0 {
		t.Fatal("durable hint remained pending")
	}
}

func TestMessageEventsUnreadTLSFailureDoesNotBlockHistoryIngest(t *testing.T) {
	e, store, l, target, now, calls, payload := messageEventFixture(t, true)
	if _, err := e.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(filepath.Dir(calls), "dws")
	script, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	failure := filepath.Join(filepath.Dir(calls), "tls-failure")
	unread := fmt.Sprintf(`case "$*" in
  *"list-unread-conversations"*)
    if [ -f %q ]; then
      echo '{"error":{"category":"api","reason":"tls_timeout"}}' >&2
      exit 1
    fi
    echo '{"result":{"conversations":[]}}'; exit 0 ;;
`, failure)
	if err := os.WriteFile(bin, []byte(strings.Replace(string(script), "case \"$*\" in\n", unread, 1)), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(failure, nil, 0600); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Minute + time.Second)
	if err := os.WriteFile(payload, []byte(fmt.Sprintf(`{"result":{"messages":[{"openMessageId":"m-during-tls-failure","openConversationId":"cid-one","content":"synthetic","timestamp":%d}]}}`, now.UnixMilli())), 0600); err != nil {
		t.Fatal(err)
	}
	hint := dingtalkdws.MessageEvent{ConversationID: "cid-one", MessageID: "m-during-tls-failure", CreatedAt: *now}
	queueMessageHint(l, target, hint)
	if n, err := e.PollOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("ingest with failed unread = %d, %v", n, err)
	}
	key := profileCollectorKey(target.platform, target.profile, profileCollectorUnread)
	backoff := e.profilePollBackoffs[key]
	if backoff.Failures != 1 || len(store.LoadMessages("one", 0, 0, 10)) != 1 {
		t.Fatalf("unread failure did not stay isolated: %+v", backoff)
	}
	if err := os.Remove(failure); err != nil {
		t.Fatal(err)
	}
	*now = backoff.NextAttemptAt
	queueMessageHint(l, target, hint)
	if n, err := e.PollOnce(context.Background()); err != nil || n != 0 || e.profilePollBackoffs[key].Failures != 0 || len(store.LoadMessages("one", 0, 0, 10)) != 1 {
		t.Fatalf("unread recovery duplicated or lost history: %d, %v", n, err)
	}
}

func TestMessageEventHintsSurviveProfileCooldownAndRetryBeforeUnread(t *testing.T) {
	e, store, l, target, now, calls, payload := messageEventFixture(t, true)
	if _, err := e.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	created := now.Add(time.Second)
	*now = created
	if err := os.WriteFile(payload, []byte(fmt.Sprintf(`{"result":{"messages":[{"openMessageId":"m-cooldown","openConversationId":"cid-one","content":"synthetic","timestamp":%d}]}}`, created.UnixMilli())), 0600); err != nil {
		t.Fatal(err)
	}
	queueMessageHint(l, target, dingtalkdws.MessageEvent{ConversationID: "cid-one", MessageID: "m-cooldown", CreatedAt: created})
	backoff := e.recordProfileRateLimit(target.platform, target.profile, *now)
	before, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	for now.Before(backoff.NextAttemptAt) {
		if n, err := e.PollOnce(context.Background()); err != nil || n != 0 {
			t.Fatalf("cooldown poll = %d, %v", n, err)
		}
		_, pending, _ := l.snapshot(target)
		if len(pending) != 1 {
			t.Fatal("profile cooldown discarded hint")
		}
		*now = now.Add(time.Second)
	}
	after, err := os.ReadFile(calls)
	if err != nil || string(before) != string(after) {
		t.Fatalf("profile cooldown issued DWS calls: %s, %v", after, err)
	}
	if n, err := e.PollOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("cooldown recovery = %d, %v", n, err)
	}
	_, pending, _ := l.snapshot(target)
	after, err = os.ReadFile(calls)
	if err != nil || len(pending) != 0 || len(store.LoadMessages("one", 0, 0, 10)) != 1 || strings.Count(string(after), "list-unread-conversations") != 1 {
		t.Fatalf("hint did not recover independently of unread: pending=%d calls=%s err=%v", len(pending), after, err)
	}
}

func TestMessageEventScanBudgetSkipsCoolingConversations(t *testing.T) {
	e, _, l, target, now, calls, _ := messageEventFixture(t, true)
	for i := 0; i < messageEventScanBudget; i++ {
		id := fmt.Sprintf("cooling-%d", i)
		cid := "cid-" + id
		e.cfg.Subscriptions = append(e.cfg.Subscriptions, dingconfig.SubscriptionConfig{
			ID: id, Platform: target.platform, TriggerScope: "none", Source: dingconfig.SourceConfig{Type: "group", Target: cid},
		})
		e.profilePollBackoffs[subscriptionConversationCollectorKey(target.platform, target.profile, id)] = profilePollBackoff{NextAttemptAt: now.Add(time.Minute)}
		queueMessageHint(l, target, dingtalkdws.MessageEvent{ConversationID: cid})
	}
	queueMessageHint(l, target, dingtalkdws.MessageEvent{ConversationID: "cid-one"})
	if _, err := e.ingestMessageEventHints(context.Background(), e.beginPollCycle(), l, target, *now, downloadOpts{}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(calls)
	if err != nil || strings.Count(string(data), "chat message list --group") != 1 || !strings.Contains(string(data), "--group cid-one") {
		t.Fatalf("cooling hints starved eligible conversation: %s, %v", data, err)
	}
	_, pending, _ := l.snapshot(target)
	if len(pending) != messageEventScanBudget {
		t.Fatalf("cooling hints must stay pending, got %d", len(pending))
	}
}

func TestMessageEventScanBudgetDefersEligibleOverflow(t *testing.T) {
	e, _, l, target, now, calls, _ := messageEventFixture(t, true)
	for i := 0; i <= messageEventScanBudget; i++ {
		id := fmt.Sprintf("eligible-%d", i)
		cid := "cid-" + id
		e.cfg.Subscriptions = append(e.cfg.Subscriptions, dingconfig.SubscriptionConfig{
			ID: id, Platform: target.platform, TriggerScope: "none", Source: dingconfig.SourceConfig{Type: "group", Target: cid},
		})
		queueMessageHint(l, target, dingtalkdws.MessageEvent{ConversationID: cid})
	}
	cycle := e.beginPollCycle()
	if _, err := e.ingestMessageEventHints(context.Background(), cycle, l, target, *now, downloadOpts{}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(calls)
	_, pending, _ := l.snapshot(target)
	if err != nil || strings.Count(string(data), "chat message list --group") != messageEventScanBudget || len(pending) != 1 {
		t.Fatalf("scan budget not enforced: pending=%d calls=%s err=%v", len(pending), data, err)
	}
	*now = now.Add(time.Second)
	if _, err := e.ingestMessageEventHints(context.Background(), cycle, l, target, *now, downloadOpts{}); err != nil {
		t.Fatal(err)
	}
	_, pending, _ = l.snapshot(target)
	if len(pending) != 0 {
		t.Fatal("overflow hint did not resume next cycle")
	}
}

func TestMessageEventUnknownConversationTriggersDiscoveryBeforeUnread(t *testing.T) {
	e, _, l, target, now, calls, _ := messageEventFixture(t, true)
	if _, err := e.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(calls, nil, 0600); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Second)
	queueMessageHint(l, target, dingtalkdws.MessageEvent{ConversationID: "cid-new", MessageID: "m-new", SingleChat: true, CreatedAt: *now})
	if _, err := e.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(calls)
	if err != nil || !strings.Contains(string(data), "list-all") || strings.Contains(string(data), "list-unread-conversations") {
		t.Fatalf("unknown hint waited for periodic unread/discovery: %s, %v", data, err)
	}
}

func TestMessageEventsRetryHistoryLagBehindCompletedCoverage(t *testing.T) {
	e, store, l, target, now, _, payload := messageEventFixture(t, true)
	if _, err := e.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	coverage := store.ConversationScanCursor("one")
	created := now.Add(-time.Second) // event timestamp is older than completed coverage.
	*now = now.Add(time.Second)
	queueMessageHint(l, target, dingtalkdws.MessageEvent{ConversationID: "cid-one", MessageID: "m-late", CreatedAt: created})
	cycle := e.beginPollCycle()
	if _, err := e.ingestMessageEventHints(context.Background(), cycle, l, target, *now, downloadOpts{}); err == nil {
		t.Fatal("history lag was acknowledged")
	}
	if got := store.ConversationScanCursor("one"); got != coverage {
		t.Fatalf("coverage advanced without message: %d -> %d", coverage, got)
	}
	_, pending, _ := l.snapshot(target)
	if len(pending) != 1 {
		t.Fatal("missing message hint lost")
	}
	if err := os.WriteFile(payload, []byte(fmt.Sprintf(`{"result":{"messages":[{"openMessageId":"m-late","openConversationId":"cid-one","content":"synthetic late","timestamp":%d}]}}`, created.UnixMilli())), 0600); err != nil {
		t.Fatal(err)
	}
	key := subscriptionConversationCollectorKey(target.platform, target.profile, "one")
	*now = e.profilePollBackoffs[key].NextAttemptAt
	if n, err := e.ingestMessageEventHints(context.Background(), cycle, l, target, *now, downloadOpts{}); err != nil || n != 1 {
		t.Fatalf("history repair = %d, %v", n, err)
	}
	_, pending, _ = l.snapshot(target)
	if len(pending) != 0 || len(store.LoadMessages("one", 0, 0, 10)) != 1 {
		t.Fatal("history repair not durable")
	}
}

func TestMessageEventsLocalTimeHintRepairsOlderHistoryBoundary(t *testing.T) {
	e, store, l, target, now, calls, payload := messageEventFixture(t, true)
	if _, err := e.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	coverage := store.ConversationScanCursor("one")
	created := now.Add(-2 * time.Minute)
	bin := filepath.Join(t.TempDir(), "event-consumer")
	script := fmt.Sprintf(`#!/bin/sh
echo '[event] ready event_count=2 bus_pid=42' >&2
echo '{"type":"user_im_message_receive_group_all","conversation_id":"cid-one","message_id":"m-old-local","create_time":"%s"}'
while IFS= read -r line; do :; done
`, created.In(time.Local).Format("2006-01-02 15:04:05"))
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	adapter := dingtalkdws.New(map[string]any{"dws_bin": bin, "discover_profiles": false})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	received, done := make(chan dingtalkdws.MessageEvent, 1), make(chan error, 1)
	go func() {
		done <- adapter.ListenMessageEvents(ctx, "corp-one", func() {}, func(event dingtalkdws.MessageEvent) {
			received <- event
			cancel()
		})
	}()
	var hint dingtalkdws.MessageEvent
	select {
	case hint = <-received:
	case <-time.After(5 * time.Second):
		t.Fatal("local-time event missing")
	}
	select {
	case <-done:
	case <-time.After(7 * time.Second):
		t.Fatal("event consumer did not stop")
	}
	queueMessageHint(l, target, hint)
	if err := os.WriteFile(calls, nil, 0600); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Second)
	cycle := e.beginPollCycle()
	if _, err := e.ingestMessageEventHints(context.Background(), cycle, l, target, *now, downloadOpts{}); err == nil {
		t.Fatal("unindexed boundary was acknowledged")
	}
	data, err := os.ReadFile(calls)
	wantStart := "--time " + created.Add(-2*time.Second).In(time.Local).Format("2006-01-02 15:04:05")
	if err != nil || !strings.Contains(string(data), wantStart) || store.ConversationScanCursor("one") != coverage {
		t.Fatalf("scan did not rewind to the old event without advancing coverage: %s, %v", data, err)
	}
	if err := os.WriteFile(payload, []byte(fmt.Sprintf(`{"result":{"messages":[{"openMessageId":"m-old-local","openConversationId":"cid-one","content":"synthetic late","timestamp":%d}]}}`, created.UnixMilli())), 0600); err != nil {
		t.Fatal(err)
	}
	*now = e.profilePollBackoffs[subscriptionConversationCollectorKey(target.platform, target.profile, "one")].NextAttemptAt
	if n, err := e.ingestMessageEventHints(context.Background(), cycle, l, target, *now, downloadOpts{}); err != nil || n != 1 {
		t.Fatalf("old local-time event repair = %d, %v", n, err)
	}
	queueMessageHint(l, target, hint)
	if n, err := e.ingestMessageEventHints(context.Background(), cycle, l, target, *now, downloadOpts{}); err != nil || n != 0 || len(store.LoadMessages("one", 0, 0, 10)) != 1 {
		t.Fatalf("repeated local-time event = %d, %v", n, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, reopened := newConversationScanTestEngine(t, filepath.Join(filepath.Dir(calls), "dws"), cycle.cfg.Subscriptions[0])
	restarted.SetSelfInfo(&dingtalkdws.SelfInfo{Name: "Owner", UserID: "owner"})
	if len(reopened.LoadMessages("one", 0, 0, 10)) != 1 || reopened.ConversationScanCursor("one") != now.UnixMilli() {
		t.Fatal("nonempty history or completed coverage did not survive reopening")
	}
	reopenedCycle := restarted.beginPollCycle()
	index := cycleSubscriptionIndexByID(reopenedCycle.cfg, "one")
	if n, caughtUp, err := restarted.reconcileConversationScan(context.Background(), reopenedCycle, index, restarted.dwsAdapterFor("dingtalkdws"), *now, conversationScanBoundary{MessageID: hint.MessageID, TimestampUnixMilli: hint.CreatedAt.UnixMilli()}, downloadOpts{}, nil); err != nil || n != 0 || !caughtUp || len(reopened.LoadMessages("one", 0, 0, 10)) != 1 {
		t.Fatalf("reopened history replay = %d, %v, %v", n, caughtUp, err)
	}
}

func TestMessageEventAcknowledgementPreservesNewerAndOtherProfileHints(t *testing.T) {
	_, _, l, target, _, _, _ := messageEventFixture(t, true)
	event := dingtalkdws.MessageEvent{ConversationID: "cid-one", MessageID: "m-one"}
	queueMessageHint(l, target, event)
	_, before, _ := l.snapshot(target)
	other := target
	other.profile = "corp-other"
	l.entries[other.key()] = &messageEventConsumer{target: other, wanted: true, ready: true, pending: map[string]pendingMessageEvent{}, cancel: func() {}}
	queueMessageHint(l, other, event)
	event.MessageID = "m-two"
	queueMessageHint(l, target, event)
	l.acknowledge(target, before[0], 0)
	_, pending, _ := l.snapshot(target)
	_, secondary, _ := l.snapshot(other)
	if len(pending) != 1 || pending[0].event.MessageID != "m-two" || len(secondary) != 1 {
		t.Fatal("ack consumed newer or other-profile event")
	}
	l.syncTargets(nil)
	_, pending, _ = l.snapshot(target)
	if len(pending) != 0 {
		t.Fatal("disabled route retained event hints")
	}
}

func TestMessageEventsDoNotRetryTerminalSubscriptionFailure(t *testing.T) {
	dir := t.TempDir()
	bin, calls := filepath.Join(dir, "dws"), filepath.Join(dir, "calls")
	if err := os.WriteFile(bin, []byte(fmt.Sprintf("#!/bin/sh\necho attempt >> %q\necho '{\"retryable\":false}' >&2\nexit 1\n", calls)), 0700); err != nil {
		t.Fatal(err)
	}
	e := &Engine{}
	l := e.startMessageEvents(context.Background(), dir)
	defer e.stopMessageEvents(l)
	target := messageEventTarget{platform: "dingtalkdws", profile: "corp-one", adapter: dingtalkdws.New(map[string]any{"dws_bin": bin, "discover_profiles": false})}
	l.syncTargets([]messageEventTarget{target})
	l.wg.Wait()
	for i := 0; i < 10; i++ {
		l.syncTargets([]messageEventTarget{target})
	}
	l.syncTargets(nil)
	l.syncTargets([]messageEventTarget{target}) // config edits cannot reset attempts.
	l.wg.Wait()
	data, _ := os.ReadFile(calls)
	if strings.Count(string(data), "attempt") != 1 {
		t.Fatalf("subscription create retried: %s", data)
	}
	e.stopMessageEvents(l)
	// A process/generation restart must not reset the failed creation attempt.
	next := e.startMessageEvents(context.Background(), dir)
	defer e.stopMessageEvents(next)
	next.syncTargets([]messageEventTarget{target})
	next.wg.Wait()
	data, _ = os.ReadFile(calls)
	if strings.Count(string(data), "attempt") != 1 {
		t.Fatalf("restart reset subscription creation budget: %s", data)
	}
}

func TestMessageEventsLifecycleBoundsHintsAndReleasesSuccessfulStartupHold(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	if err := os.WriteFile(bin, []byte(`#!/bin/sh
echo '[event] ready event_count=2 bus_pid=42' >&2
i=0
while [ "$i" -lt 300 ]; do
  printf '{"type":"user_im_message_receive_group_all","conversation_id":"cid-%s","message_id":"m-%s"}\n' "$i" "$i"
  i=$((i+1))
done
while IFS= read -r line; do :; done
`), 0700); err != nil {
		t.Fatal(err)
	}
	e := &Engine{}
	target := messageEventTarget{platform: "dingtalkdws", profile: "corp-one", adapter: dingtalkdws.New(map[string]any{"dws_bin": bin, "discover_profiles": false})}
	for generation := 0; generation < 2; generation++ {
		l := e.startMessageEvents(context.Background(), dir)
		l.syncTargets([]messageEventTarget{target})
		timer := time.NewTimer(5 * time.Second)
		ticker := time.NewTicker(time.Millisecond)
		for {
			ready, hints, resync := l.snapshot(target)
			if ready && resync >= 300 {
				if len(hints) != messageEventHintLimit {
					t.Fatalf("hint count = %d", len(hints))
				}
				break
			}
			select {
			case <-timer.C:
				e.stopMessageEvents(l)
				t.Fatal("stream never became ready or failed to bound hints")
			case <-ticker.C:
			}
		}
		timer.Stop()
		ticker.Stop()
		files, err := os.ReadDir(filepath.Join(dir, "message-event-holds"))
		if err != nil || len(files) != 0 {
			t.Fatalf("successful startup retained hold: %v, %v", files, err)
		}
		e.stopMessageEvents(l)
	}
}
