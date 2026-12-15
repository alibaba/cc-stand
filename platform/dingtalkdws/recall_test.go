package dingtalkdws

import (
	platformapi "github.com/alibaba/cc-stand/platform"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestRecallProtocolOutcomesAreNormalized(t *testing.T) {
	for _, tc := range []struct {
		message          string
		success, unknown bool
	}{
		{message: "already recalled diagnostic=sensitive-fixture", success: true},
		{message: "permission denied diagnostic=sensitive-fixture"},
		{message: "connection closed diagnostic=sensitive-fixture", unknown: true},
	} {
		err := normalizeRecallError(errors.New(tc.message))
		if (err == nil) != tc.success || platformapi.IsUnknownMutation(err) != tc.unknown {
			t.Fatalf("wrong outcome: %v", err)
		}
		if err != nil && strings.Contains(err.Error(), "sensitive-fixture") {
			t.Fatal("raw diagnostics escaped")
		}
	}
	if !errors.Is(normalizeRecallError(context.DeadlineExceeded), context.DeadlineExceeded) {
		t.Fatal("lost cancellation identity")
	}
}

func TestReactionPreflightRejectsUnknownDWSName(t *testing.T) {
	a := New(map[string]any{"discover_profiles": false})
	err := a.PrepareReaction(context.Background(), platformapi.Source{Type: "group", Target: "room", Profile: "corp"}, Message{OpenMessageID: "remote", Profile: "corp"}, platformapi.Reaction{Emoji: "CUSTOM_THUMBS_UP"})
	if err == nil || !strings.Contains(err.Error(), "unsupported emoji") {
		t.Fatalf("DWS preflight = %v", err)
	}
}
