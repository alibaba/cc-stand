package bridge

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/bridge/tree"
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

func TestTreeRevealResolvesInsideNestedStand(t *testing.T) {
	server, _, _ := newStandAPIFixture(t, false)
	dataDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := tree.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	stand, err := workspace.CreateStand("", "评审", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.WriteFile(stand.Path+"/notes.md", []byte("x"), ""); err != nil {
		t.Fatal(err)
	}
	server.SetWorkspace(workspace)
	type reveal struct {
		target string
		pick   bool
	}
	var got []reveal
	previous := revealLocal
	revealLocal = func(target string, pick bool) error { got = append(got, reveal{target, pick}); return nil }
	t.Cleanup(func() { revealLocal = previous })
	handler := server.Handler()

	rec := standAPIRequest(handler, http.MethodPost, "/api/tree/reveal", `{"path":"`+stand.Path+`/notes.md"}`, ownerOrigin)
	if rec.Code != http.StatusOK || len(got) != 1 || !got[0].pick || filepath.Base(got[0].target) != "notes.md" || !strings.HasPrefix(got[0].target, dataDir) {
		t.Fatalf("reveal = %d %s, got %+v", rec.Code, rec.Body.String(), got)
	}
	rec = standAPIRequest(handler, http.MethodPost, "/api/tree/reveal", `{"path":"../etc"}`, ownerOrigin)
	if rec.Code != http.StatusNotFound || len(got) != 1 {
		t.Fatalf("escape = %d, got %+v; want 404 and nothing revealed", rec.Code, got)
	}
	rec = standAPIRequest(handler, http.MethodPost, "/api/tree/reveal", `{"path":"x.md"}`, map[string]string{ProxySubscriptionHeader: "sub-self"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("agent reveal = %d, want 403", rec.Code)
	}
}
