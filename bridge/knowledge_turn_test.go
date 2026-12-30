package bridge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
)

// knowledgeTurnFixture 让一个假 Agent 在真的一轮里调知识工具。
type knowledgeTurnFixture struct {
	*standChatFixture
	handler http.Handler
	mu      sync.Mutex
	turns   map[string]string // 轮次 → 凭证
}

func newKnowledgeTurnFixture(t *testing.T) *knowledgeTurnFixture {
	t.Helper()
	if _, err := tree.CheckGit(context.Background()); err != nil {
		t.Skipf("git: %v", err)
	}
	f := &knowledgeTurnFixture{standChatFixture: newStandChatFixture(t, true), turns: map[string]string{}}
	f.handler = f.server.Handler()
	f.engine.proxyTurnCapabilityForTest = func(itemID, capability string) {
		f.mu.Lock()
		f.turns[itemID] = capability
		f.mu.Unlock()
	}
	return f
}

type knowledgeCall func(op string, body map[string]any) (int, string)

// during 对 Stand 说一句话，在它处理的那一轮里执行 act。
func (f *knowledgeTurnFixture) during(t *testing.T, act func(call knowledgeCall, headers map[string]string)) *InboxItem {
	t.Helper()
	f.agent.mu.Lock()
	f.agent.behaviors = []stubBehavior{{respond: func(prompt string) string {
		itemID := extractTestItemID(prompt, f.engine)
		f.mu.Lock()
		headers := map[string]string{ProxySubscriptionHeader: standChatScopeID(f.stand.ID), ProxyTurnCapabilityHeader: f.turns[itemID]}
		f.mu.Unlock()
		act(func(op string, body map[string]any) (int, string) { return f.call(op, body, headers) }, headers)
		return "好了"
	}}}
	f.agent.mu.Unlock()
	return f.say(t, "处理一下", StatusPendingReply)
}

func (f *knowledgeTurnFixture) call(op string, body map[string]any, headers map[string]string) (int, string) {
	raw, _ := json.Marshal(body)
	rec := standAPIRequest(f.handler, http.MethodPost, "/api/internal/knowledge/"+op, string(raw), headers)
	var response struct{ Content, Error string }
	_ = json.Unmarshal(rec.Body.Bytes(), &response)
	return rec.Code, response.Content + response.Error
}

func (f *knowledgeTurnFixture) owner(t *testing.T, method, path, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	rec := standAPIRequest(f.handler, method, path, body, ownerOrigin)
	requireStandAPIStatus(t, rec, want)
	return rec
}

func (f *knowledgeTurnFixture) proposals(t *testing.T, itemID string) []tree.Proposal {
	t.Helper()
	rec := f.owner(t, http.MethodGet, "/api/knowledge/proposals?item_id="+itemID, "", http.StatusOK)
	return decodeStandAPIResponse[struct{ Proposals []tree.Proposal }](t, rec).Proposals
}

// 整条主链路：查资料 → 依据记在这一轮上 → 提修改建议 → 本人批准 → 下一轮查到新的。
func TestKnowledgeLoop(t *testing.T) {
	f := newKnowledgeTurnFixture(t)
	putTreeFile(t, f.handler, "评审/规则.md", "评审要两个人。")
	putTreeFile(t, f.handler, "资料/值班.md", "本周值班：小王")
	putTreeFile(t, f.handler, "评审/AGENTS.md", "工作指南里的值班")

	item := f.during(t, func(call knowledgeCall, _ map[string]string) {
		if code, text := call("list", nil); code != http.StatusOK || !strings.Contains(text, "评审/规则.md") || strings.Contains(text, "值班") || strings.Contains(text, "AGENTS") {
			t.Errorf("list = %d %s", code, text)
		}
		// 没指定给它的查不到，也读不到
		if code, text := call("search", map[string]any{"query": "值班"}); code != http.StatusOK || !strings.Contains(text, "没有搜到") {
			t.Errorf("search outside the scope = %d %s", code, text)
		}
		if code, _ := call("read", map[string]any{"path": "资料/值班.md"}); code != http.StatusNotFound {
			t.Errorf("read outside the scope = %d", code)
		}
		if code, text := call("read", map[string]any{"path": "规则"}); code != http.StatusOK || !strings.Contains(text, "评审要两个人。") {
			t.Errorf("read by title = %d %s", code, text)
		}
	})
	if len(item.KnowledgeReads) != 1 || item.KnowledgeReads[0].Path != "评审/规则.md" || item.KnowledgeReads[0].Commit == "" || item.KnowledgeReads[0].Partial {
		t.Fatalf("reads = %#v", item.KnowledgeReads)
	}

	// 本人把「资料」指定给它之后就能查。
	assigned := f.owner(t, http.MethodPut, "/api/stands/"+f.stand.ID+"/knowledge", `{"paths":["资料"]}`, http.StatusOK)
	if body := assigned.Body.String(); !strings.Contains(body, `"资料/值班.md"`) || !strings.Contains(body, `"folder":true`) || !strings.Contains(body, `"auto_send":false`) {
		t.Errorf("assigned = %s", body)
	}
	updated := "本周值班：小王\n\n小王请假时找小李。\n"
	item = f.during(t, func(call knowledgeCall, _ map[string]string) {
		propose := map[string]any{"path": "资料/值班.md", "content": updated, "reason": "补上请假时找谁"}
		if code, text := call("propose", propose); code != http.StatusConflict || !strings.Contains(text, "先用 read") {
			t.Errorf("propose before reading = %d %s", code, text)
		}
		if code, text := call("search", map[string]any{"query": "值班"}); code != http.StatusOK || !strings.Contains(text, "资料/值班.md") || !strings.Contains(text, "小王") {
			t.Errorf("search = %d %s", code, text)
		}
		call("read", map[string]any{"path": "资料/值班.md"})
		if code, text := call("propose", propose); code != http.StatusOK || !strings.Contains(text, "批准之前资料没有变") {
			t.Errorf("propose = %d %s", code, text)
		}
		if code, text := call("propose", map[string]any{"path": "资料/新人", "content": "欢迎", "reason": "新建"}); code != http.StatusOK || !strings.Contains(text, "资料/新人.md") {
			t.Errorf("propose a new document = %d %s", code, text)
		}
	})
	proposals := f.proposals(t, item.ID)
	if len(proposals) != 2 || len(item.KnowledgeProposals) != 2 || item.KnowledgeProposals[0] != proposals[1].ID {
		t.Fatalf("proposals = %#v", proposals)
	}
	if got := decodeStandAPIResponse[map[string]any](t, standAPIRequest(f.handler, http.MethodGet, "/api/tree/file?path="+url.QueryEscape("资料/值班.md"), "", nil)); got["content"] != "本周值班：小王" {
		t.Errorf("a proposal changed the document: %v", got["content"])
	}
	for _, p := range proposals {
		detail := f.owner(t, http.MethodGet, "/api/knowledge/proposals/"+p.ID, "", http.StatusOK).Body.String()
		if !strings.Contains(detail, p.Reason) || p.StandID != f.stand.ID {
			t.Errorf("detail = %s", detail)
		}
		decision := "approve"
		if p.Create {
			decision = "reject"
		}
		f.owner(t, http.MethodPost, "/api/knowledge/proposals/"+p.ID+"/decision", `{"decision":"`+decision+`"}`, http.StatusOK)
	}
	requireStandAPIStatus(t, standAPIRequest(f.handler, http.MethodGet, "/api/tree/file?path="+url.QueryEscape("资料/新人.md"), "", nil), http.StatusNotFound)

	// 审批时看到的依据还是当时读到的那一版，并提示后来改过。
	read := item.KnowledgeReads[0]
	snapshot := decodeStandAPIResponse[map[string]any](t, f.owner(t, http.MethodGet, "/api/knowledge/snapshot?commit_sha="+read.Commit+"&path="+url.QueryEscape(read.Path), "", http.StatusOK))
	if snapshot["content"] != "本周值班：小王" || snapshot["current"] != false || snapshot["exists"] != true {
		t.Errorf("snapshot = %#v", snapshot)
	}

	f.during(t, func(call knowledgeCall, _ map[string]string) {
		if code, text := call("read", map[string]any{"path": "资料/值班.md"}); code != http.StatusOK || !strings.Contains(text, "小李") {
			t.Errorf("read after approval = %d %s", code, text)
		}
	})
	if history := knowledgeHistory(t, f.handler, "资料/值班.md"); history.Versions[0].Author != tree.ActorStand || !strings.HasPrefix(history.Versions[0].Summary, "采纳建议") {
		t.Errorf("history = %#v", history.Versions[0])
	}
}

func TestKnowledgeToolsNeedALiveTurn(t *testing.T) {
	f := newKnowledgeTurnFixture(t)
	putTreeFile(t, f.handler, "评审/规则.md", "评审要两个人。")
	var old map[string]string
	item := f.during(t, func(call knowledgeCall, headers map[string]string) {
		old = headers
		call("read", map[string]any{"path": "评审/规则.md"})
		call("propose", map[string]any{"path": "评审/规则.md", "content": "一个人就行", "reason": "改"})
		// 自己批准自己、直接写正文、给自己加资料，都不行
		id := f.proposals(t, extractLiveItem(f))[0].ID
		for _, attempt := range [][3]string{
			{http.MethodPost, "/api/knowledge/proposals/" + id + "/decision", `{"decision":"approve"}`},
			{http.MethodPut, "/api/stands/" + f.stand.ID + "/knowledge", `{"paths":["评审"]}`},
			{http.MethodPut, "/api/tree/file?path=" + url.QueryEscape("评审/规则.md"), `{"content":"x"}`},
		} {
			requireStandAPIStatus(t, standAPIRequest(f.handler, attempt[0], attempt[1], attempt[2], headers), http.StatusForbidden)
		}
		for name, bad := range map[string]map[string]any{
			"no reason": {"path": "评审/规则.md", "content": "x"}, "no content": {"path": "评审/规则.md", "reason": "x"},
		} {
			if code, _ := call("propose", bad); code != http.StatusBadRequest {
				t.Errorf("%s = %d", name, code)
			}
		}
		for _, path := range []string{"别处/x.md", "评审/AGENTS.md", "评审/memory/x.md"} {
			if code, _ := call("propose", map[string]any{"path": path, "content": "x", "reason": "x"}); code != http.StatusForbidden {
				t.Errorf("propose %s = %d", path, code)
			}
		}
	})
	if len(f.proposals(t, item.ID)) != 1 {
		t.Error("the refused attempts left proposals behind")
	}
	for name, headers := range map[string]map[string]string{
		"finished turn": old, "no turn": nil,
		"forged": {ProxySubscriptionHeader: standChatScopeID(f.stand.ID), ProxyTurnCapabilityHeader: "x"},
	} {
		if code, _ := f.call("list", nil, headers); code != http.StatusForbidden {
			t.Errorf("%s = %d", name, code)
		}
	}
}

// extractLiveItem 返回正在处理的那一轮。
func extractLiveItem(f *knowledgeTurnFixture) string {
	for _, item := range f.store.ListInbox() {
		if item.Status == StatusProcessing {
			return item.ID
		}
	}
	return ""
}

func TestGlobalStandCannotWriteKnowledgeDirectly(t *testing.T) {
	server, handler := newKnowledgeFixture(t)
	agent := httptest.NewRequest(http.MethodPut, "/api/tree/file", nil)
	agent.Header.Set(ProxyTurnCapabilityHeader, "turn")
	owner := httptest.NewRequest(http.MethodPut, "/api/tree/file", nil)
	putTreeFile(t, handler, "资料/a.md", "x")
	if server.rejectDirectKnowledgeWrite(agent, "资料/a.md") == nil {
		t.Error("a stand can write a knowledge document directly")
	}
	for _, path := range []string{"AGENTS.md", "memory/a.md", "USER.md"} {
		if err := server.rejectDirectKnowledgeWrite(agent, path); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
	if err := server.rejectDirectKnowledgeWrite(owner, "资料/a.md"); err != nil {
		t.Error(err)
	}
}

// 所有对话可用：没指定给它也查得到；出处说得清是谁在哪改的。
func TestSharedKnowledgeAndOriginAPI(t *testing.T) {
	f := newKnowledgeTurnFixture(t)
	putTreeFile(t, f.handler, "公开/值班.md", "小王")
	shared := f.owner(t, http.MethodPut, "/api/knowledge/shared", `{"paths":["公开"]}`, http.StatusOK).Body.String()
	if !strings.Contains(shared, `"path":"公开","folder":true`) || !strings.Contains(shared, `"auto_send":`) {
		t.Errorf("shared = %s", shared)
	}
	if info := f.owner(t, http.MethodGet, "/api/stands/"+f.stand.ID+"/knowledge", "", http.StatusOK).Body.String(); !strings.Contains(info, `"refs":[],"shared":[{"path":"公开"`) {
		t.Errorf("stand knowledge = %s", info)
	}
	item := f.during(t, func(call knowledgeCall, headers map[string]string) {
		if code, text := call("read", map[string]any{"path": "值班"}); code != http.StatusOK || !strings.Contains(text, "小王") {
			t.Errorf("read = %d %s", code, text)
		}
		call("propose", map[string]any{"path": "公开/值班.md", "content": "小李", "reason": "换人了"})
		requireStandAPIStatus(t, standAPIRequest(f.handler, http.MethodPut, "/api/knowledge/shared", `{"paths":[]}`, headers), http.StatusForbidden)
	})
	f.owner(t, http.MethodPost, "/api/knowledge/proposals/"+item.KnowledgeProposals[0]+"/decision", `{"decision":"approve"}`, http.StatusOK)

	type change struct {
		Author   string
		Proposal *tree.Proposal
	}
	origin := decodeStandAPIResponse[struct{ Created, Updated change }](t, f.owner(t, http.MethodGet, "/api/knowledge/origin?path="+url.QueryEscape("公开/值班.md"), "", http.StatusOK))
	if origin.Created.Author != "owner" || origin.Updated.Proposal == nil || origin.Updated.Proposal.StandName != "评审" || origin.Updated.Proposal.Conversation != "" || origin.Updated.Proposal.Reason != "换人了" {
		t.Errorf("origin = %#v", origin)
	}
	changes := decodeStandAPIResponse[struct{ Changes map[string]change }](t, f.owner(t, http.MethodGet, "/api/knowledge/recent-changes", "", http.StatusOK))
	if changes.Changes["公开/值班.md"].Author != "stand" {
		t.Errorf("changes = %#v", changes)
	}
	if body := f.owner(t, http.MethodGet, "/api/knowledge/origin?path=AGENTS.md", "", http.StatusOK).Body.String(); !strings.Contains(body, `"created":null`) {
		t.Errorf("origin of AGENTS.md = %s", body)
	}
}

// 几份同名的：要求写完整路径，不能当成没有而另建一份；路径里的 .. 也不能洗掉再用。
func TestProposeDoesNotGuessThePath(t *testing.T) {
	f := newKnowledgeTurnFixture(t)
	putTreeFile(t, f.handler, "公开/甲/发布流程.md", "甲")
	putTreeFile(t, f.handler, "公开/乙/发布流程.md", "乙")
	f.owner(t, http.MethodPut, "/api/knowledge/shared", `{"paths":["公开"]}`, http.StatusOK)
	item := f.during(t, func(call knowledgeCall, _ map[string]string) {
		propose := func(path string) (int, string) {
			return call("propose", map[string]any{"path": path, "content": "新的", "reason": "改一下"})
		}
		if code, text := propose("发布流程"); code != http.StatusConflict || !strings.Contains(text, "公开/甲/发布流程.md") {
			t.Errorf("ambiguous name = %d %s", code, text)
		}
		if code, text := propose("公开/../别处.md"); code != http.StatusBadRequest {
			t.Errorf("path with .. = %d %s", code, text)
		}
		if code, text := propose(" ../公开/别处.md"); code != http.StatusBadRequest {
			t.Errorf("leading-space path with .. = %d %s", code, text)
		}
		if code, text := propose("公开/新的.md"); code != http.StatusOK {
			t.Errorf("a new document = %d %s", code, text)
		}
	})
	if len(item.KnowledgeProposals) != 1 {
		t.Errorf("proposals = %v", item.KnowledgeProposals)
	}
}

func TestReadableLines(t *testing.T) {
	long := strings.Repeat(strings.Repeat("字", 999)+"\n", 50)
	_, first, last, total := readableLines(long, 0)
	if first != 1 || last != 20 || total != 50 {
		t.Errorf("first page = %d-%d/%d", first, last, total)
	}
	if text, first, last, _ := readableLines(long, 41); first != 41 || last != 50 || strings.Count(text, "\n") != 9 {
		t.Errorf("last page = %d-%d", first, last)
	}
	if _, first, last, _ := readableLines(strings.Repeat("字", knowledgeReadRunes*2), 1); first != 1 || last != 1 {
		t.Errorf("one huge line = %d-%d", first, last)
	}
	if text, first, last, total := readableLines("", 9); text != "" || first != 1 || last != 1 || total != 1 {
		t.Errorf("empty = %q %d %d %d", text, first, last, total)
	}
}

func TestStandKnowledgeWarnsAboutAutomaticSending(t *testing.T) {
	f := newKnowledgeTurnFixture(t)
	rule := CCRule{ID: "cc-auto", StandID: f.stand.ID, Folder: "事项", State: CCStateActive, Source: CCSource{Kind: CCSourceConversation, Ref: "sub-self"},
		Boundary: &CCBoundary{SendPolicy: dingconfig.SendPolicyAuto}}
	if _, err := f.store.PutCC(rule, time.Now()); err != nil {
		t.Fatal(err)
	}
	if body := f.owner(t, http.MethodGet, "/api/stands/"+f.stand.ID+"/knowledge", "", http.StatusOK).Body.String(); !strings.Contains(body, `"auto_send":true`) {
		t.Errorf("body = %s", body)
	}
	f.owner(t, http.MethodPut, "/api/stands/"+f.stand.ID+"/knowledge", `{"paths":["没有"]}`, http.StatusNotFound)
	f.owner(t, http.MethodGet, "/api/stands/stand_nope/knowledge", "", http.StatusNotFound)
}
