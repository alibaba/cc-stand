package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func TestRichReadItemCachesDocContent(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls.log")
	dwsBin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
printf '%s\n' "$*" >> ` + calls + `
case "$*" in
  *"doc read"*)
    echo '{"result":{"title":"方案","markdown":"# 方案\n正文"}}'
    ;;
  *)
    echo '{"result":{}}'
    ;;
esac
`
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: map[string]any{"dws_bin": dwsBin}}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:       "sub",
		Name:     "订阅",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "group", Target: "cid", Profile: "corp-secondary"},
	}}
	engine := NewEngine(cfg, store)
	item := &InboxItem{
		ID:             "item-1",
		SubscriptionID: "sub",
		Subscription:   "订阅",
		Status:         StatusQueued,
		CreatedAt:      time.Now(),
		UpdatedAt:      time.Now(),
		Message: platformapi.Message{
			ID:      "msg-1",
			Sender:  "张三",
			Content: "看方案",
			RichRefs: []platformapi.RichRef{{
				ID:     "doc_1",
				Kind:   "doc",
				Title:  "方案",
				NodeID: "node-1",
			}},
		},
	}
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	first, err := engine.RichReadItem(context.Background(), "item-1", "msg1_doc_1", RichReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != "ok" || !strings.Contains(first.Content.Text, "正文") {
		t.Fatalf("first read = %#v", first)
	}
	second, err := engine.RichReadItem(context.Background(), "item-1", "msg1_doc_1", RichReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !second.Cached {
		t.Fatalf("second read should be cached: %#v", second)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "doc read"); got != 1 {
		t.Fatalf("doc read calls = %d, want 1; log:\n%s", got, data)
	}
	if !strings.Contains(string(data), "doc read --node node-1 --content-format markdown --format json --profile corp-secondary") {
		t.Fatalf("doc read did not use subscription profile; log:\n%s", data)
	}
}

func TestRichReadDirectCachesMinutesContent(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls.log")
	dwsBin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
printf '%s\n' "$*" >> ` + calls + `
case "$*" in
  *"minutes get summary"*)
    echo '{"result":{"title":"周会","summary":"会议摘要"}}'
    ;;
  *"minutes get todos"*)
    echo '{"result":{"todos":[{"content":"跟进事项"}]}}'
    ;;
  *"minutes get transcription"*)
    echo '{"result":{"paragraphList":[{"text":"会议原文"}]}}'
    ;;
  *)
    echo '{"result":{}}'
    ;;
esac
`
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: singleProfileTestOptions(dwsBin)}
	engine := NewEngine(cfg, store)
	ref := platformapi.RichRef{Kind: "minutes", MinutesID: "minutes-1"}

	first, err := engine.RichReadDirect(context.Background(), ref, RichReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != "ok" || !strings.Contains(first.Content.Text, "会议摘要") || !strings.Contains(first.Content.Text, "跟进事项") || !strings.Contains(first.Content.Text, "会议原文") {
		t.Fatalf("first direct read = %#v", first)
	}
	second, err := engine.RichReadDirect(context.Background(), ref, RichReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !second.Cached {
		t.Fatalf("second direct read should be cached: %#v", second)
	}
	if _, err := engine.RichReadDirect(context.Background(), ref, RichReadOptions{Refresh: true}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"minutes get summary", "minutes get todos", "minutes get transcription"} {
		if got := strings.Count(string(data), command); got != 2 {
			t.Fatalf("%s calls = %d, want 2; log:\n%s", command, got, data)
		}
	}
	wantCacheDir := filepath.Join(dir, "rich", "v2")
	if entries, err := os.ReadDir(wantCacheDir); err != nil || len(entries) != 1 {
		t.Fatalf("standalone cache dir entries = %d, err=%v", len(entries), err)
	}
}

func TestInternalRichAPIListReadAndSearch(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls.log")
	dwsBin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
printf '%s\n' "$*" >> ` + calls + `
case "$*" in
  *"minutes get summary"*)
    echo '{"result":{"title":"周会","summary":"会议摘要"}}'
    ;;
  *"minutes get todos"*)
    echo '{"result":{"todos":[{"content":"跟进事项"}]}}'
    ;;
  *"minutes get transcription"*)
    echo '{"result":{"paragraphList":[{"text":"会议原文"}]}}'
    ;;
  *"doc read"*)
    echo '{"result":{"title":"方案","markdown":"正文"}}'
    ;;
  *"drive search"*)
    echo '{"result":{"doc_results":{"content":{"documents":[{"name":"方案","nodeId":"node-1","extension":"adoc"}]}}}}'
    ;;
  *"minutes list all"*)
    echo '{"result":[{"title":"周会","taskUuid":"minutes-search-1"}]}'
    ;;
  *)
    echo '{"result":{}}'
    ;;
esac
`
	if err := os.WriteFile(dwsBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: singleProfileTestOptions(dwsBin)}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID:       "sub",
		Name:     "订阅",
		Platform: "dingtalkdws",
		Source:   dingconfig.SourceConfig{Type: "group", Target: "cid"},
	}}
	engine := NewEngine(cfg, store)
	item := &InboxItem{
		ID:             "item-1",
		SubscriptionID: "sub",
		Subscription:   "订阅",
		Status:         StatusQueued,
		CreatedAt:      time.Now(),
		UpdatedAt:      time.Now(),
		Message: platformapi.Message{
			ID:      "msg-1",
			Sender:  "张三",
			Content: "看方案",
			RichRefs: []platformapi.RichRef{{
				ID:     "doc_1",
				Kind:   "doc",
				Title:  "方案",
				NodeID: "node-1",
			}},
		},
	}
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, engine)
	handler := server.Handler()

	post := func(path string, body string) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode %s: %v\n%s", path, err, rec.Body.String())
		}
		return got
	}

	list := post("/api/internal/rich/list", `{"item_id":"item-1","format":"json"}`)
	items, _ := list["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("list items = %#v", list["items"])
	}
	explicitListJSON, _ := json.Marshal(list)
	if !strings.Contains(string(explicitListJSON), "rich read item-1 msg1_doc_1") {
		t.Fatalf("explicit rich list lost compatibility hint: %s", explicitListJSON)
	}
	for _, format := range []string{"text", "json"} {
		implicitList := post("/api/internal/rich/list", fmt.Sprintf(`{"item_id":"item-1","format":%q,"implicit_turn":true}`, format))
		visible, _ := json.Marshal(implicitList)
		for _, forbidden := range []string{"item-1", "revision"} {
			if strings.Contains(strings.ToLower(string(visible)), forbidden) {
				t.Fatalf("implicit %s rich list leaked %q: %s", format, forbidden, visible)
			}
		}
		if !strings.Contains(string(visible), "rich read msg1_doc_1") {
			t.Fatalf("implicit %s rich list missing handle-only hint: %s", format, visible)
		}
	}
	read := post("/api/internal/rich/read", `{"item_id":"item-1","handle":"msg1_doc_1","format":"json"}`)
	if read["status"] != "ok" {
		t.Fatalf("read response = %#v", read)
	}
	content, _ := read["content"].(map[string]any)
	if !strings.Contains(content["text"].(string), "正文") {
		t.Fatalf("read content = %#v", content)
	}
	directMinutes := post("/api/internal/rich/read", `{"minutes_id":"minutes-1","format":"json"}`)
	if directMinutes["status"] != "ok" {
		t.Fatalf("direct minutes response = %#v", directMinutes)
	}
	directMinutesContent, _ := directMinutes["content"].(map[string]any)
	if !strings.Contains(directMinutesContent["text"].(string), "会议摘要") {
		t.Fatalf("direct minutes content = %#v", directMinutesContent)
	}
	directDoc := post("/api/internal/rich/read", `{"doc_node":"node-2","format":"json"}`)
	if directDoc["status"] != "ok" {
		t.Fatalf("direct doc response = %#v", directDoc)
	}
	search := post("/api/internal/rich/search", `{"kind":"doc","query":"方案","format":"json"}`)
	if search["status"] != "ok" {
		t.Fatalf("search response = %#v", search)
	}
	searchItems, _ := search["items"].([]any)
	if len(searchItems) != 1 || searchItems[0].(map[string]any)["node_id"] != "node-1" {
		t.Fatalf("doc search did not return a direct read locator: %#v", search)
	}
	minutesSearch := post("/api/internal/rich/search", `{"kind":"minutes","query":"周会","format":"json"}`)
	minutesItems, _ := minutesSearch["items"].([]any)
	if len(minutesItems) != 1 || minutesItems[0].(map[string]any)["minutes_id"] != "minutes-search-1" {
		t.Fatalf("minutes search did not return a direct read locator: %#v", minutesSearch)
	}
}

func TestInternalRichReadValidatesLocatorMode(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	server := mustNewServer(t, filepath.Join(dir, "config.yaml"), cfg, NewEngine(cfg, store))

	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{name: "missing locator", body: `{}`, want: "exactly one rich locator"},
		{name: "mixed locators", body: `{"minutes_id":"minutes-1","doc_node":"node-1"}`, want: "exactly one rich locator"},
		{name: "partial item locator", body: `{"item_id":"item-1"}`, want: "item_id and handle are required together"},
		{name: "partial history locator", body: `{"subscription_id":"sub","message_id":"msg-1"}`, want: "subscription_id, message_id, and ref_id are required together"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/internal/rich/read", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			server.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("status=%d body=%s, want 400 containing %q", rec.Code, rec.Body.String(), tc.want)
			}
		})
	}
}

func TestDreamRichContextFailureIsNonBlocking(t *testing.T) {
	dir := t.TempDir()
	dwsBin := filepath.Join(dir, "dws")
	if err := os.WriteFile(dwsBin, []byte("#!/bin/sh\necho 'no permission' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{Type: "dingtalkdws", Options: singleProfileTestOptions(dwsBin)}
	sub := dingconfig.SubscriptionConfig{ID: "sub", Name: "订阅", Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Type: "group", Target: "cid"}}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{sub}
	engine := NewEngine(cfg, store)
	msgs := []platformapi.Message{{
		ID:      "msg-1",
		Sender:  "张三",
		Content: "看方案",
		RichRefs: []platformapi.RichRef{{
			ID:     "doc_1",
			Kind:   "doc",
			Title:  "方案",
			NodeID: "node-1",
		}},
	}}

	ctx := engine.dreamRichContext(context.Background(), sub, msgs, nil)
	if !strings.Contains(ctx, "读取失败") || !strings.Contains(ctx, "doc_1") {
		t.Fatalf("dream rich failure context = %q", ctx)
	}
	proxyDir := ProxyWorkDir(dir, sub.ID)
	if err := ensureMemoryDirs(proxyDir); err != nil {
		t.Fatal(err)
	}
	prompt := buildDreamAgentPrompt(proxyDir, sub, []string{"2026-06-08"}, msgs, ctx)
	if !strings.Contains(prompt, "本批富媒体摘录") || !strings.Contains(prompt, "读取失败") {
		t.Fatalf("dream prompt missing conservative rich failure context:\n%s", prompt)
	}
}

func TestRenderRichReadTextIncludesError(t *testing.T) {
	res := &RichReadResult{
		Status: "error",
		Ref:    platformapi.RichRef{ID: "doc_1", Kind: "doc", Title: "方案"},
		Error:  "dws failed",
		Hint:   "check permission",
	}
	got := renderRichReadText(res)
	if !bytes.Contains([]byte(got), []byte("status: error")) || !bytes.Contains([]byte(got), []byte("dws failed")) {
		t.Fatalf("error output = %q", got)
	}
}
