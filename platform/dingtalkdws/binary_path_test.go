package dingtalkdws

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveBinPathForWindowsAddsExeSuffix(t *testing.T) {
	got := resolveBinPathForGOOS("~/.local/bin/dws", "windows")
	wantSuffix := filepath.Clean(filepath.FromSlash(".local/bin/dws.exe"))
	if !strings.HasSuffix(filepath.Clean(got), wantSuffix) {
		t.Fatalf("resolved path = %q, want suffix %q", got, wantSuffix)
	}
}

func TestResolveBinPathForWindowsPreservesExplicitExtension(t *testing.T) {
	got := resolveBinPathForGOOS(`C:\tools\dws-wrapper.cmd`, "windows")
	if got != filepath.Clean(`C:\tools\dws-wrapper.cmd`) {
		t.Fatalf("resolved path = %q, want configured wrapper path", got)
	}
}

func TestResolveBinPathForWindowsPreservesCustomExtensionlessPath(t *testing.T) {
	configured := filepath.Join(t.TempDir(), "dws-wrapper")
	got := resolveBinPathForGOOS(configured, "windows")
	if got != filepath.Clean(configured) {
		t.Fatalf("resolved path = %q, want explicit custom path %q", got, configured)
	}
}

func TestResolveBinPathForUnixPreservesExtensionlessBinary(t *testing.T) {
	got := resolveBinPathForGOOS("~/.local/bin/dws", "linux")
	if strings.HasSuffix(strings.ToLower(got), ".exe") {
		t.Fatalf("Unix path unexpectedly gained .exe suffix: %q", got)
	}
}
