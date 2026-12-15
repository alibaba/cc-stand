package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

type subscriptionSyncPlatform struct {
	syntheticPlatform
	requests []platformapi.ReadRequest
	read     func(context.Context, platformapi.ReadRequest, func(platformapi.ReadPage) error) (platformapi.ReadResult, error)
	download func(context.Context) error
}

func (p *subscriptionSyncPlatform) Read(ctx context.Context, req platformapi.ReadRequest, consume func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
	p.mu.Lock()
	p.requests = append(p.requests, req)
	p.mu.Unlock()
	if p.read != nil {
		return p.read(ctx, req, consume)
	}
	return platformapi.ReadResult{Complete: true}, nil
}

func (p *subscriptionSyncPlatform) DownloadMedia(ctx context.Context, _ platformapi.Message, _, _ string) error {
	if p.download != nil {
		return p.download(ctx)
	}
	return platformapi.ErrUnsupported
}

func (p *subscriptionSyncPlatform) readRequests() []platformapi.ReadRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]platformapi.ReadRequest(nil), p.requests...)
}

func newSubscriptionSyncTestEngine(t *testing.T, fake *subscriptionSyncPlatform, enabled bool) (*Engine, dingconfig.SubscriptionConfig) {
	t.Helper()
	registry := platformapi.NewRegistry()
	registry.MustRegister(platformapi.Definition{Type: "synthetic-sync", New: func(map[string]any) (platformapi.Transport, error) {
		return fake, nil
	}})
	var agentCalls atomic.Int64
	agents := agentruntime.NewRegistry()
	agents.MustRegister(agentruntime.Definition{Type: "sync-no-agent", New: func(map[string]any) (agentruntime.Agent, error) {
		agentCalls.Add(1)
		return nil, errors.New("cache sync must not create an Agent")
	}})
	sub := dingconfig.SubscriptionConfig{
		Platform: "sync", Enabled: &enabled, ProxyAgent: "subscription_proxy",
		Source:       dingconfig.SourceConfig{Type: "group", Target: "synthetic-room", Profile: "corp-a"},
		TriggerScope: "all", SendPolicy: dingconfig.SendPolicyAuto,
	}
	sub.ID = derivePlatformSubscriptionID(sub.Platform, sub.Source)
	cfg := &dingconfig.Config{
		Runtime:       dingconfig.RuntimeConfig{DataDir: t.TempDir(), ListenInterval: time.Second},
		Platforms:     map[string]dingconfig.PlatformConfig{"sync": {Type: "synthetic-sync"}},
		Agents:        map[string]dingconfig.AgentConfig{"subscription_proxy": {Type: "sync-no-agent"}, "execution": {Type: "sync-no-agent"}},
		Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	store, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := OpenEngine(cfg, store, "", registry, agents)
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		drainEngine(engine)
		_ = store.Close()
		if agentCalls.Load() != 0 || fake.sent() != 0 {
			t.Errorf("cache sync caused Agent/send calls: agents=%d sent=%d", agentCalls.Load(), fake.sent())
		}
	})
	return engine, engine.Config().Subscriptions[0]
}

func TestSyncSubscriptionMessagesForcesCacheOnlyRefresh(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		name := "enabled"
		if !enabled {
			name = "paused"
		}
		t.Run(name, func(t *testing.T) {
			fake := &subscriptionSyncPlatform{}
			engine, sub := newSubscriptionSyncTestEngine(t, fake, enabled)
			now := time.Now().Truncate(time.Millisecond)
			cached := platformapi.Message{ID: "cached", Content: "合成缓存消息", CreateTimeUnixMilli: now.Add(-3 * time.Minute).UnixMilli()}
			if _, err := engine.store.PersistMessages(sub.ID, []platformapi.Message{cached}, cached.CreateTimeUnixMilli); err != nil {
				t.Fatal(err)
			}
			if enabled {
				if issue := engine.EnsureSync(t.Context(), sub); issue != nil || len(fake.readRequests()) != 0 {
					t.Fatalf("EnsureSync lost its cache fast path: issue=%+v requests=%v", issue, fake.readRequests())
				}
			}
			otherProfile := sub
			otherProfile.Source.Profile = "corp-b"
			otherProfile.ID = derivePlatformSubscriptionID(sub.Platform, otherProfile.Source)
			otherSource := sub
			otherSource.Source.Target = "other-synthetic-room"
			otherSource.ID = derivePlatformSubscriptionID(sub.Platform, otherSource.Source)
			otherInstance := sub
			otherInstance.Platform = "other-sync"
			otherInstance.ID = derivePlatformSubscriptionID(otherInstance.Platform, otherInstance.Source)
			otherFake := &subscriptionSyncPlatform{}
			engine.pollMu.Lock()
			engine.cfg.Subscriptions = append(engine.cfg.Subscriptions, otherProfile, otherSource, otherInstance)
			engine.pollMu.Unlock()
			engine.platformsMu.Lock()
			engine.platforms[otherInstance.Platform] = otherFake
			engine.platformsMu.Unlock()
			for _, other := range []dingconfig.SubscriptionConfig{otherProfile, otherSource, otherInstance} {
				if _, err := engine.store.PersistMessages(other.ID, []platformapi.Message{cached}, cached.CreateTimeUnixMilli); err != nil {
					t.Fatal(err)
				}
			}
			if err := engine.store.MarkSeen(sub.ID, cached.ID); err != nil {
				t.Fatal(err)
			}
			if err := engine.store.SetPollCursor(sub.ID, pollCursorForMessage(cached)); err != nil {
				t.Fatal(err)
			}
			coverage := now.Add(-4 * time.Minute).UnixMilli()
			if err := engine.store.SetConversationScanCursor(sub.ID, coverage); err != nil {
				t.Fatal(err)
			}
			before := engine.store.Snapshot()
			newest := platformapi.Message{ID: "newest", Profile: sub.Source.Profile, Content: "请执行合成任务", CreateTimeUnixMilli: now.Add(-time.Minute).UnixMilli()}
			older := platformapi.Message{ID: "older", Profile: sub.Source.Profile, Content: "合成历史消息", CreateTimeUnixMilli: now.Add(-2 * time.Minute).UnixMilli()}
			fake.read = func(_ context.Context, req platformapi.ReadRequest, consume func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
				if len(fake.readRequests()) == 3 {
					return platformapi.ReadResult{Complete: true}, nil
				}
				// Deliberately unsorted: the sync cursor must use the maximum time.
				err := consume(platformapi.ReadPage{Messages: []platformapi.Message{newest, older, cached}, CoveredThrough: req.Through})
				return platformapi.ReadResult{Complete: err == nil}, err
			}
			var events []string
			engine.SetBroadcast(func(event string, payload any) {
				events = append(events, event)
				if event != "messages_synced" {
					t.Errorf("unexpected cache event %q", event)
					return
				}
				data := payload.(map[string]any)
				if data["subscription_id"] != sub.ID || data["count"] != 2 || len(engine.store.LoadMessages(sub.ID, 0, 0, 10)) != 3 {
					t.Errorf("event preceded durable cache commit or had wrong scope: %v", data)
				}
			})
			// Cache refresh must not wait for an unrelated global poll cycle.
			engine.pollCycleMu.Lock()
			defer engine.pollCycleMu.Unlock()
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			for i, want := range []int{2, 0, 0} {
				if n, err := engine.SyncSubscriptionMessages(ctx, sub.ID); err != nil || n != want {
					t.Fatalf("refresh %d = %d, %v, want %d", i, n, err, want)
				}
			}
			requests := fake.readRequests()
			if len(requests) != 3 || len(otherFake.readRequests()) != 0 {
				t.Fatalf("refresh did not stay on the current adapter: requests=%v other=%v", requests, otherFake.readRequests())
			}
			for _, req := range requests {
				if req.Source != sub.Source || req.From.UnixMilli() != coverage {
					t.Fatalf("wrong source/profile or coverage: %+v", req)
				}
			}
			if got := engine.store.SyncCursor(sub.ID); got != newest.CreateTimeUnixMilli {
				t.Fatalf("sync cursor = %d, want maximum %d", got, newest.CreateTimeUnixMilli)
			}
			for _, msg := range engine.store.LoadMessages(sub.ID, 0, 0, 10) {
				if msg.ID != cached.ID && (msg.Platform != sub.Platform || msg.Profile != sub.Source.Profile) {
					t.Fatalf("lost message namespace: %+v", msg)
				}
			}
			for _, other := range []dingconfig.SubscriptionConfig{otherProfile, otherSource, otherInstance} {
				if got := engine.store.LoadMessages(other.ID, 0, 0, 10); !reflect.DeepEqual(got, []platformapi.Message{cached}) || engine.store.SyncCursor(other.ID) != cached.CreateTimeUnixMilli {
					t.Fatalf("refresh changed unrelated subscription %q", other.ID)
				}
			}
			if after := engine.store.Snapshot(); !reflect.DeepEqual(before, after) {
				t.Fatal("cache refresh changed Inbox, Seen, processing cursors, sessions or memory state")
			}
			engine.mu.Lock()
			workers, runtimes := len(engine.workers), len(engine.runtimes)
			engine.mu.Unlock()
			if workers != 0 || runtimes != 0 || !reflect.DeepEqual(events, []string{"messages_synced"}) {
				t.Fatalf("unexpected workers/runtimes/events: %d/%d/%v", workers, runtimes, events)
			}
		})
	}
}

func TestSyncSubscriptionMessagesLeavesUnseenMessageForExactlyOneNormalPollRound(t *testing.T) {
	ctx := t.Context()
	now := time.Now().Truncate(time.Millisecond)
	msg := platformapi.Message{
		ID: "sync-then-poll", OpenMessageID: "synthetic-remote-message", ConversationID: "synthetic-room",
		Profile: "corp-a", Sender: "peer", SenderOpenID: "synthetic-peer", Content: "请生成草稿",
		CreateTimeUnixMilli: now.Add(-time.Second).UnixMilli(),
	}
	fake := &subscriptionSyncPlatform{syntheticPlatform: syntheticPlatform{owner: "synthetic-owner", message: msg}}
	fake.read = fake.syntheticPlatform.Read
	platforms := platformapi.NewRegistry()
	platforms.MustRegister(platformapi.Definition{Type: "synthetic-sync-poll", New: func(map[string]any) (platformapi.Transport, error) {
		return fake, nil
	}})
	var engine *Engine
	proxy := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string {
		ids := engine.activeProxyItemIDs()
		if len(ids) != 1 {
			return "expected one active synthetic round"
		}
		if _, err := engine.InternalReply(ctx, ids[0], "已处理这条合成消息", true, nil); err != nil {
			return err.Error()
		}
		return "草稿已保存"
	}}}}
	var agentCalls atomic.Int64
	agents := agentruntime.NewRegistry()
	agents.MustRegister(agentruntime.Definition{Type: "sync-poll-proxy", New: func(map[string]any) (agentruntime.Agent, error) {
		agentCalls.Add(1)
		return proxy, nil
	}})
	sub := dingconfig.SubscriptionConfig{
		ID: "synthetic-sync-poll", Platform: "sync", ProxyAgent: "subscription_proxy",
		Source:       dingconfig.SourceConfig{Type: "group", Target: msg.ConversationID, Profile: msg.Profile},
		TriggerScope: "others", TriggerKeywords: []string{"请"}, SendPolicy: dingconfig.SendPolicyApproval,
	}
	cfg := &dingconfig.Config{
		Runtime:       dingconfig.RuntimeConfig{DataDir: t.TempDir(), ListenInterval: time.Second},
		Platforms:     map[string]dingconfig.PlatformConfig{"sync": {Type: "synthetic-sync-poll"}},
		Agents:        map[string]dingconfig.AgentConfig{"subscription_proxy": {Type: "sync-poll-proxy"}, "execution": {Type: "sync-poll-proxy"}},
		Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	store, err := NewStore(cfg.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	engine, err = OpenEngine(cfg, store, "", platforms, agents)
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	engine.SetBatchWindow(time.Millisecond)
	engine.pollNow = func() time.Time { return now }
	t.Cleanup(func() { drainEngine(engine); _ = store.Close() })
	sub = engine.Config().Subscriptions[0]
	before := store.Snapshot()
	if n, err := engine.SyncSubscriptionMessages(ctx, sub.ID); err != nil || n != 1 {
		t.Fatalf("manual sync = %d, %v, want one cached message", n, err)
	}
	cached := store.LoadMessages(sub.ID, 0, 0, 10)
	if len(cached) != 1 || cached[0].ID != msg.ID || store.SyncCursor(sub.ID) != msg.CreateTimeUnixMilli {
		t.Fatalf("manual sync did not persist the unseen message: %+v", cached)
	}
	if len(store.ListInbox()) != 0 || agentCalls.Load() != 0 || proxy.promptCount() != 0 || fake.sent() != 0 {
		t.Fatal("manual sync created processing or delivery work")
	}
	if store.Seen(sub.ID, msg.ID) || store.PollCursor(sub.ID) != (PollCursor{}) || store.ConversationScanCursor(sub.ID) != 0 || !reflect.DeepEqual(before, store.Snapshot()) {
		t.Fatal("manual sync advanced ingestion state")
	}
	if n, err := engine.PollOnce(ctx); err != nil || n != 1 {
		t.Fatalf("first normal poll = %d, %v, want one processed message", n, err)
	}
	waitFor(t, roundTestTimeout, func() bool {
		items := store.ListInboxForSubscriptionFor(sub.ID, InboxReadPurposeGuard)
		return len(items) == 1 && items[0].Status == StatusDraft && engine.roundWorkers.Load() == 0
	}, "cached message to reach a completed proxy draft")
	items := store.ListInboxForSubscriptionFor(sub.ID, InboxReadPurposeGuard)
	item := items[0]
	if item.Message.ID != msg.ID || len(item.Messages) != 1 || item.Messages[0].ID != msg.ID {
		t.Fatalf("normal poll processed a different message: %+v", item)
	}
	if !store.Seen(sub.ID, msg.ID) || store.PollCursor(sub.ID) != pollCursorForMessage(msg) || store.ConversationScanCursor(sub.ID) != now.UnixMilli() {
		t.Fatal("normal poll did not commit ingestion progress")
	}
	if agentCalls.Load() != 1 || proxy.promptCount() != 1 || fake.sent() != 0 {
		t.Fatalf("first round: agents=%d turns=%d sends=%d", agentCalls.Load(), proxy.promptCount(), fake.sent())
	}
	now = now.Add(conversationScanMinInterval + time.Second)
	if n, err := engine.PollOnce(ctx); err != nil || n != 0 {
		t.Fatalf("forced normal poll replayed the cached message: %d, %v", n, err)
	}
	requests := fake.readRequests()
	if len(requests) != 3 || requests[2].From.UnixMilli() > msg.CreateTimeUnixMilli || requests[2].Through.UnixMilli() < msg.CreateTimeUnixMilli || store.ConversationScanCursor(sub.ID) != now.UnixMilli() {
		t.Fatalf("second normal poll did not reread the duplicate message: %+v", requests)
	}
	drainEngine(engine)
	items = store.ListInboxForSubscriptionFor(sub.ID, InboxReadPurposeGuard)
	if len(store.ListInbox()) != 1 || len(items) != 1 || items[0].ID != item.ID || items[0].Status != StatusDraft || len(items[0].Messages) != 1 || items[0].Messages[0].ID != msg.ID || agentCalls.Load() != 1 || proxy.promptCount() != 1 || fake.sent() != 0 {
		t.Fatalf("duplicate processing: inbox=%+v agents=%d turns=%d sends=%d", items, agentCalls.Load(), proxy.promptCount(), fake.sent())
	}
}

func TestSyncSubscriptionMessagesLookupFailures(t *testing.T) {
	fake := &subscriptionSyncPlatform{}
	engine, sub := newSubscriptionSyncTestEngine(t, fake, true)
	if n, err := engine.SyncSubscriptionMessages(t.Context(), "unknown"); n != 0 || err == nil {
		t.Fatalf("unknown subscription = %d, %v", n, err)
	}
	engine.platformsMu.Lock()
	delete(engine.platforms, sub.Platform)
	engine.platformsMu.Unlock()
	if n, err := engine.SyncSubscriptionMessages(t.Context(), sub.ID); n != 0 || err == nil || !strings.Contains(err.Error(), "not available") {
		t.Fatalf("unavailable platform = %d, %v", n, err)
	}
	if len(fake.readRequests()) != 0 || engine.store.HasMessages(sub.ID) {
		t.Fatal("lookup failure read or wrote messages")
	}
}

func TestSubscriptionMessagesSyncAPI(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		name := "enabled"
		if !enabled {
			name = "paused"
		}
		t.Run(name, func(t *testing.T) {
			fake := &subscriptionSyncPlatform{}
			engine, sub := newSubscriptionSyncTestEngine(t, fake, enabled)
			server := mustNewServer(t, "", engine.Config(), engine)
			cached := platformapi.Message{ID: "cached", CreateTimeUnixMilli: time.Now().Add(-time.Minute).UnixMilli()}
			if _, err := engine.store.PersistMessages(sub.ID, []platformapi.Message{cached}, cached.CreateTimeUnixMilli); err != nil {
				t.Fatal(err)
			}
			var requests atomic.Int64
			fake.read = func(ctx context.Context, req platformapi.ReadRequest, consume func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > 2*time.Minute || time.Until(deadline) < 110*time.Second {
					t.Errorf("missing request-derived two-minute budget: %v, %v", deadline, ok)
				}
				if requests.Add(1) > 1 {
					return platformapi.ReadResult{Complete: true}, nil
				}
				err := consume(platformapi.ReadPage{Messages: []platformapi.Message{{ID: "fresh", Profile: req.Source.Profile, Content: "合成消息", CreateTimeUnixMilli: cached.CreateTimeUnixMilli + 1}}})
				return platformapi.ReadResult{Complete: err == nil}, err
			}
			before := engine.store.Snapshot()
			for _, want := range []int{1, 0} {
				req := httptest.NewRequest(http.MethodPost, "/api/subscriptions/"+sub.ID+"/messages/sync", nil)
				rec := httptest.NewRecorder()
				server.Handler().ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
				}
				var body struct {
					SubscriptionID string `json:"subscription_id"`
					NewMessages    int    `json:"new_messages"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.SubscriptionID != sub.ID || body.NewMessages != want {
					t.Fatalf("response=%s decode error=%v, want new_messages=%d", rec.Body.String(), err, want)
				}
			}
			if requests.Load() != 2 || !reflect.DeepEqual(before, engine.store.Snapshot()) {
				t.Fatal("manual cache pull did not force reads or changed ingestion state")
			}
			server.daemonMu.Lock()
			running := server.daemonCancel != nil
			server.daemonMu.Unlock()
			if running {
				t.Fatal("manual cache pull started the daemon")
			}
		})
	}
}

func TestSubscriptionMessagesSyncAPIGuards(t *testing.T) {
	fake := &subscriptionSyncPlatform{}
	engine, sub := newSubscriptionSyncTestEngine(t, fake, true)
	server := mustNewServer(t, "", engine.Config(), engine)
	for _, tc := range []struct {
		name, method, id, header string
		want                     int
	}{
		{"get", http.MethodGet, sub.ID, "", http.StatusMethodNotAllowed},
		{"get_unknown", http.MethodGet, "unknown", ProxySubscriptionHeader, http.StatusMethodNotAllowed},
		{"unknown", http.MethodPost, "unknown", "", http.StatusNotFound},
		{"proxy", http.MethodPost, sub.ID, ProxySubscriptionHeader, http.StatusForbidden},
		{"capability", http.MethodPost, sub.ID, ProxyTurnCapabilityHeader, http.StatusForbidden},
		{"unauthorized_unknown", http.MethodPost, "unknown", ProxySubscriptionHeader, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			beforeReads := len(fake.readRequests())
			req := httptest.NewRequest(tc.method, "/api/subscriptions/"+tc.id+"/messages/sync", nil)
			if tc.header != "" {
				req.Header.Set(tc.header, "synthetic-proxy")
			}
			rec := httptest.NewRecorder()
			server.Handler().ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status=%d body=%s, want %d", rec.Code, rec.Body.String(), tc.want)
			}
			if got := len(fake.readRequests()); got != beforeReads {
				t.Fatalf("rejected request fetched messages: reads=%d, want %d", got, beforeReads)
			}
		})
	}
	server.ownerControlToken = strings.Repeat("o", 32)
	installMissionTestTurn(t, engine, sub.ID, "synthetic-active-item")
	for _, tc := range []struct {
		name, remote, token, origin string
		want                        int
	}{
		{"active_proxy_headerless", "127.0.0.1:1234", "", "", http.StatusForbidden},
		{"owner_invalid_token", "127.0.0.1:1234", strings.Repeat("x", 32), "", http.StatusForbidden},
		{"owner_valid_token_remote", "192.0.2.1:1234", server.ownerControlToken, "", http.StatusForbidden},
		{"owner_valid_token_local", "127.0.0.1:1234", server.ownerControlToken, "", http.StatusOK},
		{"same_origin_browser", "127.0.0.1:1234", "", "http://127.0.0.1:8420", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			beforeReads := len(fake.readRequests())
			req := httptest.NewRequest(http.MethodPost, "/api/subscriptions/"+sub.ID+"/messages/sync", nil)
			req.RemoteAddr = tc.remote
			req.Host = "127.0.0.1:8420"
			if tc.token != "" {
				req.Header.Set(OwnerControlTokenHeader, tc.token)
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			rec := httptest.NewRecorder()
			server.Handler().ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status=%d body=%s, want %d", rec.Code, rec.Body.String(), tc.want)
			}
			wantReads := beforeReads
			if tc.want == http.StatusOK {
				wantReads++
			}
			if got := len(fake.readRequests()); got != wantReads {
				t.Fatalf("read calls=%d, want %d", got, wantReads)
			}
		})
	}
	if len(fake.readRequests()) != 2 || engine.store.HasMessages(sub.ID) {
		t.Fatal("a rejected mutation fetched messages or an empty fetch changed the cache")
	}
}

func TestSubscriptionMessagesSyncAPIFailuresAreNotSuccess(t *testing.T) {
	for _, scenario := range []string{"fetch", "partial_fetch", "cancel_before", "cancel_fetch", "cancel_empty", "cancel_media", "deadline", "persist", "platform_unavailable"} {
		t.Run(scenario, func(t *testing.T) {
			fake := &subscriptionSyncPlatform{}
			engine, sub := newSubscriptionSyncTestEngine(t, fake, true)
			server := mustNewServer(t, "", engine.Config(), engine)
			cached := platformapi.Message{ID: "cached", CreateTimeUnixMilli: time.Now().Add(-time.Minute).UnixMilli()}
			if _, err := engine.store.PersistMessages(sub.ID, []platformapi.Message{cached}, cached.CreateTimeUnixMilli); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if scenario == "deadline" {
				ctx, cancel = context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
				defer cancel()
			}
			if scenario == "cancel_before" {
				cancel()
			}
			if scenario == "persist" {
				if err := os.Mkdir(engine.store.msgPath(sub.ID)+".tmp", 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "platform_unavailable" {
				engine.platformsMu.Lock()
				delete(engine.platforms, sub.Platform)
				engine.platformsMu.Unlock()
			}
			fake.download = func(ctx context.Context) error {
				cancel()
				return ctx.Err()
			}
			fake.read = func(_ context.Context, req platformapi.ReadRequest, consume func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
				failure := errors.New(`TOKEN_VERIFIED_FAILED token=synthetic-secret {"content":"synthetic-private-payload"}`)
				if scenario == "fetch" {
					return platformapi.ReadResult{}, failure
				}
				if scenario == "cancel_fetch" || scenario == "cancel_empty" {
					cancel()
				}
				if scenario == "cancel_empty" {
					return platformapi.ReadResult{Complete: true}, nil
				}
				msg := platformapi.Message{ID: "fresh", Profile: req.Source.Profile, CreateTimeUnixMilli: cached.CreateTimeUnixMilli + 1}
				if scenario == "cancel_media" {
					msg.Attachments = []platformapi.Attachment{{Kind: "image", ResourceID: "synthetic-image"}}
				}
				if err := consume(platformapi.ReadPage{Messages: []platformapi.Message{msg}}); err != nil {
					return platformapi.ReadResult{}, err
				}
				if scenario == "partial_fetch" {
					return platformapi.ReadResult{}, failure
				}
				return platformapi.ReadResult{Complete: true}, nil
			}
			var events []string
			engine.SetBroadcast(func(event string, _ any) { events = append(events, event) })
			before := engine.store.Snapshot()
			req := httptest.NewRequest(http.MethodPost, "/api/subscriptions/"+sub.ID+"/messages/sync", nil).WithContext(ctx)
			rec := httptest.NewRecorder()
			server.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "error") || strings.Contains(rec.Body.String(), "new_messages") {
				t.Fatalf("failed sync reported success: status=%d body=%s", rec.Code, rec.Body.String())
			}
			for _, private := range []string{"synthetic-secret", "synthetic-private-payload", engine.store.msgPath(sub.ID)} {
				if strings.Contains(rec.Body.String(), private) {
					t.Fatalf("console error exposed private detail %q", private)
				}
			}
			if (scenario == "fetch" || scenario == "partial_fetch") && !strings.Contains(rec.Body.String(), "CLI 数据访问") {
				t.Fatal("console error lost the classified recovery hint")
			}
			if got := engine.store.LoadMessages(sub.ID, 0, 0, 10); !reflect.DeepEqual(got, []platformapi.Message{cached}) || engine.store.SyncCursor(sub.ID) != cached.CreateTimeUnixMilli {
				t.Fatal("failed sync changed durable messages or sync cursor")
			}
			if len(events) != 0 || !reflect.DeepEqual(before, engine.store.Snapshot()) {
				t.Fatalf("failed sync emitted events or changed ingestion state: %v", events)
			}
		})
	}
}

func TestSubscriptionMessagesSyncAPICancelsBlockedMedia(t *testing.T) {
	fake := &subscriptionSyncPlatform{}
	engine, sub := newSubscriptionSyncTestEngine(t, fake, true)
	server := mustNewServer(t, "", engine.Config(), engine)
	cached := platformapi.Message{ID: "cached", CreateTimeUnixMilli: time.Now().Add(-time.Minute).UnixMilli()}
	if _, err := engine.store.PersistMessages(sub.ID, []platformapi.Message{cached}, cached.CreateTimeUnixMilli); err != nil {
		t.Fatal(err)
	}
	fake.read = func(_ context.Context, req platformapi.ReadRequest, consume func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
		msg := platformapi.Message{
			ID: "slow-media", Profile: req.Source.Profile, CreateTimeUnixMilli: cached.CreateTimeUnixMilli + 1,
			Attachments: []platformapi.Attachment{{Kind: "image", ResourceID: "synthetic-image"}},
		}
		err := consume(platformapi.ReadPage{Messages: []platformapi.Message{msg}, CoveredThrough: req.Through})
		return platformapi.ReadResult{Complete: err == nil}, err
	}
	mediaStarted := make(chan struct{})
	fake.download = func(ctx context.Context) error {
		close(mediaStarted)
		<-ctx.Done()
		return ctx.Err()
	}
	var events []string
	engine.SetBroadcast(func(event string, _ any) { events = append(events, event) })
	before := engine.store.Snapshot()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	budget, stopBudget := context.WithTimeout(t.Context(), 2*time.Second)
	defer stopBudget()
	req := httptest.NewRequest(http.MethodPost, "/api/subscriptions/"+sub.ID+"/messages/sync", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		server.Handler().ServeHTTP(rec, req)
		close(done)
	}()
	select {
	case <-mediaStarted:
	case <-budget.Done():
		t.Fatal("media download did not start")
	}
	select {
	case <-done:
		t.Fatal("sync returned before the blocked download was cancelled")
	default:
	}
	cancel()
	select {
	case <-done:
	case <-budget.Done():
		t.Fatal("request cancellation did not unblock media download")
	}
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "error") || strings.Contains(rec.Body.String(), "new_messages") {
		t.Fatalf("cancelled media sync reported success: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := engine.store.LoadMessages(sub.ID, 0, 0, 10); !reflect.DeepEqual(got, []platformapi.Message{cached}) || engine.store.SyncCursor(sub.ID) != cached.CreateTimeUnixMilli {
		t.Fatal("cancelled media sync changed the durable cache")
	}
	if len(fake.readRequests()) != 1 || len(events) != 0 || !reflect.DeepEqual(before, engine.store.Snapshot()) {
		t.Fatal("cancelled media sync emitted an event or changed ingestion state")
	}
}

func TestSyncSubscriptionMessagesConcurrentCommitDoesNotRegressCursor(t *testing.T) {
	fake := &subscriptionSyncPlatform{}
	engine, sub := newSubscriptionSyncTestEngine(t, fake, true)
	oldReady := make(chan struct{})
	releaseOld := make(chan struct{})
	var release sync.Once
	defer release.Do(func() { close(releaseOld) })
	var calls atomic.Int64
	now := time.Now().Add(-time.Minute).Truncate(time.Millisecond)
	fake.read = func(ctx context.Context, req platformapi.ReadRequest, consume func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
		msg := platformapi.Message{ID: "newer", Profile: req.Source.Profile, CreateTimeUnixMilli: now.UnixMilli()}
		if calls.Add(1) == 1 {
			close(oldReady)
			select {
			case <-releaseOld:
			case <-ctx.Done():
				return platformapi.ReadResult{}, ctx.Err()
			}
			msg.ID = "older"
			msg.CreateTimeUnixMilli = now.Add(-time.Second).UnixMilli()
		}
		err := consume(platformapi.ReadPage{Messages: []platformapi.Message{msg}})
		return platformapi.ReadResult{Complete: err == nil}, err
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	type outcome struct {
		n   int
		err error
	}
	oldDone := make(chan outcome, 1)
	go func() {
		n, err := engine.SyncSubscriptionMessages(ctx, sub.ID)
		oldDone <- outcome{n, err}
	}()
	select {
	case <-oldReady:
	case <-ctx.Done():
		t.Fatal("first fetch did not start")
	}
	if n, err := engine.SyncSubscriptionMessages(ctx, sub.ID); err != nil || n != 1 {
		t.Fatalf("newer commit = %d, %v", n, err)
	}
	if got := engine.store.SyncCursor(sub.ID); got != now.UnixMilli() {
		t.Fatalf("newer cursor = %d", got)
	}
	release.Do(func() { close(releaseOld) })
	select {
	case result := <-oldDone:
		if result.err != nil || result.n != 1 {
			t.Fatalf("late older commit = %d, %v", result.n, result.err)
		}
	case <-ctx.Done():
		t.Fatal("late older fetch did not finish")
	}
	if got := engine.store.SyncCursor(sub.ID); got != now.UnixMilli() || len(engine.store.LoadMessages(sub.ID, 0, 0, 10)) != 2 {
		t.Fatalf("concurrent commit lost messages or regressed cursor: %d", got)
	}
}
