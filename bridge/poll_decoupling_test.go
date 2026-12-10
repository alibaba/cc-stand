package bridge

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// stubDWSConfig wires a no-op fake dws binary into the config so fixtures
// never touch a real DWS install.
func stubDWSConfig(t *testing.T, cfg *dingconfig.Config) {
	t.Helper()
	dwsBin := filepath.Join(t.TempDir(), "dws")
	if err := os.WriteFile(dwsBin, []byte("#!/bin/sh\necho '{\"success\":true,\"result\":[]}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if cfg.Platforms == nil {
		cfg.Platforms = map[string]dingconfig.PlatformConfig{}
	}
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: map[string]any{"discover_profiles": false, "dws_bin": dwsBin},
	}
}

// fenceFixtureEngine builds an engine with one enabled group subscription and
// default auto-subscribe turned off, for dispatch fence tests.
func fenceFixtureEngine(t *testing.T) (*Engine, dingconfig.SubscriptionConfig) {
	t.Helper()
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	stubDWSConfig(t, cfg)
	sub := dingconfig.SubscriptionConfig{
		ID:           "sub-fence",
		Platform:     "dingtalkdws",
		Source:       dingconfig.SourceConfig{Type: "group", Target: "cid-fence"},
		TriggerScope: "all",
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	engine := NewEngine(cfg, store)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user", OpenID: "self-open", Name: "Self User"})
	engine.SetBatchWindow(time.Hour)
	return engine, cfg.Subscriptions[0]
}

func fenceConversation() platformapi.ConversationMessages {
	return platformapi.ConversationMessages{
		ConversationID: "cid-fence",
		Messages: []platformapi.Message{{
			ID:                  "msg-fence",
			ConversationID:      "cid-fence",
			SenderUserID:        "peer-user",
			Content:             "hello",
			CreateTimeUnixMilli: time.Now().UnixMilli(),
		}},
	}
}

// TestPollCycleDispatchFencedByLiveConfig verifies the dispatch fence: a cycle
// routes on its start-of-cycle snapshot, but before enqueue/proactive side
// effects it must re-read the live subscription. A subscription disabled or
// removed by a concurrent config save produces no agent side effects, while
// the message stays persisted/seen and the cursor converges so it is never
// replayed.
func TestPollCycleDispatchFencedByLiveConfig(t *testing.T) {
	adapter := dingtalkdws.New(map[string]any{"discover_profiles": false})

	t.Run("enabled subscription still dispatches", func(t *testing.T) {
		engine, sub := fenceFixtureEngine(t)
		cycle := engine.beginPollCycle()
		n, err := engine.ingestProfileConversations(context.Background(), cycle, "dingtalkdws", "", adapter, []platformapi.ConversationMessages{fenceConversation()}, downloadOpts{})
		if err != nil || n != 1 {
			t.Fatalf("ingest = %d, %v; want 1, nil", n, err)
		}
		worker := engine.workerFor(sub)
		worker.mu.Lock()
		defer worker.mu.Unlock()
		if len(worker.pendingMsgs) != 1 || worker.pendingMsgs[0].ID != "msg-fence" {
			t.Fatalf("pending = %#v, want msg-fence enqueued", worker.pendingMsgs)
		}
	})

	t.Run("disabled mid-cycle is fenced", func(t *testing.T) {
		engine, sub := fenceFixtureEngine(t)
		cycle := engine.beginPollCycle()
		off := false
		if err := engine.withConfigMutation(func() error {
			for i := range engine.cfg.Subscriptions {
				if engine.cfg.Subscriptions[i].ID == sub.ID {
					engine.cfg.Subscriptions[i].Enabled = &off
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		n, err := engine.ingestProfileConversations(context.Background(), cycle, "dingtalkdws", "", adapter, []platformapi.ConversationMessages{fenceConversation()}, downloadOpts{})
		if err != nil || n != 1 {
			t.Fatalf("ingest = %d, %v; want the message consumed (count 1) even though dispatch is fenced", n, err)
		}
		worker := engine.workerFor(sub)
		worker.mu.Lock()
		pending := len(worker.pendingMsgs)
		worker.mu.Unlock()
		if pending != 0 {
			t.Fatalf("pending = %d, want no dispatch for subscription disabled mid-cycle", pending)
		}
		if cursor := engine.store.PollCursor(sub.ID); cursor.MessageID != "msg-fence" {
			t.Fatalf("poll cursor = %#v, want advanced past the fenced message so it is never reprocessed", cursor)
		}
		if !engine.store.Seen(sub.ID, "msg-fence") {
			t.Fatal("fenced message must stay seen so the next cycle does not replay it")
		}
	})

	t.Run("removed mid-cycle is fenced", func(t *testing.T) {
		engine, sub := fenceFixtureEngine(t)
		cycle := engine.beginPollCycle()
		if err := engine.withConfigMutation(func() error {
			engine.cfg.Subscriptions = nil
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		n, err := engine.ingestProfileConversations(context.Background(), cycle, "dingtalkdws", "", adapter, []platformapi.ConversationMessages{fenceConversation()}, downloadOpts{})
		if err != nil || n != 1 {
			t.Fatalf("ingest = %d, %v; want the message consumed (count 1) even though dispatch is fenced", n, err)
		}
		worker := engine.workerFor(sub)
		worker.mu.Lock()
		defer worker.mu.Unlock()
		if len(worker.pendingMsgs) != 0 {
			t.Fatalf("pending = %#v, want no dispatch for subscription removed mid-cycle", worker.pendingMsgs)
		}
	})
}

// defaultDiscoveryFixture builds an engine with default direct auto-subscribe
// enabled and no subscriptions, for the discovery hard-boundary tests.
func defaultDiscoveryFixture(t *testing.T) *Engine {
	t.Helper()
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = true
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	stubDWSConfig(t, cfg)
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	engine := NewEngine(cfg, store)
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user", OpenID: "self-open", Name: "Self User"})
	engine.SetBatchWindow(time.Hour)
	return engine
}

func defaultDiscoveryConversation() platformapi.ActiveConversation {
	return platformapi.ActiveConversation{
		ID:    "cid-auto",
		Title: "自动订阅联系人",
		Source: dingconfig.SourceConfig{
			Type:           "user",
			TargetOpenID:   "peer-open",
			ConversationID: "cid-auto",
		},
		UnreadCount: 1,
		LastMessage: platformapi.Message{ID: "m-auto", SenderOpenID: "peer-open", Content: "hi", CreateTimeUnixMilli: time.Now().UnixMilli()},
	}
}

// TestDefaultDiscoveryFencedByLiveRule pins the old-poll hard boundary from
// the review: when a concurrent save flips
// runtime.default_subscriptions.direct.enabled from true to false while the
// unread fetch is in flight, the stale unread result must not create a
// subscription, must not write config or leave a workspace behind, and must
// not enqueue.
func TestDefaultDiscoveryFencedByLiveRule(t *testing.T) {
	engine := defaultDiscoveryFixture(t)
	saves := 0
	engine.SetConfigSaver(func(*dingconfig.Config) error { saves++; return nil })
	var events []string
	var mu sync.Mutex
	engine.SetBroadcast(func(event string, _ any) {
		mu.Lock()
		events = append(events, event)
		mu.Unlock()
	})

	// Cycle snapshot taken while the rule is still enabled.
	cycle := engine.beginPollCycle()

	// Concurrent save disables direct auto-subscribe before the stale unread
	// result is applied.
	if err := engine.withConfigMutation(func() error {
		engine.cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	n, err := engine.applyDefaultSubscriptionConversationsWithIngest(context.Background(), cycle, []platformapi.ActiveConversation{defaultDiscoveryConversation()}, true, false)
	if err != nil {
		t.Fatalf("apply error = %v, want the fenced candidate dropped without error", err)
	}
	if n != 0 {
		t.Fatalf("committed %d subscriptions after the live rule was disabled, want 0", n)
	}
	if len(engine.Config().Subscriptions) != 0 {
		t.Fatalf("live config gained %d subscriptions despite the disabled rule", len(engine.Config().Subscriptions))
	}
	if saves != 0 {
		t.Fatalf("config saved %d times for a fenced discovery, want 0", saves)
	}
	mu.Lock()
	broadcasts := len(events)
	mu.Unlock()
	if broadcasts != 0 {
		t.Fatalf("broadcast %d events for a fenced discovery, want 0", broadcasts)
	}
	newID := deriveSubscriptionID(defaultDiscoveryConversation().Source)
	if _, err := os.Stat(ProxyWorkDir(engine.Config().Runtime.DataDir, newID)); !os.IsNotExist(err) {
		t.Fatalf("fenced discovery left a workspace behind, stat err=%v", err)
	}
	if engine.store.HasMessages(newID) || engine.store.Seen(newID, "m-auto") {
		t.Fatal("fenced discovery must not persist messages or seen state")
	}
	if cursor := engine.store.PollCursor(newID); cursor.TimestampUnixMilli != 0 {
		t.Fatalf("fenced discovery advanced a cursor: %#v", cursor)
	}
	worker := engine.workerFor(dingconfig.SubscriptionConfig{ID: newID})
	worker.mu.Lock()
	pending := len(worker.pendingMsgs)
	worker.mu.Unlock()
	if pending != 0 {
		t.Fatalf("pending = %d, want no enqueue for a fenced discovery", pending)
	}
}

// TestPollCycleConfigSaveFailureZeroDivergence verifies persist-before-publish:
// when the narrow increment save fails, the live config, broadcasts, store
// cursors and workspaces must stay exactly where they were, and the cycle
// reports the error instead of forking a memory-ahead-of-disk state.
func TestPollCycleConfigSaveFailureZeroDivergence(t *testing.T) {
	conv := defaultDiscoveryConversation()

	t.Run("save failure rolls back", func(t *testing.T) {
		engine := defaultDiscoveryFixture(t)
		saveErr := errors.New("disk on fire")
		engine.SetConfigSaver(func(*dingconfig.Config) error { return saveErr })
		var events []string
		var mu sync.Mutex
		engine.SetBroadcast(func(event string, _ any) {
			mu.Lock()
			events = append(events, event)
			mu.Unlock()
		})

		cycle := engine.beginPollCycle()
		_, err := engine.applyDefaultSubscriptionConversationsWithIngest(context.Background(), cycle, []platformapi.ActiveConversation{conv}, false, false)
		if err == nil {
			t.Fatal("expected the failed save to surface as an error, got nil")
		}
		if len(engine.Config().Subscriptions) != 0 {
			t.Fatalf("live config gained subscriptions despite the failed save")
		}
		mu.Lock()
		broadcasts := len(events)
		mu.Unlock()
		if broadcasts != 0 {
			t.Fatalf("broadcast %d events despite the failed save, want zero", broadcasts)
		}
		newID := deriveSubscriptionID(conv.Source)
		if _, statErr := os.Stat(ProxyWorkDir(engine.Config().Runtime.DataDir, newID)); !os.IsNotExist(statErr) {
			t.Fatalf("failed commit left a workspace behind, stat err=%v", statErr)
		}
		if cursor := engine.store.PollCursor(newID); cursor.TimestampUnixMilli != 0 {
			t.Fatalf("poll cursor for uncommitted subscription = %#v, want untouched", cursor)
		}
		if engine.store.HasMessages(newID) {
			t.Fatal("messages persisted for a subscription whose config commit failed")
		}
	})

	t.Run("control: successful save publishes once", func(t *testing.T) {
		engine := defaultDiscoveryFixture(t)
		saves := 0
		engine.SetConfigSaver(func(*dingconfig.Config) error { saves++; return nil })
		var events []string
		var mu sync.Mutex
		engine.SetBroadcast(func(event string, _ any) {
			mu.Lock()
			events = append(events, event)
			mu.Unlock()
		})
		cycle := engine.beginPollCycle()
		n, err := engine.applyDefaultSubscriptionConversationsWithIngest(context.Background(), cycle, []platformapi.ActiveConversation{conv}, false, false)
		if err != nil || n != 1 {
			t.Fatalf("apply = %d, %v; want 1, nil", n, err)
		}
		if saves != 1 {
			t.Fatalf("saves = %d, want exactly 1", saves)
		}
		mu.Lock()
		joined := strings.Join(events, ",")
		mu.Unlock()
		if !strings.Contains(joined, "subscriptions_changed") || !strings.Contains(joined, "config_changed") {
			t.Fatalf("broadcast events = %q, want subscriptions_changed and config_changed", joined)
		}
		newID := deriveSubscriptionID(conv.Source)
		if _, ok := engine.subscription(newID); !ok {
			t.Fatal("committed subscription not visible in live config")
		}
	})
}

// TestPollCycleLearnConversationIDNeverOverridesUserValue pins the narrow
// increment merge rule: a learned conversation ID only fills subscriptions
// whose live value is still empty. A value the user saved concurrently always
// wins.
func TestPollCycleLearnConversationIDNeverOverridesUserValue(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{
		{ID: "sub-a", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "user", TargetOpenID: "peer-a"}},
		{ID: "sub-b", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "user", TargetOpenID: "peer-b"}},
	}
	stubDWSConfig(t, cfg)
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	store.AppendMessages("sub-a", []platformapi.Message{{ID: "m1", ConversationID: "cid-learned-a"}})
	store.AppendMessages("sub-b", []platformapi.Message{{ID: "m2", ConversationID: "cid-learned-b"}})
	engine := NewEngine(cfg, store)
	engine.SetConfigSaver(func(*dingconfig.Config) error { return nil })

	// The user concurrently fills sub-b before the cycle commits its discovery.
	if err := engine.withConfigMutation(func() error {
		for i := range engine.cfg.Subscriptions {
			if engine.cfg.Subscriptions[i].ID == "sub-b" {
				engine.cfg.Subscriptions[i].Source.ConversationID = "user-set"
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	cycle := engine.beginPollCycle()
	if err := engine.learnConversationIDsFromCache(context.Background(), cycle); err != nil {
		t.Fatalf("learn conversation IDs: %v", err)
	}
	byID := map[string]dingconfig.SubscriptionConfig{}
	for _, sub := range engine.Config().Subscriptions {
		byID[sub.ID] = sub
	}
	if got := byID["sub-a"].Source.ConversationID; got != "cid-learned-a" {
		t.Fatalf("sub-a conversation = %q, want learned cid-learned-a", got)
	}
	if got := byID["sub-b"].Source.ConversationID; got != "user-set" {
		t.Fatalf("sub-b conversation = %q, want the user value to win over the learned one", got)
	}
}

// TestPollCycleQuietCommitSkipsSaveAndBroadcast verifies a cycle with no
// discoveries neither saves nor broadcasts.
func TestPollCycleQuietCommitSkipsSaveAndBroadcast(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:       "sub-quiet",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "user", TargetOpenID: "peer-open", ConversationID: "cid-known"},
	}}
	stubDWSConfig(t, cfg)
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	saves := 0
	engine.SetConfigSaver(func(*dingconfig.Config) error { saves++; return nil })
	var events []string
	var mu sync.Mutex
	engine.SetBroadcast(func(event string, _ any) {
		mu.Lock()
		events = append(events, event)
		mu.Unlock()
	})

	cycle := engine.beginPollCycle()
	if err := engine.learnConversationIDsFromCache(context.Background(), cycle); err != nil {
		t.Fatalf("learn conversation IDs: %v", err)
	}
	if saves != 0 {
		t.Fatalf("quiet cycle saved %d times, want 0", saves)
	}
	mu.Lock()
	broadcasts := len(events)
	mu.Unlock()
	if broadcasts != 0 {
		t.Fatalf("quiet cycle broadcast %d events, want 0", broadcasts)
	}
}

// TestPollOnceSerializesWithConfigWrites runs PollOnce cycles against
// concurrent config mutations and asserts no lost updates and no data races
// (meaningful under -race).
func TestPollOnceSerializesWithConfigWrites(t *testing.T) {
	dir := t.TempDir()
	// Stub DWS binary: the race fixture must never reach a real DWS install.
	dwsBin := filepath.Join(dir, "dws")
	if err := os.WriteFile(dwsBin, []byte("#!/bin/sh\necho '{\"success\":true,\"result\":[]}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: map[string]any{"discover_profiles": false, "dws_bin": dwsBin},
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:       "sub-race",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "group", Target: "cid-race"},
	}}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	engine.SetConfigSaver(func(*dingconfig.Config) error { return nil })
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user", OpenID: "self-open", Name: "Self User"})

	base := engine.runtimeConfigSnapshot().ListenInterval
	stop := make(chan struct{})
	var writers sync.WaitGroup
	writers.Add(1)
	go func() {
		defer writers.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if err := engine.withConfigMutation(func() error {
				engine.cfg.Runtime.ListenInterval += time.Millisecond
				return nil
			}); err != nil {
				t.Errorf("withConfigMutation: %v", err)
				return
			}
		}
	}()
	for i := 0; i < 3; i++ {
		if _, err := engine.PollOnce(context.Background()); err != nil {
			t.Fatalf("PollOnce #%d error = %v", i, err)
		}
	}
	close(stop)
	writers.Wait()
	if got := engine.runtimeConfigSnapshot().ListenInterval; got <= base {
		t.Fatalf("ListenInterval = %s, want concurrent increments preserved", got)
	}
}
