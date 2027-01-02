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

func TestInboxTimelinePages(t *testing.T) {
	engine, sub, initial := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
	engine.updateItem(initial, func(i *InboxItem) { i.Status = StatusProcessing })
	handler := mustNewServer(t, "", engine.cfg, engine).Handler()
	old := time.Now().UTC().Add(-48 * time.Hour)
	add := func(id string, status InboxStatus, parent string) {
		i := evictionFixtureItem(id, sub.ID, status, old)
		i.ParentID = parent
		i.Message.Raw = map[string]any{"private": "envelope"}
		if id == "uncertain" {
			i.ActionAttempts = []ActionAttempt{{DeliveryUncertain: true}}
		}
		if id == "chat" {
			i.ChatSession = "stand-only"
		}
		insertEvictionFixture(t, engine.store, i)
	}
	add("a", StatusSent, "")
	add("b", StatusPendingReply, "")
	add("c", StatusIgnored, "")
	add("d", StatusSuperseded, "")
	add("parent", StatusSent, "")
	add("child", StatusDraft, "parent")
	add("sibling", StatusSent, "parent")
	add("failed", StatusFailed, "")
	add("queued", StatusQueued, "")
	add("uncertain", StatusSent, "")
	add("chat", StatusProcessing, "")
	insertEvictionFixture(t, engine.store, evictionFixtureItem("foreign", "other", StatusDraft, old))
	if _, err := engine.store.EvictTerminalInbox(time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	base := "/api/inbox?subscription_id=" + sub.ID + "&view=timeline"
	read := func(suffix string, want []string, next string) {
		t.Helper()
		w := doBatchRequest(t, handler, http.MethodGet, base+"&limit=1"+suffix, "")
		var page inboxTimelinePage
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil {
			t.Fatalf("invalid page: %d", w.Code)
		}
		var ids []string
		for _, i := range page.Items {
			if i.Message.Raw != nil {
				t.Fatal("raw envelope leaked")
			}
			ids = append(ids, i.ID)
		}
		if !reflect.DeepEqual(ids, want) || page.NextBefore != next {
			t.Fatalf("%s: got %v next %q, want %v next %q", suffix, ids, page.NextBefore, want, next)
		}
	}
	read("", []string{initial, "a", "child", "failed", "parent", "queued", "sibling", "uncertain"}, "a")
	read("&before=a", []string{"b"}, "b")
	read("&before=b", []string{"c"}, "c")
	read("&before=c", []string{"d"}, "")
	read("&focus=d", []string{initial, "a", "child", "d", "failed", "parent", "queued", "sibling", "uncertain"}, "a")
	read("&focus=d&before=b", []string{"c"}, "")
	for suffix, status := range map[string]int{"&limit=0": 400, "&limit=201": 400, "&limit=1&before=foreign": 409} {
		if got := doBatchRequest(t, handler, http.MethodGet, base+suffix, "").Code; got != status {
			t.Errorf("%s: %d", suffix, got)
		}
	}
	if _, ok := engine.store.inboxSummaries["parent"]; !ok {
		t.Fatal("read rehydrated archive")
	}
	// Break an unselected archived body and the durable twin of a resident.
	// Neither should be decoded by a bounded first-page request.
	if _, err := engine.store.db.db.Exec(`UPDATE inbox SET data=json_set(data,'$.revision','bad') WHERE id IN (?,?)`, "d", initial); err != nil {
		t.Fatal(err)
	}
	read("", []string{initial, "a", "child", "failed", "parent", "queued", "sibling", "uncertain"}, "a")
	if w := doBatchRequest(t, handler, http.MethodGet, base+"&limit=1&before=c", ""); w.Code == http.StatusOK {
		t.Fatal("selected decode failure was silently ignored")
	}
}

func TestInboxTimelineMessagesOptOutOfDuplicatePending(t *testing.T) {
	engine, sub, id := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
	engine.updateItem(id, func(i *InboxItem) { i.Status = StatusDraft })
	handler := mustNewServer(t, "", engine.cfg, engine).Handler()
	for suffix, count := range map[string]int{"&view=timeline": 0, "": 1} {
		w := doBatchRequest(t, handler, http.MethodGet, "/api/subscriptions/"+sub.ID+"/messages?local_only=true"+suffix, "")
		var data struct {
			Pending []InboxItem `json:"pending"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &data) != nil || data.Pending == nil || len(data.Pending) != count {
			t.Fatalf("%s: status %d, pending %d", suffix, w.Code, len(data.Pending))
		}
	}
}

func BenchmarkInboxTimeline(b *testing.B) {
	benchmarkTimelineHistory(b, 128)
}

func BenchmarkInboxTimelineLarge(b *testing.B) {
	benchmarkTimelineHistory(b, 1024)
}

func benchmarkTimelineHistory(b *testing.B, count int) {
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
	for i := range count {
		item := evictionFixtureItem(fmt.Sprintf("item-%d", i), "sub", StatusIgnored, now.Add(-time.Duration(i)*time.Hour))
		item.Message.Raw = map[string]any{"payload": payload}
		item.Messages = []platformapi.Message{item.Message}
		item.Events = []EventRecord{{ToolResult: payload}}
		if ok, err := store.InsertItem(item); err != nil || !ok {
			b.Fatalf("insert %d: %v", i, err)
		}
	}
	if n, err := store.EvictTerminalInbox(now.Add(-63 * time.Hour)); err != nil || n != count-64 {
		b.Fatalf("eviction: %d, %v", n, err)
	}
	for _, tc := range []struct{ name, suffix string }{{"full", ""}, {"timeline", "&view=timeline"}, {"page", "&view=timeline&limit=80"}} {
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
