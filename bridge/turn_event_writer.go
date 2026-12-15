package bridge

import (
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

const (
	streamFlushInterval = 100 * time.Millisecond
	streamBatchBytes    = 32 * 1024
	streamBatchEvents   = 128
)

// turnEventWriter belongs to one turn's event loop. It buffers only display
// deltas; control/tool events force a durable flush before they are published.
// There is no background writer and a failed commit is never retried here.
type turnEventWriter struct {
	persist func(EventRecord) error
	publish func(EventRecord)
	pending *EventRecord
	count   int
	timer   *time.Timer
	err     error
}

func (w *turnEventWriter) C() <-chan time.Time {
	if w.pending == nil {
		return nil
	}
	return w.timer.C
}

func batchableStreamRecord(rec EventRecord) bool {
	return (rec.Type == agentruntime.EventText || rec.Type == agentruntime.EventThinking) &&
		rec.Content != "" && rec.ToolName == "" && rec.ToolCallID == "" && rec.ToolInput == "" &&
		rec.ToolResult == "" && rec.ToolStatus == "" && rec.RequestID == "" && !rec.Done &&
		rec.Error == "" && rec.InputTokens == 0 && rec.OutputTokens == 0 && len(rec.Metadata) == 0 &&
		len(rec.RawToolInput) == 0 && len(rec.Questions) == 0 && rec.Control == "" && rec.ToolProvenance == ""
}

func (w *turnEventWriter) Write(rec EventRecord) error {
	if w.err != nil {
		return w.err
	}
	batchable := batchableStreamRecord(rec)
	if p := w.pending; p != nil && (!batchable || p.Type != rec.Type || p.Role != rec.Role ||
		p.SessionID != rec.SessionID || p.ExecutionSessionID != rec.ExecutionSessionID || p.ExecID != rec.ExecID ||
		len(p.Content)+len(rec.Content) > streamBatchBytes) {
		if err := w.Flush(); err != nil {
			return err
		}
	}
	// A single oversized provider event is committed directly, never copied
	// into an additional buffer or split across control boundaries.
	if !batchable || len(rec.Content) >= streamBatchBytes {
		return w.commit(rec)
	}
	if w.pending == nil {
		w.pending = &rec
		w.count = 1
		w.timer = time.NewTimer(streamFlushInterval)
	} else {
		w.pending.Content += rec.Content
		// TokenUsage is an immutable cumulative snapshot for this turn, not
		// a delta. Keep the latest observation; unmetered text must not clear it.
		// Ledger collection already happens independently before Write.
		if rec.TokenUsage != nil {
			w.pending.TokenUsage = rec.TokenUsage
		}
		w.count++
	}
	if w.count >= streamBatchEvents {
		return w.Flush()
	}
	return nil
}

func (w *turnEventWriter) commit(rec EventRecord) error {
	if w.err = w.persist(rec); w.err != nil {
		return w.err
	}
	w.publish(rec)
	return nil
}

func (w *turnEventWriter) Flush() error {
	if w.pending == nil {
		return w.err
	}
	w.timer.Stop()
	rec := *w.pending
	w.pending = nil
	w.count = 0
	return w.commit(rec)
}
