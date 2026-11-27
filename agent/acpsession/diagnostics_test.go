package acpsession

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestSDKDiagnosticsOnlyExposeLocalQueueCounters(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(safeSDKHandler{target: slog.New(slog.NewJSONHandler(&output, nil))})
	logger.Error("raw malformed frame", "payload", "SECRET_FRAME")
	logger.With("secret", "SECRET_CONTEXT").WithGroup("SECRET_GROUP").Error(
		"failed to queue notification; closing connection", "err", "SECRET_ERROR",
		"capacity", 1024, "queued", 1024, "frame", "SECRET_PAYLOAD")
	logger.Error("failed to queue notification; closing connection", "capacity", "SECRET_CAPACITY")
	got := output.String()
	if strings.Contains(got, "SECRET") || strings.Contains(got, "raw malformed") {
		t.Fatalf("unsafe SDK diagnostics: %s", got)
	}
	for _, want := range []string{`"capacity":1024`, `"queued":1024`, `"reason":"notification_queue_overflow"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s in %s", want, got)
		}
	}
}
