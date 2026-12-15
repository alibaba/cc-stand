package acpsession

import (
	"context"
	"log/slog"
)

// The SDK's default diagnostics include raw protocol frames and error data.
// Forward only this fixed local overflow signal and integer queue counters.
type safeSDKHandler struct{ target *slog.Logger }

func (safeSDKHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h safeSDKHandler) Handle(ctx context.Context, record slog.Record) error {
	if record.Message != "failed to queue notification; closing connection" {
		return nil
	}
	attrs := []slog.Attr{slog.String("reason", "notification_queue_overflow")}
	record.Attrs(func(a slog.Attr) bool {
		if (a.Key == "capacity" || a.Key == "queued") && a.Value.Kind() == slog.KindInt64 && a.Value.Int64() >= 0 {
			attrs = append(attrs, a)
		}
		return true
	})
	h.target.LogAttrs(ctx, slog.LevelError, "acp: notification backlog closed connection", attrs...)
	return nil
}

// Attached SDK context can also contain provider payloads; discard it.
func (h safeSDKHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h safeSDKHandler) WithGroup(string) slog.Handler      { return h }
