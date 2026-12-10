package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func enableDefaultsWithReplyRules(t *testing.T, engine *Engine, direct, group string) {
	t.Helper()
	if err := engine.withConfigMutation(func() error {
		engine.cfg.Runtime.DefaultSubscriptions.Direct.ReplyRules = direct
		engine.cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = true
		engine.cfg.Runtime.DefaultSubscriptions.GroupMentions.ReplyRules = group
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func defaultDiscoveryGroupConversation() platformapi.ActiveConversation {
	return platformapi.ActiveConversation{
		ID:    "cid-group-auto",
		Title: "自动订阅群",
		Source: dingconfig.SourceConfig{
			Type:           "group",
			Target:         "cid-group-auto",
			ConversationID: "cid-group-auto",
		},
	}
}

func mustSubscriptionByID(t *testing.T, cfg *dingconfig.Config, id string) dingconfig.SubscriptionConfig {
	t.Helper()
	sub, ok := subscriptionByID(cfg.Subscriptions, id)
	if !ok {
		t.Fatalf("subscription %q not found in %#v", id, cfg.Subscriptions)
	}
	return sub
}

func TestDefaultDiscoverySnapshotsReplyRulesPerKind(t *testing.T) {
	engine := defaultDiscoveryFixture(t)
	engine.SetConfigSaver(func(*dingconfig.Config) error { return nil })
	enableDefaultsWithReplyRules(t, engine, "私聊先给结论", "群里不超过三句")

	direct := defaultDiscoveryConversation()
	if n, err := engine.applyDefaultSubscriptionConversationsWithIngest(context.Background(), engine.beginPollCycle(), []platformapi.ActiveConversation{direct}, false, false); err != nil || n != 1 {
		t.Fatalf("direct apply = %d, %v; want 1, nil", n, err)
	}
	group := defaultDiscoveryGroupConversation()
	if n, err := engine.applyDefaultSubscriptionConversationsWithIngest(context.Background(), engine.beginPollCycle(), []platformapi.ActiveConversation{group}, false, true); err != nil || n != 1 {
		t.Fatalf("group apply = %d, %v; want 1, nil", n, err)
	}

	cfg := engine.Config()
	if got := mustSubscriptionByID(t, cfg, deriveSubscriptionID(direct.Source)).ReplyRules; got != "私聊先给结论" {
		t.Fatalf("direct sub reply_rules = %q, want direct default", got)
	}
	if got := mustSubscriptionByID(t, cfg, deriveSubscriptionID(group.Source)).ReplyRules; got != "群里不超过三句" {
		t.Fatalf("group sub reply_rules = %q, want group_mentions default", got)
	}
}

// 发现周期快照之后的并发保存，以提交时的 live 配置为准。
func TestDefaultDiscoveryReplyRulesUseLiveConfigAtCommit(t *testing.T) {
	engine := defaultDiscoveryFixture(t)
	engine.SetConfigSaver(func(*dingconfig.Config) error { return nil })
	enableDefaultsWithReplyRules(t, engine, "旧规则", "")

	cycle := engine.beginPollCycle()
	enableDefaultsWithReplyRules(t, engine, "新规则", "")

	conv := defaultDiscoveryConversation()
	if n, err := engine.applyDefaultSubscriptionConversationsWithIngest(context.Background(), cycle, []platformapi.ActiveConversation{conv}, false, false); err != nil || n != 1 {
		t.Fatalf("apply = %d, %v; want 1, nil", n, err)
	}
	if got := mustSubscriptionByID(t, engine.Config(), deriveSubscriptionID(conv.Source)).ReplyRules; got != "新规则" {
		t.Fatalf("reply_rules = %q, want live value 新规则", got)
	}
}

// 已存在订阅再次命中不回写：默认值变化和用户在 inspector 的修改都保持原样。
// 第二次以 ingestCandidates=true 带新消息命中，走已存在默认订阅的重试摄取分支
// （isRetryableDefaultSubscription），而不是只经过“已存在即跳过”。
func TestDefaultDiscoveryDoesNotRewriteExistingReplyRules(t *testing.T) {
	engine := defaultDiscoveryFixture(t)
	engine.SetConfigSaver(func(*dingconfig.Config) error { return nil })
	enableDefaultsWithReplyRules(t, engine, "初始默认", "")

	conv := defaultDiscoveryConversation()
	id := deriveSubscriptionID(conv.Source)
	if n, err := engine.applyDefaultSubscriptionConversationsWithIngest(context.Background(), engine.beginPollCycle(), []platformapi.ActiveConversation{conv}, false, false); err != nil || n != 1 {
		t.Fatalf("first apply = %d, %v; want 1, nil", n, err)
	}
	if err := engine.withConfigMutation(func() error {
		for i := range engine.cfg.Subscriptions {
			if engine.cfg.Subscriptions[i].ID == id {
				engine.cfg.Subscriptions[i].ReplyRules = "用户改过"
			}
		}
		engine.cfg.Runtime.DefaultSubscriptions.Direct.ReplyRules = "默认已更新"
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	rehit := conv
	rehit.LastMessage.ID = "m-auto-2"
	rehit.LastMessage.CreateTimeUnixMilli = time.Now().UnixMilli()
	if n, err := engine.applyDefaultSubscriptionConversationsWithIngest(context.Background(), engine.beginPollCycle(), []platformapi.ActiveConversation{rehit}, true, false); err != nil || n != 0 {
		t.Fatalf("rehit apply = %d, %v; want 0, nil", n, err)
	}
	// 证明再次命中确实进入了重试摄取分支：新消息被摄取并标记已见。
	if !engine.store.Seen(id, rehit.LastMessage.ID) {
		t.Fatalf("rehit message %q not ingested; retry branch for existing default subscription was not reached", rehit.LastMessage.ID)
	}
	if got := mustSubscriptionByID(t, engine.Config(), id).ReplyRules; got != "用户改过" {
		t.Fatalf("existing sub reply_rules = %q, want untouched 用户改过", got)
	}
}

// 群快捷命令 create 使用硬编码设置，不读默认订阅回复规则。
func TestGroupCommandCreateIgnoresDefaultReplyRules(t *testing.T) {
	engine := defaultDiscoveryFixture(t)
	engine.SetConfigSaver(func(saved *dingconfig.Config) error { return saved.Validate() })
	enableDefaultsWithReplyRules(t, engine, "私聊默认", "群默认")

	targetSource := dingconfig.SourceConfig{Type: "group", Target: "cid-cmd", ConversationID: "cid-cmd"}
	created, err := engine.createDefaultGroupSubscriptionLocked(engine.beginPollCycle(), targetSource, "目标群")
	if err != nil {
		t.Fatal(err)
	}
	if created.ReplyRules != "" {
		t.Fatalf("quick command create reply_rules = %q, want empty", created.ReplyRules)
	}
}

// 手动创建（POST /api/subscriptions）不套用默认订阅回复规则。
func TestManualCreateSubscriptionIgnoresDefaultReplyRules(t *testing.T) {
	dir := t.TempDir()
	bin := writeTwoOrgFakeDWS(t, dir)
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.ReplyRules = "私聊默认"
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": bin}}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))

	body := []byte(`{
		"name": "手动订阅",
		"platform": "dingtalkdws",
		"source": {"type": "user", "target": "user-1", "target_open_id": "open-1"},
		"mode": "translate_with_source",
		"send_policy": "approval"
	}`)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/subscriptions", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got dingconfig.SubscriptionConfig
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.ReplyRules != "" {
		t.Fatalf("manual create reply_rules = %q, want empty", got.ReplyRules)
	}
}
