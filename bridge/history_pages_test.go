package bridge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func historyCall(t *testing.T, s *Server, body historyRequest, headers map[string]string, status int) HistoryPage {
	t.Helper()
	data, _ := json.Marshal(body)
	r := httptest.NewRequest(http.MethodPost, "/api/internal/history/query", bytes.NewReader(data))
	r.RemoteAddr = "127.0.0.1:56789"
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.json(s.handleInternalHistory)(w, r)
	if w.Code != status {
		t.Fatalf("got %d want %d, response bytes=%d", w.Code, status, w.Body.Len())
	}
	var page HistoryPage
	if strings.Contains(w.Body.String(), "forbidden-raw") || strings.Contains(w.Body.String(), "local-secret") {
		t.Fatal("history exposed raw or local fields")
	}
	if status == 200 {
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
	}
	return page
}

func TestHistoryArchiveMergedCursorBoundToGrantAndRange(t *testing.T) {
	e, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	b := sub
	b.ID = "history-other"
	b.Source.Profile = "other-account"
	e.cfg.Subscriptions = append(e.cfg.Subscriptions, b)
	e.store.publishArchiveSources(e.cfg)
	s := &Server{engine: e, config: e.cfg, ownerControlToken: strings.Repeat("o", 32)}
	at := time.Now().Add(-time.Hour).UnixMilli()
	for _, id := range []string{sub.ID, b.ID} {
		rows := make([]platformapi.Message, 21)
		for j := range rows {
			rows[j] = platformapi.Message{ID: fmt.Sprint(j), CreateTimeUnixMilli: at, Content: "payload\nsecond line", Raw: map[string]any{"forbidden-raw": true}, Attachments: []platformapi.Attachment{{LocalPath: "local-secret"}}}
		}
		if n, err := e.store.PersistMessages(id, rows, 0); err != nil || n != 21 {
			t.Fatal(n, err)
		}
	}
	req := historyRequest{SubscriptionID: sub.ID, Also: []string{b.ID}, Format: "jsonl", LocalOnly: true, Limit: 20}
	headers := map[string]string{OwnerControlTokenHeader: s.ownerControlToken}
	historyCall(t, s, req, nil, 403)
	p1 := historyCall(t, s, req, headers, 200)
	if p1.Status != "partial" || len(p1.Scopes) != 2 || len(p1.Records) != 20 || !p1.Truncated || p1.Next == "" {
		t.Fatal("missing initial page or coverage")
	}
	if _, err := e.store.PersistMessages(b.ID, []platformapi.Message{{ID: "late", CreateTimeUnixMilli: at - 1}}, 0); err != nil {
		t.Fatal(err)
	}
	req.Cursor = p1.Next
	historyCall(t, s, req, nil, 403)
	modified := req
	modified.Before = at + 10
	historyCall(t, s, modified, headers, 409)
	modified = req
	modified.Also = nil
	historyCall(t, s, modified, headers, 409)
	p2 := historyCall(t, s, req, headers, 200)
	req.Cursor = p2.Next
	p3 := historyCall(t, s, req, headers, 200)
	if len(p2.Records) != 20 || len(p3.Records) != 2 || p3.Next != "" || p3.Truncated {
		t.Fatal("unexpected sizes on boundary")
	}
	seen := map[string]bool{}
	for _, p := range []HistoryPage{p1, p2, p3} {
		for _, r := range p.Records {
			key := r.SubscriptionID + "-" + r.MessageID
			if seen[key] || r.MessageID == "late" || r.SentMS != at {
				t.Fatalf("bad page key=%s", key)
			}
			seen[key] = true
		}
	}
	if len(seen) != 42 {
		t.Fatal("lost same-millisecond input")
	}
	req.Cursor = ""
	req.Limit = 100
	if fresh := historyCall(t, s, req, headers, 200); len(fresh.Records) != 43 || fresh.Records[42].MessageID != "late" {
		t.Fatal("refresh missed late message")
	}
	req.Cursor = p1.Next
	if err := e.store.UpdateMessages(sub.ID, []platformapi.Message{{ID: "1", Content: "updated", CreateTimeUnixMilli: at}}); err != nil {
		t.Fatal(err)
	}
	historyCall(t, s, req, headers, 409)
}

func TestHistoryArchiveProxyAndExecutionScope(t *testing.T) {
	e, sub, id := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	s := &Server{engine: e, config: e.cfg}
	now := time.Now().Add(-time.Minute).UnixMilli()
	if n := e.store.AppendMessages(sub.ID, []platformapi.Message{{ID: "a", CreateTimeUnixMilli: now}, {ID: "b", CreateTimeUnixMilli: now}}); n != 2 {
		t.Fatal(n)
	}
	req := historyRequest{SubscriptionID: sub.ID, Format: "jsonl", LocalOnly: true, Limit: 1}
	w := e.workerFor(sub)
	w.setActiveProxy(id, 1, 1, 0, 0)
	defer w.clearActiveProxy(id)
	installTestProxyTurnCapability(t, e, sub.ID, id)
	turn, err := e.ResolveProxyTurnContext(sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	h := map[string]string{ProxySubscriptionHeader: sub.ID, ProxyTurnCapabilityHeader: turn.Capability}
	p := historyCall(t, s, req, h, 200)
	if p.Next == "" || len(p.Records) != 1 {
		t.Fatal("expected one authorized row and a cursor")
	}
	historyCall(t, s, req, nil, 403)
	req.Cursor = p.Next
	h[ProxyTurnCapabilityHeader] = "expired"
	historyCall(t, s, req, h, 403)
	h[ProxyTurnCapabilityHeader] = turn.Capability
	req.SubscriptionID = "other"
	historyCall(t, s, req, h, 403)
	req.SubscriptionID = sub.ID
	req.Also = []string{"other"}
	historyCall(t, s, req, h, 403)
	req.Also = nil
	if _, err := e.store.MutateItem(id, func(item *InboxItem) { item.ActiveExecIDs = []string{"active-run"} }); err != nil {
		t.Fatal(err)
	}
	exec := map[string]string{HistoryExecItemHeader: id, HistoryExecIDHeader: "active-run"}
	historyCall(t, s, req, exec, 403)
	start := &ExternalExecuteStart{ItemID: id, ExecID: "active-run", SubscriptionID: sub.ID}
	e.registerExternalExecuteLease(start)
	exec[HistoryExecCapabilityHeader] = "other-context"
	historyCall(t, s, req, exec, 403)
	exec[HistoryExecCapabilityHeader] = start.HistoryCapability
	historyCall(t, s, req, exec, 409)
	req.Cursor = ""
	historyCall(t, s, req, exec, 200)
	exec[HistoryExecIDHeader] = "stale"
	historyCall(t, s, req, exec, 403)
	exec[HistoryExecIDHeader] = "active-run"
	e.mu.Lock()
	delete(e.executionProcesses, start.ExecID)
	e.mu.Unlock()
	historyCall(t, s, req, exec, 403)
}

func TestHistoryArchiveStackedCCCannotReadOtherMessages(t *testing.T) {
	e, sub, id := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	s := &Server{engine: e, config: e.cfg}
	now := time.Now().Add(-time.Hour).UnixMilli()
	m := platformapi.Message{ID: "allowed", CreateTimeUnixMilli: now, Content: "matching input"}
	e.store.AppendMessages(sub.ID, []platformapi.Message{m, {ID: "hidden", Content: "forbidden-raw", CreateTimeUnixMilli: now}})
	rule, err := e.store.PutCC(CCRule{ID: "cc-synthetic", State: CCStateActive, StandID: "stand-synthetic", Source: CCSource{Kind: CCSourceConversation, Ref: sub.ID}, Folder: "work"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.store.MutateItem(id, func(item *InboxItem) {
		item.ActiveExecIDs = []string{"active-run"}
		item.StandID = rule.StandID
		item.CCID = rule.ID
		item.CCStacked = true
		item.Messages = []platformapi.Message{m}
		item.Message = m
	}); err != nil {
		t.Fatal(err)
	}
	req := historyRequest{SubscriptionID: sub.ID, Format: "jsonl", Limit: 20}
	start := &ExternalExecuteStart{ItemID: id, ExecID: "active-run", SubscriptionID: sub.ID}
	e.registerExternalExecuteLease(start)
	h := map[string]string{HistoryExecItemHeader: id, HistoryExecIDHeader: "active-run", HistoryExecCapabilityHeader: start.HistoryCapability}
	historyCall(t, s, req, nil, 403)
	p := historyCall(t, s, req, h, 200)
	if p.Status != "partial" || len(p.Records) != 1 || p.Records[0].MessageID != m.ID {
		t.Fatalf("bad stacked scope, got %d records", len(p.Records))
	}
	if err := e.store.DeleteCC(rule.ID); err != nil {
		t.Fatal(err)
	}
	historyCall(t, s, req, h, 403)
}

func TestHistoryArchiveOwnerCannotRepeatOneStreamViaAliases(t *testing.T) {
	e, sub, _ := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	sub.Source.Profile = "confirmed"
	e.cfg.Subscriptions[0] = sub
	alias := sub
	alias.ID = "alias"
	e.cfg.Subscriptions = append(e.cfg.Subscriptions, alias)
	e.store.publishArchiveSources(e.cfg)
	s := &Server{engine: e, config: e.cfg, ownerControlToken: strings.Repeat("o", 32)}
	req := historyRequest{SubscriptionID: sub.ID, Also: []string{alias.ID}, Format: "jsonl", LocalOnly: true}
	historyCall(t, s, req, map[string]string{OwnerControlTokenHeader: s.ownerControlToken}, 400)
}
