package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	platformapi "github.com/alibaba/cc-stand/platform"
)

func TestTalkAPIInboxListsRegisteredDraftApprovesAndRetainsClosedAudit(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	item := f.startItem(t, status.TalkID)
	server := &Server{engine: f.engine, config: f.cfg, clients: map[chan sseMessage]bool{}}
	handler := server.Handler()
	list := func(path string, want InboxStatus) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		var items []InboxItem
		if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil {
			t.Fatalf("%s: decode %d %s: %v", path, w.Code, w.Body.String(), err)
		}
		if w.Code != http.StatusOK || len(items) != 1 || items[0].ID != item.ID || items[0].Status != want || items[0].TalkID != status.TalkID {
			t.Fatalf("%s: status = %d; items = %+v", path, w.Code, items)
		}
	}
	paths := []string{"/api/inbox", "/api/inbox?subscription_id=" + status.TalkID + "&include_system=1"}
	for _, path := range paths {
		list(path, StatusDraft)
	}
	if len(server.configSnapshot().Subscriptions) != 0 {
		t.Fatal("listing a temporary owner created a YAML subscription")
	}
	payload, err := json.Marshal(map[string]string{"plan_id": item.ActionPlan.PlanID})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/inbox/"+item.ID+"/approve", bytes.NewReader(payload))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK || f.transport.sent() != 1 {
		t.Fatalf("ordinary Inbox approval did not send the registered draft: %d %s sends=%d", w.Code, w.Body.String(), f.transport.sent())
	}
	closed, err := f.engine.CloseTalk(context.Background(), status.TalkID, f.closeRequest("closed-audit", status.EventID))
	if err != nil || closed.ListenStatus != "closed" {
		t.Fatalf("close = %+v, %v", closed, err)
	}
	for _, path := range paths {
		list(path, StatusSent)
	}
}

func TestTalkAPIInboxRejectsOrphanAndMismatchedTemporaryOwnership(t *testing.T) {
	f := newTalkEngineFixture(t, "")
	status := f.start(t)
	valid := f.startItem(t, status.TalkID)
	for _, tc := range []struct {
		id     string
		mutate func(*InboxItem)
	}{
		{"orphan-talk", func(item *InboxItem) { item.TalkID, item.SubscriptionID = "missing-talk", "missing-talk" }},
		{"unregistered-item", func(item *InboxItem) {}},
		{"wrong-subscription", func(item *InboxItem) { item.SubscriptionID = "missing-subscription" }},
		{"future-generation", func(item *InboxItem) { item.TalkGeneration++ }},
		{"missing-generation", func(item *InboxItem) { item.TalkGeneration = 0 }},
		{"ordinary-orphan", func(item *InboxItem) { item.TalkID = "" }},
	} {
		item := cloneInboxItem(valid)
		item.ID = tc.id
		item.ProgramNotification = nil
		tc.mutate(item)
		if err := f.engine.store.UpsertItem(item); err != nil {
			t.Fatal(err)
		}
		if tc.id != "unregistered-item" && tc.id != "ordinary-orphan" {
			if _, err := f.engine.store.MutateTalk(status.TalkID, func(talk *TalkRecord) error {
				key := "fixture-" + tc.id
				talk.SendRequests[key] = TalkSendRecord{RequestID: key, ItemID: item.ID}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	server := &Server{engine: f.engine, config: f.cfg, clients: map[chan sseMessage]bool{}}
	handler := server.Handler()
	for _, path := range []string{"/api/inbox?include_system=1", "/api/inbox?subscription_id=" + status.TalkID + "&include_system=1", "/api/inbox?subscription_id=missing-talk&include_system=1"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		var items []InboxItem
		if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil {
			t.Fatal(err)
		}
		want := 1
		if strings.Contains(path, "subscription_id=missing-talk") {
			want = 0
		}
		if w.Code != http.StatusOK || len(items) != want || want == 1 && items[0].ID != valid.ID {
			t.Fatalf("%s: status = %d, items = %+v", path, w.Code, items)
		}
	}
	if f.transport.sent() != 0 {
		t.Fatal("read-only Inbox listing sent an external message")
	}
}

func TestTalkAPIInboxKeepsLongLivedSubscriptionAndSystemFilters(t *testing.T) {
	f := newTalkEngineFixture(t, "approval")
	sub := f.cfg.Subscriptions[0]
	for _, tc := range []struct {
		id, subscriptionID, talkID string
	}{
		{"ordinary-draft", sub.ID, ""},
		{"memory-init-filter-fixture", sub.ID, ""},
		{"ordinary-orphan", "missing-subscription", ""},
		{"orphan-talk-on-yaml-subscription", sub.ID, "missing-talk"},
	} {
		item := newRoundItem(sub, []platformapi.Message{f.peerMessage("message-"+tc.id, "合成消息")}, nil)
		item.ID, item.SubscriptionID, item.TalkID = tc.id, tc.subscriptionID, tc.talkID
		item.Status = StatusDraft
		if tc.talkID != "" {
			item.TalkGeneration = 1
		}
		if err := f.engine.store.UpsertItem(item); err != nil {
			t.Fatal(err)
		}
	}
	server := &Server{engine: f.engine, config: f.cfg, clients: map[chan sseMessage]bool{}}
	handler := server.Handler()
	for _, tc := range []struct {
		path string
		want int
	}{
		{"/api/inbox", 1},
		{"/api/inbox?include_system=1", 2},
		{"/api/inbox?subscription_id=" + sub.ID, 1},
		{"/api/inbox?subscription_id=" + sub.ID + "&include_system=1", 2},
		{"/api/inbox?subscription_id=missing-subscription&include_system=1", 0},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
		var items []InboxItem
		if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusOK || len(items) != tc.want {
			t.Fatalf("%s: status=%d items=%+v, want %d", tc.path, w.Code, items, tc.want)
		}
		for _, item := range items {
			if item.ID != "ordinary-draft" && item.ID != "memory-init-filter-fixture" {
				t.Fatalf("%s exposed an orphan: %+v", tc.path, item)
			}
		}
	}
}

type fakeTalkCommands struct {
	op      string
	id      string
	start   TalkStartRequest
	send    TalkSendRequest
	close   TalkCloseRequest
	failure error
	calls   int
}

func (f *fakeTalkCommands) StartTalk(ctx context.Context, req TalkStartRequest) (TalkStatus, error) {
	f.op, f.start = "start", req
	f.calls++
	return TalkStatus{}, f.failure
}

func (f *fakeTalkCommands) SendTalk(ctx context.Context, id string, req TalkSendRequest) (TalkStatus, error) {
	f.op, f.id, f.send = "send", id, req
	f.calls++
	return TalkStatus{}, f.failure
}

func (f *fakeTalkCommands) CloseTalk(ctx context.Context, id string, req TalkCloseRequest) (TalkStatus, error) {
	f.op, f.id, f.close = "close", id, req
	f.calls++
	return TalkStatus{}, f.failure
}

func (f *fakeTalkCommands) TalkStatus(ctx context.Context, id string) (TalkStatus, error) {
	f.op, f.id = "status", id
	f.calls++
	return TalkStatus{}, f.failure
}

func (f *fakeTalkCommands) ListTalks(ctx context.Context) ([]TalkStatus, error) {
	f.op = "list"
	f.calls++
	return []TalkStatus{}, f.failure
}

func serveTalkTestRequest(engine talkCommands, r *http.Request) *httptest.ResponseRecorder {
	s := &Server{}
	handler := s.json(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return handleTalkCommand(w, r, engine)
	})
	w := httptest.NewRecorder()
	handler(w, r)
	return w
}

func TestTalkAPIRoutesExactOriginAndOperation(t *testing.T) {
	const originJSON = `"origin":{"agent_type":"codex","session_id":"thread-1","work_dir":"/synthetic/project"}`
	for _, tc := range []struct {
		op, method, path, body string
	}{
		{"start", http.MethodPost, "/api/talk/start", `{"target_open_id":"peer","profile":"org","request_id":"start-1","body":"第一行\n第二行\n","ttl_seconds":3600,` + originJSON + `}`},
		{"send", http.MethodPost, "/api/talk/talk-1/send", `{"request_id":"send-1","body":"next\n",` + originJSON + `}`},
		{"close", http.MethodPost, "/api/talk/talk-1/close", `{"request_id":"close-1","after":"event-1","reason":"completed",` + originJSON + `}`},
		{"status", http.MethodGet, "/api/talk/talk-1", ""},
		{"list", http.MethodGet, "/api/talk", ""},
	} {
		t.Run(tc.op, func(t *testing.T) {
			engine := &fakeTalkCommands{}
			r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			r.RemoteAddr = "127.0.0.1:1234"
			w := serveTalkTestRequest(engine, r)
			if w.Code != http.StatusOK || engine.op != tc.op || engine.calls != 1 {
				t.Fatalf("status = %d %s; engine = %#v", w.Code, w.Body.String(), engine)
			}
			origin := TalkOrigin{AgentType: "codex", SessionID: "thread-1", WorkDir: "/synthetic/project"}
			switch tc.op {
			case "start":
				if engine.start.TargetOpenID != "peer" || engine.start.Profile != "org" || engine.start.Body != "第一行\n第二行\n" || engine.start.Origin != origin || engine.start.TTLSeconds != 3600 {
					t.Fatalf("start = %#v", engine.start)
				}
			case "send":
				if engine.id != "talk-1" || engine.send.RequestID != "send-1" || engine.send.Body != "next\n" || engine.send.Origin != origin {
					t.Fatalf("send = %#v, ID = %q", engine.send, engine.id)
				}
			case "close":
				if engine.id != "talk-1" || engine.close.RequestID != "close-1" || engine.close.After != "event-1" || engine.close.Reason != "completed" || engine.close.Origin != origin {
					t.Fatalf("close = %#v, ID = %q", engine.close, engine.id)
				}
			case "status":
				if engine.id != "talk-1" {
					t.Fatalf("ID = %q", engine.id)
				}
			}
		})
	}
}

func TestTalkAPIRejectsRemoteAndProxyMutationsBeforeEngine(t *testing.T) {
	for _, tc := range []struct {
		name, remote, header string
	}{
		{"remote", "192.0.2.4:1234", ""},
		{"forwarded-loopback", "192.0.2.4:1234", "X-Forwarded-For"},
		{"missing-remote", "", ""},
		{"proxy-capability", "127.0.0.1:1234", ProxyTurnCapabilityHeader},
		{"proxy-subscription", "[::1]:1234", ProxySubscriptionHeader},
		{"browser-origin", "127.0.0.1:1234", "Origin"},
		{"browser-fetch", "127.0.0.1:1234", "Sec-Fetch-Site"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := &fakeTalkCommands{}
			r := httptest.NewRequest(http.MethodPost, "/api/talk/start", strings.NewReader(`{}`))
			r.RemoteAddr = tc.remote
			if tc.header != "" {
				r.Header.Set(tc.header, "127.0.0.1")
			}
			w := serveTalkTestRequest(engine, r)
			if w.Code != http.StatusForbidden || engine.calls != 0 {
				t.Fatalf("status = %d %s; calls = %d", w.Code, w.Body.String(), engine.calls)
			}
		})
	}
	engine := &fakeTalkCommands{}
	r := httptest.NewRequest(http.MethodGet, "/api/talk", nil)
	r.RemoteAddr = "192.0.2.4:1234"
	w := serveTalkTestRequest(engine, r)
	if w.Code != http.StatusForbidden || engine.calls != 0 {
		t.Fatalf("remote list: status = %d; calls = %d", w.Code, engine.calls)
	}
}

func TestTalkAPIRejectsMalformedRequestsBeforeEngine(t *testing.T) {
	for _, body := range []string{
		`{"unknown_field":"private"}`,
		`{} {}`,
		`{`,
		`{"body":"` + strings.Repeat("x", 512*1024) + `"}`,
	} {
		engine := &fakeTalkCommands{}
		r := httptest.NewRequest(http.MethodPost, "/api/talk/start", strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1234"
		w := serveTalkTestRequest(engine, r)
		if w.Code != http.StatusBadRequest || engine.calls != 0 || strings.Contains(w.Body.String(), "private") {
			t.Fatalf("status = %d; calls = %d; response = %q", w.Code, engine.calls, w.Body.String())
		}
	}
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{http.MethodPost, "/api/talk", http.StatusMethodNotAllowed},
		{http.MethodGet, "/api/talk/start", http.StatusMethodNotAllowed},
		{http.MethodPost, "/api/talk/talk-1", http.StatusMethodNotAllowed},
		{http.MethodGet, "/api/talk/talk-1/send", http.StatusMethodNotAllowed},
		{http.MethodDelete, "/api/talk/talk-1/close", http.StatusMethodNotAllowed},
		{http.MethodPost, "/api/talk/talk-1/unknown", http.StatusNotFound},
		{http.MethodPost, "/api/talk/talk-1/send/extra", http.StatusNotFound},
	} {
		engine := &fakeTalkCommands{}
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		r.RemoteAddr = "127.0.0.1:1234"
		w := serveTalkTestRequest(engine, r)
		if w.Code != tc.status || engine.calls != 0 {
			t.Fatalf("%s %s: status = %d, want %d; calls = %d", tc.method, tc.path, w.Code, tc.status, engine.calls)
		}
	}
}

func TestTalkAPIErrorPreservesPublicCodesAndHidesInternalErrors(t *testing.T) {
	for _, tc := range []struct {
		code   string
		status int
	}{
		{"not_found", http.StatusNotFound},
		{"conflict", http.StatusConflict},
		{"route_conflict", http.StatusConflict},
		{"stale_close", http.StatusConflict},
		{"pending_messages", http.StatusConflict},
		{"unresolved_send", http.StatusConflict},
		{"unresolved_delivery", http.StatusConflict},
		{"first_send_pending", http.StatusConflict},
		{"daemon_stopped", http.StatusServiceUnavailable},
		{"origin_unavailable", http.StatusServiceUnavailable},
		{"platform_unavailable", http.StatusServiceUnavailable},
		{"not_authorized", http.StatusForbidden},
		{"invalid_request", http.StatusBadRequest},
	} {
		t.Run(tc.code, func(t *testing.T) {
			domain := &TalkError{Code: tc.code, Message: "public explanation"}
			got, ok := talkAPIError(fmt.Errorf("wrapped: %w", domain)).(httpError)
			if !ok || got.status != tc.status || !strings.Contains(got.msg, tc.code) {
				t.Fatalf("error = %#v, want %d %s", got, tc.status, tc.code)
			}
		})
	}
	for _, failure := range []error{errors.New("private body at /synthetic/private.sqlite"), errors.New("not_authorized: private body")} {
		engine := &fakeTalkCommands{failure: failure}
		r := httptest.NewRequest(http.MethodGet, "/api/talk", nil)
		r.RemoteAddr = "127.0.0.1:1234"
		w := serveTalkTestRequest(engine, r)
		if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "private") || !strings.Contains(w.Body.String(), "talk_command_failed") {
			t.Fatalf("status = %d; response = %q", w.Code, w.Body.String())
		}
	}
}

func TestTalkAPIServerRequiresRunningDaemonBeforeOutgoingRequests(t *testing.T) {
	server := &Server{}
	for _, path := range []string{"/api/talk/start", "/api/talk/talk-1/send"} {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		r.RemoteAddr = "127.0.0.1:1234"
		w := httptest.NewRecorder()
		server.json(server.handleTalk)(w, r)
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "daemon_stopped") {
			t.Fatalf("%s: status = %d; response = %q", path, w.Code, w.Body.String())
		}
		r.RemoteAddr = "192.0.2.4:1234"
		w = httptest.NewRecorder()
		server.json(server.handleTalk)(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("remote %s: status = %d; response = %q", path, w.Code, w.Body.String())
		}
	}
}
