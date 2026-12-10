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
	platformapi "github.com/alibaba/cc-stand/platform"
)

func TestPollOnceScansReadSelfChatBeforeFailedHistoricalCatchup(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls.log")
	catchupReady := filepath.Join(dir, "catchup-ready")
	now := time.Date(2026, 10, 10, 17, 0, 0, 0, time.Local)
	messageTime := now.Add(-time.Second).UnixMilli()
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
 "profile list --format json") echo '{"success":true,"primaryProfile":"corp-primary","profiles":[{"corpId":"corp-primary","status":"active"}]}' ;;
 *"contact user get-self"*) echo '{"success":true,"result":[{"orgEmployeeModel":{"orgUserName":"Synthetic owner","userId":"owner","openId":"owner-open"}}]}' ;;
 *"list-unread-conversations"*) echo '{"success":true,"result":{"conversations":[]}}' ;;
 *"chat message list-direct"*"--open-dingtalk-id owner-open"*) echo '{"success":true,"result":{"messages":[{"openMessageId":"self-new","openConversationId":"cid-self","senderOpenDingTalkId":"owner-open","content":"synthetic self message","timestamp":%d}]}}' ;;
 *"chat message list-all"*)
   if [ ! -f %q ]; then echo 'synthetic historical catchup failure' >&2; exit 1; fi
   echo '{"success":true,"result":{"conversationMessagesList":[],"hasMore":false}}' ;;
 *) echo '{"success":true,"result":{"messages":[]}}' ;;
esac
`, calls, messageTime, catchupReady)
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{
		{ID: "a-peer", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "cid-peer", Profile: "corp-primary"}, TriggerScope: "none"},
		{ID: "z-self", OwnerName: "Synthetic owner", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "user", Target: "owner", TargetOpenID: "owner-open", ConversationID: "cid-self", Profile: "corp-primary"}, TriggerScope: "none"},
	}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	e := NewEngine(cfg, store)
	e.SetSelfInfo(&platformapi.SelfInfo{Name: "Synthetic owner", UserID: "owner", OpenID: "owner-open"})
	e.pollNow = func() time.Time { return now }
	profileKey := profileIngestKey("dingtalkdws", "")
	oldProfileCursor := now.Add(-48 * time.Hour).UnixMilli()
	if err := store.SetProfileIngestCursor(profileKey, oldProfileCursor); err != nil {
		t.Fatal(err)
	}
	if err := store.SetConversationScanCursor("z-self", now.Add(-10*time.Second).UnixMilli()); err != nil {
		t.Fatal(err)
	}

	if _, err := e.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := store.LoadMessages("z-self", 0, 0, 10); len(got) != 1 || got[0].ID != "self-new" || !store.Seen("z-self", "self-new") {
		t.Fatal("already-read self message did not reach persisted history and Seen before catchup failed")
	}
	if got := store.ProfileIngestCursor(profileKey); got != oldProfileCursor {
		t.Fatalf("failed catchup changed profile cursor: got %d, want %d", got, oldProfileCursor)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	selfAt, catchupAt := strings.Index(string(data), "chat message list-direct"), strings.Index(string(data), "chat message list-all")
	if selfAt < 0 || catchupAt < 0 || selfAt > catchupAt {
		t.Fatalf("self scan did not precede catchup: %s", data)
	}
	if got := store.ConversationScanCursor("z-self"); got != now.UnixMilli() {
		t.Fatalf("self coverage = %d, want successful page end %d", got, now.UnixMilli())
	}
	if err := os.WriteFile(catchupReady, nil, 0600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(10 * time.Second)
	if _, err := e.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "chat message list-direct"); got != 1 {
		t.Fatalf("self scan ignored shared minimum interval or repeated in ordinary slot: %d", got)
	}
	if !strings.Contains(string(data), "chat message list --group cid-peer") {
		t.Fatal("self priority starved the peer's ordinary scan slot")
	}
	if got := store.LoadMessages("z-self", 0, 0, 10); len(got) != 1 {
		t.Fatalf("duplicate self message persisted: %d", len(got))
	}
}
