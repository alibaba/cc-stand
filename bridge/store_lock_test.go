package bridge

import (
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
)

// 同一 data_dir 只允许一个写者：第二个 NewStore 必须 fail-fast。
func TestStoreDirLockExclusive(t *testing.T) {
	dir := t.TempDir()
	s1, err := NewStore(dir)
	if err != nil {
		t.Fatalf("first NewStore: %v", err)
	}
	defer s1.Close()

	if _, err := NewStore(dir); err == nil {
		t.Fatal("second NewStore on same dir should fail, got nil error")
	} else if !strings.Contains(err.Error(), "已被另一个 cc-stand 进程占用") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// Close 释放锁后可以重新打开。
func TestStoreDirLockReleasedOnClose(t *testing.T) {
	dir := t.TempDir()
	s1, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore after Close should succeed: %v", err)
	}
	defer s2.Close()
}

// Save("") 必须报错而非 fallback 到 DefaultPath()（生产配置路径）。
func TestConfigSaveEmptyPathErrors(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	if err := dingconfig.Save("", cfg); err == nil {
		t.Fatal("Save(\"\") should return error, got nil")
	}
}
