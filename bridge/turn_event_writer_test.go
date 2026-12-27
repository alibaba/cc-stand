package bridge

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

func TestTurnEventWriterPreservesOrderAndDurablePublication(t *testing.T) {
	var persisted, published []EventRecord
	w := turnEventWriter{
		persist: func(rec EventRecord) error { persisted = append(persisted, rec); return nil },
		publish: func(rec EventRecord) {
			if !reflect.DeepEqual(persisted[len(persisted)-1], rec) {
				t.Fatal("published before commit")
			}
			published = append(published, rec)
		},
	}
	defer w.Flush()
	for _, rec := range []EventRecord{
		{Type: agentruntime.EventThinking, Content: "a", SessionID: "one"},
		{Type: agentruntime.EventThinking, Content: "b", SessionID: "one"},
		{Type: agentruntime.EventToolUse, ToolCallID: "tool"},
		{Type: agentruntime.EventToolResult, ToolCallID: "tool", ToolResult: "ok"},
		{Type: agentruntime.EventText, Content: "c", SessionID: "one"},
		{Type: agentruntime.EventText, Content: "d", SessionID: "two"},
		{Type: agentruntime.EventText, Content: "e", SessionID: "two", Metadata: map[string]any{"checkpoint": true}},
		{Type: agentruntime.EventPermissionRequest, RequestID: "permission"},
		{Type: agentruntime.EventText, Content: "f"},
		{Type: agentruntime.EventResult, Done: true},
	} {
		if err := w.Write(rec); err != nil {
			t.Fatal(err)
		}
	}
	if len(persisted) != 9 || persisted[0].Content != "ab" || persisted[3].Content != "c" ||
		persisted[4].Content != "d" || persisted[5].Metadata["checkpoint"] != true || persisted[7].Content != "f" || !persisted[8].Done {
		t.Fatalf("lost or reordered output: %+v", persisted)
	}
	if !reflect.DeepEqual(persisted, published) || w.C() != nil {
		t.Fatal("terminal did not flush everything")
	}
}

func TestTurnEventWriterTimeSizeAndCountBounds(t *testing.T) {
	var output []EventRecord
	w := turnEventWriter{persist: func(rec EventRecord) error { output = append(output, rec); return nil }, publish: func(EventRecord) {}}
	defer w.Flush()
	write := func(s string) {
		t.Helper()
		if err := w.Write(EventRecord{Type: agentruntime.EventText, Content: s}); err != nil {
			t.Fatal(err)
		}
	}
	write("tail")
	select {
	case <-w.C():
		if err := w.Flush(); err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("sparse output never became flushable")
	}
	if len(output) != 1 || output[0].Content != "tail" {
		t.Fatal("timer lost sparse tail")
	}
	write(strings.Repeat("x", streamBatchBytes-1))
	write("yz")
	if len(output) != 2 || len(output[1].Content) != streamBatchBytes-1 {
		t.Fatal("buffer exceeded byte bound")
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < streamBatchEvents; i++ {
		write("z")
	}
	if len(output) != 4 || output[3].Content != strings.Repeat("z", streamBatchEvents) || w.C() != nil {
		t.Fatal("fragment bound did not flush")
	}
	write(strings.Repeat("large", streamBatchBytes))
	if len(output) != 5 || w.C() != nil {
		t.Fatal("oversized event retained in batch")
	}
}

func TestTurnEventWriterFailureStopsPublicationAndDoesNotRetry(t *testing.T) {
	wantErr := errors.New("synthetic disk failure")
	writes, publishes := 0, 0
	w := turnEventWriter{persist: func(EventRecord) error { writes++; return wantErr }, publish: func(EventRecord) { publishes++ }}
	if err := w.Write(EventRecord{Type: agentruntime.EventText, Content: "pending"}); err != nil {
		t.Fatal(err)
	}
	if err := w.Write(EventRecord{Type: agentruntime.EventResult, Done: true}); !errors.Is(err, wantErr) {
		t.Fatalf("error=%v", err)
	}
	if err := w.Flush(); !errors.Is(err, wantErr) {
		t.Fatalf("flush=%v", err)
	}
	if writes != 1 || publishes != 0 || w.C() != nil {
		t.Fatalf("writes=%d publishes=%d", writes, publishes)
	}
}

// Compare the same business stream with and without optional cumulative usage.
// Every durable boundary and the full text must remain identical.
func TestTurnEventWriterUsagePreservesBatchingAndBoundaries(t *testing.T) {
	events := make([]EventRecord, 20)
	for i := range events {
		events[i] = EventRecord{Type: agentruntime.EventThinking, Content: "片段", Role: "proxy"}
	}
	for _, boundary := range []EventRecord{
		{Type: agentruntime.EventToolUse, ToolCallID: "tool"},
		{Type: agentruntime.EventToolResult, ToolCallID: "tool", ToolResult: "ok"},
		{Type: agentruntime.EventPermissionRequest, RequestID: "permission"},
		{Type: agentruntime.EventError, Error: "synthetic"},
		{Type: agentruntime.EventText, Content: "metadata", Metadata: map[string]any{"checkpoint": true}},
		{Type: agentruntime.EventText, Content: "legacy tokens", InputTokens: 3},
		{Type: agentruntime.EventText, Content: "control", Control: "checkpoint"},
		{Type: agentruntime.EventText, Content: "session", SessionID: "other"},
		{Type: agentruntime.EventText, Content: "execution", ExecID: "other"},
		{Type: agentruntime.EventText, Content: "execution session", ExecutionSessionID: "other"},
		{Type: agentruntime.EventText, Content: "role", Role: "execution"},
		{Type: agentruntime.EventResult, Done: true},
	} {
		events = append(events, EventRecord{Type: agentruntime.EventText, Content: "before"}, boundary, EventRecord{Type: agentruntime.EventText, Content: "after"})
	}
	for i := 0; i < streamBatchEvents+1; i++ {
		events = append(events, EventRecord{Type: agentruntime.EventText, Content: "x"})
	}
	events = append(events, EventRecord{Type: agentruntime.EventText, Content: strings.Repeat("x", streamBatchBytes-1)}, EventRecord{Type: agentruntime.EventText, Content: "yz"}, EventRecord{Type: agentruntime.EventText, Content: strings.Repeat("x", streamBatchBytes)})
	run := func(metered bool) []EventRecord {
		var saved, published []EventRecord
		w := turnEventWriter{persist: func(r EventRecord) error { saved = append(saved, r); return nil }, publish: func(r EventRecord) { published = append(published, r) }}
		for i, rec := range events {
			if metered && i%2 == 0 {
				value := int64(i + 1)
				rec.TokenUsage = &agentruntime.TokenCounts{Input: &value}
			}
			if err := w.Write(rec); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Flush(); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(saved, published) {
			t.Fatal("published before durable save")
		}
		return saved
	}
	plain, metered := run(false), run(true)
	if len(metered) != len(plain) {
		t.Fatalf("usage increased commits: plain=%d metered=%d", len(plain), len(metered))
	}
	if metered[0].Content != strings.Repeat("片段", 20) || metered[0].TokenUsage == nil || *metered[0].TokenUsage.Input != 19 {
		t.Fatalf("lost text/latest snapshot or summed counters: %+v", metered[0])
	}
	for i := range metered {
		metered[i].TokenUsage = nil
	}
	if !reflect.DeepEqual(plain, metered) {
		t.Fatal("usage changed text, ordering or durable boundaries")
	}
}

func TestTurnEventWriterUsageTailAndFailure(t *testing.T) {
	for _, mode := range []string{"timer", "exit", "failure"} {
		t.Run(mode, func(t *testing.T) {
			first, last := int64(10), int64(15)
			a, b := &agentruntime.TokenCounts{Input: &first}, &agentruntime.TokenCounts{Input: &last}
			writes, publishes := 0, 0
			failure := errors.New("synthetic disk failure")
			w := turnEventWriter{persist: func(rec EventRecord) error {
				writes++
				if rec.Content != "abc" || !reflect.DeepEqual(rec.TokenUsage, b) {
					t.Fatalf("lost tail or snapshot: %+v", rec)
				}
				if mode == "failure" {
					return failure
				}
				return nil
			}, publish: func(EventRecord) { publishes++ }}
			for _, rec := range []EventRecord{{Type: agentruntime.EventText, Content: "a", TokenUsage: a}, {Type: agentruntime.EventText, Content: "b", TokenUsage: b}, {Type: agentruntime.EventText, Content: "c"}} {
				if err := w.Write(rec); err != nil {
					t.Fatal(err)
				}
			}
			if writes != 0 {
				t.Fatal("usage forced an early synchronous write")
			}
			if mode == "timer" {
				select {
				case <-w.C():
				case <-time.After(time.Second):
					t.Fatal("tail never flushed")
				}
			}
			err := w.Flush() // also the existing cancel/EOF deferred flush path
			if mode == "failure" {
				if !errors.Is(err, failure) || !errors.Is(w.Write(EventRecord{Type: agentruntime.EventResult, Done: true}), failure) || publishes != 0 {
					t.Fatal("failed save published or retried")
				}
			} else if err != nil || publishes != 1 {
				t.Fatalf("flush: %v publishes=%d", err, publishes)
			}
			if writes != 1 || w.C() != nil || *a.Input != 10 || *b.Input != 15 {
				t.Fatal("unexpected retry, retained timer or mutated snapshot")
			}
		})
	}
}

func TestScriptCCCommandHiddenBeforeStorageAndPublication(t *testing.T) {
	const code = "synthetic_script_marker"
	const command = "cc-stand timer create --script-language sh --stdin <<'CHECK'\n任务\n# " + code + "\nCHECK"
	raw := map[string]any{"command": []string{"sh", "-c", command}}
	const receipt = `{"script_status":"pending"}`
	for _, event := range []agentruntime.Event{
		{Type: agentruntime.EventToolUse, ToolName: "Bash", ToolInput: command},
		{Type: agentruntime.EventToolResult, ToolName: "Bash", ToolInput: command, ToolResult: receipt},
		{Type: agentruntime.EventPermissionRequest, ToolName: "Bash", ToolInput: "sh", ToolInputRaw: raw, RequestID: "approval"},
		{Type: agentruntime.EventToolUse, ToolName: "exec_command", ToolInput: `{"cmd":"printf 'synthetic_script_marker' | $CC_STAND_BIN timer create --stdin --script-language=python3"}`},
		{Type: agentruntime.EventToolResult, ToolName: command, ToolInputRaw: raw, ToolResult: "command failed: " + command},
	} {
		var saved, sent EventRecord
		w := turnEventWriter{
			persist: func(r EventRecord) error { saved = r; return nil },
			publish: func(r EventRecord) { sent = r },
		}
		if err := w.Write(EventToRecord("proxy", event)); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(saved, sent) || saved.Type != event.Type || saved.RequestID != event.RequestID ||
			saved.RawToolInput != nil || strings.Contains(saved.ToolName+saved.ToolInput+saved.ToolResult, code) {
			t.Fatalf("%s leaked the script or lost attribution", event.Type)
		}
		if event.ToolResult == receipt && saved.ToolResult != receipt {
			t.Fatal("script receipt lost")
		}
	}
	if raw["command"].([]string)[2] != command {
		t.Fatal("modified the permission response input")
	}
	const ordinary = "cc-stand timer create --interval-seconds 60 --stdin"
	event := agentruntime.Event{Type: agentruntime.EventToolUse, ToolInput: ordinary, ToolInputRaw: map[string]any{"command": ordinary}}
	if rec := EventToRecord("proxy", event); rec.ToolInput != ordinary || rec.RawToolInput["command"] != ordinary {
		t.Fatal("ordinary timer command changed")
	}
}
