//go:build windows

package main

import "testing"

func TestValidateOutboundStdin(t *testing.T) {
	t.Setenv("CC_STAND_ALLOW_LOSSY_STDIN", "")
	for _, data := range [][]byte{[]byte("why?"), []byte("中文")} {
		if err := validateOutboundStdin(data); err != nil {
			t.Fatalf("validateOutboundStdin(%q): %v", data, err)
		}
	}
	if err := validateOutboundStdin([]byte("????????")); err == nil {
		t.Fatal("expected suspected lossy stdin error")
	}

	t.Setenv("CC_STAND_ALLOW_LOSSY_STDIN", "1")
	if err := validateOutboundStdin([]byte("????????")); err != nil {
		t.Fatalf("override should allow intentional question marks: %v", err)
	}
}
