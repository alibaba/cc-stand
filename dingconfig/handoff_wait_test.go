package dingconfig

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeHandoffWaitConfig(t *testing.T, runtimeBody string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := "runtime:\n  data_dir: /tmp/cc-stand-test\n" + runtimeBody + "agents: {}\nplatforms: {}\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestHandoffWaitDefaultsToTenMinutes(t *testing.T) {
	cfg, err := Load(writeHandoffWaitConfig(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Runtime.HandoffWait; got != DefaultHandoffWait {
		t.Fatalf("runtime.handoff_wait = %s, want default %s", got, DefaultHandoffWait)
	}
	if DefaultHandoffWait != 10*time.Minute {
		t.Fatalf("DefaultHandoffWait = %s, want 10m", DefaultHandoffWait)
	}
}

func TestHandoffWaitExplicitDurationAndDisable(t *testing.T) {
	cfg, err := Load(writeHandoffWaitConfig(t, "  handoff_wait: 2m\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Runtime.HandoffWait; got != 2*time.Minute {
		t.Fatalf("runtime.handoff_wait = %s, want 2m", got)
	}

	// Negative disables the wait (immediate rc=3) and must survive
	// ApplyDefaults.
	cfg, err = Load(writeHandoffWaitConfig(t, "  handoff_wait: -1\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Runtime.HandoffWait; got >= 0 {
		t.Fatalf("runtime.handoff_wait = %s, want negative (disabled)", got)
	}
}

func TestHandoffWaitRejectsInvalidValue(t *testing.T) {
	if _, err := Load(writeHandoffWaitConfig(t, "  handoff_wait: not-a-duration\n")); err == nil {
		t.Fatal("Load succeeded with invalid runtime.handoff_wait")
	}
}

func TestHandoffWaitRejectsBelowMinimum(t *testing.T) {
	if _, err := Load(writeHandoffWaitConfig(t, "  handoff_wait: 1s\n")); err == nil {
		t.Fatal("Load succeeded with runtime.handoff_wait below the minimum")
	}
}
