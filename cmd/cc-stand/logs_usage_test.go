package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLogsIncludesDesktopUsageStderr(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "logs/server.err"), []byte("INFO component=usage event=recovered\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got := collectLogEntries(logCandidates(dir, "data"), 100, "component=usage")
	if len(got) != 1 || got[0].Line != "INFO component=usage event=recovered" {
		t.Fatal(got)
	}
}
