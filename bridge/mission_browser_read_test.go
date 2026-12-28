package bridge

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMissionBrowserReadsWhileAnotherSubscriptionRuns(t *testing.T) {
	engine, source, target, _, originID := newMissionFlowTestEngine(t)
	result, err := engine.MissionRecordCommand(t.Context(), "start", MissionRecordRequest{
		ProxySubscriptionID: target.ID, Goal: stringPointer("浏览器查询合成事项"),
	}, "", true)
	if err != nil {
		t.Fatal(err)
	}
	record := result.(MissionRecordView).MissionRecord
	server, err := NewServer("", engine.cfg, engine)
	if err != nil {
		t.Fatal(err)
	}
	installMissionTestTurn(t, engine, source.ID, originID)
	for _, tc := range []struct {
		name string
		path string
	}{
		{"empty list", "/api/missions?subscription_id=" + source.ID},
		{"populated list", "/api/missions?subscription_id=" + target.ID},
		{"detail", "/api/missions/" + record.ID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8420"+tc.path, nil)
			// A same-origin browser GET omits Origin, including while another
			// subscription has an active Proxy Turn.
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("Referer", "http://127.0.0.1:8420/subscriptions/"+target.ID)
			rr := httptest.NewRecorder()
			server.Handler().ServeHTTP(rr, req)
			if rr.Code != http.StatusOK {
				t.Fatalf("GET status = %d, body = %s", rr.Code, rr.Body.String())
			}
			if tc.name == "detail" {
				var detail MissionRecordDetail
				if err := json.Unmarshal(rr.Body.Bytes(), &detail); err != nil {
					t.Fatal(err)
				}
				if detail.Record.ID != record.ID || len(detail.Messages) != 0 {
					t.Fatalf("unexpected detail: %+v", detail)
				}
			} else {
				var page MissionRecordPage
				if err := json.Unmarshal(rr.Body.Bytes(), &page); err != nil {
					t.Fatal(err)
				}
				if page.Records == nil || page.NextOffset != nil {
					t.Fatalf("invalid page: %+v", page)
				}
				if tc.name == "empty list" && len(page.Records) != 0 || tc.name == "populated list" && (len(page.Records) != 1 || page.Records[0].ID != record.ID) {
					t.Fatalf("unexpected records: %+v", page.Records)
				}
			}
		})
	}
	if len(engine.store.ListInbox()) != 1 || !server.hasActiveStandardProxyTurn() {
		t.Fatal("browser reads changed the active Turn or Inbox")
	}
}

func TestMissionBrowserReadAuthorityDoesNotAuthorizeOtherCallers(t *testing.T) {
	engine, source, _, _, originID := newMissionFlowTestEngine(t)
	server, err := NewServer("", engine.cfg, engine)
	if err != nil {
		t.Fatal(err)
	}
	capability := installMissionTestTurn(t, engine, source.ID, originID)
	for _, tc := range []struct {
		name, method, site, origin, referer string
		proxy                               bool
	}{
		{name: "anonymous GET", method: http.MethodGet},
		{name: "referer alone", method: http.MethodGet, referer: "http://127.0.0.1:8420/"},
		{name: "same site", method: http.MethodGet, site: "same-site"},
		{name: "cross site", method: http.MethodGet, site: "cross-site"},
		{name: "direct navigation", method: http.MethodGet, site: "none"},
		{name: "cross origin wins", method: http.MethodGet, site: "same-origin", origin: "https://example.invalid"},
		{name: "null origin wins", method: http.MethodGet, site: "same-origin", origin: "null"},
		{name: "invalid origin wins", method: http.MethodGet, site: "same-origin", origin: "://invalid"},
		{name: "proxy cannot use owner API", method: http.MethodGet, site: "same-origin", proxy: true},
		{name: "write still needs existing authority", method: http.MethodPost, site: "same-origin", referer: "http://127.0.0.1:8420/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "http://127.0.0.1:8420/api/missions", nil)
			req.Header.Set("Sec-Fetch-Site", tc.site)
			req.Header.Set("Origin", tc.origin)
			req.Header.Set("Referer", tc.referer)
			if tc.proxy {
				req.Header.Set(ProxySubscriptionHeader, source.ID)
				req.Header.Set(ProxyTurnCapabilityHeader, capability)
			}
			rr := httptest.NewRecorder()
			server.Handler().ServeHTTP(rr, req)
			if rr.Code != http.StatusForbidden {
				t.Fatalf("unauthorized request status = %d, body = %s", rr.Code, rr.Body.String())
			}
		})
	}
}
