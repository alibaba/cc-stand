package bridge

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func TestInboxTimelineOmitsOnlyRawMessages(t *testing.T) {
	engine, sub, id := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
	handler := mustNewServer(t, "", engine.cfg, engine).Handler()
	engine.updateItem(id, func(item *InboxItem) {
		item.Message.Raw = map[string]any{"source": "envelope"}
		for i := range item.Messages {
			item.Messages[i].Raw = map[string]any{"source": "envelope"}
		}
		item.Events = []EventRecord{{ToolResult: "result", RawToolInput: map[string]any{"key": "input"}}}
	})
	old := evictionFixtureItem("archive", sub.ID, StatusIgnored, time.Now().Add(-48*time.Hour))
	old.Message.Raw = map[string]any{"source": "archived-envelope"}
	old.Messages = []platformapi.Message{old.Message}
	insertEvictionFixture(t, engine.store, old)
	if n, err := engine.store.EvictTerminalInbox(time.Now().Add(-time.Hour)); err != nil || n != 1 {
		t.Fatalf("eviction: %d, %v", n, err)
	}
	list := func(suffix string) []InboxItem {
		t.Helper()
		resp := doBatchRequest(t, handler, http.MethodGet, "/api/inbox?subscription_id="+sub.ID+suffix, "")
		var rows []InboxItem
		if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &rows) != nil || len(rows) != 2 {
			t.Fatalf("%s: status %d, %d rows", suffix, resp.Code, len(rows))
		}
		return rows
	}
	got := list("&view=timeline")
	// Fetch the default list afterwards to catch in-place writes to resident messages.
	want := list("")
	for i := range want {
		if want[i].Message.Raw == nil || len(want[i].Messages) == 0 {
			t.Fatal("default list lost original message fields")
		}
		want[i].Message.Raw = nil
		for j := range want[i].Messages {
			if want[i].Messages[j].Raw == nil {
				t.Fatal("default list lost grouped message fields")
			}
			want[i].Messages[j].Raw = nil
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("timeline must match the full response except for platform raw envelopes")
	}
}

func BenchmarkInboxTimeline(b *testing.B) {
	store, err := NewStore(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := store.Close(); err != nil {
			b.Error(err)
		}
	})
	cfg := &dingconfig.Config{Subscriptions: []dingconfig.SubscriptionConfig{{ID: "sub"}}}
	server := &Server{engine: &Engine{cfg: cfg, store: store}}
	handler := server.json(server.handleInbox)
	now := time.Now().UTC()
	payload := strings.Repeat("x", 8<<10)
	for i := range 128 {
		item := evictionFixtureItem(fmt.Sprintf("item-%d", i), "sub", StatusIgnored, now.Add(-time.Duration(i)*time.Hour))
		item.Message.Raw = map[string]any{"payload": payload}
		item.Messages = []platformapi.Message{item.Message}
		item.Events = []EventRecord{{ToolResult: payload}}
		if ok, err := store.InsertItem(item); err != nil || !ok {
			b.Fatalf("insert %d: %v", i, err)
		}
	}
	if n, err := store.EvictTerminalInbox(now.Add(-63 * time.Hour)); err != nil || n != 64 {
		b.Fatalf("eviction: %d, %v", n, err)
	}
	for _, tc := range []struct{ name, suffix string }{{"full", ""}, {"timeline", "&view=timeline"}} {
		b.Run(tc.name, func(b *testing.B) {
			req := httptest.NewRequest(http.MethodGet, "/api/inbox?subscription_id=sub"+tc.suffix, nil)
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
