package cliresolve

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func resetCacheForTest() {
	shellMu.Lock()
	shellCache = nil
	shellCacheKey = ""
	shellMu.Unlock()
}

func TestResolveExplicitOverrideFailsClosed(t *testing.T) {
	resetCacheForTest()
	dir := t.TempDir()
	realBin := filepath.Join(dir, "kimi")
	if err := os.WriteFile(realBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	if _, err := Resolve("/nonexistent/custom-kimi", "kimi"); err == nil {
		t.Fatal("expected missing explicit override to fail closed instead of falling back to PATH")
	}
}

func TestResolveFindsOnPathAndCachesLoginShellFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix login shell test")
	}
	resetCacheForTest()
	origRunner := loginShellRunner
	allowHostFallbackInTests = true
	t.Cleanup(func() {
		allowHostFallbackInTests = false
		loginShellRunner = origRunner
		resetCacheForTest()
	})

	dir := t.TempDir()
	hiddenDir := filepath.Join(dir, "hidden")
	if err := os.MkdirAll(hiddenDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hiddenBin := filepath.Join(hiddenDir, "kimi")
	if err := os.WriteFile(hiddenBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	calls := 0
	loginShellRunner = func(names []string) map[string]string {
		calls++
		if slices.Equal(names, []string{"custom-cli"}) {
			return map[string]string{"custom-cli": hiddenBin}
		}
		return map[string]string{"kimi": hiddenBin}
	}

	t.Setenv("HOME", dir)
	t.Setenv("PATH", filepath.Join(dir, "empty"))
	got1, err := Resolve("", "kimi")
	if err != nil {
		t.Fatalf("Resolve first call: %v", err)
	}
	if got1 != hiddenBin {
		t.Fatalf("got %q, want %q", got1, hiddenBin)
	}
	got2, err := Resolve("", "kimi")
	if err != nil || got2 != hiddenBin {
		t.Fatalf("Resolve cached call: %q, %v", got2, err)
	}
	if calls != 1 {
		t.Fatalf("expected loginShellRunner to be cached (1 call), got %d", calls)
	}
	for i := 0; i < 2; i++ {
		got, err := Resolve("", "custom-cli")
		if err != nil || got != hiddenBin || calls != 2 {
			t.Fatalf("custom lookup %d: got %q, err %v, calls %d; want cached path after one extra lookup", i, got, err, calls)
		}
	}
	// A new login environment needs a fresh sweep even within the TTL.
	t.Setenv("SHELL", filepath.Join(dir, "another-shell"))
	if got, err := Resolve("", "kimi"); err != nil || got != hiddenBin || calls != 3 {
		t.Fatalf("lookup after SHELL changed: got %q, err %v, calls %d", got, err, calls)
	}
	if err := os.Chmod(hiddenBin, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := Resolve("", "kimi"); err == nil || got != "" {
		t.Fatalf("cached path no longer executable: got %q, err %v", got, err)
	}
}
