package hookdiag

import (
	"errors"
	"strings"
	"syscall"
	"testing"
)

func TestReasonOnlyShowsKnownDiagnostics(t *testing.T) {
	const detail = "private fixture"
	if d := New(Config, "auth", errors.New(detail)); d.Reason() == "" || strings.Contains(d.Reason(), detail) {
		t.Fatal("raw diagnostic escaped")
	}
	if d := New(detail, "auth", nil); d.Reason() != "" {
		t.Fatal("unknown stage displayed")
	}
	if d := New(Bind, "io", syscall.EADDRINUSE); !strings.Contains(d.Reason(), "port in use") {
		t.Fatal("missing bind hint")
	}
}
