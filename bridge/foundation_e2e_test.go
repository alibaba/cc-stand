package bridge

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

// 底座端到端：真实的 workspace 树 + 真实的 store，经由 HTTP 接口走一遍
// 建 Stand → 给对话加 CC → 把对话交给 Stand → 列 Stand 与 CC → 接管只能一条 → 删对话连带删 CC → USER.md 落到 self.md。
func TestFoundationEndToEndWithRealWorkspace(t *testing.T) {
	server, store, _ := newStandAPIFixture(t, false) // NewServer 已经接上真实的 workspace
	handler := server.Handler()
	dataDir := server.configSnapshot().Runtime.DataDir

	// 建 Stand
	rec := standAPIRequest(handler, http.MethodPost, "/api/tree/nodes", `{"parent":"","name":"评审","kind":"stand"}`, nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	var stand struct {
		ID   string `json:"id"`
		Path string `json:"path"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &stand); err != nil || stand.ID == "" || stand.Path != "评审" {
		t.Fatalf("create stand = %s (%v)", rec.Body.String(), err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "workspace", "评审", ".stand", "stand.yaml")); err != nil {
		t.Fatalf("stand marker missing: %v", err)
	}

	// 给对话加一条 CC；对话一开始就有一条接管 CC（在它自己的 Stand 上），交给评审就是改它的 stand_id；
	// 另建第二条接管 CC 被拒绝
	ccBody := `{"stand_id":"` + stand.ID + `","folder":"评审请求","source":{"kind":"conversation","ref":"sub-1"},"when":{"trigger_keywords":["{me}"]},"prompt":"先判断是不是评审相关的"}`
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, "/api/cc/cc_review", ccBody, nil), http.StatusOK)
	rec = standAPIRequest(handler, http.MethodGet, "/api/cc?source_ref=sub-1&takeover=true", "", nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	own := decodeStandAPIResponse[struct {
		CC []CCRule `json:"cc"`
	}](t, rec).CC
	if len(own) != 1 || own[0].CreatedBy != CCCreatedBySystem || own[0].StandID == stand.ID {
		t.Fatalf("takeover cc of a fresh conversation = %+v", own)
	}
	takeover := `{"stand_id":"` + stand.ID + `","folder":"默认处理","takeover":true,"source":{"kind":"conversation","ref":"sub-1"}}`
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, "/api/cc/"+own[0].ID, takeover, nil), http.StatusOK)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, "/api/cc/cc_takeover_2", takeover, nil), http.StatusConflict)

	// 指向不存在的 Stand、不存在的对话都被拒绝
	badStand := `{"stand_id":"stand_nope","folder":"x","source":{"kind":"conversation","ref":"sub-1"}}`
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, "/api/cc/cc_bad", badStand, nil), http.StatusBadRequest)
	badSource := `{"stand_id":"` + stand.ID + `","folder":"x","source":{"kind":"conversation","ref":"sub-nope"}}`
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, "/api/cc/cc_bad", badSource, nil), http.StatusBadRequest)

	// 列 Stand：带 CC 数；不写发送策略时按请求批准
	rec = standAPIRequest(handler, http.MethodGet, "/api/stands", "", nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	var stands struct {
		Stands []struct {
			ID      string `json:"id"`
			CCCount int    `json:"cc_count"`
		} `json:"stands"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &stands)
	found := false
	for _, s := range stands.Stands {
		if s.ID == stand.ID {
			found = s.CCCount == 2
		}
	}
	if !found {
		t.Fatalf("stands = %s", rec.Body.String())
	}
	if rule, ok, _ := store.TakeoverCC("sub-1"); !ok || rule.EffectiveSendPolicy() != "approval" {
		t.Fatalf("takeover cc = %+v %v", rule, ok)
	}

	// 改 Stand 用的 Agent：写进 stand.yaml；不认识的 Agent 拒绝；普通订阅 Agent 不能改
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPatch, "/api/stands/"+stand.ID, `{"proxy_agent":"subscription_proxy"}`, nil), http.StatusOK)
	if got, err := server.workspace.Stand(stand.ID); err != nil || got.ProxyAgent != "subscription_proxy" {
		t.Fatalf("stand after patch = %+v, %v", got, err)
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPatch, "/api/stands/"+stand.ID, `{"proxy_agent":"no-such-agent"}`, nil), http.StatusBadRequest)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPatch, "/api/stands/"+stand.ID, `{"proxy_agent":""}`, map[string]string{ProxySubscriptionHeader: "sub-1"}), http.StatusForbidden)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPatch, "/api/stands/stand_nope", `{"proxy_agent":""}`, nil), http.StatusNotFound)

	// 工作子目录不能落进另一个 Stand
	if _, err := os.Stat(filepath.Join(dataDir, "workspace", "评审")); err != nil {
		t.Fatal(err)
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/tree/nodes", `{"parent":"评审","name":"子","kind":"stand"}`, nil), http.StatusOK)
	intoChild := `{"stand_id":"` + stand.ID + `","folder":"子","source":{"kind":"conversation","ref":"sub-1"}}`
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, "/api/cc/cc_child", intoChild, nil), http.StatusBadRequest)

	// 普通订阅的 Agent 不能改树
	agentHeaders := map[string]string{ProxySubscriptionHeader: "sub-1"}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, "/api/tree/file?path=AGENTS.md", `{"content":"改根规则"}`, agentHeaders), http.StatusForbidden)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/tree/nodes", `{"parent":"","name":"偷建","kind":"folder"}`, agentHeaders), http.StatusForbidden)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/tree/rename", `{"path":"评审","new_name":"改名"}`, agentHeaders), http.StatusForbidden)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/tree/move", `{"path":"评审","new_parent":"x"}`, agentHeaders), http.StatusForbidden)

	// USER.md 落到 self.md
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, "/api/tree/file?path=USER.md", `{"content":"关于我"}`, nil), http.StatusOK)
	if data, err := os.ReadFile(filepath.Join(dataDir, "self.md")); err != nil || string(data) != "关于我" {
		t.Fatalf("self.md = %q, %v", data, err)
	}

	// 最近改过的文档：树里实际的 .md，刚写的排最前；不含落在 self.md 的 USER.md 和 .stand/ 里的东西
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, "/api/tree/file?path=%E8%AF%84%E5%AE%A1/%E7%AC%94%E8%AE%B0.md", `{"content":"评审笔记"}`, nil), http.StatusOK)
	future := time.Now().Add(time.Hour).Truncate(time.Second)
	if err := os.Chtimes(filepath.Join(dataDir, "workspace", "评审", "笔记.md"), future, future); err != nil {
		t.Fatal(err)
	}
	rec = standAPIRequest(handler, http.MethodGet, "/api/tree/recent", "", nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	var recent struct {
		Files []struct {
			Path       string    `json:"path"`
			Name       string    `json:"name"`
			ModifiedAt time.Time `json:"modified_at"`
		} `json:"files"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &recent); err != nil {
		t.Fatal(err)
	}
	if len(recent.Files) < 2 || recent.Files[0].Path != "评审/笔记.md" || recent.Files[0].Name != "笔记.md" || !recent.Files[0].ModifiedAt.Equal(future) {
		t.Fatalf("recent = %s", rec.Body.String())
	}
	hasStandRules := false
	for _, file := range recent.Files {
		if file.Path == "USER.md" || strings.Contains(file.Path, ".stand") {
			t.Fatalf("recent lists %s: %s", file.Path, rec.Body.String())
		}
		hasStandRules = hasStandRules || file.Path == "评审/AGENTS.md"
	}
	if !hasStandRules {
		t.Fatalf("recent misses 评审/AGENTS.md: %s", rec.Body.String())
	}
	rec = standAPIRequest(handler, http.MethodGet, "/api/tree/recent?limit=1", "", nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), &recent); err != nil || len(recent.Files) != 1 || recent.Files[0].Path != "评审/笔记.md" {
		t.Fatalf("recent limit=1 = %s (%v)", rec.Body.String(), err)
	}

	// 删 CC：它的实际会话一起丢，同 id 重建也不会接续
	if err := store.SetSession(ccSessionKey("cc_review"), "sess-old"); err != nil {
		t.Fatal(err)
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodDelete, "/api/cc/cc_review", "", nil), http.StatusOK)
	if got := store.Session(ccSessionKey("cc_review")); got != "" {
		t.Fatalf("deleted cc kept its session %q", got)
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, "/api/cc/cc_review", ccBody, nil), http.StatusOK)

	// 删对话：它的 CC 一起删
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodDelete, "/api/subscriptions/sub-1", "", nil), http.StatusOK)
	left, err := store.ListCC(CCFilter{SourceRef: "sub-1"})
	if err != nil || len(left) != 0 {
		t.Fatalf("cc after deleting conversation = %+v, %v", left, err)
	}
}

// 启动时把非规范订阅 ID 迁移成确定性 ID，CC 的来源引用要跟着改。
func TestSubscriptionIDMigrationMovesCCSource(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID: "sub-bb-main", Name: "黑盒主群", Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-bb-main"},
	}}
	cfg.ApplyDefaults()
	rule := CCRule{ID: "cc_main", StandID: "stand_x", Folder: "默认处理", Takeover: true,
		Source: CCSource{Kind: CCSourceConversation, Ref: "sub-bb-main"}}
	if err := normalizeCC(&rule); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PutCC(rule, time.Now()); err != nil {
		t.Fatal(err)
	}
	s := &Server{config: cfg, configPath: filepath.Join(dir, "config.yaml"), engine: &Engine{store: store}}
	s.configSaver = func(*dingconfig.Config) error { return nil }
	if err := s.migrateSubscriptionIDs(); err != nil {
		t.Fatal(err)
	}
	newID := cfg.Subscriptions[0].ID
	if newID == "sub-bb-main" {
		t.Fatal("subscription id was not migrated")
	}
	got, ok, err := store.TakeoverCC(newID)
	if err != nil || !ok || got.Source.Ref != newID {
		t.Fatalf("cc after migration = %+v %v %v", got, ok, err)
	}
}
