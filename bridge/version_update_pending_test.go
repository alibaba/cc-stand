package bridge

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

func newVersionManifestServer(t *testing.T, version string) *httptest.Server {
	t.Helper()
	archive := testTarGz(t, "cc-stand-"+version+"-"+runtime.GOOS+"-"+runtime.GOARCH, []byte("#!/bin/sh\necho cc-stand\n"))
	sum := sha256.Sum256(archive)
	archiveSHA := hex.EncodeToString(sum[:])
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": version,
				"commit":  "new",
				"downloads": map[string]string{
					runtime.GOOS + "-" + runtime.GOARCH: manifestURL(r, "/pkg.tgz"),
				},
				"files": []map[string]any{
					{"name": "pkg.tgz", "sha256": archiveSHA, "url": manifestURL(r, "/pkg.tgz")},
				},
			})
		case "/pkg.tgz":
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestUpdateConfirmed(t *testing.T) {
	tests := []struct {
		running  string
		expected string
		want     bool
	}{
		{"v2.1.8", "v2.1.8", true},
		{"v2.1.9", "v2.1.8", true},
		{"v2.2.0", "v2.1.8", true},
		{"v2.1.7", "v2.1.8", false},
		// A suffixed build on the same or higher core is the local variant of
		// that core and counts as the update having taken effect.
		{"v2.1.8-hotfix", "v2.1.8", true},
		{"v2.1.9-custom", "v2.1.8", true},
		{"v2.1.7-hotfix", "v2.1.8", false},
		{"dev", "v2.1.8", false},
		{"", "v2.1.8", false},
	}
	for _, tt := range tests {
		if got := updateConfirmed(tt.running, tt.expected); got != tt.want {
			t.Fatalf("updateConfirmed(%q, %q) = %v, want %v", tt.running, tt.expected, got, tt.want)
		}
	}
}

func newUpdateStatusTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	t.Cleanup(func() { store.Close() })
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))
	return server, dir
}

func statusPendingUpdate(t *testing.T, server *Server) map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got struct {
		PendingUpdate map[string]any `json:"pending_update"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	return got.PendingUpdate
}

// An incumbent that keeps serving while the successor gave up (exit code 3)
// must report the update as unconfirmed instead of silently pretending the
// old version is the updated one (issue #694432).
func TestStatusReportsUnconfirmedUpdate(t *testing.T) {
	oldGrace := pendingUpdateConfirmGrace
	pendingUpdateConfirmGrace = time.Hour
	t.Cleanup(func() { pendingUpdateConfirmGrace = oldGrace })

	server, dir := newUpdateStatusTestServer(t)
	server.SetBuildInfo(BuildInfo{Version: "v2.1.7", Commit: "old"})
	if err := server.writeUpdatePending(pendingUpdate{
		ExpectedVersion: "v2.1.8",
		RequestedAt:     time.Now().Add(-2 * time.Hour),
	}); err != nil {
		t.Fatalf("writeUpdatePending() error = %v", err)
	}

	pending := statusPendingUpdate(t, server)
	if pending == nil {
		t.Fatal("pending_update missing from /api/status while the old version still serves")
	}
	if pending["expected_version"] != "v2.1.8" {
		t.Fatalf("expected_version = %v, want v2.1.8", pending["expected_version"])
	}
	if pending["unconfirmed"] != true {
		t.Fatalf("unconfirmed = %v, want true past the confirm grace", pending["unconfirmed"])
	}

	// Inside the grace window the restart may still be in progress.
	if err := server.writeUpdatePending(pendingUpdate{
		ExpectedVersion: "v2.1.8",
		RequestedAt:     time.Now(),
	}); err != nil {
		t.Fatalf("writeUpdatePending() error = %v", err)
	}
	pending = statusPendingUpdate(t, server)
	if pending == nil || pending["unconfirmed"] != false {
		t.Fatalf("pending = %v, want present and still restarting inside grace", pending)
	}

	// Once a process with the expected (or higher) core version serves, the
	// update is confirmed and the marker disappears.
	server.SetBuildInfo(BuildInfo{Version: "v2.1.8", Commit: "new"})
	if pending := statusPendingUpdate(t, server); pending != nil {
		t.Fatalf("pending_update = %v, want confirmed and cleared", pending)
	}
	if _, err := os.Stat(filepath.Join(dir, updatePendingFileName)); !os.IsNotExist(err) {
		t.Fatalf("marker file still present after confirmation, err = %v", err)
	}
}

// The update handler must persist the marker before spawning the successor so
// the restart outcome is observable even though this process exits.
func TestHandleVersionUpdateWritesPendingMarker(t *testing.T) {
	oldCurrentExecutablePath := currentExecutablePath
	oldInstallUpdateBinary := installUpdateBinary
	oldStartUpdatedServer := startUpdatedServer
	oldExitProcess := exitProcess
	currentExecutablePath = func() (string, error) { return "/tmp/cc-stand", nil }
	installUpdateBinary = func(string, []byte) error { return nil }
	startUpdatedServer = func(string, []string) error { return nil }
	exitProcess = func() {}
	t.Cleanup(func() {
		currentExecutablePath = oldCurrentExecutablePath
		installUpdateBinary = oldInstallUpdateBinary
		startUpdatedServer = oldStartUpdatedServer
		exitProcess = oldExitProcess
	})

	server, dir := newUpdateStatusTestServer(t)
	server.SetBuildInfo(BuildInfo{Version: "v2.1.7", Commit: "old"})
	manifest := newVersionManifestServer(t, "v2.1.8")
	t.Setenv("CC_STAND_UPDATE_MANIFEST_URL", manifest.URL+"/latest.json")

	handler := server.Handler()
	checkRec := httptest.NewRecorder()
	handler.ServeHTTP(checkRec, httptest.NewRequest(http.MethodGet, "/api/version/check", nil))
	if checkRec.Code != http.StatusOK {
		t.Fatalf("check status = %d, body = %s", checkRec.Code, checkRec.Body.String())
	}
	var check versionCheckResponse
	if err := json.NewDecoder(checkRec.Body).Decode(&check); err != nil {
		t.Fatalf("decode check response: %v", err)
	}
	requestBody, err := json.Marshal(versionUpdateRequest{UpdateToken: check.UpdateToken})
	if err != nil {
		t.Fatalf("marshal update request: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/version/update", bytes.NewReader(requestBody))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	data, err := os.ReadFile(filepath.Join(dir, updatePendingFileName))
	if err != nil {
		t.Fatalf("pending update marker not written: %v", err)
	}
	var marker pendingUpdate
	if err := json.Unmarshal(data, &marker); err != nil {
		t.Fatalf("decode marker: %v", err)
	}
	if marker.ExpectedVersion != "v2.1.8" {
		t.Fatalf("marker expected version = %q, want v2.1.8", marker.ExpectedVersion)
	}
	if marker.RequestedAt.IsZero() {
		t.Fatal("marker requested_at is zero")
	}
}
