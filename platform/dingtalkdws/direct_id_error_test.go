package dingtalkdws

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const rejectedDirectID = `{"error":{"category":"validation","code":3,"execution_started":false,"details":{"flag":"--open-dingtalk-id","expectedType":"current_d_openDingTalkId"}}}`

func TestDirectIDErrorRequiresExplicitLocalValidation(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		want       bool
	}{
		{"local rejection", rejectedDirectID, true},
		{"already executed", strings.Replace(rejectedDirectID, "false", "true", 1), false},
		{"unknown execution", strings.Replace(rejectedDirectID, `"execution_started":false,`, "", 1), false},
		{"different flag", strings.Replace(rejectedDirectID, "--open-dingtalk-id", "--time", 1), false},
		{"different type", strings.Replace(rejectedDirectID, "current_d_openDingTalkId", "other", 1), false},
		{"unstructured", "network timeout", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "dws")
			script := fmt.Sprintf("#!/bin/sh\ncat >&2 <<'JSON'\n%s\nJSON\nexit 3\n", tt.body)
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			_, err := RunCommand(context.Background(), bin, "chat", "message", "list-direct", "--open-dingtalk-id", "private-identity", "--timeout", "45")
			var invalid *InvalidDirectOpenIDError
			if errors.As(err, &invalid) != tt.want {
				t.Fatalf("unexpected error type: %T", err)
			}
			if tt.want && (strings.Contains(err.Error(), "private-identity") || strings.Contains(err.Error(), "--timeout")) {
				t.Fatal("typed error leaked CLI arguments")
			}
		})
	}
}

func TestDWSCommandErrorPreservesDeadline(t *testing.T) {
	err := dwsCommandError([]string{"chat", "message", "list-direct", "--timeout", "45"}, nil, context.DeadlineExceeded)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline lost: %v", err)
	}
}

func TestDirectIDSendErrorUsesNeutralMessage(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf("#!/bin/sh\ncat >&2 <<'JSON'\n%s\nJSON\nexit 3\n", rejectedDirectID)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := RunCommand(context.Background(), bin, "chat", "message", "send", "--open-dingtalk-id", "private-recipient")
	var invalid *InvalidDirectOpenIDError
	if !errors.As(err, &invalid) {
		t.Fatalf("expected typed ID error, got %T", err)
	}
	if got, want := err.Error(), "DWS 单聊 openDingTalkId 不符合当前版本格式"; got != want {
		t.Fatalf("send error = %q, want neutral message %q", got, want)
	}
}
