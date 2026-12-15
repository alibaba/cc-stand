package bridge

import (
	"context"
	"errors"
	"testing"
)

type dreamTestTimeoutError struct{}

func (dreamTestTimeoutError) Error() string   { return "temporary network timeout" }
func (dreamTestTimeoutError) Timeout() bool   { return true }
func (dreamTestTimeoutError) Temporary() bool { return true }

func TestDreamFailureClassUsesTypedAndStableSignals(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want DreamFailureClass
	}{
		{name: "deadline", err: context.DeadlineExceeded, want: DreamFailureTransient},
		{name: "network timeout", err: dreamTestTimeoutError{}, want: DreamFailureTransient},
		{name: "rate limit code", err: errors.New("HTTP 429"), want: DreamFailureTransient},
		{name: "server code", err: errors.New("HTTP 503"), want: DreamFailureTransient},
		{name: "resource kill marker", err: errors.New("exit status 137"), want: DreamFailureResource},
		{name: "authentication code", err: errors.New("AUTHENTICATION_ERROR"), want: DreamFailureDeterministic},
		{name: "CLI capability code", err: errors.New("unknown option --strict-mcp-config"), want: DreamFailureDeterministic},
		{name: "unknown stops", err: errors.New("backend returned an unexpected response"), want: DreamFailureUnknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := dreamFailureClass(test.err); got != test.want {
				t.Fatalf("dreamFailureClass(%v) = %q, want %q", test.err, got, test.want)
			}
		})
	}
}
