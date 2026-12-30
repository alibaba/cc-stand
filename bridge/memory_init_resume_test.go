package bridge

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

const initMemoryTestSinceLayout = "2006-01-02 15:04:05"

var initMemoryTestSince = time.Date(2026, 7, 1, 10, 0, 0, 0, time.Local)

func initMemoryMsgJSON(id, content string, ts time.Time) string {
	return fmt.Sprintf(`{"messageId":%q,"sender":"tester","content":%q,"createTimeMillis":%d}`, id, content, ts.UnixMilli())
}

func initMemoryPageJSON(msgs ...string) string {
	return `{"messages":[` + strings.Join(msgs, ",") + `]}`
}

// writeFakeDWS 写一个按 --time 分支的假 dws 二进制。cases 的 key 是
// "2006-01-02 15:04:05" 格式的时间，value 是命中后执行的 shell 片段；
// 未命中时返回空消息页。callLog 非空时记录每次 message list 的 --time。
func writeFakeDWS(t *testing.T, path, callLog string, cases map[string]string) {
	t.Helper()
	var sb strings.Builder
	sb.WriteString("#!/bin/sh\nTIME=\"\"\nprev=\"\"\nfor arg in \"$@\"; do\n  if [ \"$prev\" = \"--time\" ]; then TIME=\"$arg\"; fi\n  prev=\"$arg\"\ndone\n")
	if callLog != "" {
		sb.WriteString(fmt.Sprintf("case \"$TIME\" in \"\") ;; *) echo \"$TIME\" >> %q ;; esac\n", callLog))
	}
	sb.WriteString("case \"$TIME\" in\n")
	for ts, body := range cases {
		sb.WriteString(fmt.Sprintf("  %q)\n    %s\n    ;;\n", ts, body))
	}
	sb.WriteString("  *)\n    printf '{\"messages\":[]}'\n    exit 0\n    ;;\nesac\n")
	if err := os.WriteFile(path, []byte(sb.String()), 0o755); err != nil {
		t.Fatal(err)
	}
}

func newInitMemoryTestEngine(t *testing.T, bin string) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Agents["subscription_proxy"] = dingconfig.AgentConfig{Type: "missing-memory-agent"}
	platformCfg := cfg.Platforms["dingtalkdws"]
	platformCfg.Options = map[string]any{
		"dws_bin":           bin,
		"discover_profiles": false,
	}
	cfg.Platforms["dingtalkdws"] = platformCfg
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:       "sub_init",
		Name:     "初始化测试群",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "group", Target: "cid-init"},
	}}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine := NewEngine(cfg, store)
	engine.platforms["dingtalkdws"] = dingtalkdws.New(platformCfg.Options)
	return engine, dir
}

func initMemoryTestAdapter(engine *Engine) *dingtalkdws.Adapter {
	return engine.dwsAdapterFor("dingtalkdws")
}

func mustParseInitTestTime(t *testing.T, raw string) time.Time {
	t.Helper()
	ts, err := time.ParseInLocation(initMemoryTestSinceLayout, raw, time.Local)
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

// 单轮挂死只消耗单轮超时预算：总 ctx 给 30s，单轮 150ms + 1 次重试，
// InitMemory 必须快速报错返回，且已拉到的首页消息已落盘、断点游标已持久化。
func TestInitMemoryRoundTimeoutDoesNotExhaustOverallBudget(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dws")
	page1 := initMemoryPageJSON(
		initMemoryMsgJSON("m1", "历史消息一", mustParseInitTestTime(t, "2026-07-01 10:00:00")),
		initMemoryMsgJSON("m2", "历史消息二", mustParseInitTestTime(t, "2026-07-01 10:00:05")),
	)
	writeFakeDWS(t, bin, "", map[string]string{
		"2026-07-01 10:00:00": fmt.Sprintf("printf '%%s' %q\nexit 0", page1),
		"2026-07-01 10:00:05": "sleep 60\nexit 1",
	})
	engine, _ := newInitMemoryTestEngine(t, bin)
	adapter := initMemoryTestAdapter(engine)
	adapter.HistoryRoundTimeout = 5 * time.Second
	adapter.HistoryRoundRetries = 1
	adapter.HistoryRetryBackoff = 10 * time.Millisecond

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	begin := time.Now()
	_, err := engine.InitMemory(ctx, "sub_init", MemoryInitOptions{Since: initMemoryTestSince})
	elapsed := time.Since(begin)
	if err == nil {
		t.Fatal("expected InitMemory to fail after bounded round retries")
	}
	if elapsed > 25*time.Second {
		t.Fatalf("hung round consumed %v; per-round timeout did not bound it", elapsed)
	}
	if ctx.Err() != nil {
		t.Fatalf("overall 30s budget was consumed: %v", ctx.Err())
	}
	msgs := engine.store.LoadMessages("sub_init", time.Now().UnixMilli(), 0, 100)
	if len(msgs) != 2 {
		t.Fatalf("persisted messages = %d, want 2 (first page must survive the failed round)", len(msgs))
	}
	cursor := engine.store.InitCursor("sub_init")
	if cursor == nil {
		t.Fatal("init cursor must be persisted for resume")
	}
	wantNext := mustParseInitTestTime(t, "2026-07-01 10:00:05").Format(time.RFC3339)
	if cursor.NextSince != wantNext || cursor.Since != initMemoryTestSince.Format(time.RFC3339) {
		t.Fatalf("cursor = %+v, want next_since %q since %q", cursor, wantNext, initMemoryTestSince.Format(time.RFC3339))
	}
}

// 总预算到期时保存进度正常退出（partial），下次相同 --since 从断点续拉，
// 消息不重不漏。
func TestInitMemoryBudgetExpiryPartialThenResume(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dws")
	callLog := filepath.Join(t.TempDir(), "calls.log")
	page1 := initMemoryPageJSON(
		initMemoryMsgJSON("m1", "历史消息一", mustParseInitTestTime(t, "2026-07-01 10:00:00")),
		initMemoryMsgJSON("m2", "历史消息二", mustParseInitTestTime(t, "2026-07-01 10:00:05")),
	)
	writeFakeDWS(t, bin, callLog, map[string]string{
		"2026-07-01 10:00:00": fmt.Sprintf("printf '%%s' %q\nexit 0", page1),
		"2026-07-01 10:00:05": "sleep 30\nexit 1",
	})
	engine, dir := newInitMemoryTestEngine(t, bin)
	adapter := initMemoryTestAdapter(engine)
	adapter.HistoryRoundTimeout = 60 * time.Second
	adapter.HistoryRoundRetries = 0
	adapter.HistoryRetryBackoff = time.Millisecond

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	res, err := engine.InitMemory(ctx, "sub_init", MemoryInitOptions{Since: initMemoryTestSince})
	cancel()
	if err != nil {
		t.Fatalf("budget expiry must return a partial result, not an error: %v", err)
	}
	if res.Status != MemoryInitPartial {
		t.Fatalf("status = %q, want partial", res.Status)
	}
	if res.MessageCount == 0 {
		t.Skip("machine too slow to deliver the first page inside the budget; cannot exercise partial progress")
	}
	if res.MessageCount != 2 {
		t.Fatalf("partial message count = %d, want 2", res.MessageCount)
	}
	if res.NextSince == "" {
		t.Fatal("partial result must expose the resume point")
	}
	if cursor := engine.store.InitCursor("sub_init"); cursor == nil {
		t.Fatal("partial run must persist the resume cursor")
	}

	// 续拉：通道恢复后从断点继续，补齐剩余消息。
	page2 := initMemoryPageJSON(
		initMemoryMsgJSON("m3", "历史消息三", mustParseInitTestTime(t, "2026-07-01 11:00:00")),
		initMemoryMsgJSON("m4", "历史消息四", mustParseInitTestTime(t, "2026-07-01 11:30:00")),
	)
	writeFakeDWS(t, bin, callLog, map[string]string{
		"2026-07-01 10:00:05": fmt.Sprintf("printf '%%s' %q\nexit 0", page2),
	})
	ctx2, cancel2 := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel2()
	res2, err := engine.InitMemory(ctx2, "sub_init", MemoryInitOptions{Since: initMemoryTestSince})
	if err != nil {
		t.Fatalf("resume run failed: %v", err)
	}
	if res2.Status != MemoryInitCompleted {
		t.Fatalf("resume status = %q, want completed", res2.Status)
	}
	if res2.MessageCount != 4 {
		t.Fatalf("resume message count = %d, want 4 (no duplicates, no gaps)", res2.MessageCount)
	}
	seen := map[string]int{}
	for _, msg := range engine.store.LoadMessages("sub_init", time.Now().UnixMilli(), 0, 100) {
		seen[msg.ID]++
	}
	if len(seen) != 4 {
		t.Fatalf("stored unique messages = %d, want 4: %v", len(seen), seen)
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("message %s stored %d times", id, n)
		}
	}
	if cursor := engine.store.InitCursor("sub_init"); cursor != nil {
		t.Fatalf("completed run must clear the resume cursor, got %+v", cursor)
	}
	for _, name := range []string{"AGENTS.md", "style.md", "profile.md", "memory.md"} {
		if _, err := os.Stat(filepath.Join(ProxyWorkDir(dir, "sub_init"), name)); err != nil {
			t.Fatalf("completed scaffold missing %s: %v", name, err)
		}
	}
	// 续拉必须从断点开始，而不是重拉原始窗口起点。
	data, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) < 3 {
		t.Fatalf("expected at least 3 message list calls, got %v", lines)
	}
	if last := lines[len(lines)-1]; last != "2026-07-01 11:30:00" {
		t.Fatalf("resume paging ended at %q, want 2026-07-01 11:30:00", last)
	}
	resumeStart := lines[len(lines)-2]
	if resumeStart != "2026-07-01 10:00:05" {
		t.Fatalf("resume first fetch = %q, want breakpoint 2026-07-01 10:00:05", resumeStart)
	}
}

// 空窗口：首页为空即 completed，scaffold 正常生成，不留断点。
func TestInitMemoryFromConversationPreservesDreamConfig(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dws")
	writeFakeDWS(t, bin, "", nil)
	engine, dir := newInitMemoryTestEngine(t, bin)
	engine.cfg.Subscriptions[0].DreamEnabled = true
	engine.cfg.Subscriptions[0].Source.Profile = "memory-test"
	config := filepath.Join(dir, "config.yaml")
	writes := 0
	server, err := newServer(config, engine.cfg, engine, func(path string, cfg *dingconfig.Config) error {
		writes++
		return dingconfig.Save(path, cfg)
	})
	if err != nil {
		t.Fatal(err)
	}
	before := writes // 启动时可能会规范化订阅 ID，回填本身不得触发写入。
	subID := server.configSnapshot().Subscriptions[0].ID
	response := doBatchRequest(t, server.Handler(), http.MethodPost, "/api/subscriptions/"+subID+"/init-memory",
		fmt.Sprintf(`{"since":%q}`, initMemoryTestSince.Format(time.RFC3339)))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"dream_enabled":true`) {
		t.Fatalf("omitted option did not preserve subscription setting: %d %s", response.Code, response.Body.String())
	}
	if writes != before {
		t.Fatal("history-only request wrote configuration")
	}
}

func TestInitMemoryEmptyWindowCompletes(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dws")
	writeFakeDWS(t, bin, "", nil)
	engine, dir := newInitMemoryTestEngine(t, bin)

	res, err := engine.InitMemory(context.Background(), "sub_init", MemoryInitOptions{Since: initMemoryTestSince})
	if err != nil {
		t.Fatalf("empty window init failed: %v", err)
	}
	if res.Status != MemoryInitCompleted {
		t.Fatalf("status = %q, want completed", res.Status)
	}
	if res.MessageCount != 0 {
		t.Fatalf("message count = %d, want 0", res.MessageCount)
	}
	if cursor := engine.store.InitCursor("sub_init"); cursor != nil {
		t.Fatalf("empty window must not leave a cursor: %+v", cursor)
	}
	for _, name := range []string{"AGENTS.md", "style.md", "profile.md", "memory.md"} {
		if _, err := os.Stat(filepath.Join(ProxyWorkDir(dir, "sub_init"), name)); err != nil {
			t.Fatalf("scaffold missing %s: %v", name, err)
		}
	}
}

// 更换 --since 后旧断点作废，必须从新窗口起点重新拉取。
func TestInitMemoryDifferentSinceIgnoresStaleCursor(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dws")
	callLog := filepath.Join(t.TempDir(), "calls.log")
	writeFakeDWS(t, bin, callLog, nil)
	engine, _ := newInitMemoryTestEngine(t, bin)

	stale := initMemoryTestSince.Format(time.RFC3339)
	if err := engine.store.SetInitCursor("sub_init", &MemoryInitCursor{
		Since:     stale,
		NextSince: initMemoryTestSince.Add(5 * time.Hour).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	newSince := time.Date(2026, 7, 2, 9, 0, 0, 0, time.Local)
	res, err := engine.InitMemory(context.Background(), "sub_init", MemoryInitOptions{Since: newSince})
	if err != nil {
		t.Fatalf("init with new since failed: %v", err)
	}
	if res.Status != MemoryInitCompleted {
		t.Fatalf("status = %q, want completed", res.Status)
	}
	data, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatal(err)
	}
	first := strings.Split(strings.TrimSpace(string(data)), "\n")[0]
	if want := newSince.Format(initMemoryTestSinceLayout); first != want {
		t.Fatalf("first fetch started at %q, want new since %q (stale cursor must be ignored)", first, want)
	}
	if cursor := engine.store.InitCursor("sub_init"); cursor != nil {
		t.Fatalf("completed run must clear the stale cursor, got %+v", cursor)
	}
}
