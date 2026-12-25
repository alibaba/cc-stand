package bridge

import (
	"net/http"
	"testing"
)

func TestDataDirOpenOwnerOnly(t *testing.T) {
	server, _, _ := newStandAPIFixture(t, false)
	var opened []string
	previous := revealLocal
	revealLocal = func(dir string, _ bool) error { opened = append(opened, dir); return nil }
	t.Cleanup(func() { revealLocal = previous })
	handler := server.Handler()

	rec := standAPIRequest(handler, http.MethodPost, "/api/data-dir/open", "", map[string]string{ProxySubscriptionHeader: "sub-self"})
	if rec.Code != http.StatusForbidden || len(opened) != 0 {
		t.Fatalf("agent request = %d, opened %v; want 403 and nothing opened", rec.Code, opened)
	}
	rec = standAPIRequest(handler, http.MethodGet, "/api/data-dir/open", "", ownerOrigin)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET = %d, want 405", rec.Code)
	}
	rec = standAPIRequest(handler, http.MethodPost, "/api/data-dir/open", "", ownerOrigin)
	if rec.Code != http.StatusOK || len(opened) != 1 || opened[0] != server.configSnapshot().Runtime.DataDir {
		t.Fatalf("owner request = %d %s, opened %v", rec.Code, rec.Body.String(), opened)
	}
}
