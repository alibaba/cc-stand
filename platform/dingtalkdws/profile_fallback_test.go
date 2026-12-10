package dingtalkdws

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
)

// captureSlog redirects the default slog logger into a buffer for the duration
// of the test and returns the buffer.
func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &buf
}

// TestSourceProfileFailsFastWithoutProfiles covers the root cause of the
// intermittent blank-profile polls: when no configured profile snapshot is
// available, sourceProfile must return an explicit error instead of ("", nil),
// which used to poll silently through whatever DWS current profile happened to
// be.
func TestSourceProfileFailsFastWithoutProfiles(t *testing.T) {
	// White-box state: discovery is enabled but the cached snapshot is empty
	// and not stale, so configuredProfiles reports zero profiles without error.
	adapter := &Adapter{
		DiscoverProfiles: true,
		profileCache: &profileDiscoveryCache{
			expiresAt: time.Now().Add(time.Hour),
		},
	}
	profiles, err := adapter.configuredProfiles(context.Background())
	if err != nil {
		t.Fatalf("configuredProfiles returned error for empty snapshot: %v", err)
	}
	if len(profiles) != 0 {
		t.Fatalf("configuredProfiles = %#v, want empty snapshot", profiles)
	}
	got, err := adapter.sourceProfile(context.Background(), platformapi.Source{}, Message{})
	if err == nil {
		t.Fatalf("sourceProfile = %q with nil error, want explicit failure when no profile is available", got)
	}
	if !strings.Contains(err.Error(), "no DWS profile") {
		t.Fatalf("sourceProfile error = %v, want it to mention the missing DWS profile", err)
	}

	// Behavioral variant: DWS discovery itself fails without any last-known
	// snapshot. The failure must propagate instead of degrading to a blank poll.
	bin := writeFakeDWS(t, `echo '{"success":false}'
`)
	discovering := New(map[string]any{"dws_bin": bin})
	if _, err := discovering.sourceProfile(context.Background(), platformapi.Source{}, Message{}); err == nil {
		t.Fatal("sourceProfile succeeded while discovery failed without a last-known snapshot")
	}
}

// TestPollBlankProfileEmptyResultWarns verifies that an empty poll served
// through a blank DWS selector leaves an observable warning (throttled per
// source), so a silently broken subscription can be distinguished from a
// genuinely quiet window.
func TestPollBlankProfileEmptyResultWarns(t *testing.T) {
	bin := writeFakeDWS(t, `echo '{"success":true,"result":{"messages":[]}}'
`)
	adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})
	logs := captureSlog(t)

	source := platformapi.Source{Type: "user", Target: "liuxinshun"}
	start := time.Now().Add(-time.Hour)
	end := time.Now()

	messages, err := adapter.Poll(context.Background(), source, start, end, 50)
	if err != nil {
		t.Fatalf("legacy blank-profile poll failed: %v", err)
	}
	if len(messages) != 0 {
		t.Fatalf("poll returned %d messages, want empty result", len(messages))
	}
	if got := strings.Count(logs.String(), "blank DWS profile selector"); got != 1 {
		t.Fatalf("warn count after first poll = %d, want 1; logs:\n%s", got, logs.String())
	}

	// A repeat empty poll inside the throttle window must not warn again.
	if _, err := adapter.Poll(context.Background(), source, start, end, 50); err != nil {
		t.Fatalf("second legacy blank-profile poll failed: %v", err)
	}
	if got := strings.Count(logs.String(), "blank DWS profile selector"); got != 1 {
		t.Fatalf("warn count after throttled poll = %d, want still 1; logs:\n%s", got, logs.String())
	}
}

// TestPollBoundProfileUnaffected verifies that subscriptions with a resolvable
// profile keep working exactly as before: blank legacy sources still resolve
// to the stable primary in multi-profile mode, polls return messages, and no
// blank-profile warning is emitted.
func TestPollBoundProfileUnaffected(t *testing.T) {
	bin := writeFakeDWS(t, `case "$*" in
  *"profile list"*)
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}'
    ;;
  *)
    echo '{"success":true,"result":{"messages":[{"openMessageId":"m-1","content":"hello","createTimeUnixMilli":1700000000000}]}}'
    ;;
esac
`)
	adapter := New(map[string]any{"dws_bin": bin})
	logs := captureSlog(t)

	selector, err := adapter.sourceProfile(context.Background(), platformapi.Source{}, Message{})
	if err != nil || selector != "corp-primary" {
		t.Fatalf("blank source resolved to %q, err=%v; want stable primary corp-primary", selector, err)
	}

	start := time.Now().Add(-time.Hour)
	end := time.Now().Add(time.Hour)
	for _, source := range []platformapi.Source{
		{Type: "user", Target: "liuxinshun"},
		{Type: "user", Target: "liuxinshun", Profile: "corp-secondary"},
	} {
		messages, err := adapter.Poll(context.Background(), source, start, end, 50)
		if err != nil {
			t.Fatalf("poll with source %+v failed: %v", source, err)
		}
		if len(messages) != 1 || messages[0].ID != "m-1" {
			t.Fatalf("poll with source %+v returned %#v, want the single fake message", source, messages)
		}
	}
	if logs.String() != "" {
		t.Fatalf("unexpected warnings for healthy bound-profile polls:\n%s", logs.String())
	}
}
