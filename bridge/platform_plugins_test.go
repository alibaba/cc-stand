package bridge

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// This transport deliberately has no DWS activity/profile commands, no
// reactions/tasks, and no idempotent replay. All calls use the public seam.
type syntheticPlatform struct {
	mu        sync.Mutex
	owner     string
	message   platformapi.Message
	delivered []platformapi.Outbound
	uncertain bool
}

func (p *syntheticPlatform) Identity(context.Context, string) (*platformapi.SelfInfo, error) {
	return &platformapi.SelfInfo{OpenID: p.owner, Name: p.owner}, nil
}
func (p *syntheticPlatform) Read(ctx context.Context, req platformapi.ReadRequest, consume func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
	if err := ctx.Err(); err != nil {
		return platformapi.ReadResult{}, err
	}
	var messages []platformapi.Message
	if p.message.CreateTimeUnixMilli >= req.From.UnixMilli() && p.message.CreateTimeUnixMilli <= req.Through.UnixMilli() {
		messages = []platformapi.Message{p.message}
	}
	err := consume(platformapi.ReadPage{Messages: messages, CoveredThrough: req.Through})
	return platformapi.ReadResult{Complete: err == nil}, err
}
func (p *syntheticPlatform) Prepare(_ context.Context, out platformapi.Outbound) (platformapi.Outbound, error) {
	if out.Quote || out.FilePath != "" || len(out.Mentions) > 0 {
		return out, platformapi.ErrUnsupported
	}
	if out.Source.Profile == "" {
		return out, fmt.Errorf("explicit account required")
	}
	if out.Original.Profile != "" && out.Original.Profile != out.Source.Profile {
		return out, fmt.Errorf("cross-account reference")
	}
	return out, nil
}
func (p *syntheticPlatform) Deliver(_ context.Context, out platformapi.Outbound) (platformapi.Delivery, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.delivered = append(p.delivered, out)
	if p.uncertain {
		return platformapi.Delivery{}, context.DeadlineExceeded
	}
	return platformapi.Delivery{State: platformapi.DeliveryConfirmed, MessageID: fmt.Sprintf("remote/%d", len(p.delivered)), Receipt: platformapi.SendReceipt{UUID: out.OperationID, ConversationID: out.Source.Target, Profile: out.Source.Profile}}, nil
}
func (p *syntheticPlatform) sent() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.delivered) }

func TestPlatformPluginsShareIngestApprovalAndDelivery(t *testing.T) {
	ctx := context.Background()
	registry := platformapi.NewRegistry()
	instances := map[string]*syntheticPlatform{}
	now := time.Now()
	for _, typ := range []string{"synthetic-alpha", "synthetic-beta"} {
		registry.MustRegister(platformapi.Definition{Type: typ, New: func(opts map[string]any) (platformapi.Transport, error) {
			name := opts["instance"].(string)
			adapter := &syntheticPlatform{owner: "owner/" + name, message: platformapi.Message{ID: "same/message", OpenMessageID: "same/remote", ConversationID: "same/conversation", Profile: "same-account", Sender: "peer", SenderOpenID: "peer/" + name, Content: "请生成草稿", CreateTimeUnixMilli: now.Add(-time.Second).UnixMilli()}}
			instances[name] = adapter
			return adapter, nil
		}})
	}
	var engine *Engine
	agentType := "synthetic-platform-proxy"
	agents := agentruntime.NewRegistry()
	agents.MustRegister(agentruntime.Definition{Type: agentType, New: func(options map[string]any) (agentruntime.Agent, error) {
		target := ""
		for _, candidate := range engine.Config().Subscriptions {
			if options["work_dir"] == ProxyWorkDir(engine.Config().Runtime.DataDir, candidate.ID) {
				target = candidate.ID
			}
		}

		return &stubAgent{behaviors: []stubBehavior{{respond: func(prompt string) string {
			id := ""
			for _, candidate := range engine.activeProxyItemIDs() {
				if item := engine.store.ItemSnapshot(candidate); item != nil && item.SubscriptionID == target {
					id = candidate
					break
				}
			}
			if id == "" {
				return "missing item"
			}
			_, err := engine.InternalReply(ctx, id, "已处理这条合成消息", true, nil)
			if err != nil {
				return err.Error()
			}
			return "草稿已保存"
		}}}}, nil
	}})
	cfg := &dingconfig.Config{Runtime: dingconfig.RuntimeConfig{DataDir: t.TempDir(), ListenInterval: time.Second}, Platforms: map[string]dingconfig.PlatformConfig{}, Agents: map[string]dingconfig.AgentConfig{"subscription_proxy": {Type: agentType}, "execution": {Type: agentType}}}
	for i, name := range []string{"alpha-one", "alpha-two", "beta-one"} {
		typ := "synthetic-alpha"
		if i == 2 {
			typ = "synthetic-beta"
		}
		cfg.Platforms[name] = dingconfig.PlatformConfig{Type: typ, Options: map[string]any{"instance": name}}
		cfg.Subscriptions = append(cfg.Subscriptions, dingconfig.SubscriptionConfig{ID: name, Name: name, Platform: name, Source: dingconfig.SourceConfig{Type: "group", Target: "same/conversation", Profile: "same-account"}, ProxyAgent: "subscription_proxy", SendPolicy: dingconfig.SendPolicyApproval, TriggerScope: "others", TriggerKeywords: []string{"请"}})
	}
	cfg.ApplyDefaults()
	store, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	engine, err = OpenEngine(cfg, store, "", registry, agents)
	if err != nil {
		t.Fatal(err)
	}
	engine.SetBatchWindow(time.Millisecond)
	t.Cleanup(func() { drainEngine(engine); _ = store.Close() })
	n, err := engine.PollOnce(ctx)
	if err != nil || n != 3 {
		t.Fatalf("poll = %d, %v", n, err)
	}
	for _, sub := range cfg.Subscriptions {
		waitFor(t, roundTestTimeout, func() bool {
			items := store.ListInboxForSubscriptionFor(sub.ID, InboxReadPurposeGuard)
			return len(items) == 1 && items[0].Status == StatusDraft
		}, "platform draft "+sub.ID)
		item := store.ListInboxForSubscriptionFor(sub.ID, InboxReadPurposeGuard)[0]
		adapter := instances[sub.Platform]
		if adapter.sent() != 0 {
			t.Fatal("approval policy allowed an early send")
		}
		if item.Message.Platform != sub.Platform || !store.Seen(sub.ID, "same/message") {
			t.Fatal("message namespace lost")
		}
		if got := engine.selfInfoForPlatform(sub.Platform, "same-account"); got == nil || got.OpenID != "owner/"+sub.Platform {
			t.Fatalf("identity crossed instances: %+v", got)
		}
		if err := engine.Approve(ctx, item.ID); err != nil {
			t.Fatalf("approve %s: %v", sub.ID, err)
		}
		if adapter.sent() != 1 || store.ItemSnapshot(item.ID).Status != StatusSent {
			t.Fatalf("delivery did not use %s", sub.Platform)
		}
	}
	if n, err := engine.PollOnce(ctx); err != nil || n != 0 {
		t.Fatalf("duplicate ingest = %d, %v", n, err)
	}
	// A primary DWS cache must never be synthesized from another instance.
	if engine.SelfInfo() != nil {
		t.Fatal("non-DWS identity leaked into primary")
	}
	// Platform identities survive the same SQLite persistence path used in production.
	drainEngine(engine)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for name := range instances {
		info := reopened.PlatformSelfInfo(platformapi.AccountKey(name, "same-account"))
		if info == nil || info.OpenID != "owner/"+name {
			t.Fatalf("lost identity on restart: %s", name)
		}
	}

}

func TestPlatformUnknownDeliveryNeverReplays(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	fake := &syntheticPlatform{uncertain: true}
	engine.platforms[sub.Platform] = fake
	engine.cfg.Subscriptions[0].Source.Profile = "account"
	engine.updateItem(itemID, func(i *InboxItem) { i.Source.Profile = "account"; i.Message.Profile = "account" })
	if _, err := engine.InternalReply(context.Background(), itemID, "合成超时", true, nil); err != nil {
		t.Fatal(err)
	}
	if err := engine.Approve(context.Background(), itemID); err == nil {
		t.Fatal("unknown send should be reported")
	}
	item := engine.store.ItemSnapshot(itemID)
	if len(item.ActionAttempts) != 1 || item.ActionAttempts[0].Status != ActionDeliveryUnknown {
		t.Fatalf("attempts = %+v", item.ActionAttempts)
	}
	_ = engine.ExecuteActionPlan(context.Background(), itemID)
	if fake.sent() != 1 {
		t.Fatalf("unsafe replay: %d sends", fake.sent())
	}
}

func TestPlatformPlanRejectsUnsupportedLaterActionBeforeSending(t *testing.T) {
	engine, sub, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	fake := &syntheticPlatform{}
	engine.platforms[sub.Platform] = fake
	engine.cfg.Subscriptions[0].Source.Profile = "account"
	item := engine.store.ItemSnapshot(itemID)
	item.Source.Profile = "account"
	item.Message.Profile = "account"
	item.ActionPlan = &ActionPlan{Actions: []Action{{ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "先回复"}}, {ActionRequest: ActionRequest{Type: ActionTypeReact, Emoji: "赞"}}}}
	if err := engine.preflightPlatformPlan(context.Background(), engine.cfg.Subscriptions[0], item); !errors.Is(err, platformapi.ErrUnsupported) {
		t.Fatalf("preflight = %v", err)
	}
	if fake.sent() != 0 {
		t.Fatal("partial write before unsupported action")
	}
}

func TestPlatformConfigFactoryFailurePreservesPublishedState(t *testing.T) {
	registry := platformapi.NewRegistry()
	sentinel := errors.New("invalid plugin options")
	factoryCalls := 0
	registry.MustRegister(platformapi.Definition{Type: "synthetic", New: func(opts map[string]any) (platformapi.Transport, error) {
		factoryCalls++
		if opts["fail"] == true {
			return nil, sentinel
		}
		opts["factory-local"] = true
		return &syntheticPlatform{}, nil
	}, ValidateSource: func(s platformapi.Source) error {
		if s.Profile == "invalid" {
			return sentinel
		}
		return nil
	}})
	cfg := &dingconfig.Config{Runtime: dingconfig.RuntimeConfig{DataDir: t.TempDir()}, Platforms: map[string]dingconfig.PlatformConfig{"one": {Type: "synthetic", Options: map[string]any{}}}}
	cfg.ApplyDefaults()
	store, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine, err := OpenEngine(cfg, store, "", registry)
	if err != nil {
		t.Fatal(err)
	}
	defer drainEngine(engine)
	first := engine.platformFor("one")
	if _, changed := cfg.Platforms["one"].Options["factory-local"]; changed {
		t.Fatal("factory mutated live config")
	}
	saves := 0
	_, _, err = engine.UpdateConfig(func(c *dingconfig.Config) error {
		p := c.Platforms["one"]
		p.Options["fail"] = true
		c.Platforms["one"] = p
		return nil
	}, func(*dingconfig.Config) error { saves++; return nil })
	if !errors.Is(err, sentinel) || saves != 0 || engine.platformFor("one") != first || engine.Config().Platforms["one"].Options["fail"] == true {
		t.Fatalf("factory failure published state: err=%v saves=%d", err, saves)
	}
	before := factoryCalls
	if _, _, err = engine.UpdateConfig(func(c *dingconfig.Config) error { c.Runtime.ServerAddr = "127.0.0.1:9876"; return nil }, func(*dingconfig.Config) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if factoryCalls != before || engine.platformFor("one") != first {
		t.Fatal("unrelated update replaced platform instance")
	}
	if _, _, err = engine.UpdateConfig(func(c *dingconfig.Config) error {
		c.Subscriptions = append(c.Subscriptions, dingconfig.SubscriptionConfig{ID: "invalid", Platform: "one", Source: platformapi.Source{Type: "group", Target: "room", Profile: "invalid"}})
		return nil
	}, func(*dingconfig.Config) error { saves++; return nil }); !errors.Is(err, sentinel) || saves != 0 {
		t.Fatalf("source validation bypassed: %v saves=%d", err, saves)
	}
}

func TestPlatformDerivedSubscriptionIDsAndLegacyOrphansAreIsolated(t *testing.T) {
	source := platformapi.Source{Type: "group", Target: "room", Profile: "account"}
	ids := map[string]bool{}
	for _, instance := range []string{"dingtalkdws", "one", "two"} {
		id := derivePlatformSubscriptionID(instance, source)
		if ids[id] {
			t.Fatal("same source across instances collided")
		}
		ids[id] = true
	}
	if derivePlatformSubscriptionID("", source) != deriveSubscriptionID(source) {
		t.Fatal("changed legacy DWS ID")
	}
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	store.state.Inbox["foreign"] = &InboxItem{ID: "foreign", SubscriptionID: "removed", Source: source, Message: platformapi.Message{Platform: "one"}}
	stats, err := store.AdoptOrphanItems(map[string]bool{deriveSubscriptionID(source): true}, deriveSubscriptionID)
	if err != nil || stats.Migrated != 0 || store.ItemSnapshot("foreign").SubscriptionID != "removed" {
		t.Fatalf("adopted foreign platform: %+v %v", stats, err)
	}
}

type syntheticResources struct {
	syntheticPlatform
	reads   int
	sources []platformapi.Source
}

func (p *syntheticResources) ReadRichForSource(_ context.Context, source platformapi.Source, ref platformapi.RichRef, full bool, max int) (platformapi.RichContent, error) {
	p.reads++
	p.sources = append(p.sources, source)
	return platformapi.RichContent{Ref: ref, Text: fmt.Sprintf("%s:%s:%t:%d", p.owner, source.Profile, full, max)}, nil
}
func TestPlatformRichCacheSeparatesInstanceAccountAndBudget(t *testing.T) {
	e, _, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	a, b := &syntheticResources{syntheticPlatform: syntheticPlatform{owner: "a"}}, &syntheticResources{syntheticPlatform: syntheticPlatform{owner: "b"}}
	e.platforms["a"], e.platforms["b"] = a, b
	ref := platformapi.RichRef{Kind: "doc", NodeID: "same"}
	for _, opts := range []RichReadOptions{{Platform: "a", Source: platformapi.Source{Profile: "one"}}, {Platform: "b", Source: platformapi.Source{Profile: "one"}}, {Platform: "a", Source: platformapi.Source{Profile: "two"}}, {Platform: "a", Source: platformapi.Source{Profile: "one"}, Full: true}} {
		first, err := e.RichReadDirect(context.Background(), ref, opts)
		if err != nil || first.Cached || first.Status != "ok" {
			t.Fatalf("first read %+v %v", first, err)
		}
		second, err := e.RichReadDirect(context.Background(), ref, opts)
		if err != nil || !second.Cached || second.Content.Text != first.Content.Text {
			t.Fatalf("cache read %+v %v", second, err)
		}
	}
	if a.reads != 3 || b.reads != 1 {
		t.Fatalf("wrong cache scope: %d %d", a.reads, b.reads)
	}
}

func TestPlatformPromptOnlyAdvertisesAvailableCapabilities(t *testing.T) {
	e, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	e.platforms[sub.Platform] = &syntheticPlatform{}
	features := e.platformPromptFor(sub)
	prompt := buildSystemMessage(sub, t.TempDir(), "owner", proxySystemMessageContext{Platform: &features})
	for _, unsupported := range []string{"rich search --format", "todo list [", "recall list`", "dws chat send", "\"type\":\"todo_create\""} {
		if strings.Contains(prompt, unsupported) {
			t.Fatalf("unsupported command advertised: %s", unsupported)
		}
	}
	if !strings.Contains(prompt, "允许的 Action 类型：reply") {
		t.Fatal("missing platform capabilities")
	}
}

func TestPlatformImplicitDefaultSurvivesUnrelatedConfigCommit(t *testing.T) {
	e, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	fake := &syntheticPlatform{}
	e.platforms[sub.Platform] = fake
	for _, mutate := range []func(*dingconfig.Config) error{
		func(c *dingconfig.Config) error { c.Runtime.ServerAddr = "127.0.0.1:9988"; return nil },
		func(c *dingconfig.Config) error { c.Subscriptions[0].Name = "renamed"; return nil },
	} {
		if _, _, err := e.UpdateConfig(mutate, func(*dingconfig.Config) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if e.platformFor(sub.Platform) != fake {
			t.Fatal("an unrelated commit recreated the implicit default platform")
		}
	}
}

type replacingPlatform struct {
	syntheticPlatform
	replace func()
}

func (p *replacingPlatform) Prepare(ctx context.Context, out platformapi.Outbound) (platformapi.Outbound, error) {
	if p.replace != nil {
		replace := p.replace
		p.replace = nil
		replace()
	}
	return p.syntheticPlatform.Prepare(ctx, out)
}
func TestPlatformPlanKeepsPreparedInstanceAfterPublication(t *testing.T) {
	e, sub, id := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	e.cfg.Subscriptions[0].Source.Profile = "account"
	e.updateItem(id, func(i *InboxItem) { i.Source.Profile = "account"; i.Message.Profile = "account" })
	original, next := &replacingPlatform{}, &syntheticPlatform{}
	e.platforms[sub.Platform] = original
	if _, err := e.InternalReply(context.Background(), id, "合成配置切换", true, nil); err != nil {
		t.Fatal(err)
	}
	original.replace = func() { e.publishPlatforms(map[string]platformapi.Transport{sub.Platform: next}) }
	if err := e.Approve(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if original.sent() != 1 || next.sent() != 0 {
		t.Fatalf("plan crossed adapter publication: original=%d next=%d", original.sent(), next.sent())
	}
}

func TestPlatformConfigReservesLegacyInstanceIdentity(t *testing.T) {
	registry := platformapi.NewRegistry()
	created := false
	registry.MustRegister(platformapi.Definition{Type: "synthetic", New: func(map[string]any) (platformapi.Transport, error) {
		created = true
		return &syntheticPlatform{}, nil
	}})
	cfg := &dingconfig.Config{Platforms: map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "synthetic"}}}
	if _, err := buildPlatforms(cfg, nil, nil, registry); err == nil || created {
		t.Fatal("a different platform could claim legacy DWS identity and history")
	}
}

func TestPlatformDWSNamedInstanceNormalizesPrimary(t *testing.T) {
	for _, profile := range []string{"corp-primary", "Synthetic primary"} {
		t.Run(strings.ReplaceAll(profile, " ", "-"), func(t *testing.T) {
			e, store, _, _, agent := newProfileIngressFixture(t, profileIngressScenario{kind: "user", profile: profile, collector: "unread", account: "ordinary", wantTrigger: true})
			_, _, err := e.UpdateConfig(func(c *dingconfig.Config) error {
				c.Platforms["work-chat"] = c.Platforms["dingtalkdws"]
				delete(c.Platforms, "dingtalkdws")
				c.Subscriptions[0].Platform = "work-chat"
				return nil
			}, func(*dingconfig.Config) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			e.SetSelfInfo(&platformapi.SelfInfo{OpenID: "different-default-owner"})
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			canonical, err := canonicalProfileTag(ctx, "work-chat", e.dwsAdapterFor("work-chat"), profile)
			if err != nil || canonical != "" {
				t.Fatalf("named DWS canonical profile = %q, %v", canonical, err)
			}
			if _, err := e.PollOnce(ctx); err != nil {
				t.Fatal(err)
			}
			sub := e.Config().Subscriptions[0]
			history := store.LoadMessages(sub.ID, 0, 0, 10)
			if len(history) != 1 || history[0].Platform != "work-chat" || history[0].Profile != "" {
				t.Fatalf("named DWS history lost instance/account: %+v", history)
			}
			flushProfileIngress(t, e, sub)
			waitFor(t, 5*time.Second, func() bool { return agent.promptCount() > 0 && e.roundWorkers.Load() == 0 }, "named DWS message reaches proxy")
			if len(store.ListInbox()) != 1 || e.selfInfoForPlatform("work-chat", profile).OpenID != "owner-open" || e.SelfInfo().OpenID != "different-default-owner" {
				t.Fatal("named DWS identity crossed into the default instance")
			}
		})
	}
}

type syntheticActionsPlatform struct {
	syntheticPlatform
	reactions      []string
	rejectReaction bool
	recallErr      error
}

func (p *syntheticActionsPlatform) PrepareReaction(_ context.Context, _ platformapi.Source, _ platformapi.Message, _ platformapi.Reaction) error {
	if p.rejectReaction {
		return platformapi.ErrUnsupported
	}
	return nil
}
func (p *syntheticActionsPlatform) AddEmoji(_ context.Context, _ platformapi.Source, _ platformapi.Message, emoji string) error {
	p.reactions = append(p.reactions, emoji)
	return nil
}
func (p *syntheticActionsPlatform) RemoveEmoji(context.Context, platformapi.Source, platformapi.Message, string) error {
	return nil
}
func (p *syntheticActionsPlatform) AddTextEmotion(context.Context, platformapi.Source, platformapi.Message, string) error {
	return nil
}
func (p *syntheticActionsPlatform) Recall(context.Context, string, string, string) error {
	return p.recallErr
}
func (*syntheticActionsPlatform) ReactionEmojis() []string { return []string{"CUSTOM_THUMBS_UP"} }

func TestPlatformReactionValidationBeforeAnyWrite(t *testing.T) {
	for _, reject := range []bool{false, true} {
		t.Run(fmt.Sprint(reject), func(t *testing.T) {
			e, sub, id := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
			p := &syntheticActionsPlatform{rejectReaction: reject}
			e.platforms[sub.Platform] = p
			e.cfg.Subscriptions[0].Source.Profile = "synthetic-account"
			e.updateItem(id, func(i *InboxItem) { i.Source.Profile = "synthetic-account" })
			item := e.store.ItemSnapshot(id)
			_, err := e.SubmitActionPlan(context.Background(), id, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{
				{Ref: "reply", Type: ActionTypeReply, Content: "收到"},
				{Ref: "react", Type: ActionTypeReact, AnchorMessageID: "m-a", Emoji: "CUSTOM_THUMBS_UP"},
			}}, ActionPlanAuthorization{})
			if reject {
				if err == nil || p.sent() != 0 || len(p.reactions) != 0 {
					t.Fatalf("rejected plan wrote partially: %v", err)
				}
			} else if err != nil || p.sent() != 1 || len(p.reactions) != 1 || p.reactions[0] != "CUSTOM_THUMBS_UP" {
				t.Fatalf("platform emoji rejected or lost: %v", err)
			}
			if got := triggerReactionEmoji(dingconfig.ReactionEmojiRandom, e.platformReactionEmojis(sub.Platform)); got != "CUSTOM_THUMBS_UP" {
				t.Fatalf("random reaction borrowed another platform's catalog: %q", got)
			}
		})
	}
}

func TestPlatformRecallDoesNotInterpretOtherProtocolText(t *testing.T) {
	e, sub, id := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	e.platforms[sub.Platform] = &syntheticActionsPlatform{recallErr: errors.New("cannot determine whether already recalled")}
	now := time.Now()
	e.updateItem(id, func(i *InboxItem) {
		i.Status = StatusSent
		i.ActionPlan = &ActionPlan{PlanID: "sent-plan", Actions: []Action{{ActionID: "sent-action", ActionRequest: ActionRequest{Type: ActionTypeReply, Content: "原回复"}}}}
		i.ActionAttempts = []ActionAttempt{{PlanID: "sent-plan", ActionID: "sent-action", Type: ActionTypeReply, Status: ActionDeliverySent, SentAt: &now, RemoteMessageID: "remote-1", RemoteConversationID: "cid-1"}}
	})
	action := Action{ActionID: "recall-action", ActionRequest: ActionRequest{Type: ActionTypeRecall, RecallTarget: &RecallTargetRequest{ItemID: id, PlanID: "sent-plan", ActionID: "sent-action"}}, ResolvedRecallMessageID: "remote-1", ResolvedRecallConversationID: "cid-1"}
	owner := recallOwnerForTest(t, e, sub, id, action.ActionID)
	if err := e.sendRecallAction(context.Background(), sub, owner, action); err == nil {
		t.Fatal("ambiguous error text was treated as a successful recall")
	}
	if got := e.store.ItemSnapshot(id).ActionAttempts[0].RecallStatus; got != ActionDeliveryUnknown {
		t.Fatalf("recall state = %q", got)
	}
}
