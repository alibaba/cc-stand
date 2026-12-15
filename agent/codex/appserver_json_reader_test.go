package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"unicode/utf8"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
)

func TestAppServerJSONReaderBoundsDisplayFields(t *testing.T) {
	for _, field := range []string{"result", "aggregatedOutput", "error", "contentItems", "arguments", "changes", "command"} {
		t.Run(field, func(t *testing.T) {
			// A single huge image/string and an aggregate of many small objects
			// both exceed the same display budget.
			for _, value := range []string{
				`"data:image/jpeg;base64,` + strings.Repeat("x", 2*1024*1024) + `"`,
				`[` + strings.Repeat(`{"text":"一段内容","ok":true,"count":-1.25e+2},`, 4096) + `null]`,
			} {
				input := `{"params":{"item":{"` + field + `":` + value +
					`,"id":"same-tool","status":"failed","exitCode":7,"type":"commandExecution"}},"method":"item/completed"}`
				data, err := newAppServerJSONReader(context.Background(), strings.NewReader(input)).next()
				if err != nil {
					t.Fatal(err)
				}
				if len(data) > 8192 || !bytes.Contains(data, []byte(appServerDisplayOmitted)) {
					t.Fatalf("display retained %d bytes or lost omission marker", len(data))
				}
				var got struct{ Params itemNotification }
				if err := json.Unmarshal(data, &got); err != nil {
					t.Fatal(err)
				}
				item := got.Params.Item
				if item["id"] != "same-tool" || item["status"] != "failed" || item["exitCode"] != float64(7) || item["type"] != "commandExecution" {
					t.Fatal("projection lost tool control fields")
				}
			}
		})
	}
}

func TestAppServerJSONReaderDisplayBudgetBoundary(t *testing.T) {
	for _, size := range []int{appServerDisplayBytes - 2, appServerDisplayBytes - 1} {
		value := `"` + strings.Repeat("x", size) + `"`
		input := `{"params":{"item":{"result":` + value + `,"id":"tool"}}}`
		data, err := newAppServerJSONReader(context.Background(), strings.NewReader(input)).next()
		if err != nil {
			t.Fatal(err)
		}
		if len(value) <= appServerDisplayBytes {
			if string(data) != input {
				t.Fatal("value at the display budget was altered")
			}
		} else if !json.Valid(data) || !bytes.Contains(data, []byte(appServerDisplayOmitted)) || len(data) > 8192 {
			t.Fatal("value one byte above the budget was not safely projected")
		}
	}
}

func TestAppServerJSONReaderPreservesControlFields(t *testing.T) {
	large, _ := json.Marshal(strings.Repeat("完整参数", 1024*1024))
	for name, input := range map[string]string{
		"final reply": `{"params":{"item":{"text":` + string(large) + `,"id":"reply","type":"agentMessage"}},"method":"item/completed"}`,
		"approval":    `{"params":{"command":` + string(large) + `,"arguments":{"result":"original"},"itemId":"approval-item"},"id":"approval-request","method":"item/commandExecution/requestApproval"}`,
		"RPC result":  `{"id":31,"result":{"data":` + string(large) + `,"item":{"result":"original"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			reader := newAppServerJSONReader(context.Background(), strings.NewReader(input+"\r\n"))
			data, err := reader.next()
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != input {
				t.Fatalf("control data changed: got %d bytes, want %d", len(data), len(input))
			}
			if _, err = reader.next(); !errors.Is(err, io.EOF) {
				t.Fatalf("next frame error = %v, want EOF", err)
			}
		})
	}
}

func TestAppServerReadLoopPreservesLargeToolFailure(t *testing.T) {
	const firstLine = "implicit_turn_delivery_unknown: synthetic operation\n"
	output, _ := json.Marshal(firstLine + strings.Repeat("错误详情😀", 1000000))
	s := &appServerSession{ctx: context.Background(), events: make(chan agentruntime.Event, 4)}
	s.wg.Add(1)
	s.readLoop(strings.NewReader(`{"method":"item/completed","params":{"item":{"aggregatedOutput":` + string(output) +
		`,"id":"failed-tool","exitCode":7,"status":"failed","type":"commandExecution"}}}` + "\n"))
	if len(s.events) != 1 {
		t.Fatalf("events = %d, want one tool result", len(s.events))
	}
	event := <-s.events
	if event.Type != agentruntime.EventToolResult || event.ToolCallID != "failed-tool" || event.ToolStatus != "failed" ||
		event.ToolSuccess == nil || *event.ToolSuccess || event.ToolExitCode == nil || *event.ToolExitCode != 7 ||
		!strings.HasPrefix(event.ToolResult, firstLine) || !strings.Contains(event.ToolResult, appServerDisplayOmitted) {
		t.Fatal("large failed output lost its error prefix, identity, or failure status")
	}
}

func TestAppServerJSONReaderRejectsMalformedOmittedValuesAndResynchronizes(t *testing.T) {
	const next = `{"method":"turn/completed","params":{"turn":{"id":"next","status":"completed"}}}`
	for _, tail := range []string{`\q"`, `",}`, `","next":[1,]`, `","next":01`, `","next":1.e2`, `","next":tru`, `","next":"\u12xz"`} {
		// Invalid data is after the retention budget; it must still be checked.
		bad := `{"params":{"item":{"result":{"data":"` + strings.Repeat("x", appServerDisplayBytes+1) + tail + `}}}}`
		if json.Valid([]byte(bad)) {
			t.Fatal("malformed fixture is valid JSON")
		}
		reader := newAppServerJSONReader(context.Background(), strings.NewReader(bad+"\n"+next+"\n"))
		if _, err := reader.next(); !errors.Is(err, errAppServerInvalidJSON) {
			t.Fatalf("bad tail %q: %v", tail, err)
		}
		data, err := reader.next()
		if err != nil || string(data) != next {
			t.Fatalf("bad tail %q consumed next frame: %v", tail, err)
		}
	}
}

func TestAppServerJSONReaderFragmentationAndEscapes(t *testing.T) {
	input := ` { "params": {"item":{"\u0072esult":"中文😀 \\ \" \u4e2d \ud83d\ude00","id":"i","status":"completed"}}, "method":"item/completed" } `
	var want bytes.Buffer
	if err := json.Compact(&want, []byte(input)); err != nil {
		t.Fatal(err)
	}
	reader := newAppServerJSONReader(context.Background(), iotest.OneByteReader(strings.NewReader("\n\r\n"+input)))
	got, err := reader.next()
	if err != nil || !bytes.Equal(got, want.Bytes()) {
		t.Fatalf("fragmented/escaped frame changed: %v", err)
	}
	for _, escaped := range []string{`\u4e2d`, `\ud83d\ude00`, `\\`, `\"`, `\n`, "中文😀"} {
		input := `{"params":{"item":{"result":"` + strings.Repeat(escaped, appServerDisplayBytes) + `"}}}`
		data, err := newAppServerJSONReader(context.Background(), strings.NewReader(input)).next()
		if err != nil || !json.Valid(data) || !utf8.Valid(data) || !bytes.Contains(data, []byte(appServerDisplayOmitted)) {
			t.Fatalf("truncation split escape %q: %v", escaped, err)
		}
	}
}

func TestAppServerJSONReaderTransportErrorAndCancellation(t *testing.T) {
	want := errors.New("synthetic read failure")
	reader := newAppServerJSONReader(context.Background(), io.MultiReader(strings.NewReader(`{"id":123`), iotest.ErrReader(want)))
	if _, err := reader.next(); !errors.Is(err, want) {
		t.Fatalf("transport error = %v, want original I/O error", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	source := &cancelingJSONReader{Reader: strings.NewReader(`{"params":{"item":{"result":"` + strings.Repeat("x", 2*1024*1024) + `"}}}`), cancel: cancel}
	reader = newAppServerJSONReader(ctx, source)
	if _, err := reader.next(); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation error = %v", err)
	}
	if source.bytes > 2*64*1024 {
		t.Fatalf("read %d bytes after cancellation", source.bytes)
	}
}

type cancelingJSONReader struct {
	io.Reader
	cancel context.CancelFunc
	bytes  int
}

func (r *cancelingJSONReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.bytes += n
	r.cancel()
	return n, err
}

func FuzzAppServerJSONReader(f *testing.F) {
	for _, seed := range []string{`{}`, `[]`, `null`, `true`, `-1.2e-3`, `"中文\\\""`, `{"a":[{},false,null,3.1]}`, `{"params":{"item":{"result":{"data":"x"},"id":"i"}}}`, `{`, `"\q"`, `{"x":1,}`, `01`, `1e`, "", "   "} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input string) {
		// JSON-lines framing deliberately forbids embedded raw newlines. Keep
		// fuzz values below the display budget to compare exact JSON semantics.
		if len(input) > 32768 || strings.Contains(input, "\n") {
			t.Skip()
		}
		data, err := newAppServerJSONReader(context.Background(), strings.NewReader(input+"\n")).next()
		if !json.Valid([]byte(input)) {
			if err == nil {
				t.Fatal("accepted invalid JSON")
			}
			return
		}
		if err != nil {
			t.Fatalf("rejected valid JSON: %v", err)
		}
		var want bytes.Buffer
		_ = json.Compact(&want, []byte(input))
		if !bytes.Equal(data, want.Bytes()) {
			t.Fatal("changed a value below the display budget")
		}
	})
}

func BenchmarkAppServerJSONReaderLargeDisplay(b *testing.B) {
	input := `{"params":{"item":{"result":"` + strings.Repeat("x", 13*1024*1024) + `","id":"tool","status":"completed"}},"method":"item/completed"}`
	b.ReportAllocs()
	b.SetBytes(int64(len(input)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		data, err := newAppServerJSONReader(context.Background(), strings.NewReader(input)).next()
		if err != nil || len(data) > 8192 {
			b.Fatal("large display was not bounded", err)
		}
	}
}
