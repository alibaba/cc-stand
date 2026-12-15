package bridge

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"

	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func TestDWSAvailabilityDoesNotTreatTimeoutFlagAsTimeout(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want string
	}{
		{"flag only", errors.New(`dws chat message list-direct --timeout 45 failed: invalid argument`), "error"},
		{"validation", &dingtalkdws.InvalidDirectOpenIDError{}, "invalid_source"},
		{"real timeout", errors.New(`dws chat message list-direct --timeout 45 failed: i/o timeout`), "timeout"},
		{"deadline", fmt.Errorf("read: %w", context.DeadlineExceeded), "timeout"},
		{"net timeout without timeout text", fmt.Errorf("read: %w", &net.DNSError{Err: "resolver unavailable", IsTimeout: true}), "timeout"},
		{"net non-timeout", fmt.Errorf("read: %w", &net.DNSError{Err: "resolver unavailable"}), "error"},
		{"cancelled", context.Canceled, "error"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := classifyDWSAvailabilityError(tt.err); got.Kind != tt.want {
				t.Fatalf("kind = %s, want %s", got.Kind, tt.want)
			}
		})
	}
}

func TestDWSAvailabilityInvalidDirectIDRecoveryHint(t *testing.T) {
	issue := classifyDWSAvailabilityError(&dingtalkdws.InvalidDirectOpenIDError{})
	if issue.Hint != "单聊身份标识不兼容，请补全同组织 userId 或重新选择联系人。" {
		t.Fatalf("unexpected recovery hint: %q", issue.Hint)
	}
	if issue.Action != "" {
		t.Fatalf("unexpected raw action displayed to users: %q", issue.Action)
	}
}

func TestClassifyDWSAvailabilityErrorInvalidSource(t *testing.T) {
	issue := classifyDWSAvailabilityError(errors.New(`dws chat message list-direct failed: {"error":{"message":"peerUid is required"}}`))
	if issue == nil {
		t.Fatal("issue is nil")
	}
	if issue.Kind != "invalid_source" {
		t.Fatalf("Kind = %q, want invalid_source", issue.Kind)
	}
	if issue.Hint == "" {
		t.Fatal("Hint should explain the recovery path")
	}
}

func TestClassifyDWSAvailabilityErrorNotAuthenticated(t *testing.T) {
	issue := classifyDWSAvailabilityError(errors.New(`未登录，请先执行 dws auth login`))
	if issue == nil {
		t.Fatal("issue is nil")
	}
	if issue.Kind != "not_authenticated" {
		t.Fatalf("Kind = %q, want not_authenticated", issue.Kind)
	}
	if issue.Action != "dws auth login" {
		t.Fatalf("Action = %q, want dws auth login", issue.Action)
	}
}

func TestClassifyDWSAvailabilityErrorOldDWS(t *testing.T) {
	issue := classifyDWSAvailabilityError(errors.New(`dws chat message list failed: unknown command "chat.message:list"`))
	if issue == nil {
		t.Fatal("issue is nil")
	}
	if issue.Kind != "old_dws" {
		t.Fatalf("Kind = %q, want old_dws", issue.Kind)
	}
	if issue.Action != "upgrade dws" {
		t.Fatalf("Action = %q, want upgrade dws", issue.Action)
	}
	if issue.Hint == "" {
		t.Fatal("Hint should explain the upgrade path")
	}
}
