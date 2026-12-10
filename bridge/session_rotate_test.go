package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

type historyProviderStub struct {
	entries []agentruntime.HistoryEntry
}

func (s historyProviderStub) GetSessionHistory(context.Context, string, int) ([]agentruntime.HistoryEntry, error) {
	return append([]agentruntime.HistoryEntry(nil), s.entries...), nil
}

func TestIsBodySizeExceededError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"empty", errors.New(""), false},
		{"unrelated", errors.New("connection refused"), false},
		{"canonical", errors.New("API Error: 400 Exceeded limit on max bytes to request body : 6291456"), true},
		{"phrase max_bytes", errors.New("some wrapper: max bytes to request body limit hit"), true},
		{"phrase exceeded", errors.New("Exceeded limit on max bytes for message"), true},
		{"case sensitive miss", errors.New("EXCEEDED LIMIT ON MAX BYTES lower-check"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isBodySizeExceededError(tc.err); got != tc.want {
				t.Errorf("isBodySizeExceededError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestSessionJSONLPath_Missing(t *testing.T) {
	// 空 sessionID → ErrNotExist
	_, err := sessionJSONLPath(t.TempDir(), "")
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty sessionID: want ErrNotExist, got %v", err)
	}

	// 存在的 homeDir 但没有 .claude/projects → ErrNotExist(glob 匹配 0)
	_, err = sessionJSONLPath(t.TempDir(), "abc-def-ghi")
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("no projects: want ErrNotExist, got %v", err)
	}
}

func TestStatSessionJSONL_Found(t *testing.T) {
	home := t.TempDir()
	projectDir := filepath.Join(home, ".claude", "projects", "some-encoded-path")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sessionID := "4195f98f-2f88-4a0c-9144-94a32555d410"
	jsonlPath := filepath.Join(projectDir, sessionID+".jsonl")
	content := []byte(strings.Repeat("x", 4096))
	if err := os.WriteFile(jsonlPath, content, 0o644); err != nil {
		t.Fatal(err)
	}

	size, err := statSessionJSONL(home, sessionID)
	if err != nil {
		t.Fatalf("statSessionJSONL: %v", err)
	}
	if size != int64(len(content)) {
		t.Errorf("size = %d, want %d", size, len(content))
	}
}

func TestStatSessionJSONL_NotFoundNoError(t *testing.T) {
	// 文件不存在应返回 (0, nil),避免上层被误报为需要 rotate 或误报错误
	size, err := statSessionJSONL(t.TempDir(), "no-such-session")
	if err != nil {
		t.Fatalf("want nil err, got %v", err)
	}
	if size != 0 {
		t.Errorf("size = %d, want 0", size)
	}
}

// TestCollectRecentTurnsFromJSONL 覆盖三条关键规则:
//  1. base64 image content block 必须被剔除,不出现在输出
//  2. 大 tool_result 必须被截断,不整段带进 handoff
//  3. 只保留最后 n 条 user/assistant 消息
func TestCollectRecentTurnsFromJSONL(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")

	// 构造 5 条 message,包含各种典型 content:
	//   1. user text
	//   2. user 带 image + text
	//   3. assistant text
	//   4. assistant tool_use + tool_result(超大)
	//   5. user text
	bigToolResult := strings.Repeat("y", 2000) // > 500B 触发截断
	lines := []map[string]any{
		{
			"timestamp": "2026-07-05T09:00:00Z",
			"message": map[string]any{
				"role":    "user",
				"content": "第一轮:你好",
			},
		},
		{
			"timestamp": "2026-07-05T09:01:00Z",
			"message": map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{
						"type": "image",
						"source": map[string]any{
							"type":       "base64",
							"media_type": "image/png",
							"data":       strings.Repeat("A", 4096),
						},
					},
					map[string]any{"type": "text", "text": "这是一张截图,帮我看下"},
				},
			},
		},
		{
			"timestamp": "2026-07-05T09:02:00Z",
			"message": map[string]any{
				"role":    "assistant",
				"content": "我看到了,截图内容是 X",
			},
		},
		{
			"timestamp": "2026-07-05T09:03:00Z",
			"message": map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{"type": "text", "text": "我调一下 Read 工具"},
					map[string]any{
						"type": "tool_use",
						"name": "Read",
					},
					map[string]any{
						"type":    "tool_result",
						"content": bigToolResult,
					},
				},
			},
		},
		{
			"timestamp": "2026-07-05T09:04:00Z",
			"message": map[string]any{
				"role":    "user",
				"content": "第五轮:好的,继续",
			},
		},
	}

	// 加一条 non-user/assistant(比如 system)确认被过滤
	lines = append(lines, map[string]any{
		"timestamp": "2026-07-05T09:05:00Z",
		"message": map[string]any{
			"role":    "system",
			"content": "systemshould-be-filtered",
		},
	})

	// 写文件
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(f)
	for _, l := range lines {
		if err := enc.Encode(l); err != nil {
			t.Fatal(err)
		}
	}
	f.Close()

	// n=100 拿全部有效 turn(应有 5 条 user/assistant)
	out, err := collectRecentTurnsFromJSONL(path, 100)
	if err != nil {
		t.Fatalf("collectRecentTurnsFromJSONL: %v", err)
	}

	// 规则 1:image base64 不能出现 - 检查 "AAAA..." 不出现,也要有 "[image omitted]" 占位
	if strings.Contains(out, strings.Repeat("A", 100)) {
		t.Errorf("output should not contain base64 image data")
	}
	if !strings.Contains(out, "[image omitted]") {
		t.Errorf("output should mark image as omitted, got:\n%s", out)
	}

	// 规则 2:大 tool_result 必须被截断
	if strings.Contains(out, bigToolResult) {
		t.Errorf("output should not contain full big tool_result")
	}
	if !strings.Contains(out, "truncated") {
		t.Errorf("output should indicate truncation, got:\n%s", out)
	}

	// system 消息应被过滤
	if strings.Contains(out, "systemshould-be-filtered") {
		t.Errorf("system messages should not appear in output")
	}

	// 三条明文文本必须都在
	for _, must := range []string{"第一轮:你好", "这是一张截图,帮我看下", "第五轮:好的,继续"} {
		if !strings.Contains(out, must) {
			t.Errorf("expected text %q not in output:\n%s", must, out)
		}
	}

	// 时间戳前缀应为 HH:MM 格式(不是完整 RFC3339)
	if !strings.Contains(out, "[09:00 user]") {
		t.Errorf("expected timestamp prefix, got:\n%s", out)
	}

	// 规则 3:n=2 只保留最后 2 条 user/assistant
	out2, err := collectRecentTurnsFromJSONL(path, 2)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out2, "第一轮") {
		t.Errorf("n=2 should not include first turn, got:\n%s", out2)
	}
	if !strings.Contains(out2, "第五轮:好的,继续") {
		t.Errorf("n=2 should include last turn, got:\n%s", out2)
	}
}

func TestCollectRecentTurnsFromProviderIsAgentAgnosticAndBounded(t *testing.T) {
	provider := historyProviderStub{entries: []agentruntime.HistoryEntry{
		{Role: "user", Content: "第一条", Timestamp: time.Date(2026, 7, 10, 10, 0, 0, 0, time.Local)},
		{Role: "assistant", Content: "第二条", Timestamp: time.Date(2026, 7, 10, 10, 1, 0, 0, time.Local)},
		{Role: "user", Content: "第三条", Timestamp: time.Date(2026, 7, 10, 10, 2, 0, 0, time.Local)},
	}}

	out, err := collectRecentTurnsFromProvider(context.Background(), provider, "session-1", 2)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "第一条") {
		t.Fatalf("provider collector should keep only the latest entries: %s", out)
	}
	for _, want := range []string{"[10:01 assistant] 第二条", "[10:02 user] 第三条"} {
		if !strings.Contains(out, want) {
			t.Fatalf("provider collector missing %q: %s", want, out)
		}
	}
}

func TestCollectRecentTurnsFromProviderKeepsOnlyColdStartCurrentTask(t *testing.T) {
	wrapped := buildProxySessionStartMessage(
		"恢复入口",
		"历史 snapshot "+strings.Repeat("旧", 6000),
		[]platformapi.Message{{Sender: "甲", Content: "历史聊天命令"}},
		buildDirectiveOnlyProxyTurnInput(dingconfig.SubscriptionConfig{}, "test_task", "真正需要继续的任务"),
	)
	provider := historyProviderStub{entries: []agentruntime.HistoryEntry{
		{Role: "user", Content: wrapped},
		{Role: "assistant", Content: "READY"},
		{Role: "assistant", Content: "已完成第一步"},
	}}

	out, err := collectRecentTurnsFromProvider(context.Background(), provider, "session-1", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"真正需要继续的任务", "已完成第一步"} {
		if !strings.Contains(out, want) {
			t.Fatalf("normalized handoff history missing %q:\n%s", want, out)
		}
	}
	for _, forbidden := range []string{"历史 snapshot", "历史聊天命令", proxySessionColdStartHeader, "READY"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("normalized handoff history retained %q:\n%s", forbidden, out)
		}
	}
}

func TestBuildDeterministicHandoffMemoryRepairsInvalidUTF8(t *testing.T) {
	input := DreamHandoffInput{
		RecentTurnsText:   string([]byte{'x', '\n', 0xe6}) + strings.Repeat("会话", 5000) + "最近决策",
		TodayArchiveText:  "最近渠道消息",
		Reason:            "manual_reset",
		PreviousSessionID: "session-before-reset",
	}

	got := buildDeterministicHandoffMemory(time.Date(2026, 7, 10, 10, 3, 0, 0, time.Local), input)
	if !strings.Contains(got, "# Session Handoff") || !strings.Contains(got, "manual_reset") {
		t.Fatalf("deterministic handoff missing metadata:\n%s", got)
	}
	if !strings.Contains(got, "最近决策") || !strings.Contains(got, "最近渠道消息") {
		t.Fatalf("deterministic handoff missing recent context:\n%s", got)
	}
	if !strings.Contains(got, "previous_session_id: session-before-reset") {
		t.Fatalf("deterministic handoff missing previous session id:\n%s", got)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("deterministic handoff must be valid UTF-8 JSON text: %q", got)
	}
	if len([]rune(got)) > sessionHandoffMaxRunes {
		t.Fatalf("deterministic handoff exceeded bound: %d", len([]rune(got)))
	}
}

func TestDreamHandoffWritesOnlyDedicatedBoundedFile(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string {
		payload, _ := json.Marshal(map[string]any{
			"files": map[string]string{
				sessionHandoffRelativePath: "# Semantic handoff\n" + strings.Repeat("上下文", sessionHandoffMaxRunes),
				"memory.md":                "must not be written",
			},
		})
		return string(payload)
	}}}}
	engine, sub := newRoundTestEngine(t, agent)
	input := DreamHandoffInput{
		RecentTurnsText:   "继续 MR",
		TodayArchiveText:  "最近群聊",
		Reason:            "size_threshold",
		PreviousSessionID: "session-before-rotation",
		PreviousAgentType: "codex",
	}

	if err := engine.DreamHandoff(context.Background(), sub.ID, input); err != nil {
		t.Fatal(err)
	}
	proxyDir := ProxyWorkDir(engine.cfg.Runtime.DataDir, sub.ID)
	data, err := os.ReadFile(filepath.Join(proxyDir, filepath.FromSlash(sessionHandoffRelativePath)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "# Semantic handoff") {
		t.Fatalf("dedicated handoff missing semantic output: %s", data)
	}
	for _, want := range []string{"previous_session_id: session-before-rotation", "previous_agent_type: codex"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("dedicated handoff missing %q: %s", want, data)
		}
	}
	if len([]rune(string(data))) > sessionHandoffMaxRunes {
		t.Fatalf("handoff exceeded bound: %d", len([]rune(string(data))))
	}
	if _, err := os.Stat(filepath.Join(proxyDir, "memory.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("handoff must not write extra memory agent files: %v", err)
	}
}

func TestDreamHandoffFallsBackWhenAllowedFileMissing(t *testing.T) {
	agent := &stubAgent{behaviors: []stubBehavior{{respond: func(string) string {
		return `{"files":{"memory.md":"wrong target"}}`
	}}}}
	engine, sub := newRoundTestEngine(t, agent)
	input := DreamHandoffInput{RecentTurnsText: "未闭环：复审", TodayArchiveText: "最近群聊", Reason: "api_body_limit"}

	if err := engine.DreamHandoff(context.Background(), sub.ID, input); err != nil {
		t.Fatal(err)
	}
	proxyDir := ProxyWorkDir(engine.cfg.Runtime.DataDir, sub.ID)
	data, err := os.ReadFile(filepath.Join(proxyDir, filepath.FromSlash(sessionHandoffRelativePath)))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Historical recovery data only", "未闭环：复审", "api_body_limit"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("deterministic fallback missing %q: %s", want, data)
		}
	}
	if _, err := os.Stat(filepath.Join(proxyDir, "memory.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rejected memory agent output must not be written: %v", err)
	}
}

func TestBuildHandoffDreamAgentPromptBoundsInputs(t *testing.T) {
	daily := "DAILY_OLD" + strings.Repeat("日", handoffPromptDailyMaxRunes+100) + "DAILY_LATEST"
	turns := "TURNS_OLD" + strings.Repeat("轮", handoffPromptTurnsMaxRunes+100) + "TURNS_LATEST"
	chat := "CHAT_OLD" + strings.Repeat("聊", handoffPromptChatMaxRunes+100) + "CHAT_LATEST"
	prompt := buildHandoffDreamAgentPrompt(
		dingconfig.SubscriptionConfig{ID: "sub_test", Name: "测试"},
		"2026-07-10",
		time.Date(2026, 7, 10, 10, 3, 0, 0, time.Local),
		daily,
		DreamHandoffInput{RecentTurnsText: turns, TodayArchiveText: chat, Reason: "size_threshold"},
	)

	for _, latest := range []string{"DAILY_LATEST", "TURNS_LATEST", "CHAT_LATEST"} {
		if !strings.Contains(prompt, latest) {
			t.Fatalf("bounded handoff prompt lost %q", latest)
		}
	}
	for _, old := range []string{"DAILY_OLD", "TURNS_OLD", "CHAT_OLD"} {
		if strings.Contains(prompt, old) {
			t.Fatalf("bounded handoff prompt retained stale prefix %q", old)
		}
	}
	maxPromptRunes := handoffPromptDailyMaxRunes + handoffPromptTurnsMaxRunes + handoffPromptChatMaxRunes + 6000
	if got := len([]rune(prompt)); got > maxPromptRunes {
		t.Fatalf("handoff prompt too large: got %d, max %d", got, maxPromptRunes)
	}
}

func TestReadTodayArchiveForHandoff(t *testing.T) {
	dir := t.TempDir()
	archiveDir := filepath.Join(dir, "archive")
	if err := os.MkdirAll(archiveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// 用一个固定的日期,避免测试因跨天变红
	dateKey := "2026-07-05"
	archivePath := filepath.Join(archiveDir, "raw-"+dateKey+".jsonl")

	// 写一个较大的 archive(超过 maxBytes),验证尾截断
	body := strings.Repeat("hello world\n", 5000) // ≈ 60KB
	if err := os.WriteFile(archivePath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	// 用 fixed date 构造 time.Time,避免测试因跨天变红
	when := time.Date(2026, 7, 5, 12, 0, 0, 0, time.UTC)
	out, err := readTodayArchiveForHandoff(dir, when, 4096)
	if err != nil {
		t.Fatalf("readTodayArchiveForHandoff: %v", err)
	}
	if !strings.Contains(out, "truncated from head") {
		t.Errorf("large archive should show truncation prefix, got head:\n%s", out[:200])
	}
	if !strings.HasSuffix(strings.TrimRight(out, "\n"), "hello world") {
		t.Errorf("truncated tail should end with actual content, got tail: %q",
			out[len(out)-40:])
	}

	// 不存在的日期返回 ("", nil)
	other := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	empty, err := readTodayArchiveForHandoff(dir, other, 4096)
	if err != nil {
		t.Fatalf("missing archive should return nil err, got %v", err)
	}
	if empty != "" {
		t.Errorf("missing archive should return empty string, got %q", empty)
	}
}

func TestSessionRotateConfigDefaults(t *testing.T) {
	// 未设置 → applyDefaults 后 Enabled=true、Threshold=4MB、Recent=30
	// (通过 config.go 的 ApplyDefaults 间接测试;此处直接测方法行为)
	// 不 import dingconfig 是因为 bridge_test 已经间接依赖。这里跳过,交给 dingconfig 包
	// 自己的测试文件覆盖。
	t.Skip("covered by dingconfig package tests")
}
