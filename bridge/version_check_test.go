package bridge

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/internal/distribution"
)

func TestCompareSemver(t *testing.T) {
	tests := []struct {
		a    string
		b    string
		want int
		ok   bool
	}{
		{"v2.1.7", "v2.1.7", 0, true},
		{"v2.1.6", "v2.1.7", -1, true},
		{"v2.2.0", "v2.1.7", 1, true},
		{"v2.1.7-beta.1", "v2.1.7", -1, true},
		{"v2.1.7-beta.2", "v2.1.7-beta.10", -1, true},
		{"2.1.7+local", "v2.1.7", 0, true},
		{"dev", "v2.1.7", 0, false},
	}
	for _, tt := range tests {
		got, ok := compareSemver(tt.a, tt.b)
		if ok != tt.ok || got != tt.want {
			t.Fatalf("compareSemver(%q, %q) = (%d, %v), want (%d, %v)", tt.a, tt.b, got, ok, tt.want, tt.ok)
		}
	}
}

func TestVersionHasUpdate(t *testing.T) {
	tests := []struct {
		current string
		latest  string
		want    bool
	}{
		{"dev", "v2.1.7", true},
		{"v2.1.6", "v2.1.7", true},
		{"v2.1.7", "v2.1.7", false},
		{"v2.1.8", "v2.1.7", false},
		// Locally suffixed builds must not be rolled back onto the same-core
		// official release (8/13 incident regression, issue #692878).
		{"v2.3.3-hijackfix", "v2.3.3", false},
		{"2.3.3-hijackfix", "2.3.3", false},
		{"v2.3.3-hijackfix", "v2.3.4", true},
		{"v2.3.3-hijackfix", "v2.4.0", true},
		{"v2.3.4-hijackfix", "v2.3.3", false},
		// The update target must be a pure numeric release: suffixed builds
		// are local variants and never update targets (issue #694432).
		{"v2.1.7", "v2.1.8-rc.1", false},
		{"v2.1.7", "v2.1.7-hotfix", false},
		{"v2.3.3-hijackfix", "v2.3.4-custom", false},
		{"dev", "v2.1.8-hotfix", false},
		// Invalid formats are refused, on either side.
		{"v2.1.7", "latest", false},
		{"v2.1.7", "", false},
		{"v2.1", "v2.1.7", false},
		{"not-a-version", "v2.1.7", false},
		// Strictly greater core only: prerelease on the running build must not
		// leak into the decision.
		{"v2.1.7-beta.1", "v2.1.7", false},
		{"v2.1.7-beta.1", "v2.1.8", true},
		{"v2.1.7", "v2.1.7-beta.1", false},
	}
	for _, tt := range tests {
		got, _ := versionHasUpdate(tt.current, tt.latest)
		if got != tt.want {
			t.Fatalf("versionHasUpdate(%q, %q) = %v, want %v", tt.current, tt.latest, got, tt.want)
		}
	}
}

func TestVersionHasUpdateLocalSuffixReason(t *testing.T) {
	hasUpdate, reason := versionHasUpdate("v2.3.3-hijackfix", "v2.3.3")
	if hasUpdate {
		t.Fatal("suffixed build must not report an update against the same core release")
	}
	if strings.TrimSpace(reason) == "" {
		t.Fatal("expected a reason explaining the local-suffix refusal")
	}
}

func TestVersionHasUpdateRefusalReasons(t *testing.T) {
	tests := []struct {
		current string
		latest  string
	}{
		{"v2.1.7", "v2.1.8-hotfix"},
		{"v2.1.7", "latest"},
		{"not-a-version", "v2.1.7"},
	}
	for _, tt := range tests {
		hasUpdate, reason := versionHasUpdate(tt.current, tt.latest)
		if hasUpdate {
			t.Fatalf("versionHasUpdate(%q, %q) = true, want refusal", tt.current, tt.latest)
		}
		if strings.TrimSpace(reason) == "" {
			t.Fatalf("versionHasUpdate(%q, %q) refused without a reason", tt.current, tt.latest)
		}
	}
}

func TestHandleVersionCheck(t *testing.T) {
	manifest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/latest.json" {
			t.Fatalf("manifest path = %q, want /latest.json", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"version":  "v2.1.7",
			"commit":   "abc1234",
			"pub_date": time.Date(2026, 7, 2, 3, 53, 42, 0, time.UTC).Format(time.RFC3339),
			"notes":    "- release",
			"downloads": map[string]string{
				runtime.GOOS + "-" + runtime.GOARCH: "https://example.invalid/current-platform.tgz",
			},
			"files": []map[string]any{
				{
					"name":   "current-platform.tgz",
					"sha256": strings.Repeat("a", 64),
					"url":    "https://example.invalid/current-platform.tgz",
				},
			},
		})
	}))
	defer manifest.Close()
	t.Setenv("CC_STAND_UPDATE_MANIFEST_URL", manifest.URL+"/latest.json")

	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	defer store.Close()
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))
	server.SetBuildInfo(BuildInfo{Version: "v2.1.6", Commit: "old"})

	req := httptest.NewRequest(http.MethodGet, "/api/version/check", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got versionCheckResponse
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !got.HasUpdate {
		t.Fatalf("HasUpdate = false, want true")
	}
	if got.LatestVersion != "v2.1.7" || got.CurrentVersion != "v2.1.6" {
		t.Fatalf("versions = current %q latest %q", got.CurrentVersion, got.LatestVersion)
	}
	if got.DownloadURL == "" {
		t.Fatalf("DownloadURL should be set for current test host")
	}
	if got.UpdateToken == "" {
		t.Fatalf("UpdateToken should bind the checked release to this server")
	}
}

func TestHandleVersionCheckRefusesPackageWithoutSHA256(t *testing.T) {
	manifest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"version": "v2.3.1",
			"downloads": map[string]string{
				runtime.GOOS + "-" + runtime.GOARCH: manifestURL(r, "/pkg.tgz"),
			},
		})
	}))
	defer manifest.Close()
	t.Setenv("CC_STAND_UPDATE_MANIFEST_URL", manifest.URL)
	t.Setenv(RuntimeOwnerEnv, "")
	t.Setenv("CC_STAND_WEB_DIST", "")

	server, _ := newUpdateStatusTestServer(t)
	server.SetBuildInfo(BuildInfo{Version: "v2.3.0", Commit: "old"})
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/version/check", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got versionCheckResponse
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !got.HasUpdate || got.UpdateAction != UpdateActionApply {
		t.Fatalf("update = has_update=%v action=%q, want available standalone release", got.HasUpdate, got.UpdateAction)
	}
	if got.CanApplyUpdate || got.DownloadURL != "" || got.UpdateToken != "" {
		t.Fatalf("unverified package became executable: can_apply=%v download=%q token=%q", got.CanApplyUpdate, got.DownloadURL, got.UpdateToken)
	}
}

func TestValidReleaseSHA256(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want bool
	}{
		{name: "lowercase", raw: strings.Repeat("ab", sha256.Size), want: true},
		{name: "uppercase", raw: strings.Repeat("AB", sha256.Size), want: true},
		{name: "surrounding whitespace", raw: "  " + strings.Repeat("ab", sha256.Size) + "\n", want: true},
		{name: "missing", raw: ""},
		{name: "wrong length", raw: strings.Repeat("a", sha256.Size*2-1)},
		{name: "non hexadecimal", raw: strings.Repeat("g", sha256.Size*2)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := validReleaseSHA256(tt.raw); got != tt.want {
				t.Fatalf("validReleaseSHA256(%q) = %v, want %v", tt.raw, got, tt.want)
			}
		})
	}
}

func TestHandleVersionUpdateRejectsPackageWithoutSHA256BeforeDownload(t *testing.T) {
	var packageRequests atomic.Int32
	manifest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "v2.3.1",
				"downloads": map[string]string{
					runtime.GOOS + "-" + runtime.GOARCH: manifestURL(r, "/pkg.tgz"),
				},
			})
		case "/pkg.tgz":
			packageRequests.Add(1)
			_, _ = w.Write([]byte("unverified archive"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer manifest.Close()
	manifestURL := manifest.URL + "/latest.json"
	packageURL := manifest.URL + "/pkg.tgz"
	t.Setenv("CC_STAND_UPDATE_MANIFEST_URL", manifestURL)
	t.Setenv(RuntimeOwnerEnv, "")
	t.Setenv("CC_STAND_WEB_DIST", "")

	server, _ := newUpdateStatusTestServer(t)
	server.SetBuildInfo(BuildInfo{Version: "v2.3.0", Commit: "old"})
	release := releaseManifest{
		Version: "v2.3.1",
		Downloads: map[string]string{
			runtime.GOOS + "-" + runtime.GOARCH: packageURL,
		},
	}
	download := releaseDownload{URL: packageURL}
	token := server.versionUpdateToken(release, manifestURL, download, server.runtimeDistribution())
	body, err := json.Marshal(versionUpdateRequest{UpdateToken: token})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/version/update", bytes.NewReader(body)))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if packageRequests.Load() != 0 {
		t.Fatalf("package requests = %d, want zero", packageRequests.Load())
	}
	if !strings.Contains(rec.Body.String(), "SHA256") {
		t.Fatalf("body = %s, want SHA256 refusal", rec.Body.String())
	}
}

func TestHandleVersionCheckRoutesSourceInstallToMakeRestart(t *testing.T) {
	manifest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"version": "v2.3.1",
			"downloads": map[string]string{
				runtime.GOOS + "-" + runtime.GOARCH: "https://example.invalid/current-platform.tgz",
			},
		})
	}))
	defer manifest.Close()
	t.Setenv("CC_STAND_UPDATE_MANIFEST_URL", manifest.URL)

	dir := t.TempDir()
	webDist := filepath.Join(dir, "web-dist")
	if err := writeTestWebDist(webDist, "old"); err != nil {
		t.Fatalf("write Web dist: %v", err)
	}
	t.Setenv("CC_STAND_WEB_DIST", webDist)
	t.Setenv(RuntimeOwnerEnv, RuntimeOwnerSourceLaunchd)
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	defer store.Close()
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))
	server.SetBuildInfo(BuildInfo{Version: "v2.3.0", Commit: "old"})

	req := httptest.NewRequest(http.MethodGet, "/api/version/check", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got versionCheckResponse
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.UpdateAction != UpdateActionSourceRestart || got.CanApplyUpdate {
		t.Fatalf("update route = %q can_apply=%v, want source restart", got.UpdateAction, got.CanApplyUpdate)
	}
	if got.DownloadURL != "" {
		t.Fatalf("DownloadURL = %q, want empty for source install", got.DownloadURL)
	}
	if !strings.Contains(got.UpdateGuidance, "git pull && make restart") {
		t.Fatalf("UpdateGuidance = %q", got.UpdateGuidance)
	}
}

func TestHandleVersionUpdateRejectsSourceInstallBeforeNetworkOrWrites(t *testing.T) {
	var manifestRequests atomic.Int32
	manifest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		manifestRequests.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"version": "v2.3.1"})
	}))
	defer manifest.Close()
	t.Setenv("CC_STAND_UPDATE_MANIFEST_URL", manifest.URL)
	t.Setenv(RuntimeOwnerEnv, RuntimeOwnerSourceLaunchd)

	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	defer store.Close()
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))
	server.SetBuildInfo(BuildInfo{Version: "v2.3.0", Commit: "old"})

	req := httptest.NewRequest(http.MethodPost, "/api/version/update", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if manifestRequests.Load() != 0 {
		t.Fatalf("manifest requests = %d, want zero", manifestRequests.Load())
	}
	var body map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	if !strings.Contains(body["error"], "git pull && make restart") {
		t.Fatalf("body = %+v, want source update guidance", body)
	}
}

func TestHandleVersionUpdateRequiresCheckedPlanBeforeNetwork(t *testing.T) {
	var manifestRequests atomic.Int32
	manifest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		manifestRequests.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"version": "v2.3.1"})
	}))
	defer manifest.Close()
	t.Setenv("CC_STAND_UPDATE_MANIFEST_URL", manifest.URL)
	t.Setenv(RuntimeOwnerEnv, "")
	t.Setenv("CC_STAND_WEB_DIST", "")

	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	defer store.Close()
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))
	server.SetBuildInfo(BuildInfo{Version: "v2.3.0", Commit: "old"})

	req := httptest.NewRequest(http.MethodPost, "/api/version/update", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if manifestRequests.Load() != 0 {
		t.Fatalf("manifest requests = %d, want zero", manifestRequests.Load())
	}
}

func TestHandleVersionUpdateRejectsStalePlanBeforePackageDownload(t *testing.T) {
	var release atomic.Int32
	var packageRequests atomic.Int32
	manifest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest.json":
			version := "v2.3.1"
			packagePath := "/v231.tgz"
			if release.Load() == 1 {
				version = "v2.3.2"
				packagePath = "/v232.tgz"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": version,
				"downloads": map[string]string{
					runtime.GOOS + "-" + runtime.GOARCH: manifestURL(r, packagePath),
				},
				"files": []map[string]any{
					{
						"name":   strings.TrimPrefix(packagePath, "/"),
						"sha256": strings.Repeat("a", 64),
						"url":    manifestURL(r, packagePath),
					},
				},
			})
		case "/v231.tgz", "/v232.tgz":
			packageRequests.Add(1)
			_, _ = w.Write([]byte("unexpected"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer manifest.Close()
	t.Setenv("CC_STAND_UPDATE_MANIFEST_URL", manifest.URL+"/latest.json")
	t.Setenv(RuntimeOwnerEnv, "")
	t.Setenv("CC_STAND_WEB_DIST", "")

	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	defer store.Close()
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))
	server.SetBuildInfo(BuildInfo{Version: "v2.3.0", Commit: "old"})

	checkReq := httptest.NewRequest(http.MethodGet, "/api/version/check", nil)
	checkRec := httptest.NewRecorder()
	server.Handler().ServeHTTP(checkRec, checkReq)
	if checkRec.Code != http.StatusOK {
		t.Fatalf("check status = %d, body = %s", checkRec.Code, checkRec.Body.String())
	}
	var check versionCheckResponse
	if err := json.NewDecoder(checkRec.Body).Decode(&check); err != nil {
		t.Fatalf("decode check response: %v", err)
	}
	release.Store(1)
	body, err := json.Marshal(versionUpdateRequest{UpdateToken: check.UpdateToken})
	if err != nil {
		t.Fatal(err)
	}
	updateReq := httptest.NewRequest(http.MethodPost, "/api/version/update", bytes.NewReader(body))
	updateRec := httptest.NewRecorder()
	server.Handler().ServeHTTP(updateRec, updateReq)

	if updateRec.Code != http.StatusConflict {
		t.Fatalf("status = %d, body = %s", updateRec.Code, updateRec.Body.String())
	}
	if packageRequests.Load() != 0 {
		t.Fatalf("package requests = %d, want zero", packageRequests.Load())
	}
}

func TestHandleVersionUpdateAllowsOnlyOneApplyInFlight(t *testing.T) {
	binary := []byte("#!/bin/sh\necho cc-stand\n")
	archive := testTarGz(t, "cc-stand-v2.3.1-"+runtime.GOOS+"-"+runtime.GOARCH, binary)
	archiveSum := sha256.Sum256(archive)
	archiveSHA := hex.EncodeToString(archiveSum[:])
	var packageRequests atomic.Int32
	packageStarted := make(chan struct{}, 1)
	releasePackage := make(chan struct{})
	manifest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "v2.3.1",
				"downloads": map[string]string{
					runtime.GOOS + "-" + runtime.GOARCH: manifestURL(r, "/pkg.tgz"),
				},
				"files": []map[string]any{
					{
						"name":   "pkg.tgz",
						"sha256": archiveSHA,
						"url":    manifestURL(r, "/pkg.tgz"),
					},
				},
			})
		case "/pkg.tgz":
			if packageRequests.Add(1) == 1 {
				packageStarted <- struct{}{}
				<-releasePackage
			}
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer manifest.Close()
	t.Setenv("CC_STAND_UPDATE_MANIFEST_URL", manifest.URL+"/latest.json")
	t.Setenv(RuntimeOwnerEnv, "")
	t.Setenv("CC_STAND_WEB_DIST", "")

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

	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	defer store.Close()
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))
	server.SetBuildInfo(BuildInfo{Version: "v2.3.0", Commit: "old"})
	handler := server.Handler()

	checkRec := httptest.NewRecorder()
	handler.ServeHTTP(checkRec, httptest.NewRequest(http.MethodGet, "/api/version/check", nil))
	var check versionCheckResponse
	if err := json.NewDecoder(checkRec.Body).Decode(&check); err != nil {
		t.Fatalf("decode check response: %v", err)
	}
	body, err := json.Marshal(versionUpdateRequest{UpdateToken: check.UpdateToken})
	if err != nil {
		t.Fatal(err)
	}

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/version/update", bytes.NewReader(body)))
		firstDone <- rec
	}()
	select {
	case <-packageStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("first update did not start package download")
	}

	secondRec := httptest.NewRecorder()
	handler.ServeHTTP(secondRec, httptest.NewRequest(http.MethodPost, "/api/version/update", bytes.NewReader(body)))
	if secondRec.Code != http.StatusConflict {
		close(releasePackage)
		t.Fatalf("second status = %d, body = %s", secondRec.Code, secondRec.Body.String())
	}
	if got := packageRequests.Load(); got != 1 {
		close(releasePackage)
		t.Fatalf("package requests = %d, want one", got)
	}
	close(releasePackage)
	select {
	case firstRec := <-firstDone:
		if firstRec.Code != http.StatusOK {
			t.Fatalf("first status = %d, body = %s", firstRec.Code, firstRec.Body.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first update did not finish")
	}

	thirdRec := httptest.NewRecorder()
	handler.ServeHTTP(thirdRec, httptest.NewRequest(http.MethodPost, "/api/version/update", bytes.NewReader(body)))
	if thirdRec.Code != http.StatusConflict {
		t.Fatalf("post-success status = %d, body = %s", thirdRec.Code, thirdRec.Body.String())
	}
	if got := packageRequests.Load(); got != 1 {
		t.Fatalf("post-success package requests = %d, want retained single apply", got)
	}
}

func TestHandleVersionUpdateRejectsOwnershipCutoverBeforeInstall(t *testing.T) {
	binary := []byte("#!/bin/sh\necho cc-stand\n")
	archive := testTarGz(t, "cc-stand-v2.3.1-"+runtime.GOOS+"-"+runtime.GOARCH, binary)
	archiveSum := sha256.Sum256(archive)
	archiveSHA := hex.EncodeToString(archiveSum[:])
	packageStarted := make(chan struct{}, 1)
	releasePackage := make(chan struct{})
	manifest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "v2.3.1",
				"downloads": map[string]string{
					runtime.GOOS + "-" + runtime.GOARCH: manifestURL(r, "/pkg.tgz"),
				},
				"files": []map[string]any{{
					"name": "pkg.tgz", "sha256": archiveSHA, "url": manifestURL(r, "/pkg.tgz"),
				}},
			})
		case "/pkg.tgz":
			packageStarted <- struct{}{}
			<-releasePackage
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer manifest.Close()
	t.Setenv("CC_STAND_UPDATE_MANIFEST_URL", manifest.URL+"/latest.json")
	t.Setenv(RuntimeOwnerEnv, "")
	t.Setenv("CC_STAND_WEB_DIST", "")

	var installs atomic.Int32
	oldInstallUpdateBinary := installUpdateBinary
	installUpdateBinary = func(string, []byte) error {
		installs.Add(1)
		return nil
	}
	t.Cleanup(func() { installUpdateBinary = oldInstallUpdateBinary })

	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))
	server.SetBuildInfo(BuildInfo{Version: "v2.3.0", Commit: "old"})
	handler := server.Handler()
	checkRec := httptest.NewRecorder()
	handler.ServeHTTP(checkRec, httptest.NewRequest(http.MethodGet, "/api/version/check", nil))
	var check versionCheckResponse
	if err := json.NewDecoder(checkRec.Body).Decode(&check); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(versionUpdateRequest{UpdateToken: check.UpdateToken})
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/version/update", bytes.NewReader(body)))
		done <- rec
	}()
	select {
	case <-packageStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("update did not start package download")
	}
	if err := os.Setenv(RuntimeOwnerEnv, RuntimeOwnerSourceLaunchd); err != nil {
		t.Fatal(err)
	}
	close(releasePackage)
	select {
	case rec := <-done:
		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("update did not finish after ownership cutover")
	}
	if got := installs.Load(); got != 0 {
		t.Fatalf("install calls = %d, want zero after ownership cutover", got)
	}
}

func TestHandleVersionUpdateInstallsAndRestarts(t *testing.T) {
	binary := []byte("#!/bin/sh\necho cc-stand\n")
	archive := testTarGz(t, "cc-stand-v2.1.8-"+runtime.GOOS+"-"+runtime.GOARCH, binary)
	sum := sha256.Sum256(archive)
	archiveSHA := hex.EncodeToString(sum[:])

	manifest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "v2.1.8",
				"commit":  "new",
				"downloads": map[string]string{
					runtime.GOOS + "-" + runtime.GOARCH: manifestURL(r, "/pkg.tgz"),
				},
				"files": []map[string]any{
					{
						"name":   "pkg.tgz",
						"sha256": archiveSHA,
						"url":    manifestURL(r, "/pkg.tgz"),
					},
				},
			})
		case "/pkg.tgz":
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer manifest.Close()
	t.Setenv("CC_STAND_UPDATE_MANIFEST_URL", manifest.URL+"/latest.json")
	t.Setenv(RuntimeOwnerEnv, "")
	t.Setenv("CC_STAND_WEB_DIST", "")

	var installedPath string
	var installedBinary []byte
	var restartExec string
	var restartArgs []string
	oldCurrentExecutablePath := currentExecutablePath
	oldInstallUpdateBinary := installUpdateBinary
	oldStartUpdatedServer := startUpdatedServer
	oldExitProcess := exitProcess
	currentExecutablePath = func() (string, error) { return "/tmp/cc-stand", nil }
	installUpdateBinary = func(path string, b []byte) error {
		installedPath = path
		installedBinary = append([]byte(nil), b...)
		return nil
	}
	startUpdatedServer = func(path string, args []string) error {
		restartExec = path
		restartArgs = append([]string(nil), args...)
		return nil
	}
	exitProcess = func() {}
	t.Cleanup(func() {
		currentExecutablePath = oldCurrentExecutablePath
		installUpdateBinary = oldInstallUpdateBinary
		startUpdatedServer = oldStartUpdatedServer
		exitProcess = oldExitProcess
	})

	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.ServerAddr = ":18420"
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	defer store.Close()
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))
	server.SetBuildInfo(BuildInfo{Version: "v2.1.7", Commit: "old"})
	server.SetListenAddr(":18421")

	checkReq := httptest.NewRequest(http.MethodGet, "/api/version/check", nil)
	checkRec := httptest.NewRecorder()
	server.Handler().ServeHTTP(checkRec, checkReq)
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
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got versionUpdateResponse
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !got.Restarting || got.InstalledVersion != "v2.1.8" {
		t.Fatalf("response = %+v, want restarting v2.1.8", got)
	}
	if installedPath != "/tmp/cc-stand" || !bytes.Equal(installedBinary, binary) {
		t.Fatalf("installed path/binary = %q/%q", installedPath, string(installedBinary))
	}
	if restartExec != "/tmp/cc-stand" {
		t.Fatalf("restart exec = %q", restartExec)
	}
	wantArgs := []string{"server", "--config", filepath.Join(dir, "config.yaml"), "--addr", ":18421", "--start-daemon"}
	if !equalStringSlices(restartArgs, wantArgs) {
		t.Fatalf("restart args = %#v, want %#v", restartArgs, wantArgs)
	}
}

func testTarGz(t *testing.T, name string, payload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{
		Name: name,
		Mode: 0o755,
		Size: int64(len(payload)),
	}); err != nil {
		t.Fatalf("write tar header: %v", err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatalf("write tar payload: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buf.Bytes()
}

func TestUpdateManifestURLFollowsDistribution(t *testing.T) {
	original := distribution.Distribution
	t.Cleanup(func() { distribution.Distribution = original })

	t.Setenv("CC_STAND_UPDATE_MANIFEST_URL", "")
	distribution.Distribution = distribution.OSS
	if got := updateManifestURL(); got != distribution.DefaultUpdateManifestURL {
		t.Fatalf("oss manifest = %q, want %q", got, distribution.DefaultUpdateManifestURL)
	}
	// The public source carries no internal endpoints: without the internal
	// overlay's distribution_internal.go an internal build resolves to the
	// public value too. The overlay repo pins the injected literal itself.
	distribution.Distribution = distribution.Internal
	if got := updateManifestURL(); got != distribution.UpdateManifestURL() {
		t.Fatalf("internal manifest = %q, want %q", got, distribution.UpdateManifestURL())
	}

	t.Setenv("CC_STAND_UPDATE_MANIFEST_URL", "https://example.test/latest.json")
	if got := updateManifestURL(); got != "https://example.test/latest.json" {
		t.Fatalf("env override = %q, want explicit override to win", got)
	}
}

func manifestURL(r *http.Request, path string) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host + path
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
