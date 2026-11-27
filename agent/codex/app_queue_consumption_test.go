//go:build !windows

package codex

import (
	"context"
	"testing"
)

func TestCodexAppSessionFindConsumedQueueUserMessage(t *testing.T) {
	s := newFakeCodexAppOwner(t)
	a := s.agent()
	const event = "synthetic-consumed-queue"
	const prompt = "  合成队列输入\n保留原文。\n"
	const nativeID = "01900000-0000-7000-8000-000000000001"
	input, err := codexAppEventInput(event, prompt)
	if err != nil {
		t.Fatal(err)
	}
	message := func(kind string, texts ...string) map[string]any {
		content := make([]map[string]any, 0, len(texts))
		for _, text := range texts {
			content = append(content, map[string]any{"type": "text", "text": text})
		}
		return map[string]any{"type": kind, "content": content}
	}
	for _, tc := range []struct {
		name, id, historyKind, want string
		items                       []any
		params                      []map[string]any
		duplicate                   bool
	}{
		{name: "canonical queue consumed", id: nativeID, want: "accepted", items: []any{message("userMessage", input)}},
		{name: "wrong body", id: nativeID, want: "unknown", items: []any{message("userMessage", input+" ")}},
		{name: "assistant echo", id: nativeID, want: "unknown", items: []any{message("agentMessage", input)}},
		{name: "tool echo", id: nativeID, want: "unknown", items: []any{message("commandExecution", input)}},
		{name: "later user message", id: nativeID, want: "unknown", items: []any{message("userMessage", "其他请求"), message("userMessage", input)}},
		{name: "extra content", id: nativeID, want: "unknown", items: []any{message("userMessage", input, "其他内容")}},
		{name: "missing native id", want: "unknown", items: []any{message("userMessage", input)}},
		{name: "local placeholder", id: "local:synthetic", want: "unknown", items: []any{message("userMessage", input)}},
		{name: "client uuid v4", id: "01900000-0000-4000-8000-000000000001", want: "unknown", items: []any{message("userMessage", input)}},
		{name: "conflicting params", id: nativeID, want: "unknown", items: []any{message("userMessage", input)}, params: []map[string]any{{"type": "text", "text": "不同输入"}}},
		{name: "extra params", id: nativeID, want: "unknown", items: []any{message("userMessage", input)}, params: []map[string]any{{"type": "text", "text": input}, {"type": "text", "text": "其他输入"}}},
		{name: "noncanonical history", id: nativeID, historyKind: "partial", want: "unknown", items: []any{message("userMessage", input)}},
		{name: "duplicate actual turns", id: nativeID, want: "unknown", items: []any{message("userMessage", input)}, duplicate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turn := map[string]any{"turnId": tc.id, "params": map[string]any{"input": tc.params}, "items": tc.items}
			historyKind := tc.historyKind
			if historyKind == "" {
				historyKind = "canonical"
			}
			s.mu.Lock()
			s.historyKind = historyKind
			s.turns = map[string]any{"synthetic-local-key": turn}
			if tc.duplicate {
				s.turns["other-key"] = map[string]any{"turnId": "01900000-0000-7000-8000-000000000002", "items": tc.items}
			}
			s.mu.Unlock()
			got, err := a.FindAppTurn(context.Background(), s.threadID, event, prompt)
			if (err != nil) != tc.duplicate || got.State != tc.want || (tc.want == "accepted" && got.TurnID != nativeID) {
				t.Fatalf("Find consumed queue = %+v, %v; want %s", got, err, tc.want)
			}
			s.waitClosed(t)
		})
	}
	if s.starts != 0 {
		t.Fatalf("read-only reconciliation started %d turns", s.starts)
	}
}
