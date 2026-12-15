//go:build windows

package dingconfig

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteFileAtomicWindowsCreatesPrivateDACLAndPreservesIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := WriteFileAtomic(path, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	backend := windowsAtomicSecurityBackend{}
	before, err := backend.securityDescriptor(path)
	if err != nil {
		t.Fatal(err)
	}
	if before == "" {
		t.Fatal("new config has no DACL descriptor")
	}
	if err := WriteFileAtomic(path, []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	after, err := backend.securityDescriptor(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyAtomicSecurityPreserved(before, after); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "second" {
		t.Fatalf("config content = %q", data)
	}
}
