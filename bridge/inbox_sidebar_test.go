package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

func TestInboxSidebarResidentAndArchived(t *testing.T) {
	f := newTalkEngineFixture(t, "approval")
	subID := f.cfg.Subscriptions[0].ID
	store := f.engine.store
	now := time.Now().UTC()
	old := evictionFixtureItem("old", subID, StatusIgnored, now.Add(-24*time.Hour))
	old.Events = []EventRecord{{ToolResult: strings.Repeat("tool-output", 4096)}}
	old.Message.Raw = map[string]any{"large": "raw-payload"}
	insertEvictionFixture(t, store, old)
	insertEvictionFixture(t, store, evictionFixtureItem("new", subID, StatusDraft, now))
	insertEvictionFixture(t, store, evictionFixtureItem("memory-init-hidden", subID, StatusDraft, now.Add(time.Minute)))
	insertEvictionFixture(t, store, evictionFixtureItem("removed", "unknown", StatusSent, old.CreatedAt))
	if n, err := store.EvictTerminalInbox(now); err != nil || n != 2 {
		t.Fatalf("evicted %d: %v", n, err)
	}
	server := &Server{engine: f.engine, config: f.cfg}
	handler := server.json(server.handleInbox)
	full := doBatchRequest(t, handler, http.MethodGet, "/api/inbox", "")
	if full.Code != http.StatusOK || !strings.Contains(full.Body.String(), "raw-payload") || !strings.Contains(full.Body.String(), "tool-output") {
		t.Fatal("default list lost archived details")
	}
	// A sidebar refresh must still work without the SQLite archive reader.
	if err := store.db.readDB.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		query string
		ids   string
	}{
		{"", "new,old"},
		{"&sort=asc&subscription_id=" + subID, "old,new"},
		{"&include_system=1", "memory-init-hidden,new,old"},
		{"&subscription_id=unknown", ""},
	} {
		resp := doBatchRequest(t, handler, http.MethodGet, "/api/inbox?view=sidebar"+tc.query, "")
		var rows []map[string]any
		if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &rows) != nil || rows == nil {
			t.Fatalf("%s: invalid sidebar response (%d)", tc.query, resp.Code)
		}
		var ids []string
		for _, row := range rows {
			if len(row) != 4 || row["subscription_id"] != subID || row["updated_at"] == nil || row["status"] == nil {
				t.Fatalf("unexpected sidebar fields: %v", row)
			}
			ids = append(ids, row["id"].(string))
		}
		if got := strings.Join(ids, ","); got != tc.ids {
			t.Fatalf("%s: got %q, want %q", tc.query, got, tc.ids)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.listInboxSidebar(ctx, nil, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read: %v", err)
	}
}

func TestInboxSidebarArchivedTalkOwnership(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	item := f.startItem(t, status.TalkID)
	store := f.engine.store
	if _, err := store.MutateItem(item.ID, func(i *InboxItem) { i.Status = StatusIgnored }); err != nil {
		t.Fatal(err)
	}
	orphan := evictionFixtureItem("not-registered", status.TalkID, StatusIgnored, time.Now())
	orphan.TalkID, orphan.TalkGeneration = item.TalkID, item.TalkGeneration
	insertEvictionFixture(t, store, orphan)
	if n, err := store.EvictTerminalInbox(time.Now().Add(24 * time.Hour)); err != nil || n != 2 {
		t.Fatalf("evicted %d: %v", n, err)
	}
	server := &Server{engine: f.engine, config: f.cfg}
	resp := doBatchRequest(t, server.json(server.handleInbox), http.MethodGet, "/api/inbox?view=sidebar", "")
	var rows []inboxSidebarRow
	if err := json.Unmarshal(resp.Body.Bytes(), &rows); err != nil || len(rows) != 1 || rows[0].ID != item.ID || rows[0].Status != StatusIgnored {
		t.Fatalf("expected only the registered archived Talk round: %+v, %v", rows, err)
	}
}

func BenchmarkInboxSidebar(b *testing.B) {
	store, err := NewStore(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	defer store.Close()
	cfg := &dingconfig.Config{Subscriptions: []dingconfig.SubscriptionConfig{{ID: "sub"}}}
	server := &Server{engine: &Engine{cfg: cfg, store: store}}
	handler := server.json(server.handleInbox)
	now := time.Now().UTC()
	payload := strings.Repeat("x", 16<<10)
	for i := range 128 {
		item := evictionFixtureItem(fmt.Sprintf("item-%d", i), "sub", StatusIgnored, now.Add(-time.Duration(i)*time.Hour))
		item.Events = []EventRecord{{ToolResult: payload}}
		item.Message.Raw = map[string]any{"payload": payload}
		if ok, err := store.InsertItem(item); err != nil || !ok {
			b.Fatalf("insert %d: %v", i, err)
		}
	}
	if n, err := store.EvictTerminalInbox(now.Add(-63 * time.Hour)); err != nil || n != 64 {
		b.Fatalf("evicted %d: %v", n, err)
	}
	for _, tc := range []struct{ name, path string }{{"full", "/api/inbox"}, {"sidebar", "/api/inbox?view=sidebar"}} {
		b.Run(tc.name, func(b *testing.B) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			b.ReportAllocs()
			var size int
			for b.Loop() {
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, req)
				if w.Code != http.StatusOK {
					b.Fatal(w.Code)
				}
				size = w.Body.Len()
			}
			b.ReportMetric(float64(size), "response-B/op")
		})
	}
}
