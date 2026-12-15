//go:build !windows

package main

import "testing"

func TestValidateOutboundStdin(t *testing.T) {
	if err := validateOutboundStdin([]byte("????????")); err != nil {
		t.Fatalf("non-Windows guard should be a no-op: %v", err)
	}
}
