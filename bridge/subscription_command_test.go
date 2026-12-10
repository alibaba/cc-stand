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

func TestParseGroupSubscriptionCommand(t *testing.T) {
	tests := []struct {
		content    string
		wantKind   string
		wantSource string
		ok         bool
	}{
		{content: "/cc-stand fork sub_123", wantKind: "fork", wantSource: "sub_123", ok: true},
		{content: "/cc-stand 分身 项目主群", wantKind: "fork", wantSource: "项目主群", ok: true},
		{content: "  /cc-stand create  ", wantKind: "create", ok: true},
		{content: "/cc-stand fork"},
		{content: "/cc-stand 分身"},
		{content: "/cc-stand create extra"},
		{content: "/cc-stand create-now"},
		{content: "请 /cc-stand create"},
	}
	for _, tt := range tests {
		got, ok := parseGroupSubscriptionCommand(tt.content)
		if ok != tt.ok || got.kind != tt.wantKind || got.sourceRef != tt.wantSource {
			t.Errorf("parseGroupSubscriptionCommand(%q) = (%#v, %v), want (%q, %q, %v)", tt.content, got, ok, tt.wantKind, tt.wantSource, tt.ok)
		}
	}
}

func TestGroupSubscriptionCommandsRequireOwnerAndUnsubscribedGroup(t *testing.T) {
	dataDir := t.TempDir()
	source := dingconfig.SubscriptionConfig{
		ID: "sub_source", Name: "来源订阅", Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-source"},
	}
	cfg := &dingconfig.Config{Runtime: dingconfig.RuntimeConfig{DataDir: dataDir}, Subscriptions: []dingconfig.SubscriptionConfig{source}}
	cfg.ApplyDefaults()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(cfg, store)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "owner-user"})
	conversation := platformapi.ConversationMessages{
		ConversationID: "cid-target",
		Title:          "目标群",
		Messages: []platformapi.Message{{
			ID: "msg-command", SenderUserID: "other-user", Content: "/cc-stand create",
		}},
	}
	created, err := engine.processGroupSubscriptionCommands(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", []platformapi.ConversationMessages{conversation})
	if err != nil || len(created) != 0 || len(cfg.Subscriptions) != 1 {
		t.Fatalf("other sender result = (created=%d subscriptions=%d err=%v)", len(created), len(cfg.Subscriptions), err)
	}

	conversation.Messages[0].SenderUserID = ""
	created, err = engine.processGroupSubscriptionCommands(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", []platformapi.ConversationMessages{conversation})
	if err != nil || len(created) != 0 || len(cfg.Subscriptions) != 1 {
		t.Fatalf("unverifiable sender result = (created=%d subscriptions=%d err=%v)", len(created), len(cfg.Subscriptions), err)
	}

	conversation.Messages[0].SenderUserID = "owner-user"
	conversation.Messages[0].Content = "/cc-stand fork missing-source"
	created, err = engine.processGroupSubscriptionCommands(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", []platformapi.ConversationMessages{conversation})
	if err != nil || len(created) != 0 || len(cfg.Subscriptions) != 1 {
		t.Fatalf("invalid source result = (created=%d subscriptions=%d err=%v)", len(created), len(cfg.Subscriptions), err)
	}

	existing := dingconfig.SubscriptionConfig{
		ID:   deriveSubscriptionID(dingconfig.SourceConfig{Type: "group", Target: "cid-target", ConversationID: "cid-target"}),
		Name: "目标群", Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-target", ConversationID: "cid-target"},
	}
	cfg.Subscriptions = append(cfg.Subscriptions, existing)
	conversation.Messages[0].Content = "/cc-stand create"
	created, err = engine.processGroupSubscriptionCommands(context.Background(), engine.beginPollCycle(), "dingtalkdws", "other-profile", []platformapi.ConversationMessages{conversation})
	if err != nil || len(created) != 0 || len(cfg.Subscriptions) != 2 {
		t.Fatalf("existing group result = (created=%d subscriptions=%d err=%v)", len(created), len(cfg.Subscriptions), err)
	}
}

func TestResolveGroupForkSourceID(t *testing.T) {
	dataDir := t.TempDir()
	cfg := &dingconfig.Config{Runtime: dingconfig.RuntimeConfig{DataDir: dataDir}, Subscriptions: []dingconfig.SubscriptionConfig{
		{ID: "sub_exact", Name: "唯一来源"},
		{ID: "sub_duplicate_a", Name: "重名来源"},
		{ID: "sub_duplicate_b", Name: "重名来源"},
		{ID: "sub_global", Name: "全局助手", AgentRole: dingconfig.AgentRoleGlobal},
	}}
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(cfg, store)
	for _, tt := range []struct {
		ref    string
		wantID string
		want   string
	}{
		{ref: "sub_exact", wantID: "sub_exact"},
		{ref: "唯一来源", wantID: "sub_exact"},
		{ref: "不存在", want: "未找到订阅"},
		{ref: "重名来源", want: "匹配多个订阅"},
		{ref: "sub_global", want: "不能从全局订阅"},
	} {
		got, err := engine.resolveGroupForkSourceID(engine.beginPollCycle(), tt.ref)
		if tt.want != "" {
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("resolveGroupForkSourceID(%q) error = %v, want %q", tt.ref, err, tt.want)
			}
			continue
		}
		if err != nil || got != tt.wantID {
			t.Errorf("resolveGroupForkSourceID(%q) = (%q, %v), want %q", tt.ref, got, err, tt.wantID)
		}
	}
}

func TestDefaultGroupSubscriptionCommandRollsBackAndRecoversOrphan(t *testing.T) {
	dataDir := t.TempDir()
	cfg := &dingconfig.Config{Runtime: dingconfig.RuntimeConfig{DataDir: dataDir}}
	cfg.ApplyDefaults()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(cfg, store)
	targetSource := dingconfig.SourceConfig{Type: "group", Target: "cid-target", ConversationID: "cid-target"}
	targetID := deriveSubscriptionID(targetSource)
	engine.SetConfigSaver(func(*dingconfig.Config) error { return errors.New("disk full") })
	if _, err := engine.createDefaultGroupSubscriptionLocked(engine.beginPollCycle(), targetSource, "目标群"); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("create error = %v, want disk full", err)
	}
	if len(cfg.Subscriptions) != 0 {
		t.Fatalf("failed create left subscriptions: %#v", cfg.Subscriptions)
	}
	if _, err := os.Stat(ProxyWorkDir(dataDir, targetID)); !os.IsNotExist(err) {
		t.Fatalf("failed create left workspace, stat err=%v", err)
	}

	orphan := filepath.Join(ProxyWorkDir(dataDir, targetID), "orphan.txt")
	if err := os.MkdirAll(filepath.Dir(orphan), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orphan, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	engine.SetConfigSaver(func(saved *dingconfig.Config) error { return saved.Validate() })
	created, err := engine.createDefaultGroupSubscriptionLocked(engine.beginPollCycle(), targetSource, "目标群")
	if err != nil {
		t.Fatal(err)
	}
	if created.Name != "目标群" || created.CreatedBy != subscriptionCommandCreateCreatedBy {
		t.Fatalf("created = %#v", created)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphan survived recovery, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(ProxyWorkDir(dataDir, targetID), "AGENTS.md")); err != nil {
		t.Fatalf("default workspace not initialized: %v", err)
	}
}

func TestGroupSubscriptionCommandKeepsBootstrapWhenSeenPersistenceFails(t *testing.T) {
	dataDir := t.TempDir()
	cfg := &dingconfig.Config{Runtime: dingconfig.RuntimeConfig{DataDir: dataDir}}
	cfg.ApplyDefaults()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(cfg, store)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "owner-user"})
	engine.SetConfigSaver(func(saved *dingconfig.Config) error { return saved.Validate() })
	store.SetFaultPersist(func() error { return errors.New("injected persist failure") })

	created, err := engine.processGroupSubscriptionCommands(context.Background(), engine.beginPollCycle(), "dingtalkdws", "", []platformapi.ConversationMessages{{
		ConversationID: "cid-target",
		Title:          "目标群",
		Messages: []platformapi.Message{{
			ID: "msg-command", SenderUserID: "owner-user", Content: "/cc-stand create",
		}},
	}})
	if err == nil || !strings.Contains(err.Error(), "injected persist failure") {
		t.Fatalf("process error = %v, want injected persist failure", err)
	}
	if len(created) != 1 {
		t.Fatalf("bootstraps = %d, want receipt + hello to remain scheduled", len(created))
	}
	if len(cfg.Subscriptions) != 1 || cfg.Subscriptions[0].Name != "目标群" {
		t.Fatalf("created subscription lost after seen persistence failure: %#v", cfg.Subscriptions)
	}
}

func TestDefaultSubscriptionCreateReceiptSummarizesTemplate(t *testing.T) {
	receipt := defaultSubscriptionCreateReceipt(dingconfig.SubscriptionConfig{
		ID: "sub_internal", Name: "新项目群", SendPolicy: dingconfig.SendPolicyApproval,
		ExecutionPolicy: dingconfig.ExecutionPolicyAuto,
	})
	want := "[cc-stand] 已使用默认模板为「新项目群」创建订阅。\n" +
		"触发：其他成员消息｜项目：默认目录｜回复：审批后发送｜任务：自动执行\n" +
		"Proxy 记忆已初始化。"
	if receipt != want {
		t.Fatalf("receipt = %q, want %q", receipt, want)
	}
	if strings.Contains(receipt, "sub_internal") {
		t.Fatalf("receipt leaked subscription ID: %s", receipt)
	}
}

func TestPollOnceOwnerGroupSubscriptionCommands(t *testing.T) {
	tests := []struct {
		name      string
		command   string
		createdBy string
		wantRules string
	}{
		{name: "fork", command: "/cc-stand fork sub_source", createdBy: subscriptionForkCreatedBy, wantRules: "来源规则"},
		{name: "legacy fork alias", command: "/cc-stand 分身 sub_source", createdBy: subscriptionForkCreatedBy, wantRules: "来源规则"},
		{name: "create", command: "/cc-stand create", createdBy: subscriptionCommandCreateCreatedBy},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dataDir := t.TempDir()
			bin := filepath.Join(t.TempDir(), "dws")
			callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
			now := time.Date(2026, 8, 3, 12, 0, 0, 0, time.Local)
			script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-test","currentProfile":"corp-test","profiles":[{"corpId":"corp-test","status":"active"}]}'
    ;;
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
  *"chat message list-all"*)
    echo '{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-target","title":"新项目群","singleChat":false,"messages":[{"openMessageId":"msg-command","openConversationId":"cid-target","senderUserId":"owner-user","content":%q,"timestamp":%d}]}],"hasMore":false}}'
    ;;
  *"chat message send"*)
    echo '{"success":true,"result":{}}'
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`, callsPath, tt.command, now.UnixMilli())
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			source := dingconfig.SubscriptionConfig{
				ID:              "sub_source",
				Name:            "来源订阅",
				Platform:        "dingtalkdws",
				Source:          dingconfig.SourceConfig{Type: "group", Target: "cid-source"},
				SendPolicy:      dingconfig.SendPolicyAlways,
				ExecutionPolicy: dingconfig.ExecutionPolicyAuto,
				Rules:           "来源规则",
				TriggerKeywords: []string{"鱼鱼"},
			}
			cfg := dingconfig.DefaultConfig()
			cfg.Runtime.DataDir = dataDir
			cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
			cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
			cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: singleProfileTestOptions(bin)}
			if tt.createdBy == subscriptionCommandCreateCreatedBy {
				cfg.Subscriptions = nil
			} else {
				cfg.Subscriptions = []dingconfig.SubscriptionConfig{source}
			}
			cfg.ApplyDefaults()
			if tt.createdBy != subscriptionCommandCreateCreatedBy {
				cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
				cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
			}
			store, err := NewStore(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			engine := NewEngine(cfg, store)
			engine.pollNow = func() time.Time { return now }
			engine.skipProactiveProcessingForTest = true
			engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "owner-user"})
			engine.SetConfigSaver(func(saved *dingconfig.Config) error { return saved.Validate() })

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if _, err := engine.PollOnce(ctx); err != nil {
				t.Fatal(err)
			}
			targetID := deriveSubscriptionID(dingconfig.SourceConfig{
				Type: "group", Target: "cid-target", ConversationID: "cid-target",
			})
			created, ok := engine.subscription(targetID)
			if !ok {
				t.Fatalf("subscription %q was not created", targetID)
			}
			if created.Name != "新项目群" || created.CreatedBy != tt.createdBy {
				t.Fatalf("created subscription = %#v", created)
			}
			if created.Rules != tt.wantRules {
				t.Fatalf("created rules = %q, want %q", created.Rules, tt.wantRules)
			}
			if tt.createdBy == subscriptionCommandCreateCreatedBy {
				if created.SendPolicy != dingconfig.SendPolicyApproval || created.ExecutionPolicy != dingconfig.ExecutionPolicyAuto || created.EffectiveTriggerScope() != "others" {
					t.Fatalf("default template = %#v", created)
				}
			}
			if !store.Seen(targetID, "msg-command") {
				t.Fatal("creation command was not marked seen")
			}
			data, err := os.ReadFile(callsPath)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(string(data), "chat message send"); got != 1 {
				t.Fatalf("receipt sends = %d, want 1; calls=%s", got, data)
			}
			if items := store.ListInboxForSubscription(targetID); len(items) != 2 {
				t.Fatalf("created subscription inbox items = %d, want receipt + hello", len(items))
			}
		})
	}
}
