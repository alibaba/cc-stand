package acpsession

import (
	"context"
	"errors"
	"fmt"

	acp "github.com/coder/acp-go-sdk"
)

// ErrSessionNotRestored means a resume or load request completed, but the
// provider did not bind the requested session for the following setup or
// prompt. The error text is part of the bridge missing-resume signature.
var ErrSessionNotRestored = errors.New("stored session could not be resumed")

// RequestError contains only safe protocol facts. It never retains a provider
// message, data, stderr or the original error as an unwrap-able cause.
type RequestError struct {
	Method   string
	Code     int
	Kind     string
	Attempts int
	cause    error // only a canonical context sentinel
}

func (e *RequestError) Error() string {
	message := "agent request failed"
	switch e.Kind {
	case "timeout":
		message = "request timed out"
	case "disconnected":
		message = "connection closed"
	case "canceled":
		message = "request canceled"
	}
	if e.Method != "" {
		message = e.Method + ": " + message
	}
	if e.Code != 0 {
		message += fmt.Sprintf(" (ACP code %d)", e.Code)
	}
	return message + "; check agent configuration and diagnostics"
}

type initializationError struct {
	last         error
	attempts     int
	limit        int
	processStart bool
}

func (e *initializationError) Error() string {
	phase, limit := "初始化", e.limit
	if limit == 0 {
		limit = initializeAttempts
	}
	if e.processStart {
		phase = "启动"
	}
	return fmt.Sprintf("acp: %s失败（已尝试 %d/%d 次）：%v", phase, e.attempts, limit, e.last)
}
func (e *initializationError) Unwrap() error { return e.last }

func (e *RequestError) Unwrap() error { return e.cause }

func safeRequestError(method string, err error, ctx context.Context, conn *acp.Connection) *RequestError {
	e := &RequestError{Method: method, Kind: "internal"}
	var rpcErr *acp.RequestError
	if errors.As(err, &rpcErr) {
		e.Code = rpcErr.Code
	}
	// Explicit protocol rejections take precedence over a coincident disconnect.
	if e.Code != 0 && e.Code != -32603 && e.Code != 500 {
		e.Kind = "rejected"
		if e.Code == -32800 {
			e.Kind = "canceled"
			e.cause = context.Canceled
		}
		return e
	}
	if ctx != nil && ctx.Err() != nil {
		e.cause = ctx.Err()
	} else if errors.Is(err, context.Canceled) {
		e.cause = context.Canceled
	} else if errors.Is(err, context.DeadlineExceeded) {
		e.cause = context.DeadlineExceeded
	}
	if e.cause != nil {
		e.Kind = "canceled"
		if errors.Is(e.cause, context.DeadlineExceeded) {
			e.Kind = "timeout"
		}
		return e
	}
	if conn != nil {
		select {
		case <-conn.Done():
			e.Kind = "disconnected"
		default:
		}
	}
	return e
}

// IsPromptInternalError allows bounded bridge-owned continuations for typed prompt
// failures. -32603 also covers SDK errors, so only the internal classification
// qualifies; it is not evidence of a rate limit or another transient failure.
func IsPromptInternalError(err error) bool {
	var requestErr *RequestError
	if !errors.As(err, &requestErr) || requestErr.Method != "session/prompt" || requestErr.cause != nil {
		return false
	}
	return requestErr.Code == 500 || (requestErr.Code == -32603 && requestErr.Kind == "internal")
}
