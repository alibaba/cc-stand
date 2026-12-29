package bridge

import (
	"context"
	"errors"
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
	_, handler := newKnowledgeFixture(t)
	putTreeFile(t, handler, "资料.app/文档.md", "x")
	type call struct {
		name   string
		reveal bool
	}
	var calls []call
	previous := revealLocal
	revealLocal = func(abs string, reveal bool) error {
		calls = append(calls, call{filepath.Base(abs), reveal})
		return nil
	}
	t.Cleanup(func() { revealLocal = previous })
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

func TestTreeAPISaveChecksETag(t *testing.T) {
	_, handler := newKnowledgeFixture(t)
	putTreeFile(t, handler, "文档.md", "原文")
	etag := standAPIRequest(handler, http.MethodGet, "/api/tree/file?path="+url.QueryEscape("文档.md"), "", nil).Header().Get("ETag")
	rec := standAPIRequest(handler, http.MethodPut, "/api/tree/file?path="+url.QueryEscape("文档.md"), `{"content":"新版"}`, map[string]string{"If-Match": etag})
	requireStandAPIStatus(t, rec, http.StatusOK)
	if history := knowledgeHistory(t, handler, "文档.md"); len(history.Versions) != 2 || history.Versions[0].Summary != "保存" {
		t.Errorf("history after save = %#v", history.Versions)
	}
	rec = standAPIRequest(handler, http.MethodPut, "/api/tree/file?path="+url.QueryEscape("文档.md"), `{"content":"冲突"}`, map[string]string{"If-Match": "stale"})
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

func TestKnowledgeUnremoveOldTrashDoesNotLeakNewerDocHistory(t *testing.T) {
	_, handler := newKnowledgeFixture(t)
	putTreeFile(t, handler, "文档.md", "A1")
	putTreeFile(t, handler, "文档.md", "A2")
	removedA := postKnowledge(t, handler, "remove", `{"path":"文档.md"}`, http.StatusOK)

	putTreeFile(t, handler, "文档.md", "B1")
	putTreeFile(t, handler, "文档.md", "B2")
	b2Commit := knowledgeHistory(t, handler, "文档.md").Versions[0].Commit
	_ = postKnowledge(t, handler, "remove", `{"path":"文档.md"}`, http.StatusOK)

	restored := postKnowledge(t, handler, "unremove", `{"trash_id":"`+removedA["trash_id"].(string)+`"}`, http.StatusOK)
	if restored["path"] != "文档.md" || restored["version_recorded"] != true {
		t.Fatalf("restored = %#v", restored)
	}
	fileRec := standAPIRequest(handler, http.MethodGet, "/api/tree/file?path="+url.QueryEscape("文档.md"), "", nil)
	if got := decodeStandAPIResponse[map[string]any](t, fileRec)["content"]; got != "A2" {
		t.Fatalf("restored content = %q, want A2", got)
	}
	versions := knowledgeHistory(t, handler, "文档.md").Versions
	if len(versions) != 3 {
		t.Fatalf("history len = %d, want 3: %#v", len(versions), versions)
	}
	for _, v := range versions {
		if v.Commit == b2Commit {
			t.Fatalf("B2 commit leaked into A history: %#v", versions)
		}
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, "/api/knowledge/history?path="+url.QueryEscape("文档.md")+"&commit_sha="+b2Commit, "", nil), http.StatusNotFound)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/knowledge/revert", `{"path":"文档.md","commit_sha":"`+b2Commit+`"}`, map[string]string{"If-Match": fileRec.Header().Get("ETag")}), http.StatusNotFound)
}

type racingImportWorkspace struct {
	tree.Workspace
	onWriteNew func(path string)
}

func (w *racingImportWorkspace) WriteNewFile(path string, data []byte) (string, error) {
	if w.onWriteNew != nil {
		w.onWriteNew(path)
	}
	return w.Workspace.WriteNewFile(path, data)
}

func TestKnowledgeImportSkipsConcurrentlyCreatedFileWithoutOverwriting(t *testing.T) {
	server, handler := newKnowledgeFixture(t)
	root := filepath.Join(server.configSnapshot().Runtime.DataDir, "workspace")
	// 在 ImportSkip 检查之后、WriteNewFile 执行之前，模拟外部编辑器抢先创建同名文件。
	orig := server.workspace
	server.workspace = &racingImportWorkspace{
		Workspace: orig,
		onWriteNew: func(rel string) {
			if rel == "资料/抢先.md" {
				abs := filepath.Join(root, filepath.FromSlash(rel))
				_ = os.MkdirAll(filepath.Dir(abs), 0o755)
				_ = os.WriteFile(abs, []byte("外部刚创建"), 0o644)
			}
		},
	}
	result := postKnowledge(t, handler, "import", `{"target":"资料","files":[{"path":"抢先.md","content":"导入内容"},{"path":"正常.md","content":"新内容"},{"path":"正常.md","content":"同批重复"}]}`, http.StatusOK)
	if imported := result["imported"].([]any); len(imported) != 1 || imported[0] != "资料/正常.md" {
		t.Fatalf("imported = %#v, want [资料/正常.md]", result)
	}
	reasons := map[string]string{}
	for _, item := range result["skipped"].([]any) {
		skip := item.(map[string]any)
		reasons[skip["path"].(string)] = skip["reason"].(string)
	}
	if reasons["资料/抢先.md"] != "exists" || reasons["资料/正常.md"] != "exists" {
		t.Fatalf("skipped = %#v", result["skipped"])
	}
	got, err := os.ReadFile(filepath.Join(root, "资料", "抢先.md"))
	if err != nil || string(got) != "外部刚创建" {
		t.Fatalf("concurrently created file was overwritten: %q, %v", got, err)
	}
}

func TestRelocateCCFoldersPreservesConcurrentPauseAndRecoversCrash(t *testing.T) {
	server, _ := newKnowledgeFixture(t)
	ws := server.workspace
	store := server.engine.store
	root := filepath.Join(server.configSnapshot().Runtime.DataDir, "workspace")

	rule1 := CCRule{ID: "cc-1", StandID: tree.RootID, Folder: "项目/甲", State: CCStateActive, Source: CCSource{Kind: CCSourceConversation, Ref: "sub-1"}}
	rule2 := CCRule{ID: "cc-2", StandID: tree.RootID, Folder: "项目/乙", State: CCStateActive, Source: CCSource{Kind: CCSourceConversation, Ref: "sub-2"}}
	if _, err := store.PutCC(rule1, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PutCC(rule2, time.Now()); err != nil {
		t.Fatal(err)
	}
	server.reloadCCs()

	// 1. 磁盘移动与数据库提交之间，用户暂停了 cc-1：移动成功后，Folder 跟过去且 paused 状态不能被旧快照盖回 active。
	moved, err := server.engine.relocateCCFolders(ws, "项目", "新项目", func() error {
		if _, err := ws.Rename("项目", "新项目"); err != nil {
			return err
		}
		cur, ok, err := store.GetCC("cc-1")
		if err != nil || !ok {
			t.Fatalf("GetCC cc-1: %v %v", ok, err)
		}
		cur.State = CCStatePaused
		_, err = store.PutCC(cur, time.Now())
		return err
	}, func() error {
		_, err := ws.Rename("新项目", "项目")
		return err
	})
	if err != nil || len(moved) != 2 {
		t.Fatalf("relocateCCFolders = %v, %v", moved, err)
	}
	got1, ok, err := store.GetCC("cc-1")
	if err != nil || !ok || got1.Folder != "新项目/甲" || got1.State != CCStatePaused {
		t.Fatalf("cc-1 after relocate = %#v, %v (want folder=新项目/甲, state=paused)", got1, err)
	}
	got2, ok, err := store.GetCC("cc-2")
	if err != nil || !ok || got2.Folder != "新项目/乙" || got2.State != CCStateActive {
		t.Fatalf("cc-2 after relocate = %#v, %v", got2, err)
	}

	// 2. 并发目录冲突：移动期间 cc-2 被改挂到其他目录，事务整体回滚、磁盘恢复、且不覆盖 cc-2 的并发修改。
	_, err = server.engine.relocateCCFolders(ws, "新项目", "归档项目", func() error {
		if _, err := ws.Rename("新项目", "归档项目"); err != nil {
			return err
		}
		cur, _, _ := store.GetCC("cc-2")
		cur.Folder = "别处/乙"
		_, err := store.PutCC(cur, time.Now())
		return err
	}, func() error {
		_, err := ws.Rename("归档项目", "新项目")
		return err
	})
	if !errors.Is(err, ErrCCFolderConflict) {
		t.Fatalf("expected ErrCCFolderConflict, got %v", err)
	}
	got1, _, _ = store.GetCC("cc-1")
	got2, _, _ = store.GetCC("cc-2")
	if got1.Folder != "新项目/甲" || got1.State != CCStatePaused {
		t.Fatalf("cc-1 was not rolled back cleanly: %#v", got1)
	}
	if got2.Folder != "别处/乙" {
		t.Fatalf("cc-2 concurrent change was overwritten: %#v", got2)
	}
	if _, statErr := os.Stat(filepath.Join(root, "新项目", "甲", "MEMORY.md")); statErr != nil {
		t.Fatalf("disk was not rolled back: %v", statErr)
	}

	// 3. 进程在磁盘移动之后、数据库提交之前退出：重启后 reloadCCs 自动恢复到新目录，不重建旧目录。
	if err := store.SavePendingCCRelocation(PendingCCRelocation{
		From: "新项目", To: "已恢复项目",
		Moves: []CCFolderMove{{ID: "cc-1", StandID: tree.RootID, FromFolder: "新项目/甲", ToFolder: "已恢复项目/甲"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Rename("新项目", "已恢复项目"); err != nil {
		t.Fatal(err)
	}
	server.reloadCCs()
	got1, _, _ = store.GetCC("cc-1")
	if got1.Folder != "已恢复项目/甲" || got1.State != CCStatePaused {
		t.Fatalf("cc-1 after crash recovery = %#v", got1)
	}
	if _, statErr := os.Stat(filepath.Join(root, "新项目")); !os.IsNotExist(statErr) {
		t.Fatalf("old folder was recreated after crash recovery: %v", statErr)
	}
	if pending, err := store.PendingCCRelocation(); err != nil || pending != nil {
		t.Fatalf("pending relocation not cleared: %#v, %v", pending, err)
	}
}
