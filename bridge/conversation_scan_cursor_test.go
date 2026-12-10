package bridge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func newConversationScanTestEngine(t *testing.T, bin string, sub dingconfig.SubscriptionConfig) (*Engine, *Store) {
	t.Helper()
	dir := filepath.Dir(bin)
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.ListenInterval = time.Second
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: singleProfileTestOptions(bin)}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
	cfg.ApplyDefaults()
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine := NewEngine(cfg, store)
	engine.skipProactiveProcessingForTest = true
	return engine, store
}

func TestProfileCollectorBackfillsGapBeforeNewerDiscoveryBatch(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	zone := time.FixedZone("CST", 8*60*60)
	oldCursor := time.Date(2026, 8, 20, 17, 17, 0, 0, zone)
	first := time.Date(2026, 8, 20, 17, 18, 0, 0, zone)
	second := time.Date(2026, 8, 20, 17, 19, 0, 0, zone)
	newest := time.Date(2026, 8, 20, 17, 21, 0, 0, zone)
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"chat message list-direct"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"m-1718","openConversationId":"cid-gap","content":"first","timestamp":%d},{"openMessageId":"m-1719","openConversationId":"cid-gap","content":"second","timestamp":%d},{"openMessageId":"m-1721","openConversationId":"cid-gap","content":"newest","timestamp":%d}]}}'
    ;;
  *) echo '{"success":true,"result":[]}' ;;
esac
`, first.UnixMilli(), second.UnixMilli(), newest.UnixMilli())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := dingconfig.SubscriptionConfig{
		ID: "gap-sub", Platform: "dingtalkdws", TriggerScope: "none",
		Source: dingconfig.SourceConfig{Type: "user", Target: "peer", ConversationID: "cid-gap"},
	}
	engine, store := newConversationScanTestEngine(t, bin, sub)
	if err := store.SetPollCursor(sub.ID, PollCursor{TimestampUnixMilli: oldCursor.UnixMilli(), MessageID: "m-before"}); err != nil {
		t.Fatal(err)
	}
	var received []string
	engine.SetBroadcast(func(event string, payload any) {
		if event != "message_received" {
			return
		}
		body, _ := payload.(map[string]any)
		message, _ := body["message"].(platformapi.Message)
		received = append(received, message.ID)
	})
	batch := platformapi.ConversationMessages{
		ConversationID: "cid-gap", SingleChat: true,
		Messages: []platformapi.Message{{ID: "m-1721", ConversationID: "cid-gap", Content: "newest", CreateTimeUnixMilli: newest.UnixMilli()}},
	}
	n, err := engine.ingestProfileCollectorConversations(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", engine.dwsAdapterFor("dingtalkdws"), []platformapi.ConversationMessages{batch}, time.Now(), downloadOpts{})
	if err != nil || n != 3 {
		t.Fatalf("collector ingest = %d, %v; want 3, nil", n, err)
	}
	messages := store.LoadMessages(sub.ID, 0, 0, 10)
	if got := messageIDs(messages); strings.Join(got, ",") != "m-1718,m-1719,m-1721" {
		t.Fatalf("stored message order = %v", got)
	}
	if got := strings.Join(received, ","); got != "m-1718,m-1719,m-1721" {
		t.Fatalf("message_received order = %q", got)
	}
	if got := store.ConversationScanCursor(sub.ID); got != newest.UnixMilli() {
		t.Fatalf("conversation scan cursor = %d, want %d", got, newest.UnixMilli())
	}
	if n, err := engine.ingestProfileCollectorConversations(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", engine.dwsAdapterFor("dingtalkdws"), []platformapi.ConversationMessages{batch}, time.Now(), downloadOpts{}); err != nil || n != 0 {
		t.Fatalf("replayed collector ingest = %d, %v; want 0, nil", n, err)
	}
	if got := strings.Join(received, ","); got != "m-1718,m-1719,m-1721" {
		t.Fatalf("duplicate message_received events = %q", got)
	}
}

func TestMentionCollectorVerifiesOnlyDiscoveredMessageIDs(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	ordinaryAt := time.Date(2026, 8, 20, 17, 18, 0, 0, time.Local)
	mentionAt := ordinaryAt.Add(time.Minute)
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"chat message list --group cid-mentions"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"m-ordinary","openConversationId":"cid-mentions","senderUserId":"peer","content":"ordinary history","timestamp":%d},{"openMessageId":"m-mention","openConversationId":"cid-mentions","senderUserId":"peer","content":"structured mention","timestamp":%d}]}}'
    ;;
  *) echo '{"success":true,"result":[]}' ;;
esac
`, ordinaryAt.UnixMilli(), mentionAt.UnixMilli())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := dingconfig.SubscriptionConfig{
		ID: "mention-sub", Platform: "dingtalkdws", TriggerScope: "none",
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-mentions"},
	}
	engine, store := newConversationScanTestEngine(t, bin, sub)
	discovery := platformapi.ConversationMessages{
		ConversationID: "cid-mentions",
		Messages: []platformapi.Message{{
			ID: "m-mention", ConversationID: "cid-mentions", Content: "structured mention", CreateTimeUnixMilli: mentionAt.UnixMilli(),
		}},
	}
	n, err := engine.ingestVerifiedMentionCollectorConversations(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", engine.dwsAdapterFor("dingtalkdws"), []platformapi.ConversationMessages{discovery}, time.Now(), downloadOpts{})
	if err != nil || n != 2 {
		t.Fatalf("mention collector ingest = %d, %v; want 2, nil", n, err)
	}
	if store.VerifiedMentionSeen(sub.ID, "m-ordinary") {
		t.Fatal("ordinary history message inherited verified-mention status")
	}
	if !store.VerifiedMentionSeen(sub.ID, "m-mention") {
		t.Fatal("discovered mention ID was not marked verified")
	}
}

func TestNewUnreadDirectSubscriptionScansBeforeProcessingNewestMessage(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	now := time.Date(2026, 8, 20, 17, 21, 5, 0, time.Local)
	firstAt := now.Add(-3 * time.Second)
	newestAt := now.Add(-time.Second)
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[{"openConversationId":"cid-auto-gap","title":"peer","singleChat":true,"userId":"peer-user","openDingTalkId":"peer-open","unreadCount":2,"lastMsgCreateAt":%d,"lastMessage":{"openMessageId":"m-auto-newest","openConversationId":"cid-auto-gap","senderUserId":"peer-user","content":"newest","timestamp":%d}}]}}'
    ;;
  *"chat message list-direct"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"m-auto-first","openConversationId":"cid-auto-gap","senderUserId":"peer-user","content":"first","timestamp":%d},{"openMessageId":"m-auto-newest","openConversationId":"cid-auto-gap","senderUserId":"peer-user","content":"newest","timestamp":%d}]}}'
    ;;
  *"chat message list-all"*) echo '{"success":true,"result":{"conversationMessagesList":[],"hasMore":false}}' ;;
  *) echo '{"success":true,"result":[]}' ;;
esac
`, newestAt.UnixMilli(), newestAt.UnixMilli(), firstAt.UnixMilli(), newestAt.UnixMilli())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.ListenInterval = time.Second
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: singleProfileTestOptions(bin)}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.pollNow = func() time.Time { return now }
	engine.skipProactiveProcessingForTest = true
	var received []string
	engine.SetBroadcast(func(event string, payload any) {
		if event != "message_received" {
			return
		}
		body, _ := payload.(map[string]any)
		message, _ := body["message"].(platformapi.Message)
		received = append(received, message.ID)
	})
	if n, err := engine.PollOnce(context.Background()); err != nil || n != 2 {
		t.Fatalf("PollOnce() = %d, %v; want both unread messages", n, err)
	}
	if len(cfg.Subscriptions) != 1 {
		t.Fatalf("subscriptions = %#v, want one auto-created direct subscription", cfg.Subscriptions)
	}
	sub := cfg.Subscriptions[0]
	if got := strings.Join(messageIDs(store.LoadMessages(sub.ID, 0, 0, 10)), ","); got != "m-auto-first,m-auto-newest" {
		t.Fatalf("stored messages = %q, want ordered complete scan", got)
	}
	if got := strings.Join(received, ","); got != "m-auto-first,m-auto-newest" {
		t.Fatalf("received events = %q, want ordered complete scan", got)
	}
}

func TestConversationScanFailurePersistsOnlyProvenPageAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls")
	zone := time.FixedZone("CST", 8*60*60)
	oldCursor := time.Date(2026, 8, 20, 17, 17, 0, 0, zone)
	first := oldCursor.Add(time.Minute)
	newest := oldCursor.Add(4 * time.Minute)
	script := fmt.Sprintf(`#!/bin/sh
count=0
if [ -f %q ]; then count=$(sed -n '1p' %q); fi
count=$((count + 1))
printf '%%s\n' "$count" > %q
if [ "$count" -eq 1 ]; then
  echo '{"success":true,"result":{"messages":[{"openMessageId":"m-page-1","openConversationId":"cid-restart","content":"page one","timestamp":%d}]}}'
  exit 0
fi
echo 'synthetic transport failure' >&2
exit 1
`, calls, calls, calls, first.UnixMilli())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := dingconfig.SubscriptionConfig{
		ID: "restart-sub", Platform: "dingtalkdws", TriggerScope: "none",
		Source: dingconfig.SourceConfig{Type: "user", Target: "peer", ConversationID: "cid-restart"},
	}
	engine, store := newConversationScanTestEngine(t, bin, sub)
	engine.dwsAdapterFor("dingtalkdws").HistoryRoundRetries = 0
	if err := store.SetConversationScanCursor(sub.ID, oldCursor.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	boundary := conversationScanBoundary{TimestampUnixMilli: newest.UnixMilli(), MessageID: "m-page-2"}
	if _, _, err := engine.reconcileConversationScan(context.Background(), engine.beginPollCycle(), 0, engine.dwsAdapterFor("dingtalkdws"), newest, boundary, downloadOpts{}, nil); !errors.Is(err, errConversationScanFetch) {
		t.Fatalf("first scan error = %v, want fetch failure", err)
	}
	if got := store.ConversationScanCursor(sub.ID); got != first.UnixMilli() {
		t.Fatalf("partial cursor = %d, want completed first page %d", got, first.UnixMilli())
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	recoveryScript := fmt.Sprintf(`#!/bin/sh
echo '{"success":true,"result":{"messages":[{"openMessageId":"m-page-1","openConversationId":"cid-restart","content":"page one","timestamp":%d},{"openMessageId":"m-page-2","openConversationId":"cid-restart","content":"page two","timestamp":%d}]}}'
`, first.UnixMilli(), newest.UnixMilli())
	if err := os.WriteFile(bin, []byte(recoveryScript), 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cfg := engine.Config()
	engine = NewEngine(cfg, store)
	if got := store.ConversationScanCursor(sub.ID); got != first.UnixMilli() {
		t.Fatalf("restarted cursor = %d, want %d", got, first.UnixMilli())
	}
	n, caughtUp, err := engine.reconcileConversationScan(context.Background(), engine.beginPollCycle(), 0, engine.dwsAdapterFor("dingtalkdws"), newest, boundary, downloadOpts{}, nil)
	if err != nil || !caughtUp || n != 1 {
		t.Fatalf("recovery scan = %d, %v, %v; want one new message and caught up", n, caughtUp, err)
	}
	if got := messageIDs(store.LoadMessages(sub.ID, 0, 0, 10)); strings.Join(got, ",") != "m-page-1,m-page-2" {
		t.Fatalf("messages after restart = %v", got)
	}
}

func TestPollOncePeriodicallyScansConversationMissingFromUnread(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls.log")
	now := time.Date(2026, 8, 20, 18, 0, 0, 0, time.Local)
	messageTime := now.Add(-10 * time.Second)
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"contact user get-self"*) echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Current User","userId":"self-user","openId":"self-open"}}]}' ;;
  *"list-unread-conversations"*) echo '{"success":true,"result":{"conversations":[]}}' ;;
  *"chat message list-all"*) echo '{"success":true,"result":{"conversationMessagesList":[],"hasMore":false}}' ;;
  *"chat message list-direct"*) echo '{"success":true,"result":{"messages":[{"openMessageId":"m-read","openConversationId":"cid-read","senderUserId":"peer-user","content":"already read","timestamp":%d}]}}' ;;
  *) echo '{"success":true,"result":[]}' ;;
esac
`, calls, messageTime.UnixMilli())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := dingconfig.SubscriptionConfig{
		ID: "read-sub", Platform: "dingtalkdws", TriggerScope: "none",
		Source: dingconfig.SourceConfig{Type: "user", Target: "peer-user", ConversationID: "cid-read"},
	}
	engine, store := newConversationScanTestEngine(t, bin, sub)
	engine.pollNow = func() time.Time { return now }
	if n, err := engine.PollOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("PollOnce() = %d, %v; want 1, nil", n, err)
	}
	if !store.Seen(sub.ID, "m-read") {
		t.Fatal("periodic scan did not ingest already-read conversation message")
	}
	if got := store.ConversationScanCursor(sub.ID); got != now.UnixMilli() {
		t.Fatalf("scan cursor = %d, want request end %d", got, now.UnixMilli())
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "chat message list-direct") {
		t.Fatalf("periodic direct scan missing; calls:\n%s", data)
	}
	now = now.Add(time.Second)
	if n, err := engine.PollOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("second PollOnce() = %d, %v; want no duplicate", n, err)
	}
	data, err = os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "chat message list-direct"); got != 2 {
		// FetchHistoryPages needs a second same-window call to prove non-progress;
		// the one-minute scheduler guard must prevent any third call next cycle.
		t.Fatalf("list-direct calls = %d, want only first scan's two history rounds", got)
	}
}

func TestProfileCheckpointWaitsForVisibleConversationBoundary(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	visible := filepath.Join(dir, "boundary-visible")
	zone := time.FixedZone("CST", 8*60*60)
	now := time.Date(2026, 8, 20, 17, 21, 5, 0, zone)
	oldCursor := now.Add(-4 * time.Minute)
	messageTime := now.Add(-5 * time.Second)
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"contact user get-self"*) echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Current User","userId":"self-user","openId":"self-open"}}]}' ;;
  *"list-unread-conversations"*) echo '{"success":true,"result":{"conversations":[]}}' ;;
  *"chat message list-all"*) echo '{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-boundary","singleChat":false,"messages":[{"openMessageId":"m-boundary","openConversationId":"cid-boundary","content":"newest","timestamp":%d}]}],"hasMore":false}}' ;;
  *"chat message list --group cid-boundary"*)
    if [ -f %q ]; then
      echo '{"success":true,"result":{"messages":[{"openMessageId":"m-boundary","openConversationId":"cid-boundary","content":"newest","timestamp":%d}]}}'
    else
      echo '{"success":true,"result":{"messages":[{"openMessageId":"m-same-time","openConversationId":"cid-boundary","content":"different boundary","timestamp":%d}]}}'
    fi
    ;;
  *) echo '{"success":true,"result":[]}' ;;
esac
`, messageTime.UnixMilli(), visible, messageTime.UnixMilli(), messageTime.UnixMilli())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := dingconfig.SubscriptionConfig{
		ID: "boundary-sub", Platform: "dingtalkdws", TriggerScope: "none",
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-boundary"},
	}
	engine, store := newConversationScanTestEngine(t, bin, sub)
	engine.pollNow = func() time.Time { return now }
	profileKey := profileIngestKey("dingtalkdws", "")
	if err := store.SetProfileIngestCursor(profileKey, oldCursor.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := store.SetConversationScanCursor(sub.ID, oldCursor.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if n, err := engine.PollOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("invisible-boundary PollOnce() = %d, %v; want 0, nil", n, err)
	}
	if got := store.ProfileIngestCursor(profileKey); got != oldCursor.UnixMilli() {
		t.Fatalf("profile checkpoint advanced across invisible boundary: %d", got)
	}
	if got := store.ConversationScanCursor(sub.ID); got != oldCursor.UnixMilli() {
		t.Fatalf("conversation coverage advanced across an unproven direct boundary: %d", got)
	}
	if store.Seen(sub.ID, "m-same-time") {
		t.Fatal("message at an unproven boundary was dispatched before the required ID became visible")
	}
	catchupKey := profileCollectorKey("dingtalkdws", "", profileCollectorCatchup)
	if !engine.profileCollectorLastRun[catchupKey].IsZero() {
		t.Fatalf("catch-up last-run advanced on incomplete scan: %v", engine.profileCollectorLastRun[catchupKey])
	}

	if err := os.WriteFile(visible, []byte("visible"), 0o600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(profilePollBackoffBase)
	if n, err := engine.PollOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("visible-boundary PollOnce() = %d, %v; want 1, nil", n, err)
	}
	if got := store.ProfileIngestCursor(profileKey); got != now.UnixMilli() {
		t.Fatalf("profile checkpoint = %d, want %d after proven ingest", got, now.UnixMilli())
	}
	if !store.Seen(sub.ID, "m-boundary") {
		t.Fatal("visible boundary was not ingested")
	}
}

func TestSyncMessagesStartsAtConversationCoverageInsteadOfNewerSyncCursor(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls.log")
	if err := os.WriteFile(bin, []byte(fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
echo '{"success":true,"result":{"messages":[]}}'
`, calls)), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := dingconfig.SubscriptionConfig{ID: "sync-sub", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "user", Target: "peer"}}
	engine, store := newConversationScanTestEngine(t, bin, sub)
	now := time.Date(2026, 8, 20, 18, 0, 0, 0, time.Local)
	coverage := now.Add(-10 * time.Minute)
	if err := store.SetConversationScanCursor(sub.ID, coverage.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSyncCursor(sub.ID, now.Add(-time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.syncMessages(context.Background(), engine.Config().Subscriptions[0], engine.dwsAdapterFor("dingtalkdws"), now, downloadOpts{}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if want := "--time " + coverage.Format("2006-01-02 15:04:05"); !strings.Contains(string(data), want) {
		t.Fatalf("history start did not use coverage %q; calls:\n%s", want, data)
	}
	if got := store.ConversationScanCursor(sub.ID); got != coverage.UnixMilli() {
		t.Fatalf("history view advanced coverage to %d", got)
	}
}

func messageIDs(messages []platformapi.Message) []string {
	ids := make([]string, 0, len(messages))
	for _, message := range messages {
		ids = append(ids, message.ID)
	}
	return ids
}
