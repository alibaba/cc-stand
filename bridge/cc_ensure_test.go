package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// newCCEnsureServer 起一个接着真实 workspace 的 server。configPath 为空时配置不落盘、订阅 id 不迁移。
// prepare 在 server 启动之前改配置、往 workspace 和库里放东西。
func newCCEnsureServer(t *testing.T, configPath string, prepare func(cfg *dingconfig.Config, ws tree.Workspace, store *Store)) (*Server, *Store, tree.Workspace) {
	t.Helper()
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	stubDWSConfig(t, cfg)
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ws, err := tree.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if prepare != nil {
		prepare(cfg, ws, store)
	}
	cfg.ApplyDefaults()
	server := mustNewServer(t, configPath, cfg, NewEngine(cfg, store))
	t.Cleanup(server.Close)
	return server, store, ws
}

func ccTestSubscription(id, name, sourceType string) dingconfig.SubscriptionConfig {
	return dingconfig.SubscriptionConfig{
		ID: id, Name: name, Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: sourceType, Target: "target-" + id},
	}
}

func mustTakeoverCC(t *testing.T, store *Store, subID string) CCRule {
	t.Helper()
	rule, ok, err := store.TakeoverCC(subID)
	if err != nil || !ok {
		t.Fatalf("takeover cc of %s: found=%v err=%v", subID, ok, err)
	}
	return rule
}

func mustOwnStand(t *testing.T, ws tree.Workspace, subID string) tree.Stand {
	t.Helper()
	stands, err := ws.Stands()
	if err != nil {
		t.Fatal(err)
	}
	var own []tree.Stand
	for _, stand := range stands {
		if stand.ConversationID == subID {
			own = append(own, stand)
		}
	}
	if len(own) != 1 {
		t.Fatalf("conversation %s has %d own stands: %#v", subID, len(own), stands)
	}
	return own[0]
}

func mustPutCCRule(t *testing.T, store *Store, rule CCRule) CCRule {
	t.Helper()
	if err := normalizeCC(&rule); err != nil {
		t.Fatal(err)
	}
	stored, err := store.PutCC(rule, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

// 启动时接手已有的对话：每个对话得到自己的 Stand 和一条接管 CC，触发条件和发送策略照它原来的，
// 不看默认规则；已经交给别的 Stand 的不动；再启动一次什么都不变。
func TestEnsureAtStartupAdoptsExistingSubscriptions(t *testing.T) {
	var reviewID string
	match := &dingconfig.TriggerMatch{Contains: "发布"}
	server, store, ws := newCCEnsureServer(t, "", func(cfg *dingconfig.Config, ws tree.Workspace, store *Store) {
		group := ccTestSubscription("sub-group", "项目/群", "group")
		group.TriggerScope, group.TriggerKeywords, group.TriggerMatch = dingconfig.TriggerScopeAll, []string{"紧急"}, match
		group.ReactionEmoji, group.SendPolicy = "收到", dingconfig.SendPolicyAuto
		handed := ccTestSubscription("sub-handed", "已经交出去的", "group")
		cfg.Subscriptions = []dingconfig.SubscriptionConfig{group, ccTestSubscription("sub-user", "张三", "user"), handed}
		// 默认规则故意写得不一样：接手已有的对话不能照它来
		cfg.Runtime.SetDefaultSubscriptionRule(dingconfig.DefaultSubscriptionKindGroupMentions, dingconfig.DefaultSubscriptionRule{
			Enabled: true, Prompt: "默认说明", When: CCWhen{TriggerScope: dingconfig.TriggerScopeNone},
			Boundary: dingconfig.DefaultSubscriptionBoundary{SendPolicy: dingconfig.SendPolicyAlways},
		})
		review, err := ws.CreateStand("", "评审", "")
		if err != nil {
			t.Fatal(err)
		}
		reviewID = review.ID
		mustPutCCRule(t, store, CCRule{ID: "cc_handed", StandID: review.ID, Folder: "默认处理", Takeover: true,
			Source: CCSource{Kind: CCSourceConversation, Ref: "sub-handed"}})
	})

	group := mustTakeoverCC(t, store, "sub-group")
	groupStand := mustOwnStand(t, ws, "sub-group")
	if !groupStand.Placeholder || groupStand.Path != filepath.Join(tree.ConversationsDir, "项目 群") {
		t.Fatalf("own stand = %#v", groupStand)
	}
	wantWhen := CCWhen{TriggerScope: dingconfig.TriggerScopeAll, TriggerKeywords: []string{"紧急"}, TriggerMatch: match, ReactionEmoji: "收到"}
	if group.StandID != groupStand.ID || group.Folder != "项目 群" || !group.Takeover || group.State != CCStateActive ||
		group.CreatedBy != CCCreatedBySystem || !strings.HasPrefix(group.ID, "cc_") || group.Prompt != "" ||
		!reflect.DeepEqual(group.When, wantWhen) || group.Boundary == nil || group.Boundary.SendPolicy != dingconfig.SendPolicyAuto || group.Boundary.AllowedActions != nil {
		t.Fatalf("adopted group cc = %+v (boundary %+v)", group, group.Boundary)
	}
	user := mustTakeoverCC(t, store, "sub-user")
	if user.StandID != mustOwnStand(t, ws, "sub-user").ID || !reflect.DeepEqual(user.When, CCWhen{TriggerScope: dingconfig.TriggerScopeOthers}) || user.Boundary != nil {
		t.Fatalf("adopted user cc = %+v", user)
	}
	// 已经交给别的 Stand 的：接管 CC 原样，仍然给它建好自己的 Stand
	if handed := mustTakeoverCC(t, store, "sub-handed"); handed.ID != "cc_handed" || handed.StandID != reviewID {
		t.Fatalf("pre-existing takeover was rewritten: %+v", handed)
	}
	mustOwnStand(t, ws, "sub-handed")

	// 引擎读到的对话配置已经叠上接管 CC：工作目录在它自己的 Stand 底下
	live, _ := server.engine.subscription("sub-group")
	if live.CCID != group.ID || !strings.HasSuffix(live.Proxy.WorkDir, filepath.Join(tree.ConversationsDir, "项目 群", "项目 群")) || live.SendPolicy != dingconfig.SendPolicyAuto {
		t.Fatalf("live subscription = cc %q workdir %q policy %q", live.CCID, live.Proxy.WorkDir, live.SendPolicy)
	}

	// 再启动一次：不多建 CC，不多建 Stand
	rulesBefore, _ := store.ListCC(CCFilter{})
	standsBefore, _ := ws.Stands()
	server.Close()
	cfg := server.configSnapshot()
	second := mustNewServer(t, "", cfg, NewEngine(cfg, store))
	t.Cleanup(second.Close)
	rulesAfter, _ := store.ListCC(CCFilter{})
	standsAfter, _ := ws.Stands()
	if !reflect.DeepEqual(rulesBefore, rulesAfter) || !reflect.DeepEqual(standsBefore, standsAfter) || len(rulesAfter) != 3 || len(standsAfter) != 5 {
		t.Fatalf("second start changed state:\ncc %+v\n→ %+v\nstands %+v\n→ %+v", rulesBefore, rulesAfter, standsBefore, standsAfter)
	}
}

// 手动添加对话：照这类对话的默认规则建接管 CC（不看 enabled）；默认规则指定的 Stand 在就交给它，
// 不在了交给对话自己的 Stand。
func TestEnsureOnManualCreateAppliesDefaultRule(t *testing.T) {
	var reviewID string
	groupRule := dingconfig.DefaultSubscriptionRule{
		Enabled: false, Prompt: "群里不超过三句",
		When:     CCWhen{TriggerScope: dingconfig.TriggerScopeAll, TriggerKeywords: []string{"{me}", "急"}},
		Boundary: dingconfig.DefaultSubscriptionBoundary{AllowedActions: []string{"reply"}, SendPolicy: dingconfig.SendPolicyAuto},
	}
	server, store, ws := newCCEnsureServer(t, "", func(cfg *dingconfig.Config, ws tree.Workspace, store *Store) {
		review, err := ws.CreateStand("", "评审", "")
		if err != nil {
			t.Fatal(err)
		}
		reviewID = review.ID
		groupRule.StandID = review.ID
		cfg.Runtime.SetDefaultSubscriptionRule(dingconfig.DefaultSubscriptionKindGroupMentions, groupRule)
	})
	handler := server.Handler()
	create := func(name, target string) dingconfig.SubscriptionConfig {
		t.Helper()
		body := fmt.Sprintf(`{"name":%q,"platform":"dingtalkdws","source":{"type":"group","target":%q},"mode":"translate_private","send_policy":"always","trigger_scope":"none"}`, name, target)
		rec := standAPIRequest(handler, http.MethodPost, "/api/subscriptions", body, nil)
		requireStandAPIStatus(t, rec, http.StatusOK)
		return decodeStandAPIResponse[dingconfig.SubscriptionConfig](t, rec)
	}

	first := create("项目群", "cid-new-1")
	cc := mustTakeoverCC(t, store, first.ID)
	own := mustOwnStand(t, ws, first.ID)
	if cc.StandID != reviewID || cc.Folder != "项目群" || cc.CreatedBy != CCCreatedBySystem || cc.Prompt != "群里不超过三句" ||
		!reflect.DeepEqual(cc.When, groupRule.When) || cc.Boundary == nil ||
		!reflect.DeepEqual(*cc.Boundary, CCBoundary{AllowedActions: []string{"reply"}, SendPolicy: dingconfig.SendPolicyAuto}) {
		t.Fatalf("manual create cc = %+v (boundary %+v)", cc, cc.Boundary)
	}
	if !own.Placeholder || own.ID == reviewID {
		t.Fatalf("own stand = %#v", own)
	}
	// 请求体里的触发条件和发送策略不决定接管 CC：对话配置上是 none/always，CC 上是默认规则的
	if live, _ := server.engine.subscription(first.ID); live.CCID != cc.ID || live.TriggerScope != dingconfig.TriggerScopeAll || live.SendPolicy != dingconfig.SendPolicyAuto {
		t.Fatalf("live subscription = cc %q scope %q policy %q", live.CCID, live.TriggerScope, live.SendPolicy)
	}

	// 默认规则指定的 Stand 被删了：新对话交给它自己的 Stand；
	// 之前交给那个 Stand 的对话也回到自己的 Stand。
	if err := os.RemoveAll(filepath.Join(server.configSnapshot().Runtime.DataDir, "workspace", "评审")); err != nil {
		t.Fatal(err)
	}
	second := create("另一个群", "cid-new-2")
	secondCC := mustTakeoverCC(t, store, second.ID)
	if secondCC.StandID != mustOwnStand(t, ws, second.ID).ID || secondCC.Prompt != "群里不超过三句" || !reflect.DeepEqual(secondCC.When, groupRule.When) {
		t.Fatalf("cc when the default stand is missing = %+v", secondCC)
	}
	fallen := mustTakeoverCC(t, store, first.ID)
	if fallen.ID == cc.ID || fallen.StandID != own.ID || fallen.CreatedBy != CCCreatedBySystem || !reflect.DeepEqual(fallen.When, groupRule.When) {
		t.Fatalf("cc after its stand vanished = %+v, want a fresh one on the own stand %s", fallen, own.ID)
	}
	if _, found, _ := store.GetCC(cc.ID); found {
		t.Fatalf("takeover cc of a vanished stand was kept: %s", cc.ID)
	}
}

// 新私聊走 direct 这一份默认规则；没配过时是出厂值，交给对话自己的 Stand。
func TestEnsureOnManualCreateDirectUsesDirectRule(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": writeTwoOrgFakeDWS(t, dir)}}
	direct := cfg.Runtime.DefaultSubscriptions.Direct
	direct.Prompt = "私聊先给结论"
	cfg.Runtime.SetDefaultSubscriptionRule(dingconfig.DefaultSubscriptionKindDirect, direct)
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))
	t.Cleanup(server.Close)

	body := `{"name":"手动订阅","platform":"dingtalkdws","source":{"type":"user","target":"user-1","target_open_id":"open-1"},"mode":"translate_with_source","send_policy":"auto"}`
	rec := standAPIRequest(server.Handler(), http.MethodPost, "/api/subscriptions", body, nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	created := decodeStandAPIResponse[dingconfig.SubscriptionConfig](t, rec)
	cc := mustTakeoverCC(t, store, created.ID)
	own := mustOwnStand(t, server.workspace, created.ID)
	if cc.StandID != own.ID || cc.Prompt != "私聊先给结论" || cc.Boundary != nil ||
		!reflect.DeepEqual(cc.When, CCWhen{TriggerScope: dingconfig.TriggerScopeOthers}) {
		t.Fatalf("direct cc = %+v (boundary %+v)", cc, cc.Boundary)
	}
	agents, _, err := server.workspace.ReadFile(filepath.Join(own.Path, "AGENTS.md"))
	if err != nil || !strings.Contains(string(agents), "# 手动订阅") {
		t.Fatalf("own stand AGENTS.md = %q, %v", agents, err)
	}
}

// 「我自己」：接管 CC 交给根 Stand，什么消息都处理、回复不等批准；仍然有自己的 Stand，
// 删掉接管 CC 就回到那里。
func TestEnsureSelfConversationGoesToRootStand(t *testing.T) {
	server, store, ws := newCCEnsureServer(t, "", nil)
	self := ccTestSubscription("sub-self", "我自己", "user")
	self.OwnerName = "我"
	if _, err := server.withNarrowConfigCommit(func(cfg *dingconfig.Config) error {
		cfg.Subscriptions = append(cfg.Subscriptions, self)
		cfg.ApplyDefaults()
		return cfg.Validate()
	}); err != nil {
		t.Fatal(err)
	}
	self, _ = server.engine.rawSubscription("sub-self")
	if changed, err := server.engine.ensureConversationCC(self, ccSeedDefaultRule); err != nil || !changed {
		t.Fatalf("ensure = %v, %v", changed, err)
	}
	cc := mustTakeoverCC(t, store, "sub-self")
	own := mustOwnStand(t, ws, "sub-self")
	if cc.StandID != tree.RootID || cc.When.TriggerScope != dingconfig.TriggerScopeAll || cc.EffectiveSendPolicy() != dingconfig.SendPolicyAuto || !own.Placeholder {
		t.Fatalf("self cc = %+v (boundary %+v), own stand %#v", cc, cc.Boundary, own)
	}
	if changed, err := server.engine.ensureConversationCC(self, ccSeedDefaultRule); err != nil || changed {
		t.Fatalf("second ensure = %v, %v; want no change", changed, err)
	}
	live, _ := server.engine.subscription("sub-self")
	if live.CCID != cc.ID || live.SendPolicy != dingconfig.SendPolicyAuto || filepath.Base(filepath.Dir(live.Proxy.WorkDir)) != "workspace" {
		t.Fatalf("live self subscription = cc %q policy %q workdir %q", live.CCID, live.SendPolicy, live.Proxy.WorkDir)
	}

	// 删掉接管 CC：回到自己的 Stand，仍然不等批准
	requireStandAPIStatus(t, standAPIRequest(server.Handler(), http.MethodDelete, "/api/cc/"+cc.ID, "", nil), http.StatusOK)
	back := mustTakeoverCC(t, store, "sub-self")
	if back.ID == cc.ID || back.StandID != own.ID || back.When.TriggerScope != dingconfig.TriggerScopeAll || back.EffectiveSendPolicy() != dingconfig.SendPolicyAuto {
		t.Fatalf("self cc after delete = %+v", back)
	}
}

// 启动时接手已有的「我自己」：交给根 Stand，触发条件和发送策略照它原来的。
func TestEnsureAtStartupAdoptsSelfConversationToRoot(t *testing.T) {
	_, store, ws := newCCEnsureServer(t, "", func(cfg *dingconfig.Config, _ tree.Workspace, _ *Store) {
		self := ccTestSubscription("sub-self", "我自己", "user")
		self.OwnerName, self.TriggerScope, self.SendPolicy = "我", dingconfig.TriggerScopeMe, dingconfig.SendPolicyAlways
		cfg.Subscriptions = []dingconfig.SubscriptionConfig{self}
	})
	cc := mustTakeoverCC(t, store, "sub-self")
	if cc.StandID != tree.RootID || cc.When.TriggerScope != dingconfig.TriggerScopeMe || cc.EffectiveSendPolicy() != dingconfig.SendPolicyAlways {
		t.Fatalf("adopted self cc = %+v (boundary %+v)", cc, cc.Boundary)
	}
	mustOwnStand(t, ws, "sub-self")
}

// 删掉接管 CC（或让它不再接管）：对话立刻得到一条新的，回到自己的 Stand，触发条件和边界照默认规则。
func TestDeleteTakeoverFallsBackToOwnStand(t *testing.T) {
	var reviewID string
	server, store, ws := newCCEnsureServer(t, "", func(cfg *dingconfig.Config, ws tree.Workspace, _ *Store) {
		sub := ccTestSubscription("sub-1", "项目群", "group")
		sub.TriggerScope, sub.SendPolicy = dingconfig.TriggerScopeAll, dingconfig.SendPolicyAlways
		cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
		review, err := ws.CreateStand("", "评审", "")
		if err != nil {
			t.Fatal(err)
		}
		reviewID = review.ID
		// 默认规则指定了 Stand：回落时不看它，只回对话自己的 Stand
		cfg.Runtime.SetDefaultSubscriptionRule(dingconfig.DefaultSubscriptionKindGroupMentions, dingconfig.DefaultSubscriptionRule{
			Enabled: true, StandID: review.ID, Prompt: "默认说明",
			When:     CCWhen{TriggerScope: dingconfig.TriggerScopeOthers, TriggerKeywords: []string{"{me}"}},
			Boundary: dingconfig.DefaultSubscriptionBoundary{AllowedActions: []string{}},
		})
	})
	handler := server.Handler()
	own := mustOwnStand(t, ws, "sub-1")
	adopted := mustTakeoverCC(t, store, "sub-1")

	// 交给别的 Stand：改接管 CC 的 stand_id
	handed := fmt.Sprintf(`{"stand_id":%q,"folder":"项目群","takeover":true,"source":{"kind":"conversation","ref":"sub-1"},"when":{"trigger_scope":"all"}}`, reviewID)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, "/api/cc/"+adopted.ID, handed, nil), http.StatusOK)
	if got := mustTakeoverCC(t, store, "sub-1"); got.ID != adopted.ID || got.StandID != reviewID {
		t.Fatalf("handed over cc = %+v", got)
	}
	if err := store.SetSession(ccSessionKey(adopted.ID), "sess-old"); err != nil {
		t.Fatal(err)
	}

	rec := standAPIRequest(handler, http.MethodDelete, "/api/cc/"+adopted.ID, "", nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	if got := decodeStandAPIResponse[map[string]string](t, rec); !reflect.DeepEqual(got, map[string]string{"status": "ok"}) {
		t.Fatalf("delete response = %v", got)
	}
	fresh := mustTakeoverCC(t, store, "sub-1")
	if fresh.ID == adopted.ID || fresh.StandID != own.ID || fresh.CreatedBy != CCCreatedBySystem || fresh.Prompt != "默认说明" ||
		!reflect.DeepEqual(fresh.When, CCWhen{TriggerScope: dingconfig.TriggerScopeOthers, TriggerKeywords: []string{"{me}"}}) ||
		fresh.Boundary == nil || fresh.Boundary.AllowedActions == nil || len(fresh.Boundary.AllowedActions) != 0 || fresh.Boundary.SendPolicy != "" {
		t.Fatalf("cc after delete = %+v (boundary %+v), want a fresh one on the own stand %s", fresh, fresh.Boundary, own.ID)
	}
	if got := store.Session(ccSessionKey(adopted.ID)); got != "" {
		t.Fatalf("deleted takeover kept its session %q", got)
	}
	if live, _ := server.engine.subscription("sub-1"); live.CCID != fresh.ID {
		t.Fatalf("engine still on cc %q, want %q", live.CCID, fresh.ID)
	}
	rules, _ := store.ListCC(CCFilter{SourceRef: "sub-1"})
	if len(rules) != 1 {
		t.Fatalf("conversation has %d cc after delete, want exactly the fresh takeover: %+v", len(rules), rules)
	}

	// 把接管 CC 改成不接管：它留下当叠加 CC，对话另得一条新的接管 CC
	demoted := fmt.Sprintf(`{"stand_id":%q,"folder":"项目群","source":{"kind":"conversation","ref":"sub-1"}}`, own.ID)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, "/api/cc/"+fresh.ID, demoted, nil), http.StatusOK)
	if again := mustTakeoverCC(t, store, "sub-1"); again.ID == fresh.ID || again.StandID != own.ID {
		t.Fatalf("takeover after demoting = %+v", again)
	}
	if rules, _ := store.ListCC(CCFilter{SourceRef: "sub-1"}); len(rules) != 2 {
		t.Fatalf("cc after demoting = %+v", rules)
	}
}

// 删对话：它的 CC 一起删；自己的 Stand 还没起名就连目录删掉，起过名的留着；
// 还被别的对话的 CC 指着的也留着。
func TestDeleteSubscriptionRemovesPlaceholderStandOnly(t *testing.T) {
	server, store, ws := newCCEnsureServer(t, "", func(cfg *dingconfig.Config, _ tree.Workspace, _ *Store) {
		cfg.Subscriptions = []dingconfig.SubscriptionConfig{
			ccTestSubscription("sub-plain", "没起名的", "group"), ccTestSubscription("sub-named", "起过名的", "group"),
			ccTestSubscription("sub-shared", "被别人用着的", "group"), ccTestSubscription("sub-other", "别的对话", "group"),
		}
	})
	handler := server.Handler()
	root := filepath.Join(server.configSnapshot().Runtime.DataDir, "workspace")
	plain, named, shared := mustOwnStand(t, ws, "sub-plain"), mustOwnStand(t, ws, "sub-named"), mustOwnStand(t, ws, "sub-shared")
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPatch, "/api/stands/"+named.ID, `{"name":"小张助手"}`, nil), http.StatusOK)
	// 别的对话交给了 sub-shared 自己的 Stand
	other := mustTakeoverCC(t, store, "sub-other")
	body := fmt.Sprintf(`{"stand_id":%q,"folder":"别的对话","takeover":true,"source":{"kind":"conversation","ref":"sub-other"}}`, shared.ID)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, "/api/cc/"+other.ID, body, nil), http.StatusOK)
	for _, stand := range []tree.Stand{plain, shared} {
		if _, err := os.Stat(filepath.Join(root, stand.Path, "AGENTS.md")); err != nil {
			t.Fatalf("%s before delete: %v", stand.Path, err)
		}
	}

	for _, id := range []string{"sub-plain", "sub-named", "sub-shared"} {
		requireStandAPIStatus(t, standAPIRequest(handler, http.MethodDelete, "/api/subscriptions/"+id, "", nil), http.StatusOK)
		if left, _ := store.ListCC(CCFilter{SourceRef: id}); len(left) != 0 {
			t.Fatalf("cc of deleted %s = %+v", id, left)
		}
	}
	if _, err := os.Stat(filepath.Join(root, plain.Path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("placeholder stand directory was not removed: %v", err)
	}
	if _, err := ws.Stand(plain.ID); !errors.Is(err, tree.ErrNotFound) {
		t.Fatalf("placeholder stand still listed: %v", err)
	}
	if got, err := ws.Stand(named.ID); err != nil || got.Path != "小张助手" || got.ConversationID != "sub-named" {
		t.Fatalf("named stand after delete = %#v, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(root, "小张助手", "AGENTS.md")); err != nil {
		t.Fatalf("named stand files: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, shared.Path, "AGENTS.md")); err != nil {
		t.Fatalf("placeholder stand still used by another conversation was removed: %v", err)
	}
	if got := mustTakeoverCC(t, store, "sub-other"); got.StandID != shared.ID {
		t.Fatalf("other conversation's cc = %+v", got)
	}
}

// 同一个对话、不同对话同时补：每个对话恰好一个自己的 Stand、一条接管 CC。
func TestEnsureConversationCCConcurrent(t *testing.T) {
	server, store, ws := newCCEnsureServer(t, "", nil)
	subs := make([]dingconfig.SubscriptionConfig, 4)
	for i := range subs {
		subs[i] = ccTestSubscription(fmt.Sprintf("sub-%d", i), "同名的对话", "group")
	}
	if _, err := server.withNarrowConfigCommit(func(cfg *dingconfig.Config) error {
		cfg.Subscriptions = append(cfg.Subscriptions, subs...)
		cfg.ApplyDefaults()
		return cfg.Validate()
	}); err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, len(subs)*6)
	for round := 0; round < 6; round++ {
		for _, sub := range subs {
			go func() {
				seed := ccSeedDefaultRule
				if round%2 == 1 {
					seed = ccSeedSubscription
				}
				_, err := server.engine.ensureConversationCC(sub, seed)
				errs <- err
			}()
		}
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	names := map[string]bool{}
	for _, sub := range subs {
		own := mustOwnStand(t, ws, sub.ID)
		names[own.Name] = true
		rules, err := store.ListCC(CCFilter{SourceRef: sub.ID})
		if err != nil || len(rules) != 1 || !rules[0].Takeover || rules[0].StandID != own.ID {
			t.Fatalf("cc of %s = %+v, %v; own stand %#v", sub.ID, rules, err, own)
		}
	}
	// 同名的对话各有各的目录
	if len(names) != len(subs) {
		t.Fatalf("own stand directories = %v, want %d distinct", names, len(subs))
	}
}

// 新对话的默认规则接口：读、写、校验；写进 config.yaml，重新加载还在。
func TestCCDefaultsAPI(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	var reviewID string
	server, _, _ := newCCEnsureServer(t, configPath, func(cfg *dingconfig.Config, ws tree.Workspace, _ *Store) {
		review, err := ws.CreateStand("", "评审", "")
		if err != nil {
			t.Fatal(err)
		}
		reviewID = review.ID
	})
	handler := server.Handler()
	type ccDefault = map[string]any
	get := func() map[string]ccDefault {
		t.Helper()
		rec := standAPIRequest(handler, http.MethodGet, "/api/cc-defaults", "", nil)
		requireStandAPIStatus(t, rec, http.StatusOK)
		return decodeStandAPIResponse[map[string]ccDefault](t, rec)
	}

	// 没配过：出厂值，字段齐全
	wantFactory := map[string]ccDefault{
		"direct": {"enabled": true, "stand_id": "", "when": map[string]any{"trigger_scope": "others"}, "prompt": "",
			"boundary": map[string]any{"allowed_actions": nil, "send_policy": ""}},
		"group_mentions": {"enabled": true, "stand_id": "", "when": map[string]any{"trigger_scope": "others", "trigger_keywords": []any{"{me}"}}, "prompt": "",
			"boundary": map[string]any{"allowed_actions": nil, "send_policy": ""}},
	}
	if got := get(); !reflect.DeepEqual(got, wantFactory) {
		t.Fatalf("factory defaults = %v\nwant %v", got, wantFactory)
	}

	// 校验：和 CC 一样
	valid := fmt.Sprintf(`{"enabled":false,"stand_id":%q,"when":{"trigger_scope":"all","trigger_keywords":["急"]},"prompt":"  先给结论  ","boundary":{"allowed_actions":[],"send_policy":"auto"}}`, reviewID)
	for name, tc := range map[string]struct {
		path, body string
		status     int
	}{
		"unknown kind":     {"/api/cc-defaults/channel", valid, http.StatusNotFound},
		"bad json":         {"/api/cc-defaults/direct", `{`, http.StatusBadRequest},
		"bad scope":        {"/api/cc-defaults/direct", `{"when":{"trigger_scope":"keywords"}}`, http.StatusBadRequest},
		"bad match":        {"/api/cc-defaults/direct", `{"when":{"trigger_match":{"matches":"("}}}`, http.StatusBadRequest},
		"bad send policy":  {"/api/cc-defaults/direct", `{"boundary":{"send_policy":"draft_only"}}`, http.StatusBadRequest},
		"unknown action":   {"/api/cc-defaults/direct", `{"boundary":{"allowed_actions":["fly"]}}`, http.StatusBadRequest},
		"unknown stand":    {"/api/cc-defaults/direct", `{"stand_id":"stand_nope"}`, http.StatusBadRequest},
		"extra path":       {"/api/cc-defaults/direct/x", valid, http.StatusNotFound},
		"ordinary agent":   {"/api/cc-defaults/direct", valid, http.StatusForbidden},
		"valid for direct": {"/api/cc-defaults/direct", valid, http.StatusOK},
	} {
		headers := map[string]string(nil)
		if name == "ordinary agent" {
			headers = map[string]string{ProxySubscriptionHeader: "sub-1"}
		}
		if rec := standAPIRequest(handler, http.MethodPut, tc.path, tc.body, headers); rec.Code != tc.status {
			t.Fatalf("%s: status = %d, want %d; body = %s", name, rec.Code, tc.status, rec.Body.String())
		}
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, "/api/cc-defaults/direct", "", nil), http.StatusMethodNotAllowed)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, "/api/cc-defaults", valid, nil), http.StatusMethodNotAllowed)

	// 写：返回存下的那份；另一类不受影响
	rec := standAPIRequest(handler, http.MethodPut, "/api/cc-defaults/direct", valid, nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	wantDirect := ccDefault{"enabled": false, "stand_id": reviewID, "when": map[string]any{"trigger_scope": "all", "trigger_keywords": []any{"急"}}, "prompt": "先给结论",
		"boundary": map[string]any{"allowed_actions": []any{}, "send_policy": "auto"}}
	if got := decodeStandAPIResponse[ccDefault](t, rec); !reflect.DeepEqual(got, wantDirect) {
		t.Fatalf("PUT response = %v\nwant %v", got, wantDirect)
	}
	if got := get(); !reflect.DeepEqual(got["direct"], wantDirect) || !reflect.DeepEqual(got["group_mentions"], wantFactory["group_mentions"]) {
		t.Fatalf("after PUT = %v", got)
	}
	// 落盘：重新加载配置还是这份，空列表没有变成「没写」
	reloaded, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	stored := reloaded.Runtime.DefaultSubscriptions.Direct
	if stored.Enabled || stored.StandID != reviewID || stored.Prompt != "先给结论" || stored.Boundary.SendPolicy != dingconfig.SendPolicyAuto ||
		stored.Boundary.AllowedActions == nil || len(stored.Boundary.AllowedActions) != 0 ||
		!reflect.DeepEqual(stored.When, CCWhen{TriggerScope: dingconfig.TriggerScopeAll, TriggerKeywords: []string{"急"}}) {
		t.Fatalf("reloaded direct rule = %#v", stored)
	}
	if !reloaded.Runtime.DefaultSubscriptions.GroupMentions.Enabled {
		t.Fatal("PUT of one kind flipped the other kind's enabled")
	}
	// 和整份配置的并发保存配合：默认规则改了，配置的 ETag 跟着变
	etag := currentConfigETag(t, server)

	// enabled 不传表示不改；when 一项都不写回到出厂的触发条件；boundary 传 null 表示全部允许、请求批准
	rec = standAPIRequest(handler, http.MethodPut, "/api/cc-defaults/direct", `{"stand_id":"","boundary":null}`, nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	wantReset := ccDefault{"enabled": false, "stand_id": "", "when": map[string]any{"trigger_scope": "others"}, "prompt": "",
		"boundary": map[string]any{"allowed_actions": nil, "send_policy": ""}}
	if got := decodeStandAPIResponse[ccDefault](t, rec); !reflect.DeepEqual(got, wantReset) {
		t.Fatalf("reset response = %v\nwant %v", got, wantReset)
	}
	if currentConfigETag(t, server) == etag {
		t.Fatal("config ETag did not change after PUT /api/cc-defaults")
	}
	// /api/config 里是同一份，没有旧字段
	rec = standAPIRequest(handler, http.MethodGet, "/api/config", "", nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	var config struct {
		Runtime struct {
			DefaultSubscriptions map[string]ccDefault `json:"default_subscriptions"`
		} `json:"runtime"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &config); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(config.Runtime.DefaultSubscriptions["direct"], wantReset) {
		t.Fatalf("/api/config default_subscriptions.direct = %v", config.Runtime.DefaultSubscriptions["direct"])
	}
}

// 旧配置里的 first_match / send_policy / reply_rules 读进来映射成 CC 形状，接口上只见新字段。
func TestCCDefaultsAPIMapsLegacyConfigKeys(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	legacy := fmt.Sprintf(`runtime:
  data_dir: %s
  default_subscriptions:
    direct:
      enabled: true
      first_match: create_passive
      send_policy: always
      reply_rules: 私聊先给结论
    group_mentions:
      enabled: false
      first_match: create_and_process
      send_policy: approval
agents: {}
platforms: {}
`, dir)
	if err := os.WriteFile(configPath, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	stubDWSConfig(t, cfg)
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	server := mustNewServer(t, configPath, cfg, NewEngine(cfg, store))
	t.Cleanup(server.Close)

	rec := standAPIRequest(server.Handler(), http.MethodGet, "/api/cc-defaults", "", nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	got := decodeStandAPIResponse[map[string]map[string]any](t, rec)
	want := map[string]map[string]any{
		"direct": {"enabled": true, "stand_id": "", "when": map[string]any{"trigger_scope": "none"}, "prompt": "私聊先给结论",
			"boundary": map[string]any{"allowed_actions": nil, "send_policy": "always"}},
		"group_mentions": {"enabled": false, "stand_id": "", "when": map[string]any{"trigger_scope": "others", "trigger_keywords": []any{"{me}"}}, "prompt": "",
			"boundary": map[string]any{"allowed_actions": nil, "send_policy": ""}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("legacy config through /api/cc-defaults = %v\nwant %v", got, want)
	}
	// 存一次之后文件里只剩新键
	requireStandAPIStatus(t, standAPIRequest(server.Handler(), http.MethodPut, "/api/cc-defaults/group_mentions", `{"enabled":true,"prompt":"群里简短"}`, nil), http.StatusOK)
	saved, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"first_match", "reply_rules"} {
		if strings.Contains(string(saved), key) {
			t.Fatalf("saved config still has legacy key %s:\n%s", key, saved)
		}
	}
	reloaded, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	direct := reloaded.Runtime.DefaultSubscriptions.Direct
	if direct.When.TriggerScope != dingconfig.TriggerScopeNone || direct.Prompt != "私聊先给结论" || direct.Boundary.SendPolicy != dingconfig.SendPolicyAlways ||
		reloaded.Runtime.DefaultSubscriptions.GroupMentions.Prompt != "群里简短" {
		t.Fatalf("reloaded = %#v", reloaded.Runtime.DefaultSubscriptions)
	}
}

// 起名转正：还没起名的对话 Stand 从 conversations/ 移到根下，id 不变，CC 照常用；其余 Stand 原地改名。
func TestStandAPIPatchName(t *testing.T) {
	var reviewID string
	server, store, ws := newCCEnsureServer(t, "", func(cfg *dingconfig.Config, ws tree.Workspace, _ *Store) {
		cfg.Subscriptions = []dingconfig.SubscriptionConfig{ccTestSubscription("sub-1", "张三", "user")}
		if _, err := ws.CreateFolder("", "工作"); err != nil {
			t.Fatal(err)
		}
		review, err := ws.CreateStand("工作", "评审", "")
		if err != nil {
			t.Fatal(err)
		}
		reviewID = review.ID
	})
	handler := server.Handler()
	own := mustOwnStand(t, ws, "sub-1")
	cc := mustTakeoverCC(t, store, "sub-1")
	root := filepath.Join(server.configSnapshot().Runtime.DataDir, "workspace")

	// 知识库的根目录和「最近改过」看不到保留目录；按路径照常；Stand 列表里有它
	rec := standAPIRequest(handler, http.MethodGet, "/api/tree?path=", "", nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	if body := rec.Body.String(); strings.Contains(body, tree.ConversationsDir) || !strings.Contains(body, `"工作"`) {
		t.Fatalf("root listing = %s", body)
	}
	rec = standAPIRequest(handler, http.MethodGet, "/api/tree/recent", "", nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	if body := rec.Body.String(); strings.Contains(body, tree.ConversationsDir) || !strings.Contains(body, "评审/AGENTS.md") {
		t.Fatalf("recent = %s", body)
	}
	rec = standAPIRequest(handler, http.MethodGet, "/api/tree?path=conversations/%E5%BC%A0%E4%B8%89", "", nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), "AGENTS.md") {
		t.Fatalf("listing under the reserved folder = %s", rec.Body.String())
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, "/api/tree/file?path=conversations/%E5%BC%A0%E4%B8%89/AGENTS.md", "", nil), http.StatusOK)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/tree/nodes", `{"parent":"","name":"conversations","kind":"folder"}`, nil), http.StatusBadRequest)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/tree/move", `{"path":"工作","new_parent":"conversations"}`, nil), http.StatusBadRequest)
	rec = standAPIRequest(handler, http.MethodGet, "/api/stands", "", nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	listed := decodeStandAPIResponse[struct {
		Stands []map[string]any `json:"stands"`
	}](t, rec)
	var ownView map[string]any
	for _, stand := range listed.Stands {
		if stand["id"] == own.ID {
			ownView = stand
		} else if _, has := stand["placeholder"]; has || stand["conversation_id"] != nil {
			t.Fatalf("ordinary stand carries conversation fields: %v", stand)
		}
	}
	if ownView["conversation_id"] != "sub-1" || ownView["placeholder"] != true || ownView["path"] != "conversations/张三" ||
		ownView["cc_count"] != float64(1) || ownView["description"] != "负责处理「张三」这个对话。" {
		t.Fatalf("own stand in /api/stands = %v", ownView)
	}

	// 名字不合规 400，撞名 409，根 400，不存在 404，普通订阅的 Agent 403
	for body, status := range map[string]int{`{"name":"a/b"}`: http.StatusBadRequest, `{"name":"  "}`: http.StatusBadRequest,
		`{"name":"conversations"}`: http.StatusBadRequest, `{"name":"工作"}`: http.StatusConflict} {
		requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPatch, "/api/stands/"+own.ID, body, nil), status)
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPatch, "/api/stands/"+tree.RootID, `{"name":"x"}`, nil), http.StatusBadRequest)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPatch, "/api/stands/stand_nope", `{"name":"x"}`, nil), http.StatusNotFound)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPatch, "/api/stands/"+own.ID, `{"name":"x"}`, map[string]string{ProxySubscriptionHeader: "sub-1"}), http.StatusForbidden)
	if got, err := ws.Stand(own.ID); err != nil || got != own {
		t.Fatalf("rejected naming changed the stand: %#v, %v", got, err)
	}

	// 起名：移到根下、转正；id 和所属对话不变；通知到原来的位置和新位置
	events := make(chan sseMessage, 8)
	server.clientsMu.Lock()
	server.clients[events] = true
	server.clientsMu.Unlock()
	rec = standAPIRequest(handler, http.MethodPatch, "/api/stands/"+own.ID, `{"name":" 小张助手 ","character":"coding"}`, nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	server.clientsMu.Lock()
	delete(server.clients, events)
	server.clientsMu.Unlock()
	if event := <-events; event.Event != "tree_changed" || !reflect.DeepEqual(event.Data, map[string]any{"paths": []string{"conversations/张三", "小张助手"}}) {
		t.Fatalf("naming event = %q %#v", event.Event, event.Data)
	}
	want := map[string]any{"id": own.ID, "name": "小张助手", "path": "小张助手", "parent_id": tree.RootID, "character": "coding", "conversation_id": "sub-1"}
	if got := decodeStandAPIResponse[map[string]any](t, rec); !reflect.DeepEqual(got, want) {
		t.Fatalf("PATCH name response = %v\nwant %v", got, want)
	}
	if _, err := os.Stat(filepath.Join(root, tree.ConversationsDir, "张三")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old directory still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "小张助手", "AGENTS.md")); err != nil {
		t.Fatalf("files did not move with the stand: %v", err)
	}
	rec = standAPIRequest(handler, http.MethodGet, "/api/tree?path=", "", nil)
	if !strings.Contains(rec.Body.String(), `"小张助手"`) {
		t.Fatalf("named stand missing from the root listing: %s", rec.Body.String())
	}
	// CC 引用的是 id：不用改，引擎的工作目录跟到新位置
	if got := mustTakeoverCC(t, store, "sub-1"); got.ID != cc.ID || got.StandID != own.ID {
		t.Fatalf("cc after naming = %+v", got)
	}
	if live, _ := server.engine.subscription("sub-1"); live.CCID != cc.ID || !strings.HasSuffix(live.Proxy.WorkDir, filepath.Join("workspace", "小张助手", "张三")) {
		t.Fatalf("engine work dir after naming = %q (cc %q)", live.Proxy.WorkDir, live.CCID)
	}
	// 对话还认得它：不再另建占位
	if changed, err := server.engine.ensureConversationCC(ccTestSubscription("sub-1", "张三", "user"), ccSeedSubscription); err != nil || changed {
		t.Fatalf("ensure after naming = %v, %v", changed, err)
	}
	if got := mustOwnStand(t, ws, "sub-1"); got.Placeholder || got.Path != "小张助手" {
		t.Fatalf("own stand after naming = %#v", got)
	}

	// 普通 Stand：原地改名
	rec = standAPIRequest(handler, http.MethodPatch, "/api/stands/"+reviewID, `{"name":"代码评审"}`, nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	wantRenamed := map[string]any{"id": reviewID, "name": "代码评审", "path": "工作/代码评审", "parent_id": tree.RootID}
	if got := decodeStandAPIResponse[map[string]any](t, rec); !reflect.DeepEqual(got, wantRenamed) {
		t.Fatalf("rename response = %v\nwant %v", got, wantRenamed)
	}
}

// 订阅 id 迁移后，对话 Stand 上记的对话 id 跟着改，对话还认得自己的 Stand。
func TestSubscriptionIDMigrationMovesConversationStand(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID: "sub-bb-main", Name: "黑盒主群", Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-bb-main"},
	}}
	cfg.ApplyDefaults()
	ws, err := tree.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	own, _, err := ws.EnsureConversationStand("sub-bb-main", "黑盒主群")
	if err != nil {
		t.Fatal(err)
	}
	timer := timerAPIRule(own.ID)
	timer.Source.Ref = cfg.Subscriptions[0].ID
	mustPutCCRule(t, store, timer)
	s := &Server{config: cfg, configPath: filepath.Join(dir, "config.yaml"), engine: &Engine{store: store}, workspace: ws}
	s.configSaver = func(*dingconfig.Config) error { return nil }
	if err := s.migrateSubscriptionIDs(); err != nil {
		t.Fatal(err)
	}
	newID := cfg.Subscriptions[0].ID
	if newID == "sub-bb-main" {
		t.Fatal("subscription id was not migrated")
	}
	if got, found, err := store.GetCC(timer.ID); err != nil || !found || got.Source.Ref != newID || got.StandID != own.ID {
		t.Fatalf("timer after migration = %+v %v", got, err)
	}
	if got := mustOwnStand(t, ws, newID); got.ID != own.ID || !got.Placeholder {
		t.Fatalf("own stand after migration = %#v", got)
	}
}

// newCCDiscoveryEngine 是开着默认发现、接着 Stand 树、Agent 用桩的引擎；返回桩和它每次启动收到的参数。
func newCCDiscoveryEngine(t *testing.T) (*Engine, *stubAgent, *capturedAgentOptions) {
	t.Helper()
	var engine *Engine
	agent := replyingStubAgent(&engine, "Stand 处理")
	agentType := fmt.Sprintf("stub-cc-discovery-%d", time.Now().UnixNano())
	captured := &capturedAgentOptions{}
	registerTestAgent(t, agentType, func(opts map[string]any) (agentruntime.Agent, error) {
		captured.mu.Lock()
		captured.opts = append(captured.opts, opts)
		captured.mu.Unlock()
		return agent, nil
	})
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Agents = map[string]dingconfig.AgentConfig{"subscription_proxy": {Type: agentType}, "execution": {Type: agentType}}
	stubDWSConfig(t, cfg)
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine = NewEngine(cfg, store)
	engine.SetConfigSaver(func(*dingconfig.Config) error { return nil })
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user", OpenID: "self-open", Name: "Self User"})
	engine.SetBatchWindow(20 * time.Millisecond)
	t.Cleanup(func() { drainEngine(engine) })
	ws, err := tree.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	engine.SetWorkspace(ws)
	return engine, agent, captured
}

func setCCDefaultRule(t *testing.T, engine *Engine, kind string, mutate func(rule *dingconfig.DefaultSubscriptionRule)) {
	t.Helper()
	if err := engine.withConfigMutation(func() error {
		rule, _ := engine.cfg.Runtime.DefaultSubscriptions.Rule(kind)
		mutate(&rule)
		engine.cfg.Runtime.SetDefaultSubscriptionRule(kind, rule)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// 自动建立的对话：第一条消息就由它的接管 CC 处理——轮次记着 Stand 和 CC，
// Agent 在它自己的 Stand 的工作子目录里跑，带着默认规则里的交办说明。
func TestAutoCreatedConversationFirstMessageRunsThroughItsCC(t *testing.T) {
	engine, agent, captured := newCCDiscoveryEngine(t)
	setCCDefaultRule(t, engine, dingconfig.DefaultSubscriptionKindDirect, func(rule *dingconfig.DefaultSubscriptionRule) {
		rule.Prompt = "私聊先给结论"
	})
	conv := defaultDiscoveryConversation()
	subID := deriveSubscriptionID(conv.Source)
	if n, err := engine.applyDefaultSubscriptionConversationsWithIngest(context.Background(), engine.beginPollCycle(), []platformapi.ActiveConversation{conv}, true, false); err != nil || n != 1 {
		t.Fatalf("apply = %d, %v; want 1, nil", n, err)
	}
	// 对话建好的同时接管 CC 就在了，照默认规则
	cc := mustTakeoverCC(t, engine.store, subID)
	own := mustOwnStand(t, engine.ccWorkspace(), subID)
	if cc.StandID != own.ID || cc.CreatedBy != CCCreatedBySystem || cc.Prompt != "私聊先给结论" ||
		!reflect.DeepEqual(cc.When, CCWhen{TriggerScope: dingconfig.TriggerScopeOthers}) || !own.Placeholder || own.Name != "自动订阅联系人" {
		t.Fatalf("cc = %+v, own stand = %#v", cc, own)
	}

	waitFor(t, roundTestTimeout, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status == StatusDraft
	}, "first round of the auto-created conversation to reach draft")
	item := soleOpenItem(engine)
	if item.SubscriptionID != subID || item.CCID != cc.ID || item.StandID != own.ID || item.CCStacked || item.ReplyDraft != "Stand 处理" {
		t.Fatalf("first round = sub %q cc %q stand %q stacked %v draft %q; want cc %q stand %q", item.SubscriptionID, item.CCID, item.StandID, item.CCStacked, item.ReplyDraft, cc.ID, own.ID)
	}
	if agent.promptCount() != 1 {
		t.Fatalf("agent prompts = %d, want 1", agent.promptCount())
	}
	opts := captured.last()
	workDir, _ := opts["work_dir"].(string)
	if !strings.HasSuffix(workDir, filepath.Join("workspace", tree.ConversationsDir, "自动订阅联系人", "自动订阅联系人")) {
		t.Fatalf("work_dir = %q, want the own stand's work folder", workDir)
	}
	system, _ := opts["system_prompt"].(string)
	for _, want := range []string{"Stand：自动订阅联系人", "私聊先给结论", "负责处理「自动订阅联系人」这个对话。"} {
		if !strings.Contains(system, want) {
			t.Fatalf("system prompt missing %q", want)
		}
	}
	// 会话 id 在轮次到草稿之后才落库，等它写进来再比
	waitFor(t, roundTestTimeout, func() bool {
		return engine.store.Session(ccSessionKey(cc.ID)) != ""
	}, "the cc session id to be saved")
	if engine.store.Session(sessionKey(subID, "proxy")) != "" {
		t.Fatalf("round did not use the cc session: cc=%q legacy=%q", engine.store.Session(ccSessionKey(cc.ID)), engine.store.Session(sessionKey(subID, "proxy")))
	}
}

// 默认规则写「建立但先不处理」：对话和接管 CC 都建，第一条消息存下但不开轮次。
func TestAutoCreatedConversationWithScopeNoneDoesNotProcess(t *testing.T) {
	engine, agent, _ := newCCDiscoveryEngine(t)
	setCCDefaultRule(t, engine, dingconfig.DefaultSubscriptionKindDirect, func(rule *dingconfig.DefaultSubscriptionRule) {
		rule.When = CCWhen{TriggerScope: dingconfig.TriggerScopeNone}
	})
	conv := defaultDiscoveryConversation()
	subID := deriveSubscriptionID(conv.Source)
	if n, err := engine.applyDefaultSubscriptionConversationsWithIngest(context.Background(), engine.beginPollCycle(), []platformapi.ActiveConversation{conv}, true, false); err != nil || n != 1 {
		t.Fatalf("apply = %d, %v; want 1, nil", n, err)
	}
	if cc := mustTakeoverCC(t, engine.store, subID); cc.When.TriggerScope != dingconfig.TriggerScopeNone {
		t.Fatalf("cc when = %+v", cc.When)
	}
	if !engine.store.Seen(subID, conv.LastMessage.ID) {
		t.Fatal("first message was not ingested")
	}
	time.Sleep(100 * time.Millisecond)
	if got := len(engine.store.ListInbox()); got != 0 || agent.promptCount() != 0 {
		t.Fatalf("scope none created %d rounds / %d prompts", got, agent.promptCount())
	}
}

// 默认规则按类型分开；建好之后再改默认规则，已有对话的接管 CC 不回写。
func TestAutoCreatedConversationsSnapshotDefaultRulePerKind(t *testing.T) {
	engine, _, _ := newCCDiscoveryEngine(t)
	setCCDefaultRule(t, engine, dingconfig.DefaultSubscriptionKindDirect, func(rule *dingconfig.DefaultSubscriptionRule) {
		rule.Prompt = "旧规则"
	})
	setCCDefaultRule(t, engine, dingconfig.DefaultSubscriptionKindGroupMentions, func(rule *dingconfig.DefaultSubscriptionRule) {
		rule.Prompt, rule.Boundary.SendPolicy = "群里不超过三句", dingconfig.SendPolicyAuto
	})
	// 发现周期快照之后的保存，以建接管 CC 时的配置为准
	cycle := engine.beginPollCycle()
	setCCDefaultRule(t, engine, dingconfig.DefaultSubscriptionKindDirect, func(rule *dingconfig.DefaultSubscriptionRule) {
		rule.Prompt = "私聊先给结论"
	})
	direct := defaultDiscoveryConversation()
	if n, err := engine.applyDefaultSubscriptionConversationsWithIngest(context.Background(), cycle, []platformapi.ActiveConversation{direct}, false, false); err != nil || n != 1 {
		t.Fatalf("direct apply = %d, %v; want 1, nil", n, err)
	}
	group := platformapi.ActiveConversation{ID: "cid-group-auto", Title: "自动订阅群",
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-group-auto", ConversationID: "cid-group-auto"}}
	if n, err := engine.applyDefaultSubscriptionConversationsWithIngest(context.Background(), engine.beginPollCycle(), []platformapi.ActiveConversation{group}, false, true); err != nil || n != 1 {
		t.Fatalf("group apply = %d, %v; want 1, nil", n, err)
	}
	directCC := mustTakeoverCC(t, engine.store, deriveSubscriptionID(direct.Source))
	groupCC := mustTakeoverCC(t, engine.store, deriveSubscriptionID(group.Source))
	if directCC.Prompt != "私聊先给结论" || directCC.Boundary != nil {
		t.Fatalf("direct cc = %+v", directCC)
	}
	if groupCC.Prompt != "群里不超过三句" || groupCC.EffectiveSendPolicy() != dingconfig.SendPolicyAuto ||
		!reflect.DeepEqual(groupCC.When, CCWhen{TriggerScope: dingconfig.TriggerScopeOthers, TriggerKeywords: []string{"{me}"}}) {
		t.Fatalf("group cc = %+v (boundary %+v)", groupCC, groupCC.Boundary)
	}
	// 对话配置上记的触发条件和发送策略和默认规则一致，不再记回复规则
	groupSub, _ := engine.rawSubscription(deriveSubscriptionID(group.Source))
	if groupSub.SendPolicy != dingconfig.SendPolicyAuto || !reflect.DeepEqual(groupSub.TriggerKeywords, []string{"{me}"}) || groupSub.ReplyRules != "" {
		t.Fatalf("group subscription = policy %q keywords %v reply_rules %q", groupSub.SendPolicy, groupSub.TriggerKeywords, groupSub.ReplyRules)
	}

	setCCDefaultRule(t, engine, dingconfig.DefaultSubscriptionKindDirect, func(rule *dingconfig.DefaultSubscriptionRule) {
		rule.Prompt = "默认已更新"
	})
	rehit := direct
	rehit.LastMessage.ID = "m-auto-2"
	if n, err := engine.applyDefaultSubscriptionConversationsWithIngest(context.Background(), engine.beginPollCycle(), []platformapi.ActiveConversation{rehit}, false, false); err != nil || n != 0 {
		t.Fatalf("rehit apply = %d, %v; want 0, nil", n, err)
	}
	if again := mustTakeoverCC(t, engine.store, deriveSubscriptionID(direct.Source)); !reflect.DeepEqual(again, directCC) {
		t.Fatalf("existing cc was rewritten: %+v → %+v", directCC, again)
	}
}

// 别的入口建的对话（这里是群命令）没有当场建接管 CC：下一个轮询周期开头补上，
// 照对话配置上的触发条件和发送策略，不套默认规则；就算没等到轮询，轮次开始时也会补。
func TestConversationsFromOtherEntriesGetTakeoverCC(t *testing.T) {
	engine, _, _ := newCCDiscoveryEngine(t)
	engine.SetConfigSaver(func(saved *dingconfig.Config) error { return saved.Validate() })
	setCCDefaultRule(t, engine, dingconfig.DefaultSubscriptionKindGroupMentions, func(rule *dingconfig.DefaultSubscriptionRule) {
		rule.Prompt = "群默认"
	})
	created, err := engine.createDefaultGroupSubscriptionLocked(engine.beginPollCycle(),
		dingconfig.SourceConfig{Type: "group", Target: "cid-cmd", ConversationID: "cid-cmd"}, "目标群")
	if err != nil {
		t.Fatal(err)
	}
	if _, found, _ := engine.store.TakeoverCC(created.ID); found {
		t.Fatal("group command create is expected to leave the takeover cc to the next poll cycle")
	}
	engine.ensureConversationCCs(engine.beginPollCycle().cfg.Subscriptions, ccSeedSubscription, false)
	cc := mustTakeoverCC(t, engine.store, created.ID)
	if cc.StandID != mustOwnStand(t, engine.ccWorkspace(), created.ID).ID || cc.Prompt != "" || cc.Boundary != nil ||
		!reflect.DeepEqual(cc.When, CCWhen{TriggerScope: dingconfig.TriggerScopeOthers}) {
		t.Fatalf("cc for a group-command conversation = %+v (boundary %+v)", cc, cc.Boundary)
	}
	// 有了之后每个周期开头都不再动它
	engine.ensureConversationCCs(engine.beginPollCycle().cfg.Subscriptions, ccSeedSubscription, false)
	if again := mustTakeoverCC(t, engine.store, created.ID); again.ID != cc.ID {
		t.Fatalf("takeover cc was recreated: %s → %s", cc.ID, again.ID)
	}

	// 接管 CC 被直接从库里拿掉（没经过接口）：消息来了，轮次开始时补上，仍然按 Stand 跑
	if err := engine.store.DeleteCC(cc.ID); err != nil {
		t.Fatal(err)
	}
	engine.reloadCCs()
	live, _ := engine.subscription(created.ID)
	if live.CCID != "" {
		t.Fatalf("precondition: conversation still has cc %q", live.CCID)
	}
	engine.EnqueueMessage(live, testMessage("m1", "看一下"))
	waitFor(t, roundTestTimeout, func() bool {
		item := soleOpenItem(engine)
		return item != nil && item.Status == StatusDraft
	}, "round to reach draft")
	healed := mustTakeoverCC(t, engine.store, created.ID)
	if item := soleOpenItem(engine); healed.ID == cc.ID || item.CCID != healed.ID || item.StandID != healed.StandID {
		t.Fatalf("round = cc %q stand %q; want the re-created takeover %+v", item.CCID, item.StandID, healed)
	}
}
