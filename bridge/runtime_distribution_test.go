package bridge

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/alibaba/cc-stand/dingconfig"
)

func TestRuntimeDistributionLegacySourceInstallFallsBackToEmbedded(t *testing.T) {
	dataDir := t.TempDir()
	webDist := filepath.Join(dataDir, "web-dist")
	if err := writeTestWebDist(webDist, "stale external"); err != nil {
		t.Fatalf("write external web dist: %v", err)
	}
	embedded := fstest.MapFS{
		"index.html": &fstest.MapFile{Data: []byte("current embedded")},
	}

	distribution := ResolveRuntimeDistribution(RuntimeDistributionConfig{
		Build:          BuildInfo{Version: "v2.3.1", Commit: "new"},
		EmbeddedWebFS:  embedded,
		DataDir:        dataDir,
		ExecutablePath: filepath.Join(dataDir, "bin", "cc-stand"),
		WebDistPath:    webDist,
		Platform:       "darwin",
	})

	page, err := fs.ReadFile(distribution.WebFS(), "index.html")
	if err != nil {
		t.Fatalf("read selected web UI: %v", err)
	}
	if got, want := string(page), "current embedded"; got != want {
		t.Fatalf("selected web UI = %q, want %q", got, want)
	}
	info := distribution.Info()
	if info.Owner != RuntimeOwnerSourceLaunchd || info.WebSource != RuntimeWebSourceEmbedded {
		t.Fatalf("distribution info = %+v, want source-launchd with embedded Web", info)
	}
	if policy := distribution.UpdatePolicy(); policy.Action != UpdateActionSourceRestart || policy.CanApply {
		t.Fatalf("update policy = %+v, want source restart without in-app apply", policy)
	}
}

func TestServerServesEmbeddedWebWhenLegacySourceResourcesAreStale(t *testing.T) {
	dataDir := t.TempDir()
	webDist := filepath.Join(dataDir, "web-dist")
	if err := writeTestWebDist(webDist, "stale external"); err != nil {
		t.Fatalf("write external web dist: %v", err)
	}
	t.Setenv("CC_STAND_WEB_DIST", webDist)
	t.Setenv(RuntimeOwnerEnv, "")

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dataDir
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	defer store.Close()
	server := mustNewServer(t, filepath.Join(dataDir, "config.yaml"), cfg, NewEngine(cfg, store))
	server.SetBuildInfo(BuildInfo{Version: "v2.3.1", Commit: "new"})
	server.SetWebFS(fstest.MapFS{
		"index.html": &fstest.MapFile{Data: []byte("current embedded")},
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got, want := rec.Body.String(), "current embedded"; got != want {
		t.Fatalf("served Web UI = %q, want %q", got, want)
	}
}

func TestRuntimeDistributionRejectsManagedMarkerWithoutBuildCommit(t *testing.T) {
	dataDir := t.TempDir()
	webDist := filepath.Join(dataDir, "web-dist")
	if err := writeTestWebDist(webDist, "external without commit"); err != nil {
		t.Fatalf("write external web dist: %v", err)
	}
	if err := writeTestWebMarker(webDist, webResourceMarker{
		Protocol: webResourceMarkerProtocol,
		Version:  "v2.3.1",
	}); err != nil {
		t.Fatalf("write Web marker: %v", err)
	}
	embedded := fstest.MapFS{
		"index.html": &fstest.MapFile{Data: []byte("current embedded")},
	}

	distribution := ResolveRuntimeDistribution(RuntimeDistributionConfig{
		Build:         BuildInfo{Version: "v2.3.1", Commit: "build-commit"},
		EmbeddedWebFS: embedded,
		DataDir:       dataDir,
		RuntimeOwner:  RuntimeOwnerSourceLaunchd,
		WebDistPath:   webDist,
		Platform:      "darwin",
	})

	page, err := fs.ReadFile(distribution.WebFS(), "index.html")
	if err != nil {
		t.Fatalf("read selected Web UI: %v", err)
	}
	if got, want := string(page), "current embedded"; got != want {
		t.Fatalf("selected Web UI = %q, want %q", got, want)
	}
}

func TestRuntimeDistributionRejectsManagedMarkerWhenBuildCommitIsUnknown(t *testing.T) {
	dataDir := t.TempDir()
	webDist := filepath.Join(dataDir, "web-dist")
	if err := writeTestWebDist(webDist, "same-version external"); err != nil {
		t.Fatalf("write external web dist: %v", err)
	}
	if err := writeTestWebMarker(webDist, webResourceMarker{
		Protocol: webResourceMarkerProtocol,
		Version:  "v2.3.1",
		Commit:   "external-commit",
	}); err != nil {
		t.Fatalf("write Web marker: %v", err)
	}
	embedded := fstest.MapFS{
		"index.html": &fstest.MapFile{Data: []byte("current embedded")},
	}

	distribution := ResolveRuntimeDistribution(RuntimeDistributionConfig{
		Build:         BuildInfo{Version: "v2.3.1"},
		EmbeddedWebFS: embedded,
		DataDir:       dataDir,
		RuntimeOwner:  RuntimeOwnerSourceLaunchd,
		WebDistPath:   webDist,
		Platform:      "darwin",
	})

	page, err := fs.ReadFile(distribution.WebFS(), "index.html")
	if err != nil {
		t.Fatalf("read selected Web UI: %v", err)
	}
	if got, want := string(page), "current embedded"; got != want {
		t.Fatalf("selected Web UI = %q, want %q", got, want)
	}
	if info := distribution.Info(); info.WebSource != RuntimeWebSourceEmbedded || !info.IsCoherent {
		t.Fatalf("distribution info = %+v, want coherent embedded fallback", info)
	}
}

func TestRuntimeDistributionManagedWebSnapshotSurvivesDirectoryReplacement(t *testing.T) {
	dataDir := t.TempDir()
	webDist := filepath.Join(dataDir, "web-dist")
	build := BuildInfo{Version: "v2.3.1", Commit: "old-commit"}
	if err := writeTestWebDist(webDist, "old coherent Web"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webDist, "asset.js"), []byte("old asset"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeTestWebMarker(webDist, webResourceMarker{
		Protocol: webResourceMarkerProtocol,
		Version:  build.Version,
		Commit:   build.Commit,
	}); err != nil {
		t.Fatal(err)
	}
	distribution := ResolveRuntimeDistribution(RuntimeDistributionConfig{
		Build:         build,
		EmbeddedWebFS: fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("embedded")}},
		RuntimeOwner:  RuntimeOwnerSourceLaunchd,
		WebDistPath:   webDist,
		Platform:      "darwin",
	})

	if err := os.RemoveAll(webDist); err != nil {
		t.Fatal(err)
	}
	if err := writeTestWebDist(webDist, "new mismatched Web"); err != nil {
		t.Fatal(err)
	}
	if err := writeTestWebMarker(webDist, webResourceMarker{
		Protocol: webResourceMarkerProtocol,
		Version:  "v2.3.2",
		Commit:   "new-commit",
	}); err != nil {
		t.Fatal(err)
	}

	page, err := fs.ReadFile(distribution.WebFS(), "index.html")
	if err != nil {
		t.Fatalf("read mounted Web snapshot: %v", err)
	}
	if got, want := string(page), "old coherent Web"; got != want {
		t.Fatalf("mounted Web changed after directory replacement: got %q, want %q", got, want)
	}
	mux := http.NewServeMux()
	mountWebUI(mux, distribution.WebFS())
	req := httptest.NewRequest(http.MethodGet, "/asset.js", nil)
	req.Header.Set("Range", "bytes=0-2")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "old" {
		t.Fatalf("snapshot range response = %d/%q, want 206/%q", rec.Code, rec.Body.String(), "old")
	}
}

func TestRuntimeDistributionRejectsExplicitStandaloneOwner(t *testing.T) {
	embedded := fstest.MapFS{
		"index.html": &fstest.MapFile{Data: []byte("embedded")},
	}
	distribution := ResolveRuntimeDistribution(RuntimeDistributionConfig{
		Build:         BuildInfo{Version: "v2.3.1", Commit: "build-commit"},
		EmbeddedWebFS: embedded,
		RuntimeOwner:  RuntimeOwnerStandalone,
		Platform:      "darwin",
	})

	if info := distribution.Info(); info.Owner != RuntimeOwnerUnknown || info.WebSource != RuntimeWebSourceEmbedded {
		t.Fatalf("distribution info = %+v, want unknown owner with embedded fallback", info)
	}
	if policy := distribution.UpdatePolicy(); policy.Action != UpdateActionManual || policy.CanApply {
		t.Fatalf("update policy = %+v, want fail-closed manual update", policy)
	}
}

func TestRuntimeDistributionGenericResourcesLayoutStaysCustom(t *testing.T) {
	resourcesDir := filepath.Join(t.TempDir(), "resources")
	webDist := filepath.Join(resourcesDir, "web-dist")
	if err := writeTestWebDist(webDist, "custom external"); err != nil {
		t.Fatalf("write external Web dist: %v", err)
	}
	embedded := fstest.MapFS{
		"index.html": &fstest.MapFile{Data: []byte("embedded")},
	}
	distribution := ResolveRuntimeDistribution(RuntimeDistributionConfig{
		Build:          BuildInfo{Version: "v2.3.1", Commit: "build-commit"},
		EmbeddedWebFS:  embedded,
		ExecutablePath: filepath.Join(resourcesDir, "cc-stand"),
		WebDistPath:    webDist,
		Platform:       "darwin",
	})

	page, err := fs.ReadFile(distribution.WebFS(), "index.html")
	if err != nil {
		t.Fatalf("read selected Web UI: %v", err)
	}
	if got, want := string(page), "custom external"; got != want {
		t.Fatalf("selected Web UI = %q, want %q", got, want)
	}
	if info := distribution.Info(); info.Owner != RuntimeOwnerCustom || info.WebSource != RuntimeWebSourceExternal {
		t.Fatalf("distribution info = %+v, want custom external", info)
	}
	if policy := distribution.UpdatePolicy(); policy.Action != UpdateActionManual || policy.CanApply {
		t.Fatalf("update policy = %+v, want manual custom update", policy)
	}
}

func TestRuntimeDistributionOwnershipMatrix(t *testing.T) {
	build := BuildInfo{Version: "v2.3.1", Commit: "build-commit"}
	embedded := fstest.MapFS{
		"index.html": &fstest.MapFile{Data: []byte("embedded")},
	}
	coherentDist := filepath.Join(t.TempDir(), "coherent")
	if err := writeTestWebDist(coherentDist, "coherent external"); err != nil {
		t.Fatal(err)
	}
	if err := writeTestWebMarker(coherentDist, webResourceMarker{
		Protocol: webResourceMarkerProtocol,
		Version:  build.Version,
		Commit:   build.Commit,
	}); err != nil {
		t.Fatal(err)
	}
	customDist := filepath.Join(t.TempDir(), "custom")
	if err := writeTestWebDist(customDist, "custom external"); err != nil {
		t.Fatal(err)
	}
	legacyDesktopRoot := filepath.Join(t.TempDir(), "cc-stand.app", "Contents", "Resources")
	legacyDesktopDist := filepath.Join(legacyDesktopRoot, "web-dist")
	if err := writeTestWebDist(legacyDesktopDist, "stale desktop"); err != nil {
		t.Fatal(err)
	}
	legacyDesktopNestedDist := filepath.Join(legacyDesktopRoot, "resources", "web-dist")
	if err := writeTestWebDist(legacyDesktopNestedDist, "stale nested desktop"); err != nil {
		t.Fatal(err)
	}
	legacyWindowsRoot := filepath.Join(t.TempDir(), "cc-stand")
	legacyWindowsDist := filepath.Join(legacyWindowsRoot, "resources", "web-dist")
	if err := writeTestWebDist(legacyWindowsDist, "stale windows desktop"); err != nil {
		t.Fatal(err)
	}
	adjacentCustomRoot := t.TempDir()
	adjacentCustomDist := filepath.Join(adjacentCustomRoot, "web-dist")
	if err := writeTestWebDist(adjacentCustomDist, "adjacent custom"); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		config     RuntimeDistributionConfig
		wantOwner  string
		wantSource string
		wantAction string
		wantPage   string
		canApply   bool
	}{
		{
			name: "standalone",
			config: RuntimeDistributionConfig{
				Build: build, EmbeddedWebFS: embedded, Platform: "darwin",
			},
			wantOwner: RuntimeOwnerStandalone, wantSource: RuntimeWebSourceEmbedded,
			wantAction: UpdateActionApply, wantPage: "embedded", canApply: true,
		},
		{
			name: "managed source",
			config: RuntimeDistributionConfig{
				Build: build, EmbeddedWebFS: embedded, RuntimeOwner: RuntimeOwnerSourceLaunchd,
				WebDistPath: coherentDist, Platform: "darwin",
			},
			wantOwner: RuntimeOwnerSourceLaunchd, wantSource: RuntimeWebSourceExternal,
			wantAction: UpdateActionSourceRestart, wantPage: "coherent external",
		},
		{
			name: "managed desktop",
			config: RuntimeDistributionConfig{
				Build: build, EmbeddedWebFS: embedded, RuntimeOwner: RuntimeOwnerDesktop,
				WebDistPath: coherentDist, Platform: "darwin",
			},
			wantOwner: RuntimeOwnerDesktop, wantSource: RuntimeWebSourceExternal,
			wantAction: UpdateActionDesktopInstaller, wantPage: "coherent external",
		},
		{
			name: "legacy desktop self heals",
			config: RuntimeDistributionConfig{
				Build: build, EmbeddedWebFS: embedded,
				ExecutablePath: filepath.Join(legacyDesktopRoot, "cc-stand"),
				WebDistPath:    legacyDesktopDist, Platform: "darwin",
			},
			wantOwner: RuntimeOwnerDesktop, wantSource: RuntimeWebSourceEmbedded,
			wantAction: UpdateActionDesktopInstaller, wantPage: "embedded",
		},
		{
			name: "legacy nested desktop self heals",
			config: RuntimeDistributionConfig{
				Build: build, EmbeddedWebFS: embedded,
				ExecutablePath: filepath.Join(legacyDesktopRoot, "resources", "cc-stand"),
				WebDistPath:    legacyDesktopNestedDist, Platform: "darwin",
			},
			wantOwner: RuntimeOwnerDesktop, wantSource: RuntimeWebSourceEmbedded,
			wantAction: UpdateActionDesktopInstaller, wantPage: "embedded",
		},
		{
			name: "legacy windows desktop self heals",
			config: RuntimeDistributionConfig{
				Build: build, EmbeddedWebFS: embedded,
				ExecutablePath: filepath.Join(legacyWindowsRoot, "resources", "cc-stand.exe"),
				WebDistPath:    legacyWindowsDist, Platform: "windows",
			},
			wantOwner: RuntimeOwnerDesktop, wantSource: RuntimeWebSourceEmbedded,
			wantAction: UpdateActionDesktopInstaller, wantPage: "embedded",
		},
		{
			name: "adjacent custom install stays custom",
			config: RuntimeDistributionConfig{
				Build: build, EmbeddedWebFS: embedded,
				ExecutablePath: filepath.Join(adjacentCustomRoot, "cc-stand"),
				WebDistPath:    adjacentCustomDist, Platform: "darwin",
			},
			wantOwner: RuntimeOwnerCustom, wantSource: RuntimeWebSourceExternal,
			wantAction: UpdateActionManual, wantPage: "adjacent custom",
		},
		{
			name: "custom external",
			config: RuntimeDistributionConfig{
				Build: build, EmbeddedWebFS: embedded, WebDistPath: customDist, Platform: "darwin",
			},
			wantOwner: RuntimeOwnerCustom, wantSource: RuntimeWebSourceExternal,
			wantAction: UpdateActionManual, wantPage: "custom external",
		},
		{
			name: "missing custom falls back",
			config: RuntimeDistributionConfig{
				Build: build, EmbeddedWebFS: embedded, RuntimeOwner: RuntimeOwnerCustom,
				WebDistPath: filepath.Join(t.TempDir(), "missing"), Platform: "darwin",
			},
			wantOwner: RuntimeOwnerCustom, wantSource: RuntimeWebSourceEmbedded,
			wantAction: UpdateActionManual, wantPage: "embedded",
		},
		{
			name: "unknown owner fails closed",
			config: RuntimeDistributionConfig{
				Build: build, EmbeddedWebFS: embedded, RuntimeOwner: "future-launcher",
				WebDistPath: customDist, Platform: "darwin",
			},
			wantOwner: RuntimeOwnerUnknown, wantSource: RuntimeWebSourceEmbedded,
			wantAction: UpdateActionManual, wantPage: "embedded",
		},
		{
			name: "windows standalone is manual",
			config: RuntimeDistributionConfig{
				Build: build, EmbeddedWebFS: embedded, Platform: "windows",
			},
			wantOwner: RuntimeOwnerStandalone, wantSource: RuntimeWebSourceEmbedded,
			wantAction: UpdateActionManual, wantPage: "embedded",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			distribution := ResolveRuntimeDistribution(tt.config)
			page, err := fs.ReadFile(distribution.WebFS(), "index.html")
			if err != nil {
				t.Fatalf("read selected Web UI: %v", err)
			}
			info := distribution.Info()
			policy := distribution.UpdatePolicy()
			if info.Owner != tt.wantOwner || info.WebSource != tt.wantSource {
				t.Fatalf("info = %+v, want owner=%q source=%q", info, tt.wantOwner, tt.wantSource)
			}
			if policy.Action != tt.wantAction || policy.CanApply != tt.canApply {
				t.Fatalf("policy = %+v, want action=%q can_apply=%v", policy, tt.wantAction, tt.canApply)
			}
			if got := string(page); got != tt.wantPage {
				t.Fatalf("page = %q, want %q", got, tt.wantPage)
			}
		})
	}
}

func writeTestWebDist(dir, index string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "index.html"), []byte(index), 0o644)
}

func writeTestWebMarker(dir string, marker webResourceMarker) error {
	raw, err := json.Marshal(marker)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, WebResourceMarkerName), raw, 0o644)
}
