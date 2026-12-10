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

func TestPublicAccountPrimaryCacheTriggersIngest(t *testing.T) {
	for _, tc := range []struct {
		name, profile string
		verified      bool
	}{
		{"blank_primary_text_mention", "", false},
		{"explicit_primary_text_mention", "corp-public", false},
		{"explicit_primary_verified_mention", "corp-public", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			calls := filepath.Join(dir, "calls")
			bin := filepath.Join(dir, "fake-dws")
			script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-public","currentProfile":"corp-public","profiles":[{"corpId":"corp-public","status":"active"}]}' ;;
  *"contact user get-self"*)
    echo 'synthetic get-self failure' >&2
    exit 1 ;;
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[]}}' ;;
  *)
    echo 'unsupported synthetic operation' >&2
    exit 1 ;;
esac
`, calls)
			if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			cfg := dingconfig.DefaultConfig()
			cfg.Runtime.DataDir = dir
			cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
			cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
				ID: "sub-public-diagnostic", Platform: "dingtalkdws",
				Source:       dingconfig.SourceConfig{Type: "group", Target: "cid-diagnostic", Profile: tc.profile},
				TriggerScope: "others", TriggerKeywords: []string{"{me}"},
			}}
			cfg.ApplyDefaults()
			store, err := NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			engine := NewEngine(cfg, store)
			engine.SetBatchWindow(time.Hour)
			engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "PUBLIC-ACCOUNT", OpenID: "open-public", Name: "Public Account"})
			adapter := engine.dwsAdapterFor("dingtalkdws")
			tag, err := adapter.CanonicalProfileTag(context.Background(), tc.profile)
			if err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(calls)
			engine.ensureProfileIdentity(context.Background(), "dingtalkdws", tag, adapter, time.Now())
			after, _ := os.ReadFile(calls)
			refreshCalls := strings.Count(string(after), "contact user get-self") - strings.Count(string(before), "contact user get-self")
			msg := platformapi.Message{ID: "msg-diagnostic", ConversationID: "cid-diagnostic", SenderUserID: "peer-user", SenderOpenID: "peer-open", Content: "@Public Account ping", CreateTimeUnixMilli: time.Now().UnixMilli()}
			convs := []platformapi.ConversationMessages{{ConversationID: "cid-diagnostic", Messages: []platformapi.Message{msg}}}
			var count int
			if tc.verified {
				count, err = engine.ingestVerifiedMentionConversations(context.Background(), engine.beginPollCycle(), "dingtalkdws", tag, adapter, convs, downloadOpts{})
			} else {
				count, err = engine.ingestProfileConversations(context.Background(), engine.beginPollCycle(), "dingtalkdws", tag, adapter, convs, downloadOpts{})
			}
			if err != nil {
				t.Fatal(err)
			}
			worker := engine.workerFor(cfg.Subscriptions[0])
			worker.mu.Lock()
			triggered, pending := worker.hasTrigger, len(worker.pendingMsgs)
			if worker.timer != nil {
				worker.timer.Stop()
			}
			worker.mu.Unlock()
			stored := store.StoredMessages(cfg.Subscriptions[0].ID, []string{msg.ID})
			if refreshCalls != 0 || count != 1 || len(stored) != 1 || pending != 1 || !store.Seen(cfg.Subscriptions[0].ID, msg.ID) {
				t.Fatalf("unexpected ingest result: get-self=%d ingested=%d stored=%d pending=%d", refreshCalls, count, len(stored), pending)
			}
			if !triggered {
				t.Errorf("confirmed primary cache should allow peer mention to trigger despite get-self failure")
			}
		})
	}
}
