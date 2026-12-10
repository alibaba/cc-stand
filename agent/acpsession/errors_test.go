package acpsession

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestPromptInternalErrorRecoveryClassification(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"prompt internal", &RequestError{Method: "session/prompt", Code: -32603, Kind: "internal"}, true},
		{"wrapped internal", fmt.Errorf("acp prompt: %w", &RequestError{Method: "session/prompt", Code: -32603, Kind: "internal"}), true},
		{"prompt 500", &RequestError{Method: "session/prompt", Code: 500, Kind: "internal"}, true},
		{"500 after disconnect", &RequestError{Method: "session/prompt", Code: 500, Kind: "disconnected"}, true},
		{"disconnected", &RequestError{Method: "session/prompt", Code: -32603, Kind: "disconnected"}, false},
		{"canceled", &RequestError{Method: "session/prompt", Code: -32603, Kind: "canceled", cause: context.Canceled}, false},
		{"timeout", &RequestError{Method: "session/prompt", Code: -32603, Kind: "timeout", cause: context.DeadlineExceeded}, false},
		{"new session", &RequestError{Method: "session/new", Code: -32603, Kind: "internal"}, false},
		{"invalid params", &RequestError{Method: "session/prompt", Code: -32602, Kind: "rejected"}, false},
		{"model text", errors.New("session/prompt: ACP code -32603"), false},
		{"nil", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsPromptInternalError(tc.err); got != tc.want {
				t.Fatalf("recoverable=%t, want %t", got, tc.want)
			}
		})
	}
}
