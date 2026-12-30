package bridge

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

type apiFakeWorkspace struct {
	entries         []tree.Entry
	stands          []tree.Stand
	recent          []tree.RecentFile
	content         []byte
	etag            string
	createdFolder   tree.Entry
	createdStand    tree.Stand
	moved           tree.Entry
	renamed         tree.Entry
	listErr         error
	readErr         error
	writeErr        error
	createFolderErr error
	createStandErr  error
	moveErr         error
	renameErr       error
	standsErr       error
	standErr        error
	recentErr       error
	lastLimit       int
	lastPath        string
	lastParent      string
	lastName        string
	lastAgents      string
	lastContent     string
	lastIfMatch     string
}

func (f *apiFakeWorkspace) List(path string) ([]tree.Entry, error) {
	f.lastPath = path
	return f.entries, f.listErr
}

func (f *apiFakeWorkspace) ReadFile(path string) ([]byte, string, error) {
	f.lastPath = path
	return f.content, f.etag, f.readErr
}

func (f *apiFakeWorkspace) WriteFile(path string, data []byte, ifMatch string) (string, error) {
	f.lastPath, f.lastContent, f.lastIfMatch = path, string(data), ifMatch
	return f.etag, f.writeErr
}

func (f *apiFakeWorkspace) CreateFolder(parentPath, name string) (tree.Entry, error) {
	f.lastParent, f.lastName = parentPath, name
	return f.createdFolder, f.createFolderErr
}

func (f *apiFakeWorkspace) CreateStand(parentPath, name, agents string) (tree.Stand, error) {
	f.lastParent, f.lastName, f.lastAgents = parentPath, name, agents
	return f.createdStand, f.createStandErr
}

func (f *apiFakeWorkspace) Rename(path, newName string) (tree.Entry, error) {
	f.lastPath, f.lastName = path, newName
	return f.renamed, f.renameErr
}

func (f *apiFakeWorkspace) Move(path, newParentPath string) (tree.Entry, error) {
	f.lastPath, f.lastParent = path, newParentPath
	return f.moved, f.moveErr
}

func (f *apiFakeWorkspace) Recent(limit int) ([]tree.RecentFile, error) {
	f.lastLimit = limit
	return f.recent, f.recentErr
}

func (f *apiFakeWorkspace) Stands() ([]tree.Stand, error) {
	return f.stands, f.standsErr
}

func (f *apiFakeWorkspace) Stand(id string) (tree.Stand, error) {
	if f.standErr != nil {
		return tree.Stand{}, f.standErr
	}
	for _, stand := range f.stands {
		if stand.ID == id {
			return stand, nil
		}
	}
	return tree.Stand{}, tree.ErrNotFound
}

func (f *apiFakeWorkspace) Abs(standID, rel string) (string, error) {
	return "", nil
}

func (f *apiFakeWorkspace) AgentsChain(standID string) ([]tree.Doc, error) {
	return nil, nil
}

func (f *apiFakeWorkspace) View() (tree.View, error) {
	return f, nil
}

func (f *apiFakeWorkspace) WriteNewFile(path string, data []byte) (string, error) {
	return "", tree.ErrNotFound
}

func (f *apiFakeWorkspace) CreateFile(parentPath, name string) (tree.Entry, error) {
	return tree.Entry{}, tree.ErrNotFound
}

func (f *apiFakeWorkspace) Remove(path string) (string, error) { return "", tree.ErrNotFound }

func (f *apiFakeWorkspace) SetTrashAnchor(trashID, commit string) error { return nil }

func (f *apiFakeWorkspace) Unremove(trashID string) (tree.Entry, string, error) {
	return tree.Entry{}, "", tree.ErrNotFound
}

func (f *apiFakeWorkspace) LocalPath(path string) (string, bool, error) {
	return "", false, tree.ErrNotFound
}

func (f *apiFakeWorkspace) UpdateStand(standID string, patch tree.StandPatch) (tree.Stand, error) {
	return tree.Stand{}, tree.ErrNotFound
}

func (f *apiFakeWorkspace) Knowledge(string) ([]string, error) { return nil, nil }

func (f *apiFakeWorkspace) SetKnowledge(_ string, paths []string) ([]string, error) {
	return paths, nil
}

func (f *apiFakeWorkspace) SharedKnowledge() ([]string, error) { return nil, nil }

func (f *apiFakeWorkspace) SetSharedKnowledge(paths []string) ([]string, error) { return paths, nil }

func (f *apiFakeWorkspace) EnsureConversationStand(conversationID, name string) (tree.Stand, bool, error) {
	for _, stand := range f.stands {
		if stand.ConversationID == conversationID {
			return stand, false, nil
		}
	}
	stand := tree.Stand{ID: "stand-own-" + conversationID, Name: name, Path: tree.ConversationsDir + "/" + name, ParentID: tree.RootID, ConversationID: conversationID, Placeholder: true}
	f.stands = append(f.stands, stand)
	return stand, true, nil
}

func (f *apiFakeWorkspace) EnsureConversationStands(conversations []tree.ConversationRef) ([]tree.Stand, []bool, error) {
	stands, created := make([]tree.Stand, len(conversations)), make([]bool, len(conversations))
	for i, conversation := range conversations {
		stands[i], created[i], _ = f.EnsureConversationStand(conversation.ID, conversation.Name)
	}
	return stands, created, nil
}

func (f *apiFakeWorkspace) RenameConversation(oldID, newID string) (int, error) {
	return 0, nil
}

func (f *apiFakeWorkspace) RemovePlaceholderStand(standID string) error {
	return nil
}

func newStandAPIFixture(t *testing.T, withWorkspace bool) (*Server, *Store, *apiFakeWorkspace) {
	t.Helper()
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{
		ID: "sub-1", Name: "订阅一", Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: "group", Target: "cid-1"},
	}}
	cfg.ApplyDefaults()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	server := mustNewServer(t, "", cfg, NewEngine(cfg, store))
	t.Cleanup(server.Close)
	workspace := &apiFakeWorkspace{
		entries: []tree.Entry{{Kind: tree.KindFolder, Name: "资料", Path: "资料"}},
		stands: []tree.Stand{
			{ID: tree.RootID, Name: "root"},
			{ID: "stand-1", Name: "评审", Path: "评审", ParentID: tree.RootID},
		},
		content:       []byte("old"),
		etag:          "etag-1",
		createdFolder: tree.Entry{Kind: tree.KindFolder, Name: "新建", Path: "资料/新建"},
		createdStand:  tree.Stand{ID: "stand-2", Name: "新 Stand", Path: "新 Stand", ParentID: tree.RootID},
		moved:         tree.Entry{Kind: tree.KindFolder, Name: "资料", Path: "目标/资料"},
		renamed:       tree.Entry{Kind: tree.KindFolder, Name: "新名字", Path: "新名字"},
	}
	if withWorkspace {
		// 换成假的树：启动时在真实的树上给对话补的接管 CC 先删掉，这些用例只看接口本身。
		if _, err := store.DeleteCCBySource(CCSourceConversation, "sub-1"); err != nil {
			t.Fatal(err)
		}
		server.SetWorkspace(workspace)
	}
	return server, store, workspace
}

func standAPIRequest(handler http.Handler, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	return recorder
}

func decodeStandAPIResponse[T any](t *testing.T, recorder *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(recorder.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode response %q: %v", recorder.Body.String(), err)
	}
	return value
}

func requireStandAPIStatus(t *testing.T, recorder *httptest.ResponseRecorder, status int) {
	t.Helper()
	if recorder.Code != status {
		t.Fatalf("status = %d, want %d; body = %s", recorder.Code, status, recorder.Body.String())
	}
}

func TestTreeAPIList(t *testing.T) {
	server, _, workspace := newStandAPIFixture(t, true)
	handler := server.Handler()
	recorder := standAPIRequest(handler, http.MethodGet, "/api/tree?path=%E8%B5%84%E6%96%99", "", nil)
	requireStandAPIStatus(t, recorder, http.StatusOK)
	response := decodeStandAPIResponse[struct {
		Entries []tree.Entry `json:"entries"`
	}](t, recorder)
	if workspace.lastPath != "资料" || len(response.Entries) != 1 || response.Entries[0].Path != "资料" {
		t.Fatalf("unexpected list response: %#v, path=%q", response, workspace.lastPath)
	}
	workspace.listErr = tree.ErrInvalidPath
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, "/api/tree?path=..", "", nil), http.StatusBadRequest)
	workspace.listErr = tree.ErrNotFound
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, "/api/tree?path=missing", "", nil), http.StatusNotFound)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/tree", "", nil), http.StatusMethodNotAllowed)
	server.SetWorkspace(nil)
	recorder = standAPIRequest(handler, http.MethodGet, "/api/tree", "", nil)
	requireStandAPIStatus(t, recorder, http.StatusServiceUnavailable)
	if decodeStandAPIResponse[map[string]string](t, recorder)["error"] != "workspace unavailable" {
		t.Fatalf("unexpected unavailable response: %s", recorder.Body.String())
	}
}

func TestTreeAPIFile(t *testing.T) {
	server, _, workspace := newStandAPIFixture(t, true)
	handler := server.Handler()
	recorder := standAPIRequest(handler, http.MethodGet, "/api/tree/file?path=README.md", "", nil)
	requireStandAPIStatus(t, recorder, http.StatusOK)
	if recorder.Header().Get("ETag") != "etag-1" {
		t.Fatalf("ETag = %q", recorder.Header().Get("ETag"))
	}
	response := decodeStandAPIResponse[map[string]string](t, recorder)
	if response["path"] != "README.md" || response["content"] != "old" || response["etag"] != "etag-1" {
		t.Fatalf("unexpected file response: %#v", response)
	}

	events := make(chan sseMessage, 4)
	server.clientsMu.Lock()
	server.clients[events] = true
	server.clientsMu.Unlock()
	workspace.etag = "etag-2"
	recorder = standAPIRequest(handler, http.MethodPut, "/api/tree/file?path=README.md", `{"content":"new"}`, map[string]string{"If-Match": "etag-1"})
	requireStandAPIStatus(t, recorder, http.StatusOK)
	if workspace.lastContent != "new" || workspace.lastIfMatch != "etag-1" || recorder.Header().Get("ETag") != "etag-2" {
		t.Fatalf("write arguments or response incorrect: %#v, ETag=%q", workspace, recorder.Header().Get("ETag"))
	}
	event := <-events
	if event.Event != "tree_changed" {
		t.Fatalf("event = %q", event.Event)
	}

	for name, test := range map[string]struct {
		err    error
		status int
	}{
		"invalid":  {tree.ErrInvalidPath, http.StatusBadRequest},
		"missing":  {tree.ErrNotFound, http.StatusNotFound},
		"conflict": {tree.ErrConflict, http.StatusConflict},
	} {
		t.Run(name, func(t *testing.T) {
			workspace.writeErr = test.err
			requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, "/api/tree/file?path=README.md", `{"content":"new"}`, nil), test.status)
		})
	}
	workspace.readErr = tree.ErrInvalidPath
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, "/api/tree/file?path=bad", "", nil), http.StatusBadRequest)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, "/api/tree/file?path=README.md", `{`, nil), http.StatusBadRequest)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/tree/file", "", nil), http.StatusMethodNotAllowed)
	server.SetWorkspace(nil)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, "/api/tree/file?path=README.md", "", nil), http.StatusServiceUnavailable)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, "/api/tree/file?path=README.md", `{"content":"new"}`, nil), http.StatusServiceUnavailable)
}

func TestTreeAPIRecent(t *testing.T) {
	server, _, workspace := newStandAPIFixture(t, true)
	handler := server.Handler()
	workspace.recent = []tree.RecentFile{{Path: "资料/笔记.md", Name: "笔记.md", ModifiedAt: time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)}}
	recorder := standAPIRequest(handler, http.MethodGet, "/api/tree/recent", "", nil)
	requireStandAPIStatus(t, recorder, http.StatusOK)
	if got, want := strings.TrimSpace(recorder.Body.String()), `{"files":[{"path":"资料/笔记.md","name":"笔记.md","modified_at":"2026-12-16T10:00:00Z"}]}`; got != want {
		t.Fatalf("recent response = %s, want %s", got, want)
	}
	for query, limit := range map[string]int{"": 20, "?limit=5": 5, "?limit=0": 1, "?limit=-3": 1, "?limit=100": 100, "?limit=1000": 100} {
		requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, "/api/tree/recent"+query, "", nil), http.StatusOK)
		if workspace.lastLimit != limit {
			t.Fatalf("limit for %q = %d, want %d", query, workspace.lastLimit, limit)
		}
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, "/api/tree/recent?limit=nope", "", nil), http.StatusBadRequest)
	workspace.recent = nil
	recorder = standAPIRequest(handler, http.MethodGet, "/api/tree/recent", "", nil)
	requireStandAPIStatus(t, recorder, http.StatusOK)
	if got := strings.TrimSpace(recorder.Body.String()); got != `{"files":[]}` {
		t.Fatalf("empty recent response = %s", got)
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/tree/recent", "", nil), http.StatusMethodNotAllowed)
	server.SetWorkspace(nil)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, "/api/tree/recent", "", nil), http.StatusServiceUnavailable)
}

func TestTreeAPINodes(t *testing.T) {
	server, _, workspace := newStandAPIFixture(t, true)
	handler := server.Handler()
	recorder := standAPIRequest(handler, http.MethodPost, "/api/tree/nodes", `{"parent":"资料","name":"新建","kind":"folder"}`, nil)
	requireStandAPIStatus(t, recorder, http.StatusOK)
	folder := decodeStandAPIResponse[tree.Entry](t, recorder)
	if folder.Path != "资料/新建" || workspace.lastParent != "资料" || workspace.lastName != "新建" {
		t.Fatalf("unexpected folder: %#v, fake=%#v", folder, workspace)
	}
	recorder = standAPIRequest(handler, http.MethodPost, "/api/tree/nodes", `{"parent":"","name":"新 Stand","kind":"stand","agents":"规则"}`, nil)
	requireStandAPIStatus(t, recorder, http.StatusOK)
	stand := decodeStandAPIResponse[tree.Stand](t, recorder)
	if stand.ID != "stand-2" || workspace.lastAgents != "规则" {
		t.Fatalf("unexpected stand: %#v, agents=%q", stand, workspace.lastAgents)
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/tree/nodes", `{"kind":"other"}`, nil), http.StatusBadRequest)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/tree/nodes", `{`, nil), http.StatusBadRequest)
	for _, test := range []struct {
		err    error
		status int
	}{
		{tree.ErrExists, http.StatusConflict},
		{tree.ErrInvalidPath, http.StatusBadRequest},
		{tree.ErrNotFound, http.StatusNotFound},
	} {
		workspace.createFolderErr = test.err
		requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/tree/nodes", `{"kind":"folder"}`, nil), test.status)
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, "/api/tree/nodes", "", nil), http.StatusMethodNotAllowed)
	server.SetWorkspace(nil)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/tree/nodes", `{"kind":"folder"}`, nil), http.StatusServiceUnavailable)
}

func TestTreeAPIMoveAndRename(t *testing.T) {
	server, _, workspace := newStandAPIFixture(t, true)
	handler := server.Handler()
	recorder := standAPIRequest(handler, http.MethodPost, "/api/tree/move", `{"path":"资料","new_parent":"目标"}`, nil)
	requireStandAPIStatus(t, recorder, http.StatusOK)
	if got := decodeStandAPIResponse[tree.Entry](t, recorder).Path; got != "目标/资料" || workspace.lastParent != "目标" {
		t.Fatalf("move result = %q, parent=%q", got, workspace.lastParent)
	}
	recorder = standAPIRequest(handler, http.MethodPost, "/api/tree/rename", `{"path":"资料","new_name":"新名字"}`, nil)
	requireStandAPIStatus(t, recorder, http.StatusOK)
	if got := decodeStandAPIResponse[tree.Entry](t, recorder).Path; got != "新名字" || workspace.lastName != "新名字" {
		t.Fatalf("rename result = %q, name=%q", got, workspace.lastName)
	}
	for _, test := range []struct {
		err    error
		status int
	}{
		{tree.ErrInvalidPath, http.StatusBadRequest},
		{tree.ErrNotFound, http.StatusNotFound},
		{tree.ErrExists, http.StatusConflict},
	} {
		workspace.moveErr, workspace.renameErr = test.err, test.err
		requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/tree/move", `{"path":"资料","new_parent":"目标"}`, nil), test.status)
		requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/tree/rename", `{"path":"资料","new_name":"新名字"}`, nil), test.status)
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, "/api/tree/move", "", nil), http.StatusMethodNotAllowed)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, "/api/tree/rename", "", nil), http.StatusMethodNotAllowed)
	server.SetWorkspace(nil)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/tree/move", `{}`, nil), http.StatusServiceUnavailable)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/tree/rename", `{}`, nil), http.StatusServiceUnavailable)
}

func TestStandAndPluginAPIs(t *testing.T) {
	server, store, _ := newStandAPIFixture(t, true)
	for _, id := range []string{"cc-1", "cc-2"} {
		rule := CCRule{ID: id, StandID: "stand-1", Folder: "工作", Source: CCSource{Kind: CCSourceConversation, Ref: "sub-1"}}
		if err := normalizeCC(&rule); err != nil {
			t.Fatal(err)
		}
		if _, err := store.PutCC(rule, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	handler := server.Handler()
	recorder := standAPIRequest(handler, http.MethodGet, "/api/stands", "", nil)
	requireStandAPIStatus(t, recorder, http.StatusOK)
	response := decodeStandAPIResponse[struct {
		Stands []standView `json:"stands"`
	}](t, recorder)
	if len(response.Stands) != 2 || response.Stands[0].CCCount != 0 || response.Stands[1].CCCount != 2 {
		t.Fatalf("unexpected stands: %#v", response.Stands)
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/stands", "", nil), http.StatusMethodNotAllowed)
	// Stand 对话的行为见 stand_chat_test.go；这里只看路由
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, "/api/stands/stand-1/chat", "", nil), http.StatusOK)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodDelete, "/api/stands/stand-1/chat", "", nil), http.StatusMethodNotAllowed)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/stands/stand-1/other", `{}`, nil), http.StatusNotFound)
	recorder = standAPIRequest(handler, http.MethodGet, "/api/plugins", "", nil)
	requireStandAPIStatus(t, recorder, http.StatusOK)
	if plugins := decodeStandAPIResponse[map[string][]any](t, recorder)["plugins"]; len(plugins) < 2 {
		t.Fatalf("expected official plugins in catalog, got %#v", plugins)
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/plugins", "", nil), http.StatusMethodNotAllowed)
	server.SetWorkspace(nil)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, "/api/stands", "", nil), http.StatusServiceUnavailable)
}

func TestStandDescriptionFirstBodyLine(t *testing.T) {
	for name, test := range map[string]struct {
		content string
		want    string
	}{
		"empty":          {"", ""},
		"only headings":  {"# 评审\n\n## 它是谁\n", ""},
		"after heading":  {"# 评审\r\n\r\n  负责代码评审。  \r\n第二行\n", "负责代码评审。"},
		"list marker":    {"\n- 先看改动范围\n- 再看测试\n", "先看改动范围"},
		"star marker":    {"* 只读不写", "只读不写"},
		"quote marker":   {"> 引用的一句话", "引用的一句话"},
		"nested markers": {"> - 引用里的列表", "引用里的列表"},
		"quoted heading": {"> # 标题\n正文", "正文"},
		"not a marker":   {"-5 度以下不开工", "-5 度以下不开工"},
		"truncated":      {strings.Repeat("界", 121), strings.Repeat("界", 120)},
		"exact":          {"- " + strings.Repeat("a", 120), strings.Repeat("a", 120)},
	} {
		t.Run(name, func(t *testing.T) {
			if got := firstBodyLine(test.content, standDescriptionMaxRunes); got != test.want {
				t.Fatalf("firstBodyLine(%q) = %q, want %q", test.content, got, test.want)
			}
		})
	}
}

// 真实的 workspace：列表里的简介取自各 Stand 的 AGENTS.md，没有或没正文就不带这一项。
func TestStandsAPIDescription(t *testing.T) {
	server, _, _ := newStandAPIFixture(t, false)
	handler := server.Handler()
	for _, body := range []string{
		`{"parent":"","name":"评审","kind":"stand","agents":"# 评审\n\n- 负责代码评审，只提意见不改代码。\n\n## 边界\n"}`,
		`{"parent":"评审","name":"子","kind":"stand","agents":"# 子\n"}`,
		`{"parent":"","name":"长","kind":"stand","agents":"` + strings.Repeat("界", 130) + `"}`,
	} {
		requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/tree/nodes", body, nil), http.StatusOK)
	}
	recorder := standAPIRequest(handler, http.MethodGet, "/api/stands", "", nil)
	requireStandAPIStatus(t, recorder, http.StatusOK)
	response := decodeStandAPIResponse[struct {
		Stands []map[string]any `json:"stands"`
	}](t, recorder)
	descriptions := make(map[string]any)
	for _, stand := range response.Stands {
		description, ok := stand["description"]
		if !ok {
			description = nil
		}
		descriptions[stand["path"].(string)] = description
	}
	want := map[string]any{"": nil, "评审": "负责代码评审，只提意见不改代码。", "评审/子": nil, "长": strings.Repeat("界", 120),
		"conversations/订阅一": "负责处理「订阅一」这个对话。"}
	if !reflect.DeepEqual(descriptions, want) {
		t.Fatalf("descriptions = %#v, want %#v", descriptions, want)
	}
}

// 真实的 workspace：PATCH 改形象，和 Agent 互不影响；不合规的拒绝。
func TestStandAPIPatchCharacter(t *testing.T) {
	server, _, _ := newStandAPIFixture(t, false)
	handler := server.Handler()
	recorder := standAPIRequest(handler, http.MethodPost, "/api/tree/nodes", `{"parent":"","name":"评审","kind":"stand"}`, nil)
	requireStandAPIStatus(t, recorder, http.StatusOK)
	id := decodeStandAPIResponse[tree.Stand](t, recorder).ID
	listed := func() tree.Stand {
		t.Helper()
		recorder := standAPIRequest(handler, http.MethodGet, "/api/stands", "", nil)
		requireStandAPIStatus(t, recorder, http.StatusOK)
		for _, stand := range decodeStandAPIResponse[struct {
			Stands []standView `json:"stands"`
		}](t, recorder).Stands {
			if stand.ID == id {
				return stand.Stand
			}
		}
		t.Fatalf("stand %s not listed: %s", id, recorder.Body.String())
		return tree.Stand{}
	}
	if strings.Contains(standAPIRequest(handler, http.MethodGet, "/api/stands", "", nil).Body.String(), "character") {
		t.Fatal("stand without character lists the field")
	}

	events := make(chan sseMessage, 4)
	server.clientsMu.Lock()
	server.clients[events] = true
	server.clientsMu.Unlock()
	// 只带 character：不要求也不校验 Agent
	recorder = standAPIRequest(handler, http.MethodPatch, "/api/stands/"+id, `{"character":" fox_01 "}`, nil)
	requireStandAPIStatus(t, recorder, http.StatusOK)
	if got := decodeStandAPIResponse[tree.Stand](t, recorder); got.ID != id || got.Character != "fox_01" || got.Path != "评审" {
		t.Fatalf("patched stand = %#v", got)
	}
	if event := <-events; event.Event != "tree_changed" {
		t.Fatalf("event = %q", event.Event)
	}
	server.clientsMu.Lock()
	delete(server.clients, events)
	server.clientsMu.Unlock()
	if got := listed(); got.Character != "fox_01" {
		t.Fatalf("listed stand = %#v", got)
	}

	// 改 Agent 不动形象，改形象不动 Agent
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPatch, "/api/stands/"+id, `{"proxy_agent":"subscription_proxy"}`, nil), http.StatusOK)
	if got := listed(); got.Character != "fox_01" || got.ProxyAgent != "subscription_proxy" {
		t.Fatalf("after agent patch = %#v", got)
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPatch, "/api/stands/"+id, `{"character":"owl-2"}`, nil), http.StatusOK)
	if got := listed(); got.Character != "owl-2" || got.ProxyAgent != "subscription_proxy" {
		t.Fatalf("after character patch = %#v", got)
	}

	for name, body := range map[string]string{
		"uppercase": `{"character":"Fox"}`,
		"space":     `{"character":"a b"}`,
		"chinese":   `{"character":"狐"}`,
		"too long":  `{"character":"` + strings.Repeat("a", 33) + `"}`,
		"newline":   `{"character":"fox\nowl"}`,
		"not text":  `{"character":1}`,
		// 形象不合规时整个请求都不生效
		"with agent": `{"proxy_agent":"","character":"Fox"}`,
	} {
		t.Run(name, func(t *testing.T) {
			requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPatch, "/api/stands/"+id, body, nil), http.StatusBadRequest)
		})
	}
	if got := listed(); got.Character != "owl-2" || got.ProxyAgent != "subscription_proxy" {
		t.Fatalf("after rejected patches = %#v", got)
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPatch, "/api/stands/"+id, `{"character":"`+strings.Repeat("a", 32)+`"}`, nil), http.StatusOK)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPatch, "/api/stands/"+id, `{"character":"fox"}`, map[string]string{ProxySubscriptionHeader: "sub-1"}), http.StatusForbidden)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPatch, "/api/stands/stand_nope", `{"character":"fox"}`, nil), http.StatusNotFound)

	// 空串清掉，返回里不再带这一项
	recorder = standAPIRequest(handler, http.MethodPatch, "/api/stands/"+id, `{"character":""}`, nil)
	requireStandAPIStatus(t, recorder, http.StatusOK)
	if strings.Contains(recorder.Body.String(), "character") {
		t.Fatalf("cleared stand = %s", recorder.Body.String())
	}
	if got := listed(); got.Character != "" || got.ProxyAgent != "subscription_proxy" {
		t.Fatalf("after clear = %#v", got)
	}
}

func apiCCBody(id, standID, sourceRef string, takeover bool) string {
	body, _ := json.Marshal(CCRule{
		ID: id, StandID: standID, Folder: "工作", Takeover: takeover,
		Source: CCSource{Kind: CCSourceConversation, Ref: sourceRef},
	})
	return string(body)
}

func TestCCAPI(t *testing.T) {
	server, store, workspace := newStandAPIFixture(t, true)
	handler := server.Handler()
	events := make(chan sseMessage, 8)
	server.clientsMu.Lock()
	server.clients[events] = true
	server.clientsMu.Unlock()

	recorder := standAPIRequest(handler, http.MethodPut, "/api/cc/cc-1", apiCCBody("ignored-body-id", "stand-1", "sub-1", true), nil)
	requireStandAPIStatus(t, recorder, http.StatusOK)
	created := decodeStandAPIResponse[CCRule](t, recorder)
	if created.ID != "cc-1" || created.State != CCStateActive || created.CreatedBy != CCCreatedByUser || created.CreatedAt == 0 {
		t.Fatalf("created cc = %#v", created)
	}
	if event := <-events; event.Event != "cc_changed" {
		t.Fatalf("event = %q", event.Event)
	}
	recorder = standAPIRequest(handler, http.MethodGet, "/api/cc/cc-1", "", nil)
	requireStandAPIStatus(t, recorder, http.StatusOK)
	if got := decodeStandAPIResponse[CCRule](t, recorder).ID; got != "cc-1" {
		t.Fatalf("cc id = %q", got)
	}
	recorder = standAPIRequest(handler, http.MethodGet, "/api/cc?source_kind=conversation&source_ref=sub-1&stand_id=stand-1&takeover=true", "", nil)
	requireStandAPIStatus(t, recorder, http.StatusOK)
	listed := decodeStandAPIResponse[struct {
		CC []CCRule `json:"cc"`
	}](t, recorder)
	if len(listed.CC) != 1 || listed.CC[0].ID != "cc-1" {
		t.Fatalf("listed cc = %#v", listed.CC)
	}
	recorder = standAPIRequest(handler, http.MethodGet, "/api/cc?takeover=false", "", nil)
	if len(decodeStandAPIResponse[struct {
		CC []CCRule `json:"cc"`
	}](t, recorder).CC) != 0 {
		t.Fatal("takeover=false returned a takeover rule")
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, "/api/cc?takeover=yes", "", nil), http.StatusBadRequest)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, "/api/cc/missing", "", nil), http.StatusNotFound)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/cc", "", nil), http.StatusMethodNotAllowed)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/cc/cc-1", "", nil), http.StatusMethodNotAllowed)

	for _, test := range []struct {
		name string
		body string
	}{
		{"json", `{`},
		{"normalize", apiCCBody("cc-x", "", "sub-1", false)},
		{"source", apiCCBody("cc-x", "stand-1", "missing", false)},
		{"stand", apiCCBody("cc-x", "missing", "sub-1", false)},
	} {
		t.Run(test.name, func(t *testing.T) {
			requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, "/api/cc/cc-x", test.body, nil), http.StatusBadRequest)
		})
	}
	recorder = standAPIRequest(handler, http.MethodPut, "/api/cc/cc-2", apiCCBody("cc-2", "stand-1", "sub-1", true), nil)
	requireStandAPIStatus(t, recorder, http.StatusConflict)

	server.SetWorkspace(nil)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, "/api/cc/cc-3", apiCCBody("cc-3", "stand-1", "sub-1", false), nil), http.StatusServiceUnavailable)
	server.SetWorkspace(workspace)
	recorder = standAPIRequest(handler, http.MethodDelete, "/api/cc/cc-1", "", nil)
	requireStandAPIStatus(t, recorder, http.StatusOK)
	if event := <-events; event.Event != "cc_changed" {
		t.Fatalf("delete event = %q", event.Event)
	}
	if _, found, err := store.GetCC("cc-1"); err != nil || found {
		t.Fatalf("deleted cc: found=%v err=%v", found, err)
	}
	// 删的是接管 CC：对话立刻得到一条系统建的，回到它自己的 Stand
	if fresh, found, err := store.TakeoverCC("sub-1"); err != nil || !found || fresh.CreatedBy != CCCreatedBySystem || fresh.StandID != "stand-own-sub-1" {
		t.Fatalf("takeover after delete = %#v found=%v err=%v", fresh, found, err)
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodDelete, "/api/cc/missing", "", nil), http.StatusNotFound)
}

func TestCCAPIWriteAuthorization(t *testing.T) {
	server, _, _ := newStandAPIFixture(t, true)
	handler := server.Handler()
	headers := map[string]string{ProxySubscriptionHeader: "sub-1"}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, "/api/cc/cc-1", apiCCBody("cc-1", "stand-1", "sub-1", false), headers), http.StatusForbidden)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodDelete, "/api/cc/cc-1", "", headers), http.StatusForbidden)
}

func TestDeleteSubscriptionDeletesCC(t *testing.T) {
	server, store, _ := newStandAPIFixture(t, false)
	for _, rule := range []CCRule{
		{ID: "cc-delete", StandID: "stand-1", Folder: "工作", Source: CCSource{Kind: CCSourceConversation, Ref: "sub-1"}},
		{ID: "cc-keep", StandID: "stand-1", Folder: "工作", Source: CCSource{Kind: CCSourceConversation, Ref: "sub-other"}},
	} {
		if err := normalizeCC(&rule); err != nil {
			t.Fatal(err)
		}
		if _, err := store.PutCC(rule, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	recorder := standAPIRequest(server.Handler(), http.MethodDelete, "/api/subscriptions/sub-1", "", nil)
	requireStandAPIStatus(t, recorder, http.StatusOK)
	if _, found, err := store.GetCC("cc-delete"); err != nil || found {
		t.Fatalf("source cc remains: found=%v err=%v", found, err)
	}
	if _, found, err := store.GetCC("cc-keep"); err != nil || !found {
		t.Fatalf("unrelated cc deleted: found=%v err=%v", found, err)
	}
}

func TestActivityAPI(t *testing.T) {
	server, store, _ := newStandAPIFixture(t, false)
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	items := []*InboxItem{
		{ID: "item-old", SubscriptionID: "sub-1", StandID: "stand-1", CCID: "cc-1", Status: StatusSent, CreatedAt: base, UpdatedAt: base, ReplyDraft: "旧回复"},
		{ID: "item-new", SubscriptionID: "sub-1", StandID: "stand-2", CCID: "cc-2", Status: StatusDraft, CreatedAt: base, UpdatedAt: base.Add(2 * time.Minute), Message: platformapi.Message{ID: "message-1", Content: strings.Repeat("界", 81)}},
		{ID: "item-other", SubscriptionID: "sub-other", Status: StatusIgnored, CreatedAt: base, UpdatedAt: base.Add(time.Minute), Decision: &Decision{ReplyDraft: "其他订阅"}},
	}
	for _, item := range items {
		if err := store.UpsertItem(item); err != nil {
			t.Fatal(err)
		}
	}
	handler := server.Handler()
	recorder := standAPIRequest(handler, http.MethodGet, "/api/activity?subscription_id=sub-1", "", nil)
	requireStandAPIStatus(t, recorder, http.StatusOK)
	response := decodeStandAPIResponse[struct {
		Entries []activityEntry `json:"entries"`
	}](t, recorder)
	if len(response.Entries) != 2 || response.Entries[0].ItemID != "item-new" || response.Entries[1].Title != "旧回复" {
		t.Fatalf("activity entries = %#v", response.Entries)
	}
	if response.Entries[0].ID != "item-new" || response.Entries[0].StandID != "stand-2" || response.Entries[0].CCID != "cc-2" || len([]rune(response.Entries[0].Title)) != 80 || !response.Entries[0].At.Equal(base.Add(2*time.Minute)) {
		t.Fatalf("newest activity = %#v", response.Entries[0])
	}
	recorder = standAPIRequest(handler, http.MethodGet, "/api/activity?stand_id=stand-1&limit=1", "", nil)
	response = decodeStandAPIResponse[struct {
		Entries []activityEntry `json:"entries"`
	}](t, recorder)
	if len(response.Entries) != 1 || response.Entries[0].ItemID != "item-old" {
		t.Fatalf("filtered activity = %#v", response.Entries)
	}
	for _, query := range []string{"limit=0", "limit=nope"} {
		requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, "/api/activity?"+query, "", nil), http.StatusBadRequest)
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/activity", "", nil), http.StatusMethodNotAllowed)
}
