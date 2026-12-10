package bridge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// TestConfigSaveNotBlockedBySlowPollUnread reproduces Issue #688126: while a
// poll cycle is inside a slow DWS unread fetch, a runtime config mutation must
// complete without waiting for the rest of the cycle. On the baseline the
// whole cycle holds pollMu, so the mutation blocks until the DWS call is
// released.
func TestConfigSaveNotBlockedBySlowPollUnread(t *testing.T) {
	dir := t.TempDir()
	callsPath := filepath.Join(dir, "calls.log")
	releasePath := filepath.Join(dir, "release")
	t.Cleanup(func() { _ = os.WriteFile(releasePath, []byte("release"), 0o600) })
	dwsBin := filepath.Join(dir, "dws")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
while [ ! -f %q ]; do sleep 0.01; done
echo '{"success":true,"result":[]}'
`, callsPath, releasePath)
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Runtime.DefaultSubscriptions.Direct.Enabled = false
	cfg.Runtime.DefaultSubscriptions.GroupMentions.Enabled = false
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: map[string]any{"dws_bin": dwsBin, "discover_profiles": false},
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:       "sub-slow",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "group", Target: "cid-slow"},
	}}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := NewEngine(cfg, store)
	// Seed the primary identity cache so the cycle's first DWS call is the
	// unread fetch under test, not a get-self identity refresh.
	engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "self-user", OpenID: "self-open", Name: "Self User"})

	pollDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, err := engine.PollOnce(ctx)
		pollDone <- err
	}()

	// Wait for the cycle to reach the slow unread fetch (observable state, no
	// unbounded sleep).
	deadline := time.Now().Add(10 * time.Second)
	for {
		if data, readErr := os.ReadFile(callsPath); readErr == nil && strings.Contains(string(data), "list-unread-conversations") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("poll cycle never reached the unread DWS fetch")
		}
		time.Sleep(5 * time.Millisecond)
	}

	mutated := make(chan error, 1)
	go func() {
		mutated <- engine.withConfigMutation(func() error {
			engine.cfg.Runtime.ListenInterval = 7 * time.Second
			return nil
		})
	}()
	select {
	case err := <-mutated:
		if err != nil {
			t.Fatalf("withConfigMutation error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("config mutation waited for the in-flight poll cycle; poll work must not hold the config lock")
	}
	if got := engine.runtimeConfigSnapshot().ListenInterval; got != 7*time.Second {
		t.Fatalf("ListenInterval = %s, want the mutation visible immediately", got)
	}

	if err := os.WriteFile(releasePath, []byte("release"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-pollDone:
		if err != nil {
			t.Fatalf("PollOnce error = %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("PollOnce did not finish after releasing the slow DWS call")
	}
}
