package bridge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func TestProfileRoutingCanonicalizesOrganizationNameAlias(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","corpName":"阿里巴巴集团","status":"active"},{"corpId":"corp-external","corpName":"A货公司","status":"active"}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID: "alias-sub", Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-external", Profile: "A货公司"},
	}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	adapter := dingtalkdws.New(map[string]any{"dws_bin": bin, "profiles": []any{"A货公司", "corp-external"}})
	engine.platforms["dingtalkdws"] = adapter

	profiles, err := engine.pollProfilesForPlatform(context.Background(), engine.beginPollCycle(), "dingtalkdws", adapter)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(profiles, ","), ",corp-external"; got != want {
		t.Fatalf("profiles = %q, want one canonical external profile %q", got, want)
	}
	if index := engine.subscriptionIndexForConversation(context.Background(), engine.beginPollCycle(), "dingtalkdws", "corp-external", adapter, platformapi.ConversationMessages{
		ConversationID: "cid-external",
	}); index != 0 {
		t.Fatalf("canonical conversation matched subscription index %d, want 0", index)
	}
}

func TestCollectedSecondaryConversationRepairsLegacyBlankGroupProfile(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-secondary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}'
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	legacySource := dingconfig.SourceConfig{Type: "group", Target: "cid-secondary"}
	legacyID := deriveSubscriptionID(legacySource)
	original := dingconfig.SubscriptionConfig{
		ID: legacyID, Name: "legacy group", Platform: "dingtalkdws", TriggerScope: "none",
		TriggerKeywords: []string{"review"}, SendPolicy: dingconfig.SendPolicyApproval,
		Source: legacySource,
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{original}
	cfg.ApplyDefaults()
	original = cfg.Subscriptions[0]
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.SetBatchWindow(time.Hour)
	adapter := dingtalkdws.New(map[string]any{"dws_bin": bin})
	engine.platforms["dingtalkdws"] = adapter
	oldMessage := platformapi.Message{ID: "msg-old", ConversationID: "cid-secondary", Content: "before upgrade", CreateTimeUnixMilli: 1785830300000}
	if _, err := store.PersistMessages(legacyID, []platformapi.Message{oldMessage}, oldMessage.CreateTimeUnixMilli); err != nil {
		t.Fatal(err)
	}
	oldItem := &InboxItem{
		ID: "item-old", SubscriptionID: legacyID, Subscription: original.Name, Status: StatusDraft,
		Source: legacySource, Message: oldMessage, Messages: []platformapi.Message{oldMessage},
		Events: []EventRecord{{At: time.Unix(1785830300, 0), Role: "proxy", Content: "existing timeline"}},
	}
	if err := store.UpsertItem(oldItem); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSession(sessionKey(legacyID, "proxy"), "session-before-rebind"); err != nil {
		t.Fatal(err)
	}
	memoryPath := filepath.Join(ProxyWorkDir(dir, legacyID), "memory", "memory.md")
	if err := os.MkdirAll(filepath.Dir(memoryPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(memoryPath, []byte("memory-before-rebind"), 0o600); err != nil {
		t.Fatal(err)
	}
	var saved *dingconfig.Config
	engine.SetConfigSaver(func(savedCfg *dingconfig.Config) error {
		saved = savedCfg.Clone()
		return nil
	})

	n, err := engine.ingestProfileConversations(context.Background(), engine.beginPollCycle(), "dingtalkdws", "corp-secondary", adapter, []platformapi.ConversationMessages{{
		ConversationID: "cid-secondary",
		Profile:        "corp-secondary",
		Messages: []platformapi.Message{{
			ID: "msg-new", ConversationID: "cid-secondary", Content: "hello", CreateTimeUnixMilli: 1785830400000,
		}},
	}}, downloadOpts{})
	if err != nil || n != 1 {
		t.Fatalf("ingest = (%d, %v), want (1, nil)", n, err)
	}
	if got := cfg.Subscriptions[0].Source.Profile; got != "corp-secondary" {
		t.Fatalf("profile = %q, want corp-secondary", got)
	}
	gotSub := cfg.Subscriptions[0]
	if got := gotSub.ID; got != legacyID {
		t.Fatalf("subscription ID changed to %q", got)
	}
	gotWithoutProfile := gotSub
	gotWithoutProfile.Source.Profile = ""
	if !reflect.DeepEqual(gotWithoutProfile, original) {
		t.Fatalf("subscription fields changed beyond profile:\n got: %#v\nwant: %#v", gotWithoutProfile, original)
	}
	if saved == nil || saved.Subscriptions[0].Source.Profile != "corp-secondary" {
		t.Fatalf("saved config = %#v, want corp-secondary", saved)
	}
	if got := store.Session(sessionKey(legacyID, "proxy")); got != "session-before-rebind" {
		t.Fatalf("proxy session changed to %q", got)
	}
	if got := store.Item("item-old"); got == nil || len(got.Events) != 1 || got.Events[0].Content != "existing timeline" {
		t.Fatalf("existing inbox timeline changed: %#v", got)
	}
	messages := store.LoadMessages(legacyID, 0, 0, 10)
	if len(messages) != 2 || messages[0].ID != "msg-old" || messages[1].ID != "msg-new" || messages[1].Profile != "corp-secondary" {
		t.Fatalf("messages under legacy ID = %#v", messages)
	}
	if got, err := os.ReadFile(memoryPath); err != nil || string(got) != "memory-before-rebind" {
		t.Fatalf("memory = %q, %v", got, err)
	}
	secondarySource := legacySource
	secondarySource.Profile = "corp-secondary"
	if got := store.LoadMessages(deriveSubscriptionID(secondarySource), 0, 0, 10); len(got) != 0 {
		t.Fatalf("messages moved to a new subscription ID: %#v", got)
	}
}

func TestCrossOrgPermissionRepairsLegacyBlankGroupProfile(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-secondary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}'
    ;;
  *"chat message list --group cid-secondary"*"--profile corp-secondary"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"msg-1","openConversationId":"cid-secondary","content":"hello","timestamp":1785830400000}]}}'
    ;;
  *)
    echo 'CrossOrgPermissionDenied' >&2
    exit 1
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID: "legacy-id", Platform: "dingtalkdws", TriggerScope: "none",
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-secondary"},
	}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.SetBatchWindow(time.Hour)
	adapter := dingtalkdws.New(map[string]any{"dws_bin": bin})
	engine.platforms["dingtalkdws"] = adapter
	saves := 0
	engine.SetConfigSaver(func(*dingconfig.Config) error {
		saves++
		return nil
	})

	now := time.Unix(1785830500, 0)
	conversation := platformapi.ActiveConversation{
		ID: "cid-secondary", Type: "group",
		Source:                     dingconfig.SourceConfig{Type: "group", Target: "cid-secondary"},
		UnreadCount:                1,
		LastMessageCreateUnixMilli: 1785830400000,
		LastMessage:                platformapi.Message{ID: "msg-1", ConversationID: "cid-secondary", CreateTimeUnixMilli: 1785830400000},
	}
	oldStateKey := profileCollectorKey("dingtalkdws", "", "unread-sub:legacy-id")
	oldSnapshot := conversation
	oldSnapshot.UnreadCount = 2
	engine.unreadConversationState[oldStateKey] = snapshotForUnreadConversation(oldSnapshot)
	n, err := engine.ingestUnreadConversations(context.Background(), engine.beginPollCycle(), "dingtalkdws", adapter, []platformapi.ActiveConversation{conversation}, now, downloadOpts{})
	if err != nil || n != 1 {
		t.Fatalf("ingestUnreadConversations = (%d, %v), want (1, nil)", n, err)
	}
	if got := cfg.Subscriptions[0].Source.Profile; got != "corp-secondary" {
		t.Fatalf("profile = %q, want corp-secondary", got)
	}
	if saves != 1 {
		t.Fatalf("config saves = %d, want 1", saves)
	}
	messages := store.LoadMessages("legacy-id", 0, 0, 10)
	if len(messages) != 1 || messages[0].ID != "msg-1" || messages[0].Profile != "corp-secondary" {
		t.Fatalf("current batch messages = %#v, want msg-1 on repaired profile", messages)
	}
	newStateKey := profileCollectorKey("dingtalkdws", "corp-secondary", "unread-sub:legacy-id")
	if _, ok := engine.unreadConversationState[newStateKey]; !ok {
		t.Fatalf("repaired unread state missing key %q", newStateKey)
	}
	if _, ok := engine.unreadConversationState[oldStateKey]; ok {
		t.Fatalf("unread state retained stale primary key %q", oldStateKey)
	}
	if !isDWSCrossOrgPermissionError(errors.New("server_error_code=CrossOrgPermissionDenied")) {
		t.Fatal("cross-org permission error was not classified")
	}
	if !isDWSCrossOrgPermissionError(errors.New("error_code=CROSS_ORG_PERMISSION_DENIED")) {
		t.Fatal("snake-case cross-org permission error was not classified")
	}
	if isDWSCrossOrgPermissionError(errors.New("NETWORK_ERROR")) {
		t.Fatal("network error must not trigger profile repair")
	}
}

func TestLegacyGroupProfileRepairRejectsInconclusiveCandidates(t *testing.T) {
	tests := []struct {
		name             string
		profiles         string
		candidateResults string
	}{
		{
			name:     "multiple profiles accessible",
			profiles: `[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-a","status":"active"},{"corpId":"corp-b","status":"active"}]`,
			candidateResults: `
  *"--profile corp-a"*|*"--profile corp-b"*)
    echo '{"success":true,"result":{"messages":[]}}'
    ;;`,
		},
		{
			name:     "authentication error on another candidate",
			profiles: `[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-a","status":"active"},{"corpId":"corp-b","status":"active"}]`,
			candidateResults: `
  *"--profile corp-a"*)
    echo '{"success":true,"result":{"messages":[]}}'
    ;;
  *"--profile corp-b"*)
    echo 'AUTH_PERMISSION_DENIED' >&2
    exit 1
    ;;`,
		},
		{
			name:     "network error on another candidate",
			profiles: `[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-a","status":"active"},{"corpId":"corp-b","status":"active"}]`,
			candidateResults: `
  *"--profile corp-a"*)
    echo '{"success":true,"result":{"messages":[]}}'
    ;;
  *"--profile corp-b"*)
    echo 'NETWORK_TIMEOUT' >&2
    exit 1
    ;;`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "dws")
			script := `#!/bin/sh
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":` + tt.profiles + `}'
    ;;` + tt.candidateResults + `
  *)
    echo 'CrossOrgPermissionDenied' >&2
    exit 1
    ;;
esac
`
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			cfg := dingconfig.DefaultConfig()
			cfg.Runtime.DataDir = dir
			cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
				ID: "legacy-id", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "cid-secondary"},
			}}
			store, err := NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			engine := NewEngine(cfg, store)
			adapter := dingtalkdws.New(map[string]any{"dws_bin": bin})
			saves := 0
			engine.SetConfigSaver(func(*dingconfig.Config) error {
				saves++
				return nil
			})

			_, repaired, err := engine.rebindLegacyGroupProfileAfterPermissionError(
				context.Background(), engine.beginPollCycle(), 0, adapter, time.Unix(1785830300, 0), time.Unix(1785830500, 0), errors.New("CrossOrgPermissionDenied"),
			)
			if err == nil || repaired {
				t.Fatalf("repair = (%v, %v), want false with original error", repaired, err)
			}
			if got := cfg.Subscriptions[0].Source.Profile; got != "" || saves != 0 {
				t.Fatalf("profile = %q, saves = %d; want unchanged", got, saves)
			}
		})
	}
}

func TestLegacyGroupProfileRepairIgnoresNonCrossOrgRouteErrors(t *testing.T) {
	for _, routeErr := range []error{errors.New("NETWORK_TIMEOUT"), errors.New("AUTH_PERMISSION_DENIED")} {
		t.Run(routeErr.Error(), func(t *testing.T) {
			cfg := dingconfig.DefaultConfig()
			cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
				ID: "legacy-id", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "cid-secondary"},
			}}
			engine := &Engine{cfg: cfg}
			adapter := dingtalkdws.New(map[string]any{"dws_bin": filepath.Join(t.TempDir(), "must-not-run")})
			_, repaired, err := engine.rebindLegacyGroupProfileAfterPermissionError(
				context.Background(), engine.beginPollCycle(), 0, adapter, time.Time{}, time.Time{}, routeErr,
			)
			if repaired || !errors.Is(err, routeErr) || cfg.Subscriptions[0].Source.Profile != "" {
				t.Fatalf("repair = (%v, %v), profile %q; want unchanged original error", repaired, err, cfg.Subscriptions[0].Source.Profile)
			}
		})
	}
}

func TestCollectedSecondaryProfileRepairRollsBackOnSaveFailure(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID: "legacy-id", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "cid-secondary"},
	}}
	engine := &Engine{cfg: cfg}
	sentinel := errors.New("disk full")
	engine.SetConfigSaver(func(*dingconfig.Config) error { return sentinel })
	repaired, err := engine.rebindLegacyGroupProfileFromCollectedConversation(engine.beginPollCycle(), "dingtalkdws", "corp-secondary", "cid-secondary")
	if repaired || !errors.Is(err, sentinel) {
		t.Fatalf("repair = (%v, %v), want save failure", repaired, err)
	}
	if got := cfg.Subscriptions[0].Source.Profile; got != "" {
		t.Fatalf("profile = %q after failed save, want blank", got)
	}
	if engine.subscriptionSourcesDirty {
		t.Fatal("failed repair changed the prior dirty state")
	}
}

func TestMentionCollectorProfileErrorsDoNotHideValidSubscription(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dws")
	script := `#!/bin/sh
echo '{"success":true,"primaryProfile":"corp-a","currentProfile":"corp-a","profiles":[{"corpId":"corp-a","corpName":"同名组织","status":"active"},{"corpId":"corp-b","corpName":"同名组织","status":"active"},{"corpId":"corp-valid","corpName":"有效组织","status":"active"}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{
		{
			ID: "invalid-profile", Platform: "dingtalkdws",
			Source:        dingconfig.SourceConfig{Type: "group", Target: "cid-invalid", Profile: "同名组织"},
			ReactionEmoji: "收到", ReactionScope: dingconfig.ReactionScopeMentions,
		},
		{
			ID: "valid-profile", Platform: "dingtalkdws",
			Source:        dingconfig.SourceConfig{Type: "group", Target: "cid-valid", Profile: "corp-valid"},
			ReactionEmoji: "收到", ReactionScope: dingconfig.ReactionScopeMentions,
		},
	}
	adapter := dingtalkdws.New(map[string]any{"dws_bin": bin})
	engine := &Engine{cfg: cfg}
	collect, err := engine.shouldCollectMentionsForProfile(context.Background(), engine.beginPollCycle(), "dingtalkdws", "corp-valid", adapter)
	if !collect {
		t.Fatalf("valid profile mention collection disabled by unrelated error: %v", err)
	}
	if err == nil || !strings.Contains(err.Error(), "invalid-profile") {
		t.Fatalf("mention profile error = %v, want invalid subscription context", err)
	}
}

func TestPollOnceProfileErrorsDoNotHideValidSubscription(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls.log")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-a","currentProfile":"corp-a","profiles":[{"corpId":"corp-a","corpName":"同名组织","status":"active"},{"corpId":"corp-b","corpName":"同名组织","status":"active"},{"corpId":"corp-valid","corpName":"有效组织","status":"active"}]}'
    ;;
  *"contact user get-self"*)
    echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Current User","userId":"current-user","openId":"current-open"}}]}'
    ;;
  *"list-unread-conversations"*"--profile corp-valid"*)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
  *"chat message list-all"*"--profile corp-valid"*)
    echo '{"success":true,"result":{"conversationMessagesList":[],"hasMore":false}}'
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`, calls)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{
		{ID: "invalid-profile", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "cid-invalid", Profile: "同名组织"}, TriggerScope: "none"},
		{ID: "valid-profile", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "cid-valid", Profile: "corp-valid"}, TriggerScope: "none"},
	}
	cfg.ApplyDefaults()
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	matched, routeErr := engine.shouldPollProfile(context.Background(), engine.beginPollCycle(), "dingtalkdws", "corp-valid", engine.dwsAdapterFor("dingtalkdws"))
	if !matched || routeErr == nil || !strings.Contains(routeErr.Error(), "invalid-profile") {
		t.Fatalf("valid profile routing = matched:%v err:%v, want match plus invalid selector diagnostic", matched, routeErr)
	}
	if _, err := engine.PollOnce(context.Background()); err != nil {
		t.Fatalf("PollOnce() error = %v; valid profile should keep the cycle successful", err)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "list-unread-conversations") || !strings.Contains(string(data), "--profile corp-valid") {
		t.Fatalf("valid profile was hidden by invalid selector; calls:\n%s", data)
	}
}

func TestPollOnceDoesNotWaitForSlowTriggerReaction(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls.log")
	entered := filepath.Join(dir, "reaction-entered")
	release := filepath.Join(dir, "reaction-release")
	now := time.Date(2026, 7, 21, 13, 0, 0, 0, time.Local)
	t.Cleanup(func() { _ = os.WriteFile(release, []byte("release"), 0o600) })
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-test","currentProfile":"corp-test","profiles":[{"corpId":"corp-test","status":"active"}]}'
    ;;
  *"contact user get-self"*)
    echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Current User","userId":"current-user","openId":"current-open"}}]}'
    ;;
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[{"openConversationId":"cid-slow","title":"slow","type":"group","unreadCount":1,"lastMsgCreateAt":%d},{"openConversationId":"cid-fast","title":"fast","type":"group","unreadCount":1,"lastMsgCreateAt":%d}]}}'
    ;;
  *"chat message list --group cid-slow"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"msg-slow","openConversationId":"cid-slow","content":"slow","timestamp":%d}]}}'
    ;;
  *"chat message list --group cid-fast"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"msg-fast","openConversationId":"cid-fast","content":"fast","timestamp":%d}]}}'
    ;;
  *"chat message add-emoji"*"cid-slow"*)
    : > %q
    while [ ! -f %q ]; do sleep 0.01; done
    echo '{"success":true}'
    ;;
  *"chat message list-all"*)
    echo '{"success":true,"result":{"conversationMessagesList":[],"hasMore":false}}'
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`, calls,
		now.Add(-time.Second).UnixMilli(), now.Add(-time.Second).UnixMilli(),
		now.Add(-time.Second).UnixMilli(), now.Add(-time.Second).UnixMilli(),
		entered, release)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{
		{ID: "slow", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "cid-slow"}, TriggerScope: "all", ReactionEmoji: "收到"},
		{ID: "fast", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "cid-fast"}, TriggerScope: "all"},
	}
	cfg.ApplyDefaults()
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.SetBatchWindow(time.Hour)
	engine.pollNow = func() time.Time { return now }

	pollDone := make(chan error, 1)
	go func() {
		_, err := engine.PollOnce(context.Background())
		pollDone <- err
	}()
	waitFor(t, roundTestTimeout, func() bool {
		_, err := os.Stat(entered)
		return err == nil
	}, "slow PollOnce reaction entry")
	select {
	case err := <-pollDone:
		if err != nil {
			t.Fatalf("PollOnce() error = %v", err)
		}
	case <-time.After(roundTestTimeout):
		t.Fatal("PollOnce waited for slow AddEmoji")
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "chat message list --group cid-fast") || store.PollCursor("fast").MessageID != "msg-fast" {
		t.Fatalf("fast subscription did not advance while reaction was blocked; calls:\n%s", data)
	}
	if err := os.WriteFile(release, []byte("release"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := engine.workerFor(cfg.Subscriptions[0]).waitForTriggerReactionAdds(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestPollOnceLazilyRefreshesIdentityForCLIAddedProfile(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	modePath := filepath.Join(dir, "mode")
	callsPath := filepath.Join(dir, "calls")
	if err := os.WriteFile(modePath, []byte("single"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  "profile list --format json")
    if [ "$(cat %q)" = "multi" ]; then
      echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-external","status":"active"}]}'
    else
      echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","status":"active"}]}'
    fi
    ;;
  *"contact user get-self"*"--profile corp-external"*)
    echo '{"result":[{"orgEmployeeModel":{"orgUserName":"External User","nick":"external","userId":"external-user","openId":"external-open"}}]}'
    ;;
  *"contact user get-self"*)
    echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Primary User","nick":"primary","userId":"primary-user","openId":"primary-open"}}]}'
    ;;
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
  *"chat message list-all"*)
    echo '{"success":true,"result":{"conversationMessagesList":[],"hasMore":false}}'
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`, callsPath, modePath)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	adapter := engine.dwsAdapterFor("dingtalkdws")
	engine.DetectSelf()
	if err := os.WriteFile(modePath, []byte("multi"), 0o600); err != nil {
		t.Fatal(err)
	}
	adapter.InvalidateProfileCache()

	if _, err := engine.PollOnce(context.Background()); err != nil {
		t.Fatalf("PollOnce() error = %v", err)
	}
	isSelf, err := engine.classifySelfMessage(platformapi.Message{Profile: "corp-external", SenderUserID: "external-user"})
	if err != nil || !isSelf {
		t.Fatalf("secondary identity after lazy refresh = isSelf %v, err %v", isSelf, err)
	}
	calls, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(calls), "contact user get-self --format json --profile corp-external"); got != 1 {
		t.Fatalf("secondary get-self calls = %d, want one lazy refresh; calls:\n%s", got, calls)
	}
}

func TestPollOnceUsesUnreadChangesAndLowFrequencyCatchupPerProfile(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls.log")
	now := time.Date(2026, 7, 14, 20, 0, 0, 0, time.Local)
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"contact user get-self"*) echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Test owner","nick":"Owner","userId":"owner","openId":"owner-open"}}]}' ;;
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-external","status":"active"}]}'
    ;;
  *"list-unread-conversations"*"--profile corp-primary"*)
    echo '{"success":true,"result":{"conversations":[{"openConversationId":"cid-primary","title":"primary","type":"group","unreadCount":1,"lastMsgCreateAt":%d}]}}'
    ;;
  *"list-unread-conversations"*"--profile corp-external"*)
    echo '{"success":true,"result":{"conversations":[{"openConversationId":"cid-external","title":"external","type":"group","unreadCount":1,"lastMsgCreateAt":%d}]}}'
    ;;
  *"chat message list --group cid-primary --time"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"m-primary","openConversationId":"cid-primary","content":"primary","timestamp":%d}]}}'
    ;;
  *"chat message list --group cid-external --time"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"m-external","openConversationId":"cid-external","content":"external","timestamp":%d}]}}'
    ;;
  *"chat message list-all"*)
    echo '{"success":true,"result":{"conversationMessagesList":[],"hasMore":false}}'
    ;;
  *) echo '{"success":true,"result":{"messages":[]}}' ;;
esac
`, calls,
		now.Add(-time.Second).UnixMilli(), now.Add(-time.Second).UnixMilli(),
		now.Add(-time.Second).UnixMilli(), now.Add(-time.Second).UnixMilli())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	for i := 0; i < 10; i++ {
		primaryTarget := fmt.Sprintf("cid-primary-%d", i)
		externalTarget := fmt.Sprintf("cid-external-%d", i)
		if i == 0 {
			primaryTarget = "cid-primary"
			externalTarget = "cid-external"
		}
		cfg.Subscriptions = append(cfg.Subscriptions,
			dingconfig.SubscriptionConfig{ID: fmt.Sprintf("primary-%d", i), Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: primaryTarget}, TriggerScope: "none"},
			dingconfig.SubscriptionConfig{ID: fmt.Sprintf("external-%d", i), Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: externalTarget, Profile: "corp-external"}, TriggerScope: "none"},
		)
	}
	cfg.ApplyDefaults()
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.pollNow = func() time.Time { return now }

	if n, err := engine.PollOnce(context.Background()); err != nil || n != 2 {
		t.Fatalf("PollOnce() = %d, %v; want 2, nil", n, err)
	}
	now = now.Add(time.Second)
	if n, err := engine.PollOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("second PollOnce() = %d, %v; want 0, nil", n, err)
	}
	now = now.Add(profileReconcileInterval)
	if n, err := engine.PollOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("reconcile PollOnce() = %d, %v; want 0, nil", n, err)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "chat message list-all"); got != 4 {
		t.Fatalf("list-all calls = %d, want startup and one-minute catch-up per profile; calls:\n%s", got, data)
	}
	if got := strings.Count(string(data), "list-unread-conversations"); got != 6 {
		t.Fatalf("unread calls = %d, want one per profile per cycle; calls:\n%s", got, data)
	}
	if got := strings.Count(string(data), "chat message list --group"); got != 8 {
		t.Fatalf("conversation scan calls = %d, want unread scans plus one periodic safety-net scan per profile and cycle; calls:\n%s", got, data)
	}
	if strings.Contains(string(data), "list-mentions") {
		t.Fatalf("mention search ran before its low-frequency interval:\n%s", data)
	}
	if got := store.ProfileIngestCursor(profileIngestKey("dingtalkdws", "")); got != now.UnixMilli() {
		t.Fatalf("primary profile cursor = %d, want %d", got, now.UnixMilli())
	}
	if got := store.ProfileIngestCursor(profileIngestKey("dingtalkdws", "corp-external")); got != now.UnixMilli() {
		t.Fatalf("external profile cursor = %d, want %d", got, now.UnixMilli())
	}
}

func TestPollOnceShrinksCatchupWindowAfterPaginationLimit(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls.log")
	pageCount := filepath.Join(dir, "page-count")
	zone := time.FixedZone("CST", 8*60*60)
	now := time.Date(2026, 8, 18, 18, 0, 0, 0, zone)
	oldCursor := now.Add(-2 * time.Hour)
	messageTime := now.Add(-90 * time.Minute)
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
  *"chat message list-all"*"--end %s"*)
    count=0
    if [ -f %q ]; then count=$(sed -n '1p' %q); fi
    count=$((count + 1))
    printf '%%s\n' "$count" > %q
    echo "{\"success\":true,\"result\":{\"conversationMessagesList\":[],\"hasMore\":true,\"nextCursor\":\"page-$count\"}}"
    ;;
  *"chat message list-all"*)
    echo '{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-backlog","title":"backlog","singleChat":false,"messages":[{"openMessageId":"m-backlog","openConversationId":"cid-backlog","content":"backlog","timestamp":%d}]}],"hasMore":false}}'
    ;;
  *"chat message list --group cid-backlog"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"m-backlog","openConversationId":"cid-backlog","content":"backlog","timestamp":%d}]}}'
    ;;
  *)
    echo '{"success":true,"result":{}}'
    ;;
esac
`, calls, now.Format(time.RFC3339), pageCount, pageCount, pageCount, messageTime.UnixMilli(), messageTime.UnixMilli())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: singleProfileTestOptions(bin)}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID: "backlog", Platform: "dingtalkdws", TriggerScope: "none",
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-backlog"},
	}}
	cfg.ApplyDefaults()
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cursorKey := profileIngestKey("dingtalkdws", "")
	if err := store.SetProfileIngestCursor(cursorKey, oldCursor.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(cfg, store)
	engine.pollNow = func() time.Time { return now }

	if n, err := engine.PollOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("PollOnce() = %d, %v; want 1, nil", n, err)
	}
	gotCursor := store.ProfileIngestCursor(cursorKey)
	if gotCursor <= oldCursor.UnixMilli() || gotCursor >= now.UnixMilli() {
		t.Fatalf("profile cursor = %d, want partial progress between %d and %d", gotCursor, oldCursor.UnixMilli(), now.UnixMilli())
	}
	if got := store.LoadMessages("backlog", 0, 0, 10); len(got) != 1 || got[0].ID != "m-backlog" {
		t.Fatalf("persisted messages = %#v, want m-backlog", got)
	}
	catchupKey := profileCollectorKey("dingtalkdws", "", profileCollectorCatchup)
	if !engine.profileCollectorLastRun[catchupKey].IsZero() {
		t.Fatalf("catch-up last run = %v, want immediate next chunk", engine.profileCollectorLastRun[catchupKey])
	}
}

func TestListAllProfileCatchupChunkCapsInitialWindow(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls.log")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
echo '{"success":true,"result":{"conversationMessagesList":[],"hasMore":false}}'
`, calls)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	zone := time.FixedZone("CST", 8*60*60)
	start := time.Date(2026, 8, 18, 0, 0, 0, 0, zone)
	end := start.Add(12 * time.Hour)
	adapter := dingtalkdws.New(singleProfileTestOptions(bin))

	conversations, chunkEnd, err := listAllProfileCatchupChunk(context.Background(), adapter, "", start, end, 50)
	if err != nil || len(conversations) != 0 {
		t.Fatalf("listAllProfileCatchupChunk() = %#v, %v; want empty success", conversations, err)
	}
	wantEnd := start.Add(profileCatchupMaxWindow)
	if !chunkEnd.Equal(wantEnd) {
		t.Fatalf("chunk end = %v, want %v", chunkEnd, wantEnd)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "--end "+wantEnd.Format(time.RFC3339)) {
		t.Fatalf("DWS calls did not use bounded end %s:\n%s", wantEnd.Format(time.RFC3339), data)
	}
}

func TestPollOnceKeepsCursorAndBacksOffAtMinimumCatchupWindow(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	pageCount := filepath.Join(dir, "page-count")
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
  *"chat message list-all"*)
    count=0
    if [ -f %q ]; then count=$(sed -n '1p' %q); fi
    count=$((count + 1))
    printf '%%s\n' "$count" > %q
    echo "{\"success\":true,\"result\":{\"conversationMessagesList\":[],\"hasMore\":true,\"nextCursor\":\"page-$count\"}}"
    ;;
  *)
    echo '{"success":true,"result":{}}'
    ;;
esac
`, pageCount, pageCount, pageCount)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	zone := time.FixedZone("CST", 8*60*60)
	now := time.Date(2026, 8, 18, 18, 0, 0, 0, zone)
	adapter := dingtalkdws.New(singleProfileTestOptions(bin))

	start := now.Add(-profileCatchupMinWindow)
	_, _, err := listAllProfileCatchupChunk(context.Background(), adapter, "", start, now, 50)
	if !errors.Is(err, dingtalkdws.ErrPaginationLimit) {
		t.Fatalf("minimum-window error = %v, want ErrPaginationLimit", err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: singleProfileTestOptions(bin)}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID: "backlog", Platform: "dingtalkdws", TriggerScope: "none",
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-backlog"},
	}}
	cfg.ApplyDefaults()
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cursorKey := profileIngestKey("dingtalkdws", "")
	cursorBefore := now.Add(-time.Millisecond).UnixMilli()
	if err := store.SetProfileIngestCursor(cursorKey, cursorBefore); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(cfg, store)
	engine.pollNow = func() time.Time { return now }

	if n, err := engine.PollOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("PollOnce() = %d, %v; want 0, nil with independent unread success", n, err)
	}
	if got := store.ProfileIngestCursor(cursorKey); got != cursorBefore {
		t.Fatalf("profile cursor = %d, want unchanged %d", got, cursorBefore)
	}
	catchupKey := profileCollectorKey("dingtalkdws", "", profileCollectorCatchup)
	backoff := engine.profilePollBackoffs[catchupKey]
	if backoff.Failures != 1 || !backoff.NextAttemptAt.After(now) {
		t.Fatalf("catch-up backoff = %#v, want one failure scheduled after %v", backoff, now)
	}
}

func TestPollOnceLearnsDirectConversationIDAndRoutesSelfMessages(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	now := time.Date(2026, 7, 14, 20, 0, 0, 0, time.Local)
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"chat message list-all"*)
    echo '{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-direct","singleChat":true,"messages":[{"openMessageId":"m-peer","openConversationId":"cid-direct","senderUserId":"peer-user","senderOpenDingTalkId":"peer-open","content":"incoming","timestamp":%d},{"openMessageId":"m-self","openConversationId":"cid-direct","senderUserId":"self-user","senderOpenDingTalkId":"self-open","content":"personal note","timestamp":%d}]}],"hasMore":false}}'
    ;;
  *"chat message list-direct"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"m-peer","openConversationId":"cid-direct","senderUserId":"peer-user","senderOpenDingTalkId":"peer-open","content":"incoming","timestamp":%d},{"openMessageId":"m-self","openConversationId":"cid-direct","senderUserId":"self-user","senderOpenDingTalkId":"self-open","content":"personal note","timestamp":%d}]}}'
    ;;
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
  *) echo '{"success":true,"result":[]}' ;;
esac
`, now.Add(-2*time.Second).UnixMilli(), now.Add(-time.Second).UnixMilli(), now.Add(-2*time.Second).UnixMilli(), now.Add(-time.Second).UnixMilli())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: singleProfileTestOptions(bin)}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:           "direct",
		Platform:     "dingtalkdws",
		Source:       dingconfig.SourceConfig{Type: "user", Target: "peer-user", TargetOpenID: "peer-open"},
		TriggerScope: "none",
	}}
	cfg.ApplyDefaults()
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user", OpenID: "self-open", Name: "我"})
	engine.pollNow = func() time.Time { return now }

	if n, err := engine.PollOnce(context.Background()); err != nil || n != 2 {
		t.Fatalf("PollOnce() = %d, %v; want 2, nil", n, err)
	}
	if got := cfg.Subscriptions[0].Source.ConversationID; got != "cid-direct" {
		t.Fatalf("conversation_id = %q, want cid-direct", got)
	}
	messages := store.LoadMessages("direct", 0, 0, 10)
	if len(messages) != 2 || messages[0].ID != "m-peer" || messages[1].ID != "m-self" || !messages[1].IsSelf {
		t.Fatalf("stored direct messages = %#v", messages)
	}
}

func TestPollOnceRoutesSelfOnlyDirectMessageBeforeConversationIDIsKnown(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	now := time.Date(2026, 7, 14, 20, 0, 0, 0, time.Local)
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"chat message list-all"*)
    echo '{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-direct","singleChat":true,"messages":[{"openMessageId":"m-self","openConversationId":"cid-direct","senderUserId":"self-user","senderOpenDingTalkId":"self-open","content":"personal note","timestamp":%d}]}],"hasMore":false}}'
    ;;
  *"chat message list-direct"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"m-self","openConversationId":"cid-direct","senderUserId":"self-user","senderOpenDingTalkId":"self-open","content":"personal note","timestamp":%d}]}}'
    ;;
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
esac
`, now.Add(-time.Second).UnixMilli(), now.Add(-time.Second).UnixMilli())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: singleProfileTestOptions(bin)}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:           "direct",
		Platform:     "dingtalkdws",
		Source:       dingconfig.SourceConfig{Type: "user", Target: "peer-user", TargetOpenID: "peer-open"},
		TriggerScope: "none",
	}}
	cfg.ApplyDefaults()
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user", OpenID: "self-open", Name: "我"})
	engine.pollNow = func() time.Time { return now }

	if n, err := engine.PollOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("PollOnce() = %d, %v; want 1, nil", n, err)
	}
	if got := cfg.Subscriptions[0].Source.ConversationID; got != "cid-direct" {
		t.Fatalf("conversation_id = %q, want cid-direct", got)
	}
	messages := store.LoadMessages("direct", 0, 0, 10)
	if len(messages) != 1 || messages[0].ID != "m-self" || !messages[0].IsSelf {
		t.Fatalf("stored direct messages = %#v", messages)
	}
}

func TestPollOnceListAllCreatesGroupMentionSubscription(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	now := time.Date(2026, 7, 14, 20, 0, 0, 0, time.Local)
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  *"chat message list-all"*)
    echo '{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-mention","title":"托管问题集中解决7.14","singleChat":false,"messages":[{"openMessageId":"m-mention","openConversationId":"cid-mention","senderUserId":"peer-user","content":"@Self User 请看","timestamp":%d}]}],"hasMore":false}}'
    ;;
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
  *"chat message list --group cid-mention"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"m-mention","openConversationId":"cid-mention","senderUserId":"peer-user","content":"@Self User 请看","timestamp":%d}]}}'
    ;;
esac
`, now.Add(-time.Second).UnixMilli(), now.Add(-time.Second).UnixMilli())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.FirstMatch = dingconfig.FirstMatchCreatePassive
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: singleProfileTestOptions(bin)}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user", OpenID: "self-open", Name: "Self User"})
	engine.pollNow = func() time.Time { return now }

	if n, err := engine.PollOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("PollOnce() = %d, %v; want 1, nil", n, err)
	}
	if len(cfg.Subscriptions) != 1 {
		t.Fatalf("subscriptions = %#v, want one", cfg.Subscriptions)
	}
	sub := cfg.Subscriptions[0]
	if sub.Source.Target != "cid-mention" || sub.Source.ConversationID != "cid-mention" || sub.TriggerScope != "none" {
		t.Fatalf("created subscription = %#v", sub)
	}
	if messages := store.LoadMessages(sub.ID, 0, 0, 10); len(messages) != 1 || messages[0].ID != "m-mention" {
		t.Fatalf("stored mention messages = %#v", messages)
	}
}

func TestPollOnceUsesLowFrequencyMentionDiscovery(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls.log")
	now := time.Date(2026, 7, 14, 20, 0, 0, 0, time.Local)
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
  *"chat message list-all"*)
    echo '{"success":true,"result":{"conversationMessagesList":[],"hasMore":false}}'
    ;;
  *"chat message list-mentions"*)
    echo '{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-mention","title":"托管问题集中解决7.14","singleChat":false,"messages":[{"openMessageId":"m-mention","openConversationId":"cid-mention","senderUserId":"peer-user","content":"请看","timestamp":%d}]}],"hasMore":false}}'
    ;;
  *"chat message list --group cid-mention"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"m-mention","openConversationId":"cid-mention","senderUserId":"peer-user","content":"请看","timestamp":%d}]}}'
    ;;
  *) echo '{"success":true,"result":[]}' ;;
esac
`, calls, now.Add(10*time.Second).UnixMilli(), now.Add(10*time.Second).UnixMilli())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.FirstMatch = dingconfig.FirstMatchCreateAndProcess
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: singleProfileTestOptions(bin)}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user", OpenID: "self-open", Name: "Self User"})
	engine.SetBatchWindow(time.Hour)
	engine.pollNow = func() time.Time { return now }

	if n, err := engine.PollOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("startup PollOnce() = %d, %v; want 0, nil", n, err)
	}
	if len(cfg.Subscriptions) != 0 {
		t.Fatalf("startup subscriptions = %#v, want none", cfg.Subscriptions)
	}
	now = now.Add(profileMentionScanInterval)
	if n, err := engine.PollOnce(context.Background()); err != nil || n != 1 {
		data, _ := os.ReadFile(calls)
		t.Fatalf("mention PollOnce() = %d, %v; want 1, nil; subscriptions=%#v calls:\n%s", n, err, cfg.Subscriptions, data)
	}
	if len(cfg.Subscriptions) != 1 || cfg.Subscriptions[0].Source.Target != "cid-mention" || cfg.Subscriptions[0].TriggerScope == "none" {
		t.Fatalf("mention subscription = %#v", cfg.Subscriptions)
	}
	w := engine.workerFor(cfg.Subscriptions[0])
	w.mu.Lock()
	hasTrigger := w.hasTrigger
	pending := append([]platformapi.Message(nil), w.pendingMsgs...)
	if w.timer != nil {
		w.timer.Stop()
	}
	w.mu.Unlock()
	if !hasTrigger || len(pending) != 1 || pending[0].ID != "m-mention" {
		t.Fatalf("verified mention worker state = trigger:%v pending:%#v", hasTrigger, pending)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "chat message list-mentions"); got != 1 {
		t.Fatalf("list-mentions calls = %d, want 1 after 30 seconds; calls:\n%s", got, data)
	}
	if got := strings.Count(string(data), "chat message list-all"); got != 1 {
		t.Fatalf("list-all calls = %d, want startup catch-up only; calls:\n%s", got, data)
	}
}

func TestPollOnceUsesMentionDiscoveryForExistingMentionScopedSubscription(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls.log")
	now := time.Date(2026, 7, 21, 12, 0, 0, 0, time.Local)
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
  *"chat message list-all"*)
    echo '{"success":true,"result":{"conversationMessagesList":[],"hasMore":false}}'
    ;;
  *"chat message list-mentions"*)
    echo '{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-existing-mention","title":"existing","singleChat":false,"messages":[{"openMessageId":"m-existing-mention","openConversationId":"cid-existing-mention","senderUserId":"peer-user","content":"structured mention","timestamp":%d}]}],"hasMore":false}}'
    ;;
  *"chat message list --group cid-existing-mention"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"m-existing-mention","openConversationId":"cid-existing-mention","senderUserId":"peer-user","content":"structured mention","timestamp":%d}]}}'
    ;;
  *"chat message add-emoji"*)
    echo '{"success":true}'
    ;;
esac
`, calls, now.Add(10*time.Second).UnixMilli(), now.Add(10*time.Second).UnixMilli())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: singleProfileTestOptions(bin)}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:            "existing-mention",
		Platform:      "dingtalkdws",
		Source:        dingconfig.SourceConfig{Type: "group", Target: "cid-existing-mention"},
		TriggerScope:  "all",
		ReactionEmoji: "收到",
		ReactionScope: dingconfig.ReactionScopeMentions,
	}}
	cfg.ApplyDefaults()
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	// Mention ingestion starts an asynchronous reaction. Join it and stop the
	// batch timer before closing the store or removing the fake DWS directory.
	defer drainEngine(engine)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user", OpenID: "self-open", Name: "Self User"})
	engine.SetBatchWindow(time.Hour)
	engine.pollNow = func() time.Time { return now }

	if n, err := engine.PollOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("startup PollOnce() = %d, %v; want 0, nil", n, err)
	}
	now = now.Add(profileMentionScanInterval)
	if n, err := engine.PollOnce(context.Background()); err != nil || n != 1 {
		data, _ := os.ReadFile(calls)
		t.Fatalf("mention PollOnce() = %d, %v; want 1, nil; calls:\n%s", n, err, data)
	}
	if len(cfg.Subscriptions) != 1 {
		t.Fatalf("mention discovery created a default subscription: %#v", cfg.Subscriptions)
	}
	if !store.VerifiedMentionSeen("existing-mention", "m-existing-mention") {
		t.Fatal("existing mention-scoped subscription did not ingest the verified mention")
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "chat message list-mentions"); got != 1 {
		t.Fatalf("list-mentions calls = %d, want 1; calls:\n%s", got, data)
	}
}

func TestPollOnceUsesExplicitProfileWhenDiscoveryFails(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls.log")
	now := time.Date(2026, 7, 14, 20, 0, 0, 0, time.Local)
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  "profile list --format json")
    echo 'profile discovery unavailable' >&2
    exit 1
    ;;
  *"list-unread-conversations"*"--profile corp-external"*)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
  *"chat message list-all"*"--profile corp-external"*)
    echo '{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-external","singleChat":false,"messages":[{"openMessageId":"m-external","openConversationId":"cid-external","content":"external","timestamp":%d}]}],"hasMore":false}}'
    ;;
  *"chat message list --group cid-external"*"--profile corp-external"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"m-external","openConversationId":"cid-external","content":"external","timestamp":%d}]}}'
    ;;
  *) echo '{"success":true,"result":[]}' ;;
esac
`, calls, now.Add(-time.Second).UnixMilli(), now.Add(-time.Second).UnixMilli())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID: "external", Platform: "dingtalkdws",
		Source:       dingconfig.SourceConfig{Type: "group", Target: "cid-external", Profile: "corp-external"},
		TriggerScope: "none",
	}}
	cfg.ApplyDefaults()
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.pollNow = func() time.Time { return now }

	if n, err := engine.PollOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("PollOnce() = %d, %v; want explicit profile to succeed", n, err)
	}
	if messages := store.LoadMessages("external", 0, 0, 10); len(messages) != 1 || messages[0].ID != "m-external" {
		t.Fatalf("stored explicit-profile messages = %#v", messages)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "chat message list-all") || !strings.Contains(string(data), "--profile corp-external") {
		t.Fatalf("explicit profile was not polled after discovery failure; calls:\n%s", data)
	}
}

func TestPollOnceSerializesConcurrentCycles(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Subscriptions = nil
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	entered := make(chan int, 2)
	releaseFirst := make(chan struct{})
	calls := 0
	engine.pollNow = func() time.Time {
		calls++
		entered <- calls
		if calls == 1 {
			<-releaseFirst
		}
		return time.Now()
	}
	done := make(chan error, 2)
	go func() {
		_, err := engine.PollOnce(context.Background())
		done <- err
	}()
	if call := <-entered; call != 1 {
		t.Fatalf("first poll entry = %d", call)
	}
	go func() {
		_, err := engine.PollOnce(context.Background())
		done <- err
	}()
	select {
	case call := <-entered:
		t.Fatalf("second PollOnce entered before first completed: call %d", call)
	case <-time.After(50 * time.Millisecond):
	}
	close(releaseFirst)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if call := <-entered; call != 2 {
		t.Fatalf("second poll entry = %d", call)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestPollOnceDoesNotRecheckUnchangedUnknownUnreadGroup(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls.log")
	now := time.Date(2026, 7, 14, 20, 0, 0, 0, time.Local)
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[{"openConversationId":"cid-ordinary","title":"普通群","type":"group","unreadCount":1,"lastMsgCreateAt":%d}]}}'
    ;;
  *"chat message list --group cid-ordinary"*"--forward=false"*)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"m-ordinary","openConversationId":"cid-ordinary","senderUserId":"peer-user","content":"普通消息","timestamp":%d}]}}'
    ;;
  *"chat message list-all"*)
    echo '{"success":true,"result":{"conversationMessagesList":[],"hasMore":false}}'
    ;;
esac
`, calls, now.Add(-time.Second).UnixMilli(), now.Add(-time.Second).UnixMilli())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: singleProfileTestOptions(bin)}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user", OpenID: "self-open", Name: "Self User"})
	engine.pollNow = func() time.Time { return now }
	engine.defaultSubscriptionNow = func() time.Time { return now }

	if n, err := engine.PollOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("first PollOnce() = %d, %v; want 0, nil", n, err)
	}
	now = now.Add(time.Second)
	if n, err := engine.PollOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("second PollOnce() = %d, %v; want 0, nil", n, err)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "--forward=false"); got != 1 {
		t.Fatalf("unchanged unknown group checks = %d, want 1; calls:\n%s", got, data)
	}
	if len(cfg.Subscriptions) != 0 {
		t.Fatalf("ordinary group created subscription: %#v", cfg.Subscriptions)
	}
}

func TestPollOnceRetriesUnreadMessageUntilConversationListCatchesUp(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls.log")
	now := time.Date(2026, 7, 14, 20, 0, 0, 0, time.Local)
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[{"openConversationId":"cid","title":"group","type":"group","unreadCount":1,"lastMsgCreateAt":%d,"lastMessage":{"openMessageId":"m-new","timestamp":%d}}]}}'
    ;;
  *"chat message list --group cid"*)
    if [ "$(grep -c 'chat message list --group cid' %q)" -eq 1 ]; then
      echo '{"success":true,"result":{"messages":[]}}'
    else
      echo '{"success":true,"result":{"messages":[{"openMessageId":"m-new","openConversationId":"cid","content":"new","timestamp":%d}]}}'
    fi
    ;;
  *"chat message list-all"*)
    echo '{"success":true,"result":{"conversationMessagesList":[],"hasMore":false}}'
    ;;
esac
`, calls, now.Add(-time.Second).UnixMilli(), now.Add(-time.Second).UnixMilli(), calls, now.Add(-time.Second).UnixMilli())
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: singleProfileTestOptions(bin)}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:           "sub",
		Platform:     "dingtalkdws",
		Source:       dingconfig.SourceConfig{Type: "group", Target: "cid"},
		TriggerScope: "none",
	}}
	cfg.ApplyDefaults()
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.pollNow = func() time.Time { return now }

	if n, err := engine.PollOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("first PollOnce() = %d, %v; want 0, nil", n, err)
	}
	now = now.Add(time.Second)
	if n, err := engine.PollOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("backoff PollOnce() = %d, %v; want 0, nil", n, err)
	}
	now = now.Add(profilePollBackoffBase)
	if n, err := engine.PollOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("retry PollOnce() = %d, %v; want 1, nil", n, err)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "chat message list --group cid"); got != 3 {
		t.Fatalf("conversation list calls = %d, want initial empty page plus the delayed retry's two forward-pagination rounds; calls:\n%s", got, data)
	}
	if messages := store.LoadMessages("sub", 0, 0, 10); len(messages) != 1 || messages[0].ID != "m-new" {
		t.Fatalf("stored messages = %#v", messages)
	}
}

func TestPollOnceRateLimitPausesAllCollectorsForOnlyFailingProfile(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls.log")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  *"contact user get-self"*) echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Test owner","nick":"Owner","userId":"owner","openId":"owner-open"}}]}' ;;
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-external","status":"active"}]}'
    ;;
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
  *"chat message list-all"*"--profile corp-external"*)
    echo '{"success":false,"errorCode":"RATE_LIMIT_ERROR","errorMessage":"busy"}'
    ;;
  *"chat message list-all"*)
    echo '{"success":true,"result":{"conversationMessagesList":[],"hasMore":false}}'
    ;;
esac
`, calls)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{
		{ID: "primary", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "cid-primary"}, TriggerScope: "none"},
		{ID: "external", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "cid-external", Profile: "corp-external"}, TriggerScope: "none"},
	}
	cfg.ApplyDefaults()
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	now := time.Date(2026, 7, 14, 20, 0, 0, 0, time.Local)
	engine.pollNow = func() time.Time { return now }

	if _, err := engine.PollOnce(context.Background()); err != nil {
		t.Fatalf("partial profile failure should not fail the whole cycle: %v", err)
	}
	now = now.Add(time.Second)
	if _, err := engine.PollOnce(context.Background()); err != nil {
		t.Fatalf("backoff cycle: %v", err)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "chat message list-all"); got != 2 {
		t.Fatalf("list-all calls after backoff = %d, want one startup catch-up per profile; calls:\n%s", got, data)
	}
	if got := strings.Count(string(data), "list-unread-conversations"); got != 3 {
		t.Fatalf("rate-limited profile should pause unread discovery while primary continues; got %d calls:\n%s", got, data)
	}

	externalAttempts := func(data []byte) int {
		n := 0
		for _, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, "chat message list-all") && strings.Contains(line, "corp-external") {
				n++
			}
		}
		return n
	}
	primaryUnreadCalls := func(data []byte) int {
		n := 0
		for _, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, "list-unread-conversations") && strings.Contains(line, "corp-primary") {
				n++
			}
		}
		return n
	}

	// DWS rate limiting is bursty and often a transient blip, not sustained
	// throttling. A single hit must be retried within a few seconds, not the
	// old 30-second profile-wide floor, so a one-off rejection cannot stall
	// realtime delivery. The per-collector catch-up backoff (independent of
	// this profile-wide gate, and unchanged by this hardening) also applies,
	// so advance comfortably past both before expecting a retry.
	now = now.Add(profileRateLimitFastRetryDelay + time.Second)
	if _, err := engine.PollOnce(context.Background()); err != nil {
		t.Fatalf("fast-retry cycle: %v", err)
	}
	data, err = os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := externalAttempts(data); got != 2 {
		t.Fatalf("external catch-up attempts after fast retry = %d, want 2 (must recover in seconds, not the old 30s floor)", got)
	}
	if got := primaryUnreadCalls(data); got != 3 {
		t.Fatalf("primary unread calls = %d, want 3 (primary must not be slowed down by the other profile's cooldown)", got)
	}

	// Even if the profile keeps failing across several more cycles, the total
	// worst-case wait before another attempt must stay far below the old
	// 5-minute ceiling: two minutes is enough to clear both the escalated
	// profile-wide cooldown (capped at profileRateLimitBackoffMax) and the
	// independent per-collector catch-up backoff (capped at profilePollBackoffMax).
	now = now.Add(2 * time.Minute)
	if _, err := engine.PollOnce(context.Background()); err != nil {
		t.Fatalf("bounded-recovery cycle: %v", err)
	}
	data, err = os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := externalAttempts(data); got != 3 {
		t.Fatalf("external catch-up attempts after two more minutes = %d, want 3 (worst case must recover well under the old 5-minute stall)", got)
	}
	if got := primaryUnreadCalls(data); got != 4 {
		t.Fatalf("primary unread calls = %d, want 4 (primary keeps polling every cycle regardless of external's cooldown)", got)
	}
}

func TestProfileRateLimitBackoffDelayTakesFastRetriesBeforeEscalating(t *testing.T) {
	tests := []struct {
		failures int
		want     time.Duration
	}{
		{failures: 1, want: 5 * time.Second},
		{failures: 2, want: 5 * time.Second},
		{failures: 3, want: 5 * time.Second},
		{failures: 4, want: 15 * time.Second},
		{failures: 5, want: 30 * time.Second},
		{failures: 6, want: time.Minute},
		{failures: 7, want: time.Minute},
		{failures: 20, want: time.Minute},
	}
	for _, test := range tests {
		if got := profileRateLimitBackoffDelay(test.failures); got != test.want {
			t.Fatalf("profileRateLimitBackoffDelay(%d) = %s, want %s", test.failures, got, test.want)
		}
	}
	if profileRateLimitBackoffMax > time.Minute {
		t.Fatalf("profileRateLimitBackoffMax = %s, must stay far below the old 5-minute ceiling so a rate-limited profile recovers quickly", profileRateLimitBackoffMax)
	}
}

// TestProfileRateLimitRecordResetsFailureStreakOnSuccess verifies that only
// *consecutive* rate limits escalate the cooldown. A successful collector run
// (clearProfileRateLimit) must reset the failure streak so a later isolated
// RATE_LIMIT_ERROR is treated as a fresh fast retry, not a continuation of an
// old escalated cooldown.
func TestProfileRateLimitRecordResetsFailureStreakOnSuccess(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	now := time.Date(2026, 7, 14, 20, 0, 0, 0, time.Local)

	// Exceed the fast-retry tolerance so the cooldown escalates past the base.
	var backoff profilePollBackoff
	for i := 0; i < profileRateLimitFastRetryLimit+2; i++ {
		backoff = engine.recordProfileRateLimit("dingtalkdws", "corp-x", now)
		now = backoff.NextAttemptAt
	}
	if backoff.Failures != profileRateLimitFastRetryLimit+2 {
		t.Fatalf("failures = %d, want %d", backoff.Failures, profileRateLimitFastRetryLimit+2)
	}
	if got := profileRateLimitBackoffDelay(backoff.Failures); got <= profileRateLimitFastRetryDelay {
		t.Fatalf("escalated delay = %s, want greater than the fast-retry delay after %d consecutive hits", got, backoff.Failures)
	}

	// A successful poll clears the streak entirely.
	engine.clearProfileRateLimit("dingtalkdws", "corp-x")

	// The next rate limit, even though DWS is flaky again, must be treated as
	// a brand-new isolated blip: fast retry, not a continuation of the old
	// escalated cooldown.
	fresh := engine.recordProfileRateLimit("dingtalkdws", "corp-x", now)
	if fresh.Failures != 1 {
		t.Fatalf("failures after reset = %d, want 1", fresh.Failures)
	}
	if got := fresh.NextAttemptAt.Sub(now); got != profileRateLimitFastRetryDelay {
		t.Fatalf("cooldown after reset = %s, want fast retry delay %s", got, profileRateLimitFastRetryDelay)
	}
}

func TestConversationIDConfigSaveRetriesAfterFailure(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:       "direct",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "user", TargetOpenID: "peer-open"},
	}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	store.AppendMessages("direct", []platformapi.Message{{ID: "m1", ConversationID: "cid-direct"}})
	engine := NewEngine(cfg, store)
	saves := 0
	engine.SetConfigSaver(func(*dingconfig.Config) error {
		saves++
		if saves == 1 {
			return errors.New("temporary save failure")
		}
		return nil
	})
	if err := engine.learnConversationIDsFromCache(context.Background(), engine.beginPollCycle()); err == nil {
		t.Fatal("first learnConversationIDsFromCache() succeeded, want save error")
	}
	if err := engine.learnConversationIDsFromCache(context.Background(), engine.beginPollCycle()); err != nil {
		t.Fatalf("retry learnConversationIDsFromCache() error = %v", err)
	}
	if saves != 2 || engine.subscriptionSourcesDirty {
		t.Fatalf("save attempts = %d dirty=%v, want 2 and clean", saves, engine.subscriptionSourcesDirty)
	}
}

func TestProfilesOnlyPollingDoesNotInventBlankPrimary(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:       "legacy-blank",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "group", Target: "cid-legacy"},
	}}
	adapter := dingtalkdws.New(map[string]any{
		"discover_profiles": false,
		"profiles":          []any{"corp-a", "corp-b"},
	})
	engine := &Engine{cfg: cfg}
	profiles, err := engine.pollProfilesForPlatform(context.Background(), engine.beginPollCycle(), "dingtalkdws", adapter)
	if err == nil || !strings.Contains(err.Error(), "blank profile") {
		t.Fatalf("pollProfilesForPlatform error = %v, want blank profile rejection", err)
	}
	if got, want := strings.Join(profiles, ","), "corp-a,corp-b"; got != want {
		t.Fatalf("profiles = %q, want %q without an implicit blank profile", got, want)
	}
	shouldPollBlank, err := engine.shouldPollProfile(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", adapter)
	if err != nil || shouldPollBlank {
		t.Fatalf("shouldPollProfile(blank) = %v, %v; want false, nil", shouldPollBlank, err)
	}
}

func TestVerifiedMentionUpgradesAlreadySeenMessage(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	sub := dingconfig.SubscriptionConfig{
		ID:              "sub-mention-upgrade",
		Platform:        "dingtalkdws",
		Source:          dingconfig.SourceConfig{Type: "group", Target: "cid-mention"},
		TriggerScope:    "others",
		TriggerKeywords: []string{"{me}"},
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user", OpenID: "self-open", Name: "Self User"})
	engine.SetBatchWindow(time.Hour)
	adapter := dingtalkdws.New(map[string]any{"discover_profiles": false})
	conversation := platformapi.ConversationMessages{
		ConversationID: "cid-mention",
		Messages: []platformapi.Message{{
			ID:                  "msg-mention-upgrade",
			ConversationID:      "cid-mention",
			SenderUserID:        "peer-user",
			Content:             "structured mention without textual @",
			CreateTimeUnixMilli: time.Now().UnixMilli(),
		}},
	}
	if n, err := engine.ingestProfileConversations(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", adapter, []platformapi.ConversationMessages{conversation}, downloadOpts{}); err != nil || n != 1 {
		t.Fatalf("unverified ingest = %d, %v; want 1, nil", n, err)
	}
	worker := engine.workerFor(cfg.Subscriptions[0])
	worker.mu.Lock()
	if worker.hasTrigger {
		worker.mu.Unlock()
		t.Fatal("unverified message unexpectedly triggered {me}")
	}
	worker.mu.Unlock()
	if n, err := engine.ingestVerifiedMentionConversations(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", adapter, []platformapi.ConversationMessages{conversation}, downloadOpts{}); err != nil || n != 1 {
		t.Fatalf("verified ingest = %d, %v; want upgrade to be evaluated", n, err)
	}
	worker.mu.Lock()
	defer worker.mu.Unlock()
	if !worker.hasTrigger || len(worker.pendingMsgs) != 1 || worker.pendingMsgs[0].ID != "msg-mention-upgrade" {
		t.Fatalf("upgraded worker state = trigger:%v pending:%#v", worker.hasTrigger, worker.pendingMsgs)
	}
	if !store.VerifiedMentionSeen(sub.ID, "msg-mention-upgrade") {
		t.Fatal("verified mention evaluation was not persisted")
	}
}

// pngDWSBin writes a fake dws whose download-media materializes real PNG bytes,
// so imageAttachmentsFromMessages accepts the result (it drops attachments whose
// content does not sniff as an image).
func pngDWSBin(t *testing.T, counterPath string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dws")
	script := "#!/bin/sh\nout=''\nprev=''\nfor a in \"$@\"; do\n" +
		"  if [ \"$prev\" = --output ]; then out=\"$a\"; fi\n" +
		"  if [ \"$a\" = download-media ]; then echo x >> '" + counterPath + "'; fi\n" +
		"  prev=\"$a\"\ndone\n" +
		"if [ -n \"$out\" ]; then printf '\\211PNG\\r\\n\\032\\nfake-image' > \"$out\"; fi\n" +
		"echo '{\"result\":{}}'\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestVerifiedMentionReingestKeepsImageDownload is the end-to-end regression for
// the "图片看不到" bug: the plain poll downloads the image, then the verified-mention
// pass re-ingests the SAME message with the raw DWS payload (mediaId only). Before
// the fix that second pass skipped attachment preparation (gated on !alreadySeen)
// and overwrote the prepared pending copy, so the agent was handed an attachment
// with no local_path and truthfully answered that the picture had not loaded.
func TestVerifiedMentionReingestKeepsImageDownload(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	sub := dingconfig.SubscriptionConfig{
		ID:              "sub-mention-image",
		Platform:        "dingtalkdws",
		Source:          dingconfig.SourceConfig{Type: "group", Target: "cid-mention-image"},
		TriggerScope:    "others",
		TriggerKeywords: []string{"{me}"},
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user", OpenID: "self-open", Name: "Self User"})
	engine.SetBatchWindow(time.Hour)
	counter := filepath.Join(dir, "calls.txt")
	adapter := dingtalkdws.New(singleProfileTestOptions(pngDWSBin(t, counter)))

	// Every pass gets a freshly built conversation on purpose: ingest copies the
	// message by value but shares the Attachments backing array with its input,
	// so reusing one fixture would leak pass 1's download into pass 2 and hide
	// exactly the overwrite this test guards.
	rawConversation := func() []platformapi.ConversationMessages {
		return []platformapi.ConversationMessages{{
			ConversationID: "cid-mention-image",
			Messages: []platformapi.Message{{
				ID:                  "msg-mention-image",
				OpenMessageID:       "msg-mention-image",
				ConversationID:      "cid-mention-image",
				SenderUserID:        "peer-user",
				Content:             "看下这个报错",
				CreateTimeUnixMilli: time.Now().UnixMilli(),
				Attachments: []platformapi.Attachment{{
					Kind:       "image",
					Type:       "mediaId",
					ResourceID: "@lQ-media-1",
					FileName:   "image_1.jpg",
				}},
			}},
		}}
	}

	if n, err := engine.ingestProfileConversations(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", adapter, rawConversation(), downloadOpts{}); err != nil || n != 1 {
		t.Fatalf("unverified ingest = %d, %v; want 1, nil", n, err)
	}
	if got := downloadCount(t, counter); got != 1 {
		t.Fatalf("downloads after first pass = %d, want 1", got)
	}
	worker := engine.workerFor(cfg.Subscriptions[0])
	worker.mu.Lock()
	firstPath := ""
	if len(worker.pendingMsgs) == 1 && len(worker.pendingMsgs[0].Attachments) == 1 {
		firstPath = worker.pendingMsgs[0].Attachments[0].LocalPath
	}
	worker.mu.Unlock()
	if firstPath == "" {
		t.Fatal("first pass did not attach a downloaded image to the pending message")
	}

	if n, err := engine.ingestVerifiedMentionConversations(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", adapter, rawConversation(), downloadOpts{}); err != nil || n != 1 {
		t.Fatalf("verified ingest = %d, %v; want 1, nil", n, err)
	}
	if got := downloadCount(t, counter); got != 1 {
		t.Errorf("downloads after re-ingest = %d, want 1 (already-downloaded media must not be re-fetched)", got)
	}

	worker.mu.Lock()
	defer worker.mu.Unlock()
	if len(worker.pendingMsgs) != 1 {
		t.Fatalf("pending messages = %#v, want exactly the one message", worker.pendingMsgs)
	}
	if !worker.hasTrigger {
		t.Error("verified mention did not trigger the worker")
	}
	pending := worker.pendingMsgs[0]
	if got := pending.Attachments[0].LocalPath; got != firstPath {
		t.Errorf("pending LocalPath = %q, want it preserved as %q after the raw re-ingest", got, firstPath)
	}
	if images := imageAttachmentsFromMessages(worker.pendingMsgs); len(images) != 1 {
		t.Fatalf("images handed to the agent = %d, want 1", len(images))
	}
	if got := formatMessageForPrompt(pending); !strings.Contains(got, "图片1已附加给 agent") {
		t.Errorf("prompt = %q, want it to advertise the attached image", got)
	}
	storedByID := store.StoredMessages(sub.ID, []string{"msg-mention-image"})
	stored, found := storedByID["msg-mention-image"]
	if !found || len(stored.Attachments) != 1 || stored.Attachments[0].LocalPath != firstPath {
		t.Errorf("stored copy = found:%v %#v, want it to keep local_path %q", found, stored.Attachments, firstPath)
	}
}
