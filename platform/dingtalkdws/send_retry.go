package dingtalkdws

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
)

// Outbound send failures fall into three classes. The class decides whether a
// bounded retry is safe; zero duplicate sends always wins over delivery rate.
type SendFailureKind string

const (
	// SendFailureTransient is a pre-delivery rejection or transport fault
	// (rate limit, quota burst, connection refused/reset, DNS, DWS briefly
	// unavailable). The server never accepted the message, so retrying with
	// the same uuid cannot duplicate it.
	SendFailureTransient SendFailureKind = "transient"
	// SendFailureDefinite is an explicit business rejection (blacklisted,
	// conversation gone, content violation, expired permission). Retrying
	// cannot succeed.
	SendFailureDefinite SendFailureKind = "definite"
	// SendFailureUnknown means the result is uncertain (timeout, interrupt,
	// crash). The message may already have been delivered; it is only
	// retryable because the DWS server dedupes by uuid (verified by the
	// issue #688837 probe): a retry either delivers the never-sent message
	// or is rejected as a repeated uuid, which proves original delivery.
	SendFailureUnknown SendFailureKind = "unknown"
	// SendFailureRepeatedUUID is the server's duplicate rejection for an
	// already-delivered uuid. It is proof that the original send succeeded.
	SendFailureRepeatedUUID SendFailureKind = "repeated_uuid"
)

const (
	defaultSendAttempts         = 3
	defaultSendRetryBackoff     = 2 * time.Second
	dwsRepeatedUUIDMarker       = "REQUEST IS REPEATED WITH UUID"
	sendPerAttemptTimeoutFactor = 2
)

var sendTransientMarkers = []string{
	"RATE_LIMIT_ERROR",
	"429",
	"TOO MANY REQUESTS",
	"SERVER_IS_BUSY",
	"SERVICE_UNAVAILABLE",
	"SERVER_ERROR",
	"502",
	"503",
	"504",
	"CONNECTION REFUSED",
	"CONNECTION RESET",
	"BROKEN PIPE",
	"NO SUCH HOST",
	"NETWORK IS UNREACHABLE",
	"I/O TIMEOUT",
	"TLS HANDSHAKE TIMEOUT",
	"EOF",
}

// SendAttemptRecord is one observed failure inside a bounded send retry
// sequence. It is carried to the bridge for durable attempt audit and never
// triggers delivery itself.
type SendAttemptRecord struct {
	Attempt int             `json:"attempt"`
	Kind    SendFailureKind `json:"kind"`
	Reason  string          `json:"reason"`
	DelayMS int64           `json:"delay_ms,omitempty"`
}

// SendError wraps the final error of a send after its bounded retry budget is
// exhausted (or after a non-retryable class stopped the loop early). It keeps
// the failure class and the full retry history for observability.
type SendError struct {
	Kind     SendFailureKind
	Err      error
	Attempts []SendAttemptRecord
}

func (e *SendError) Error() string { return e.Err.Error() }
func (e *SendError) Unwrap() error { return e.Err }
func (e *SendError) OutcomeUnknown() bool {
	return e.Kind != SendFailureDefinite && e.Kind != SendFailureTransient
}
func (e *SendError) RetryHistory() []platformapi.RetryRecord {
	result := make([]platformapi.RetryRecord, 0, len(e.Attempts))
	for _, attempt := range e.Attempts {
		result = append(result, platformapi.RetryRecord{Attempt: attempt.Attempt, Kind: string(attempt.Kind), Reason: attempt.Reason, DelayMS: attempt.DelayMS})
	}
	return result
}

// RepeatedUUIDRejection reports that the DWS server rejected this send because
// the same delivery uuid was already accepted. It proves the original delivery
// happened; callers must treat it as sent, never as a failure to retry.
type RepeatedUUIDRejection struct {
	Err error
}

func (e *RepeatedUUIDRejection) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return "DWS rejected a repeated delivery uuid"
}

func (e *RepeatedUUIDRejection) Unwrap() error { return e.Err }

func (a *Adapter) sendAttempts() int {
	if a.SendAttempts > 0 {
		return a.SendAttempts
	}
	return defaultSendAttempts
}

func (a *Adapter) sendRetryBackoff() time.Duration {
	if a.SendRetryBackoff > 0 {
		return a.SendRetryBackoff
	}
	return defaultSendRetryBackoff
}

// classifySendFailure buckets a raw dws CLI failure. Context cancellations are
// never classified retryable: the caller is going away.
func classifySendFailure(ctx context.Context, err error) SendFailureKind {
	if err == nil {
		return ""
	}
	// Command diagnostics include arguments such as the delivery UUID. Once the
	// context expires, incidental markers in those arguments cannot prove rejection.
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		return SendFailureUnknown
	}
	message := strings.ToUpper(err.Error())
	if strings.Contains(message, dwsRepeatedUUIDMarker) {
		return SendFailureRepeatedUUID
	}
	if isBusinessDWSFailure(err) || strings.Contains(message, "AUTH_PERMISSION_DENIED") {
		return SendFailureDefinite
	}
	for _, marker := range sendTransientMarkers {
		if strings.Contains(message, marker) {
			return SendFailureTransient
		}
	}
	// Timeouts, killed processes, unrecognized stderr: the server may already
	// have accepted the message.
	return SendFailureUnknown
}

func sendFailureReason(err error) string {
	reason := strings.TrimSpace(err.Error())
	const limit = 300
	if len(reason) > limit {
		reason = reason[:limit] + "…"
	}
	return reason
}

// runSendCommand runs one outbound write with the bounded retry policy. Only
// transient failures retry; unknown failures retry exclusively when uuid
// idempotent replay is enabled (the server dedupes by uuid, so a retry can
// never duplicate a delivered message). A repeated-uuid rejection surfaces as
// RepeatedUUIDRejection so the caller can close the delivery as sent.
func (a *Adapter) runSendCommand(ctx context.Context, idempotentReplay bool, op string, args ...string) ([]byte, error) {
	attempts := a.sendAttempts()
	backoff := a.sendRetryBackoff()
	var history []SendAttemptRecord
	var lastOut []byte
	for attempt := 1; attempt <= attempts; attempt++ {
		out, err := a.run(ctx, args...)
		if err == nil {
			if len(history) > 0 {
				slog.Info("dws send succeeded after retry", "operation", op, "attempt", attempt, "retries", len(history))
			}
			return out, nil
		}
		kind := classifySendFailure(ctx, err)
		var delay time.Duration
		if attempt < attempts {
			// Quadrupling backoff: base 2s yields 2s, 8s, 32s.
			delay = backoff << (2 * uint(attempt-1))
		}
		history = append(history, SendAttemptRecord{
			Attempt: attempt,
			Kind:    kind,
			Reason:  sendFailureReason(err),
			DelayMS: delay.Milliseconds(),
		})
		slog.Warn("dws send attempt failed",
			"operation", op, "attempt", attempt, "max_attempts", attempts,
			"kind", string(kind), "retry_delay", delay.String())
		if kind == SendFailureRepeatedUUID {
			return nil, &RepeatedUUIDRejection{Err: err}
		}
		retryable := kind == SendFailureTransient || (kind == SendFailureUnknown && idempotentReplay)
		if !retryable || attempt == attempts || ctx.Err() != nil {
			return lastOut, &SendError{Kind: kind, Err: err, Attempts: history}
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, &SendError{Kind: SendFailureUnknown, Err: ctx.Err(), Attempts: history}
		case <-timer.C:
		}
	}
	// Unreachable: the loop always returns. Keep the last output shape for the compiler.
	return lastOut, fmt.Errorf("dingtalkdws: %s: retry budget exhausted", op)
}
