//go:build !windows

package dingconfig

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteFileAtomicPreservesExistingPrivateMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(path, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("existing config mode = %o, want 600", got)
	}
}

func TestSaveCreatesPrivateConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := Save(path, DefaultConfig()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("new config mode = %o, want 600", got)
	}
}

func TestValidateProxyWorkDirIsolationResolvesSymlinks(t *testing.T) {
	dataDir := t.TempDir()
	auditDir := filepath.Join(dataDir, "audit")
	if err := os.MkdirAll(auditDir, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "workspace-link")
	if err := os.Symlink(auditDir, link); err != nil {
		t.Fatal(err)
	}
	if err := ValidateProxyWorkDirIsolation(dataDir, link); err == nil {
		t.Fatal("symlink resolving to audit directory was accepted")
	}
	parentLink := filepath.Join(t.TempDir(), "data-link")
	if err := os.Symlink(dataDir, parentLink); err != nil {
		t.Fatal(err)
	}
	if err := ValidateProxyWorkDirIsolation(dataDir, parentLink); err == nil {
		t.Fatal("symlink resolving to audit ancestor was accepted")
	}
}
