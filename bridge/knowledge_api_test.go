package bridge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/tree"
)

type knowledgeHistoryResponse struct {
	Versioned bool           `json:"versioned"`
	Versions  []tree.Version `json:"versions"`
}

// newKnowledgeFixture 用真实的树和版本库。
func newKnowledgeFixture(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	if _, err := tree.CheckGit(context.Background()); err != nil {
		t.Skipf("git: %v", err)
	}
	server, _, _ := newStandAPIFixture(t, false)
	return server, server.Handler()
}

func knowledgeHistory(t *testing.T, handler http.Handler, path string) knowledgeHistoryResponse {
	t.Helper()
	rec := standAPIRequest(handler, http.MethodGet, "/api/knowledge/history?path="+url.QueryEscape(path), "", nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	return decodeStandAPIResponse[knowledgeHistoryResponse](t, rec)
}

func putTreeFile(t *testing.T, handler http.Handler, path, content string) map[string]any {
	t.Helper()
	rec := standAPIRequest(handler, http.MethodPut, "/api/tree/file?path="+url.QueryEscape(path), `{"content":"`+content+`"}`, nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	return decodeStandAPIResponse[map[string]any](t, rec)
}

func TestKnowledgeHistoryAndRevertAPI(t *testing.T) {
	_, handler := newKnowledgeFixture(t)
	putTreeFile(t, handler, "资料/登录.md", "一")
	saved := putTreeFile(t, handler, "资料/登录.md", "二")
	if saved["version_recorded"] != true || saved["commit_sha"] == nil || saved["etag"] == nil || saved["path"] != "资料/登录.md" {
		t.Fatalf("save response = %#v", saved)
	}

	// 改名和移动的响应保留原来的字段，历史接得上。
	rec := standAPIRequest(handler, http.MethodPost, "/api/tree/rename", `{"path":"资料/登录.md","new_name":"登录失败.md"}`, nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	renamed := decodeStandAPIResponse[map[string]any](t, rec)
	if renamed["kind"] != "file" || renamed["path"] != "资料/登录失败.md" || renamed["version_recorded"] != true {
		t.Fatalf("rename response = %#v", renamed)
	}
	rec = standAPIRequest(handler, http.MethodPost, "/api/tree/move", `{"path":"资料/登录失败.md","new_parent":""}`, nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	history := knowledgeHistory(t, handler, "登录失败.md")
	if !history.Versioned || len(history.Versions) != 4 {
		t.Fatalf("history = %#v", history)
	}
	first := history.Versions[3]
	if first.Author != tree.ActorOwner || first.Summary != "保存" || first.Time.IsZero() {
		t.Errorf("first version = %#v", first)
	}

	rec = standAPIRequest(handler, http.MethodGet, "/api/knowledge/history?path="+url.QueryEscape("登录失败.md")+"&commit_sha="+history.Versions[2].Commit, "", nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	detail := decodeStandAPIResponse[map[string]any](t, rec)
	if detail["content"] != "二" || !strings.Contains(detail["diff"].(string), "-一") || detail["commit_sha"] != history.Versions[2].Commit {
		t.Errorf("detail = %#v", detail)
	}

	body := `{"path":"登录失败.md","commit_sha":"` + first.Commit + `"}`
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/knowledge/revert", body, nil), http.StatusBadRequest)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/knowledge/revert", body, map[string]string{"If-Match": "stale"}), http.StatusConflict)
	file := standAPIRequest(handler, http.MethodGet, "/api/tree/file?path="+url.QueryEscape("登录失败.md"), "", nil)
	rec = standAPIRequest(handler, http.MethodPost, "/api/knowledge/revert", body, map[string]string{"If-Match": file.Header().Get("ETag")})
	requireStandAPIStatus(t, rec, http.StatusOK)
	reverted := decodeStandAPIResponse[map[string]any](t, rec)
	if reverted["restored_from"] != first.Commit || reverted["version_recorded"] != true || reverted["etag"] != rec.Header().Get("ETag") {
		t.Errorf("revert response = %#v", reverted)
	}
	file = standAPIRequest(handler, http.MethodGet, "/api/tree/file?path="+url.QueryEscape("登录失败.md"), "", nil)
	if got := decodeStandAPIResponse[map[string]any](t, file)["content"]; got != "一" {
		t.Errorf("content after revert = %q", got)
	}
	if got := knowledgeHistory(t, handler, "登录失败.md").Versions; len(got) != 5 || !strings.HasPrefix(got[0].Summary, "恢复到 ") {
		t.Errorf("history after revert = %#v", got)
	}
}

func TestKnowledgeAPIRejectsBadRequests(t *testing.T) {
	_, handler := newKnowledgeFixture(t)
	putTreeFile(t, handler, "文档.md", "一")
	for _, test := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodGet, "/api/knowledge/history", "", http.StatusBadRequest},
		{http.MethodGet, "/api/knowledge/history?path=a.md&limit=x", "", http.StatusBadRequest},
		{http.MethodPost, "/api/knowledge/history?path=a.md", "", http.StatusMethodNotAllowed},
		{http.MethodGet, "/api/knowledge/history?path=../state.md", "", http.StatusBadRequest},
		{http.MethodGet, "/api/knowledge/history?path=/etc/passwd.md&commit_sha=0000", "", http.StatusBadRequest},
		{http.MethodPost, "/api/knowledge/revert", `{"path":"/etc/passwd.md","commit_sha":"0000"}`, http.StatusBadRequest},
		{http.MethodGet, "/api/knowledge/history?path=" + url.QueryEscape("文档.md") + "&commit_sha=--all", "", http.StatusNotFound},
		{http.MethodGet, "/api/knowledge/revert", "", http.StatusMethodNotAllowed},
		{http.MethodPost, "/api/knowledge/revert", "{", http.StatusBadRequest},
		{http.MethodPost, "/api/knowledge/revert", `{"path":"文档.md","commit_sha":"0000"}`, http.StatusNotFound},
		{http.MethodPost, "/api/knowledge/revert", `{"path":"AGENTS.md","commit_sha":"0000"}`, http.StatusBadRequest},
		{http.MethodGet, "/api/knowledge/unknown", "", http.StatusNotFound},
	} {
		rec := standAPIRequest(handler, test.method, test.path, test.body, map[string]string{"If-Match": "x"})
		if rec.Code != test.status {
			t.Errorf("%s %s %s = %d, want %d: %s", test.method, test.path, test.body, rec.Code, test.status, rec.Body)
		}
	}
}

func TestKnowledgeRevertIsOwnerOnly(t *testing.T) {
	server, handler := newKnowledgeFixture(t)
	putTreeFile(t, handler, "文档.md", "一")
	commit := knowledgeHistory(t, handler, "文档.md").Versions[0].Commit
	rec := standAPIRequest(handler, http.MethodPost, "/api/knowledge/revert", `{"path":"文档.md","commit_sha":"`+commit+`"}`,
		map[string]string{"If-Match": "x", ProxyTurnCapabilityHeader: "turn", ProxySubscriptionHeader: "sub-1"})
	requireStandAPIStatus(t, rec, http.StatusForbidden)

	owner := httptest.NewRequest(http.MethodPut, "/api/tree/file", nil)
	agent := httptest.NewRequest(http.MethodPut, "/api/tree/file", nil)
	agent.Header.Set(ProxyTurnCapabilityHeader, "turn")
	if server.changeActor(owner) != tree.ActorOwner || server.changeActor(agent) != tree.ActorStand {
		t.Error("changes must be recorded under whoever made them")
	}
}

func TestTreeAPIVersionReceipts(t *testing.T) {
	server, handler := newKnowledgeFixture(t)
	// 工作指南这类文件不归版本管，不能让界面以为「没记下版本」。
	saved := putTreeFile(t, handler, "AGENTS.md", "指南")
	if _, ok := saved["version_recorded"]; ok {
		t.Errorf("AGENTS.md save response = %#v", saved)
	}
	if history := knowledgeHistory(t, handler, "AGENTS.md"); history.Versioned || history.Versions == nil {
		t.Errorf("AGENTS.md history = %#v", history)
	}

	// 对话自己的 Stand 起名：从不记版本的目录移出来，里面的文档从这时开始记。
	stand, _, err := server.workspace.EnsureConversationStand("sub-1", "订阅一")
	if err != nil {
		t.Fatal(err)
	}
	putTreeFile(t, handler, stand.Path+"/结论.md", "起名前")
	rec := standAPIRequest(handler, http.MethodPatch, "/api/stands/"+stand.ID, `{"character":"cat"}`, nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	if patched := decodeStandAPIResponse[map[string]any](t, rec); patched["id"] != stand.ID || patched["character"] != "cat" || patched["version_recorded"] != nil {
		t.Errorf("character patch response = %#v", patched)
	}
	rec = standAPIRequest(handler, http.MethodPatch, "/api/stands/"+stand.ID, `{"name":"评审"}`, nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	if patched := decodeStandAPIResponse[map[string]any](t, rec); patched["path"] != "评审" || patched["version_recorded"] != true {
		t.Errorf("name patch response = %#v", patched)
	}
	if history := knowledgeHistory(t, handler, "评审/结论.md"); len(history.Versions) != 1 {
		t.Errorf("history after naming = %#v", history)
	}
	// 用 Stand 的 id 改名也接得上。
	rec = standAPIRequest(handler, http.MethodPost, "/api/tree/rename", `{"path":"`+stand.ID+`","new_name":"代码评审"}`, nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	if history := knowledgeHistory(t, handler, "代码评审/结论.md"); len(history.Versions) != 2 {
		t.Errorf("history after renaming by id = %#v", history)
	}
}

func TestTreeAPISavesWithoutGit(t *testing.T) {
	server, handler := newKnowledgeFixture(t)
	t.Setenv("PATH", t.TempDir())
	saved := putTreeFile(t, handler, "文档.md", "正文")
	if saved["version_recorded"] != false || !strings.Contains(saved["commit_error"].(string), "没有找到 git") {
		t.Fatalf("save response = %#v", saved)
	}
	data, err := os.ReadFile(filepath.Join(server.configSnapshot().Runtime.DataDir, "workspace", "文档.md"))
	if err != nil || string(data) != "正文" {
		t.Fatalf("saved file = %q, %v", data, err)
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, "/api/knowledge/history?path="+url.QueryEscape("文档.md"), "", nil), http.StatusServiceUnavailable)
}

func postKnowledge(t *testing.T, handler http.Handler, action, body string, status int) map[string]any {
	t.Helper()
	rec := standAPIRequest(handler, http.MethodPost, "/api/knowledge/"+action, body, nil)
	requireStandAPIStatus(t, rec, status)
	return decodeStandAPIResponse[map[string]any](t, rec)
}

func TestKnowledgeCreateRemoveAndUndo(t *testing.T) {
	_, handler := newKnowledgeFixture(t)
	rec := standAPIRequest(handler, http.MethodPost, "/api/tree/nodes", `{"parent":"","name":"计划.md","kind":"file"}`, nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	if created := decodeStandAPIResponse[map[string]any](t, rec); created["path"] != "计划.md" || created["version_recorded"] != true {
		t.Fatalf("create response = %#v", created)
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/tree/nodes", `{"parent":"","name":"计划.md","kind":"file"}`, nil), http.StatusConflict)
	putTreeFile(t, handler, "计划.md", "正文")

	removed := postKnowledge(t, handler, "remove", `{"path":"计划.md"}`, http.StatusOK)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, "/api/tree/file?path="+url.QueryEscape("计划.md"), "", nil), http.StatusNotFound)
	restored := postKnowledge(t, handler, "unremove", `{"trash_id":"`+removed["trash_id"].(string)+`"}`, http.StatusOK)
	if restored["path"] != "计划.md" || restored["version_recorded"] != true {
		t.Errorf("restore response = %#v", restored)
	}
	if history := knowledgeHistory(t, handler, "计划.md"); len(history.Versions) != 3 {
		t.Errorf("history after undo = %#v", history.Versions)
	}
	putTreeFile(t, handler, "AGENTS.md", "指南")
	postKnowledge(t, handler, "remove", `{"path":"AGENTS.md"}`, http.StatusBadRequest)
	postKnowledge(t, handler, "remove", `{"path":"没有.md"}`, http.StatusNotFound)
	postKnowledge(t, handler, "unremove", `{"trash_id":"../../x"}`, http.StatusBadRequest)
}

func TestKnowledgeImport(t *testing.T) {
	_, handler := newKnowledgeFixture(t)
	putTreeFile(t, handler, "资料/旧.md", "原来的")
	result := postKnowledge(t, handler, "import", `{"target":"资料","files":[
		{"path":"笔记/一.md","content":"一"},{"path":"笔记/深/二.md","content":"二"},{"path":"旧.md","content":"不能覆盖"},
		{"path":"笔记/AGENTS.md","content":"指令"},{"path":"笔记/.obsidian/x.md","content":"x"},{"path":"笔记/memory/m.md","content":"x"},
		{"path":"笔记/图.png","content":"x"},{"path":"../逃逸.md","content":"x"},{"path":"/tmp/绝对.md","content":"x"}]}`, http.StatusOK)
	if imported := result["imported"].([]any); len(imported) != 2 || result["version_recorded"] != true {
		t.Fatalf("import = %#v", result)
	}
	reasons := map[string]string{}
	for _, item := range result["skipped"].([]any) {
		skip := item.(map[string]any)
		reasons[skip["path"].(string)] = skip["reason"].(string)
	}
	for path, want := range map[string]string{
		"资料/旧.md": "exists", "资料/笔记/AGENTS.md": "runtime", "资料/笔记/.obsidian/x.md": "runtime",
		"资料/笔记/memory/m.md": "runtime", "资料/笔记/图.png": "invalid", "逃逸.md": "invalid", "资料/tmp/绝对.md": "invalid",
	} {
		if reasons[path] != want {
			t.Errorf("skip reason of %s = %q, want %q (all: %v)", path, reasons[path], want, reasons)
		}
	}
	// 一批记成一版。
	one, two := knowledgeHistory(t, handler, "资料/笔记/一.md").Versions, knowledgeHistory(t, handler, "资料/笔记/深/二.md").Versions
	if len(one) != 1 || len(two) != 1 || one[0].Commit != two[0].Commit || one[0].Summary != "导入" {
		t.Errorf("imported versions = %#v / %#v", one, two)
	}
	rec := standAPIRequest(handler, http.MethodGet, "/api/tree/file?path="+url.QueryEscape("资料/旧.md"), "", nil)
	if got := decodeStandAPIResponse[map[string]any](t, rec)["content"]; got != "原来的" {
		t.Errorf("existing document was overwritten: %q", got)
	}
	postKnowledge(t, handler, "import", `{"target":"","files":[]}`, http.StatusBadRequest)

	// Stand 的记忆、技能里不导入，说清楚原因；工作子目录里可以，只是不记版本。
	putTreeFile(t, handler, "报销/MEMORY.md", "")
	refused := postKnowledge(t, handler, "import", `{"target":"报销/memory","files":[{"path":"一.md","content":"一"}]}`, http.StatusBadRequest)
	if !strings.Contains(refused["error"].(string), "请换一个文件夹") {
		t.Errorf("refusal = %#v", refused)
	}
	result = postKnowledge(t, handler, "import", `{"target":"报销","files":[{"path":"一.md","content":"一"}]}`, http.StatusOK)
	if len(result["imported"].([]any)) != 1 || result["version_recorded"] != nil {
		t.Errorf("import into a work folder = %#v", result)
	}
}

func TestKnowledgeOpenLocal(t *testing.T) {
	server, handler := newKnowledgeFixture(t)
	putTreeFile(t, handler, "资料.app/文档.md", "x")
	type call struct {
		name   string
		reveal bool
	}
	var calls []call
	server.openLocalFile = func(_ context.Context, abs string, reveal bool) error {
		calls = append(calls, call{filepath.Base(abs), reveal})
		return nil
	}
	open := func(body, remote string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/knowledge/open", strings.NewReader(body))
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}
	const local = "127.0.0.1:5000"
	for _, body := range []string{`{"path":"资料.app/文档.md"}`, `{"path":"资料.app/文档.md","reveal":true}`, `{"path":"资料.app"}`} {
		if code := open(body, local); code != http.StatusOK {
			t.Errorf("open %s = %d", body, code)
		}
	}
	// 目录一律只显示，不直接打开。
	if want := []call{{"文档.md", false}, {"文档.md", true}, {"资料.app", true}}; len(calls) != 3 || calls[0] != want[0] || calls[1] != want[1] || calls[2] != want[2] {
		t.Errorf("calls = %v", calls)
	}
	if code := open(`{"path":"资料.app/文档.md"}`, "10.0.0.8:5000"); code != http.StatusForbidden {
		t.Errorf("remote open = %d", code)
	}
	if code := open(`{"path":"../state.db"}`, local); code != http.StatusBadRequest {
		t.Errorf("escaping open = %d", code)
	}
	if len(calls) != 3 {
		t.Errorf("rejected requests still opened something: %v", calls)
	}
}

func TestKnowledgeChangesAreOwnerOnly(t *testing.T) {
	_, handler := newKnowledgeFixture(t)
	for _, action := range []string{"remove", "unremove", "import", "open"} {
		rec := standAPIRequest(handler, http.MethodPost, "/api/knowledge/"+action, `{}`, map[string]string{ProxyTurnCapabilityHeader: "turn", ProxySubscriptionHeader: "sub-1"})
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s by an agent = %d", action, rec.Code)
		}
		requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, "/api/knowledge/"+action, "", nil), http.StatusMethodNotAllowed)
	}
}

func TestTreeAPIMarksUnversionedFiles(t *testing.T) {
	_, handler := newKnowledgeFixture(t)
	// 报销 里有 MEMORY.md，是工作子目录：里面的普通文档也不记版本。
	paths := []string{"资料/笔记.md", "报销/MEMORY.md", "报销/产出.md", "报销/memory/2026-12-25.md", "skills/周报/SKILL.md", "AGENTS.md", "USER.md"}
	for _, path := range paths {
		putTreeFile(t, handler, path, "x")
	}
	for i, path := range paths {
		rec := standAPIRequest(handler, http.MethodGet, "/api/tree/file?path="+url.QueryEscape(path), "", nil)
		if marked := decodeStandAPIResponse[map[string]any](t, rec)["unversioned"] == true; marked != (i > 0) {
			t.Errorf("%s unversioned = %v", path, marked)
		}
		if history := knowledgeHistory(t, handler, path); history.Versioned != (i == 0) { // 和历史接口说的一致
			t.Errorf("%s history versioned = %v", path, history.Versioned)
		}
	}
}

func TestTreeAPIAutosave(t *testing.T) {
	_, handler := newKnowledgeFixture(t)
	putTreeFile(t, handler, "文档.md", "原文")
	etag := standAPIRequest(handler, http.MethodGet, "/api/tree/file?path="+url.QueryEscape("文档.md"), "", nil).Header().Get("ETag")
	for _, content := range []string{"一", "一二", "一二三"} {
		rec := standAPIRequest(handler, http.MethodPut, "/api/tree/file?draft=1&path="+url.QueryEscape("文档.md"), `{"content":"`+content+`"}`, map[string]string{"If-Match": etag})
		requireStandAPIStatus(t, rec, http.StatusOK)
		etag = rec.Header().Get("ETag")
	}
	if history := knowledgeHistory(t, handler, "文档.md"); len(history.Versions) != 2 || history.Versions[0].Summary != "编辑" {
		t.Errorf("history after autosaves = %#v", history.Versions)
	}
	rec := standAPIRequest(handler, http.MethodPut, "/api/tree/file?draft=1&path="+url.QueryEscape("文档.md"), `{"content":"x"}`, map[string]string{"If-Match": "stale"})
	requireStandAPIStatus(t, rec, http.StatusConflict)
}

// CC 按名字记着工作子目录：目录改名、移动时一起改过去，记忆不断，旧名字下也不会再冒出一个空的。
func TestTreeAPIRenameAndMoveKeepCCFolders(t *testing.T) {
	server, handler := newKnowledgeFixture(t)
	root := filepath.Join(server.configSnapshot().Runtime.DataDir, "workspace")
	workspace := server.workspace
	stand, err := workspace.CreateStand("", "客服", "")
	if err != nil {
		t.Fatal(err)
	}
	other, err := workspace.CreateStand("", "财务", "")
	if err != nil {
		t.Fatal(err)
	}
	store := server.engine.store
	put := func(id, standID, folder string) {
		t.Helper()
		rule := CCRule{ID: id, StandID: standID, Folder: folder, State: CCStateActive, Source: CCSource{Kind: CCSourceConversation, Ref: "sub-1"}}
		if _, err := store.PutCC(rule, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	folderOf := func(id string) string {
		t.Helper()
		rule, ok, err := store.GetCC(id)
		if err != nil || !ok {
			t.Fatalf("cc %s: %v %v", id, ok, err)
		}
		return rule.Folder
	}
	call := func(api, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		rec := standAPIRequest(handler, http.MethodPost, "/api/tree/"+api, body, nil)
		requireStandAPIStatus(t, rec, want)
		return rec
	}
	exists := func(rel string) bool {
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
		return err == nil
	}
	put("cc-root", tree.RootID, "我(昵称)")
	put("cc-deep", stand.ID, "事项/退款")
	put("cc-near", tree.RootID, "我(昵称)二")
	server.reloadCCs()
	putTreeFile(t, handler, "我(昵称)/memory/以前.md", "以前的记忆")

	call("rename", `{"path":"我(昵称)","new_name":"我"}`, http.StatusOK)
	server.reloadCCs()
	if folderOf("cc-root") != "我" || !exists("我/memory/以前.md") || exists("我(昵称)") {
		t.Errorf("after rename: folder=%q", folderOf("cc-root"))
	}
	if folderOf("cc-near") != "我(昵称)二" {
		t.Errorf("a folder that only shares the prefix changed to %q", folderOf("cc-near"))
	}

	// 改上一层的名字、移动到 Stand 里别的地方，都跟得上；改 Stand 自己的名字不影响。
	call("rename", `{"path":"客服/事项","new_name":"业务"}`, http.StatusOK)
	call("move", `{"path":"客服/业务/退款","new_parent":"客服"}`, http.StatusOK)
	call("rename", `{"path":"客服","new_name":"售后"}`, http.StatusOK)
	server.reloadCCs()
	if folderOf("cc-deep") != "退款" || !exists("售后/退款/MEMORY.md") || exists("客服") || exists("售后/业务/退款") {
		t.Errorf("after moves: folder=%q", folderOf("cc-deep"))
	}

	// 跟不过去的不动文件，说明原因。
	for _, parent := range []string{"", other.Path} {
		rec := call("move", `{"path":"售后/退款","new_parent":"`+parent+`"}`, http.StatusUnprocessableEntity)
		if !strings.Contains(rec.Body.String(), "售后") {
			t.Errorf("move to %q: %s", parent, rec.Body.String())
		}
	}
	server.engine.ccs.mu.Lock()
	server.engine.ccs.pinned = map[string]ccBinding{"cc-deep": {}}
	server.engine.ccs.mu.Unlock()
	call("rename", `{"path":"售后/退款","new_name":"退货"}`, http.StatusUnprocessableEntity)
	server.engine.ccs.mu.Lock()
	server.engine.ccs.pinned = nil
	server.engine.ccs.mu.Unlock()
	// 目标已经存在：文件没动，CC 也不能改。
	putTreeFile(t, handler, "售后/退货/a.md", "x")
	call("rename", `{"path":"售后/退款","new_name":"退货"}`, http.StatusConflict)
	if folderOf("cc-deep") != "退款" || !exists("售后/退款/MEMORY.md") {
		t.Errorf("a refused change went through: folder=%q", folderOf("cc-deep"))
	}
}
