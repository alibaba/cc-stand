package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	dws "github.com/alibaba/cc-stand/platform/dingtalkdws"
)

type profileIngressScenario struct {
	name, kind, profile, collector, account, sender, scope string
	scopedIdentity, discoveryDisabled, selfChat            bool
	wantTrigger                                            bool
}

var profileIngressScenarios = []profileIngressScenario{
	{name: "ordinary_direct_unread", kind: "user", profile: "corp-primary", collector: "unread", account: "ordinary", wantTrigger: true},
	{name: "self_read_catchup_failure", kind: "user", profile: "corp-primary", collector: "periodic", account: "ordinary", sender: "self", scope: "all", selfChat: true, wantTrigger: true},
	{name: "public_direct_unread", kind: "user", profile: "corp-primary", collector: "unread", wantTrigger: true},
	{name: "public_group_unread", kind: "group", profile: "corp-primary", collector: "unread", wantTrigger: true},
	{name: "ordinary_group_catchup", kind: "group", profile: "corp-primary", collector: "catchup", account: "ordinary", wantTrigger: true},
	{name: "public_group_periodic", kind: "group", profile: "corp-primary", collector: "periodic", wantTrigger: true},
	{name: "blank_primary_periodic", kind: "group", collector: "periodic", wantTrigger: true},
	{name: "primary_alias_periodic", kind: "group", profile: "Synthetic primary", collector: "periodic", wantTrigger: true},
	{name: "public_verified_mention", kind: "group", profile: "corp-primary", collector: "mentions", wantTrigger: true},
	{name: "missing_identity_verified_mention", kind: "group", profile: "corp-primary", collector: "mentions", account: "missing", wantTrigger: true},
	{name: "secondary_own_cache", kind: "group", profile: "corp-secondary", collector: "unread", scopedIdentity: true, wantTrigger: true},
	{name: "secondary_cannot_use_primary", kind: "group", profile: "corp-secondary", collector: "unread"},
	{name: "self_others_filtered", kind: "group", profile: "corp-primary", collector: "unread", sender: "self"},
	{name: "self_me_triggered", kind: "group", profile: "corp-primary", collector: "unread", sender: "self", scope: "me", wantTrigger: true},
	{name: "known_identity_missing_sender", kind: "group", profile: "corp-primary", collector: "mentions", sender: "missing"},
	{name: "explicit_only_cannot_use_primary", kind: "group", profile: "corp-primary", collector: "unread", discoveryDisabled: true},
}

// All scenarios enter through PollOnce and the production DWS adapter. The fake
// CLI only supplies external responses; it does not normalize tags or enqueue
// messages. The same fixture is also used by the production-model replay.
func newProfileIngressFixture(t *testing.T, tc profileIngressScenario) (*Engine, *Store, *dingconfig.Config, string, *stubAgent) {
	t.Helper()
	dir := t.TempDir()
	bin, calls := filepath.Join(dir, "dws"), filepath.Join(dir, "calls")
	writeJSON := func(name string, value any) string {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name+".json")
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	profiles := []map[string]any{{"corpId": "corp-primary", "corpName": "Synthetic primary", "status": "active"}}
	if tc.profile == "corp-secondary" {
		profiles = append(profiles, map[string]any{"corpId": "corp-secondary", "corpName": "Synthetic secondary", "status": "active"})
	}
	profileFile := writeJSON("profiles", map[string]any{"success": true, "primaryProfile": "corp-primary", "profiles": profiles})
	self := &dws.SelfInfo{UserID: "PUBLIC-ACCOUNT", OpenID: "owner-open", Name: "Same Name", Source: "manual"}
	if tc.account == "ordinary" {
		self.UserID, self.Source = "owner-user", "dws"
	}
	senderID, senderOpen := "peer-user", "peer-open"
	if tc.kind == "user" {
		// Real direct messages may expose only senderOpenId.
		senderID = ""
	}
	if tc.sender == "self" {
		senderID, senderOpen = self.UserID, self.OpenID
	}
	if tc.sender == "missing" {
		senderID, senderOpen = "", ""
	}
	now := time.Now().Add(-time.Second)
	message := map[string]any{"openMessageId": "incoming-one", "openConversationId": "cid-ingress", "senderUserId": senderID, "senderOpenId": senderOpen, "content": publicIdentityReplayMessage, "timestamp": now.UnixMilli(), "profile": "untrusted-wire-profile"}
	historyFile := writeJSON("history", map[string]any{"success": true, "result": map[string]any{"messages": []any{message}, "hasMore": false}})
	unread := []any{}
	if tc.collector == "unread" {
		unread = append(unread, map[string]any{"openConversationId": "cid-ingress", "title": "Synthetic conversation", "singleChat": tc.kind == "user", "userId": "peer-user", "openDingTalkId": "peer-open", "unreadCount": 1, "lastMsgCreateAt": now.UnixMilli(), "lastMessage": message})
	}
	unreadFile := writeJSON("unread", map[string]any{"success": true, "result": map[string]any{"conversations": unread}})
	batch := map[string]any{"openConversationId": "cid-ingress", "singleChat": tc.kind == "user", "messages": []any{message}}
	collectorFile := writeJSON("collector", map[string]any{"success": true, "result": map[string]any{"conversationMessagesList": []any{batch}, "hasMore": false}})
	emptyFile := writeJSON("empty", map[string]any{"success": true, "result": map[string]any{"conversationMessagesList": []any{}, "hasMore": false}})
	catchupFile, mentionFile := emptyFile, emptyFile
	if tc.collector == "catchup" {
		catchupFile = collectorFile
	}
	if tc.collector == "mentions" {
		mentionFile = collectorFile
	}
	selfReply := "echo 'synthetic get-self failure' >&2; exit 1"
	if tc.account == "ordinary" {
		selfFile := writeJSON("self", map[string]any{"success": true, "result": []any{map[string]any{"orgEmployeeModel": map[string]any{"orgUserName": self.Name, "userId": self.UserID, "openId": self.OpenID}}}})
		selfReply = fmt.Sprintf("cat %q", selfFile)
	}
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
 "profile list --format json") cat %q ;;
 "auth status --format json") echo '{"authenticated":true}' ;;
 "version --format json") echo '{"version":"1.0.58"}' ;;
 "cache refresh") echo '{"success":true}' ;;
 *"contact user get-self"*) %s ;;
 *"list-unread-conversations"*) cat %q ;;
 *"list-mentions"*) %s ;;
 *"chat message list-all"*) cat %q ;;
 *"chat message list --group cid-ingress"*|*"chat message list-direct"*) cat %q ;;
 *) echo '{"success":true,"result":{"messages":[]}}' ;;
esac
`, calls, profileFile, selfReply, unreadFile, func() string {
		if tc.collector == "mentions" {
			return fmt.Sprintf("cat %q", mentionFile)
		}
		return "echo 'synthetic list-mentions failure' >&2; exit 1"
	}(), catchupFile, historyFile)
	if tc.selfChat {
		// Same scenario in L1 and L2: no unread signal, and global history fails.
		script = strings.Replace(script, fmt.Sprintf("*\"chat message list-all\"*) cat %q ;;", catchupFile), "*\"chat message list-all\"*) echo 'synthetic historical catchup failure' >&2; exit 1 ;;", 1)
	}
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.ListenInterval = time.Second
	options := map[string]any{"dws_bin": bin}
	if tc.discoveryDisabled {
		options["discover_profiles"], options["profiles"] = false, []string{"corp-primary"}
	}
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: options}
	source := dingconfig.SourceConfig{Type: tc.kind, Target: "cid-ingress", Profile: tc.profile}
	if tc.kind == "user" {
		source.Target, source.TargetOpenID, source.ConversationID = "peer-user", "peer-open", "cid-ingress"
	}
	scope := tc.scope
	if scope == "" {
		scope = "others"
	}
	sub := dingconfig.SubscriptionConfig{ID: deriveSubscriptionID(source), Name: "Synthetic ingress", Platform: "dingtalkdws", Source: source, TriggerScope: scope, SendPolicy: dingconfig.SendPolicyApproval, ExecutionPolicy: dingconfig.ExecutionPolicyDisabled, ProxyAgent: "subscription_proxy"}
	if tc.selfChat {
		sub.OwnerName = self.Name
		sub.Source.Target, sub.Source.TargetOpenID = self.UserID, self.OpenID
	}
	if tc.kind == "group" {
		sub.TriggerKeywords = []string{"{me}"}
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
	agent := &stubAgent{}
	agentType := "profile-ingress-" + t.Name()
	registerTestAgent(t, agentType, func(map[string]any) (agentruntime.Agent, error) { return agent, nil })
	cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{Type: agentType}
	cfg.ApplyDefaults()
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = tc.kind == "group"
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if tc.account != "missing" {
		if err := store.SetSelfInfo(self); err != nil {
			t.Fatal(err)
		}
	}
	if tc.scopedIdentity {
		if err := store.SetProfileSelfInfo(map[string]*dws.SelfInfo{"corp-secondary": {OpenID: "secondary-owner", Name: "Same Name", Source: "manual"}}); err != nil {
			t.Fatal(err)
		}
	}
	e := NewEngine(cfg, store)
	e.SetBatchWindow(time.Hour)
	e.skipProactiveProcessingForTest = true
	for _, tag := range []string{"", "corp-primary", "corp-secondary"} {
		e.profileCollectorLastRun[profileCollectorKey("dingtalkdws", tag, profileCollectorMentions)] = now.Add(-10 * time.Minute)
	}
	t.Cleanup(func() { drainEngine(e); e.ResetRuntimes() })
	return e, store, cfg, calls, agent
}

func flushProfileIngress(t *testing.T, e *Engine, sub dingconfig.SubscriptionConfig) {
	t.Helper()
	w := e.workerFor(sub)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := w.waitForTriggerReactionAdds(ctx); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
	w.mu.Unlock()
	w.flush()
}

func TestProfileIngressPollOnce(t *testing.T) {
	for _, tc := range profileIngressScenarios {
		t.Run(tc.name, func(t *testing.T) {
			e, store, cfg, calls, agent := newProfileIngressFixture(t, tc)
			sub := cfg.Subscriptions[0]
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if _, err := e.PollOnce(ctx); err != nil {
				t.Fatal(err)
			}
			history := store.LoadMessages(sub.ID, 0, 0, 10)
			wantTag := ""
			if tc.profile == "corp-secondary" || tc.discoveryDisabled {
				wantTag = tc.profile
			}
			if len(history) != 1 || history[0].Profile != wantTag {
				t.Fatalf("scan must preserve authoritative profile tag %q: %+v", wantTag, history)
			}
			if !store.Seen(sub.ID, "incoming-one") || store.PollCursor(sub.ID).MessageID != "incoming-one" || store.ConversationScanCursor(sub.ID) < history[0].CreateTimeUnixMilli {
				t.Fatal("ingress did not preserve Seen and scan/poll cursor contracts")
			}
			if store.VerifiedMentionSeen(sub.ID, "incoming-one") != (tc.collector == "mentions") {
				t.Fatal("mention provenance does not match the discovery channel")
			}
			if tc.collector == "unread" {
				key := subscriptionConversationCollectorKey(sub.Platform, wantTag, sub.ID)
				if e.profileCollectorLastRun[key].IsZero() {
					t.Fatal("unread and periodic scan do not share the canonical attempt key")
				}
				rawKey := subscriptionConversationCollectorKey(sub.Platform, sub.Source.Profile, sub.ID)
				if rawKey != key && !e.profileCollectorLastRun[rawKey].IsZero() {
					t.Fatal("unread scan wrote a second key from the explicit selector")
				}
			}
			flushProfileIngress(t, e, sub)
			inbox := store.ListInbox()
			if !tc.wantTrigger {
				if len(inbox) != 0 || agent.promptCount() != 0 {
					t.Fatal("unproven identity/self message reached a proxy turn")
				}
				return
			}
			if len(inbox) != 1 {
				t.Fatalf("history-only regression: inbox count = %d, want 1", len(inbox))
			}
			item := inbox[0]
			if item.ConsoleOrigin || len(item.TriggeredMessageIDs) != 1 || item.TriggeredMessageIDs[0] != "incoming-one" || item.Message.Profile != wantTag {
				t.Fatalf("incoming turn has wrong provenance: %+v", item)
			}
			waitFor(t, 5*time.Second, func() bool { return agent.promptCount() > 0 && e.roundWorkers.Load() == 0 }, "ingested message reaches proxy")
			if _, err := e.PollOnce(ctx); err != nil {
				t.Fatal(err)
			}
			flushProfileIngress(t, e, sub)
			if len(store.ListInbox()) != 1 || len(store.LoadMessages(sub.ID, 0, 0, 10)) != 1 {
				t.Fatal("repeat poll duplicated message/turn")
			}
			out, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(out), " send ") {
				t.Fatal("ingress bypassed approval policy")
			}
			if tc.account != "missing" && tc.profile != "corp-secondary" && strings.Contains(string(out), "contact user get-self") {
				t.Fatal("primary ingress ignored its usable cached identity")
			}
		})
	}
}

func TestProfileIngressKeepsPrimaryCacheDuringDiscoveryFailure(t *testing.T) {
	tc := profileIngressScenarios[2]
	e, store, cfg, calls, _ := newProfileIngressFixture(t, tc)
	if e.selfInfoForProfile("corp-primary") != nil {
		t.Fatal("cold cache guessed the primary binding")
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Fatal("identity read invoked DWS")
	}
	a := e.dwsAdapterFor("dingtalkdws")
	if _, err := a.ProfileTags(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, selector := range []string{"", "corp-primary", "Synthetic primary"} {
		if got := e.selfInfoForProfile(selector); got == nil || got.OpenID != "owner-open" {
			t.Fatalf("primary alias %q did not reuse persisted self: %+v", selector, got)
		}
	}
	if e.selfInfoForProfile("corp-secondary") != nil {
		t.Fatal("secondary inherited the primary identity")
	}
	bin := cfg.Platforms["dingtalkdws"].Options["dws_bin"].(string)
	script, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(script), ` "profile list --format json")`, ` "profile list --format json") echo unavailable >&2; exit 1 ;;`+"\n"+` "unused-profile-response")`, 1)
	if err := os.WriteFile(bin, []byte(updated), 0700); err != nil {
		t.Fatal(err)
	}
	a.InvalidateProfileCache()
	if _, err := e.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	flushProfileIngress(t, e, cfg.Subscriptions[0])
	if len(store.ListInbox()) != 1 {
		t.Fatal("cached primary stopped triggering after discovery failed")
	}
	if got := e.selfInfoForProfile("Synthetic primary"); got == nil || got.OpenID != "owner-open" {
		t.Fatal("discovery failure erased the proven primary binding")
	}
}

func TestProfileIngressUnreadSharesFailureStateWithPeriodicScan(t *testing.T) {
	for _, tc := range []struct{ name, failure string }{
		{"transient", "synthetic transport failure"},
		{"rate_limit", "429 Too Many Requests"},
		{"cross_org", "CrossOrgPermissionDenied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, store, cfg, calls, _ := newProfileIngressFixture(t, profileIngressScenarios[0])
			// Count scheduler attempts independently of the adapter's own bounded
			// paging retries (covered by the adapter tests).
			e.dwsAdapterFor("dingtalkdws").HistoryRoundRetries = 0
			sub := cfg.Subscriptions[0]
			bin := cfg.Platforms["dingtalkdws"].Options["dws_bin"].(string)
			script, err := os.ReadFile(bin)
			if err != nil {
				t.Fatal(err)
			}
			// Fail only authoritative history. Unread discovery still succeeds.
			updated := strings.Replace(string(script), ` *"chat message list --group cid-ingress"*|*"chat message list-direct"*)`, fmt.Sprintf(` *"chat message list-direct"*) echo %q >&2; exit 1 ;;`, tc.failure)+"\n"+` *"unused-history-command"*)`, 1)
			if err := os.WriteFile(bin, []byte(updated), 0700); err != nil {
				t.Fatal(err)
			}
			_, _ = e.PollOnce(context.Background())
			key := subscriptionConversationCollectorKey(sub.Platform, "", sub.ID)
			rawKey := subscriptionConversationCollectorKey(sub.Platform, sub.Source.Profile, sub.ID)
			if e.profileCollectorLastRun[key].IsZero() || !e.profileCollectorLastRun[rawKey].IsZero() {
				t.Fatal("scan attempt used the raw primary selector")
			}
			switch tc.name {
			case "transient":
				if !e.profilePollBackoffs[key].NextAttemptAt.After(time.Now()) {
					t.Fatal("canonical scan backoff missing")
				}
			case "rate_limit":
				if e.profileRateLimitReady(sub.Platform, "", time.Now()) {
					t.Fatal("unread rate limit did not pause the canonical primary")
				}
			case "cross_org":
				issue, ok := store.SubscriptionIngestIssue(sub.ID)
				if !ok || issue.Profile != "" || !issue.Quarantined(time.Now()) {
					t.Fatalf("quarantine used a different profile: %+v", issue)
				}
			}
			before, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(string(before), "chat message list-direct") != 1 {
				t.Fatal("periodic scan retried the same failed unread scan in one cycle")
			}
			_, _ = e.PollOnce(context.Background())
			after, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(string(after), "chat message list-direct") != 1 {
				t.Fatal("next poll bypassed the shared retry state")
			}
			if len(store.ListInbox()) != 0 || store.ConversationScanCursor(sub.ID) != 0 {
				t.Fatal("failed history scan advanced coverage or dispatched a turn")
			}
		})
	}
}
