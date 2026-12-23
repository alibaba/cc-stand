package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
)

// ownerOrigin 让测试请求像控制台页面发的（同源）：有 Agent 在跑时，只有本人的请求过得了权限检查。
var ownerOrigin = map[string]string{"Origin": "http://example.com"}

type standChatFixture struct {
	server   *Server
	engine   *Engine
	store    *Store
	ws       tree.Workspace
	dir      string
	stand    tree.Stand
	self     *stubAgent // 「我自己」对话（根 Stand）用的 Agent
	agent    *stubAgent // 被聊的那个 Stand 用的 Agent
	captured *capturedAgentOptions
	dwsCalls string
	types    [2]string
}

// newStandChatFixture 起一个接着真实 workspace 的 server：一个「我自己」对话（发送策略是 auto，
// 接管 CC 交给根 Stand），一个叫「评审」的 Stand 用它自己的 Agent。withSelf 为 false 时没有「我自己」。
func newStandChatFixture(t *testing.T, withSelf bool) *standChatFixture {
	t.Helper()
	f := &standChatFixture{dir: t.TempDir(), self: &stubAgent{}, agent: &stubAgent{}, captured: &capturedAgentOptions{}}
	f.dwsCalls = filepath.Join(t.TempDir(), "dws-calls.log")
	f.types = [2]string{fmt.Sprintf("stub-chat-self-%d", time.Now().UnixNano()), fmt.Sprintf("stub-chat-stand-%d", time.Now().UnixNano())}
	registerTestAgent(t, f.types[0], func(map[string]any) (agentruntime.Agent, error) { return f.self, nil })
	registerTestAgent(t, f.types[1], func(opts map[string]any) (agentruntime.Agent, error) {
		f.captured.mu.Lock()
		f.captured.opts = append(f.captured.opts, opts)
		f.captured.mu.Unlock()
		return f.agent, nil
	})
	ws, err := tree.New(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	f.ws = ws
	if f.stand, err = ws.CreateStand("", "评审", "# 评审\n\n只看评审相关的事。"); err != nil {
		t.Fatal(err)
	}
	if f.stand, err = ws.UpdateStand(f.stand.ID, tree.StandPatch{ProxyAgent: &f.types[1]}); err != nil {
		t.Fatal(err)
	}
	f.start(t, withSelf)
	return f
}

// start 起（或重起）server；库和 workspace 都在 f.dir 里，重起后还在。
func (f *standChatFixture) start(t *testing.T, withSelf bool) {
	t.Helper()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = f.dir
	cfg.Agents = map[string]dingconfig.AgentConfig{"subscription_proxy": {Type: f.types[0]}, "execution": {Type: f.types[0]}}
	cfg.Platforms = map[string]dingconfig.PlatformConfig{"dingtalkdws": {
		Type: "dingtalkdws", Options: map[string]any{"discover_profiles": false, "dws_bin": fakeDWSBinRecordingCalls(t, f.dwsCalls)},
	}}
	if withSelf {
		self := ccTestSubscription("sub-self", "我自己", "user")
		self.OwnerName, self.SendPolicy, self.TriggerScope = "我", dingconfig.SendPolicyAuto, dingconfig.TriggerScopeAll
		self.Source.TargetOpenID = "open-self"
		cfg.Subscriptions = []dingconfig.SubscriptionConfig{self}
	}
	cfg.ApplyDefaults()
	store, err := NewStore(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(cfg, store)
	engine.SetBatchWindow(20 * time.Millisecond)
	server := mustNewServer(t, "", cfg, engine)
	f.server, f.engine, f.store = server, engine, store
	t.Cleanup(func() { f.stop(server, engine, store) })
}

func (f *standChatFixture) stop(server *Server, engine *Engine, store *Store) {
	drainEngine(engine)
	server.Close()
	_ = store.Close()
}

func (f *standChatFixture) restart(t *testing.T, withSelf bool) {
	t.Helper()
	f.stop(f.server, f.engine, f.store)
	f.start(t, withSelf)
}

func (f *standChatFixture) chatPath(suffix string) string {
	return "/api/stands/" + f.stand.ID + "/chat" + suffix
}

type standChatResponse struct {
	SessionID string       `json:"session_id"`
	StartedAt string       `json:"started_at"`
	Items     []*InboxItem `json:"items"`
}

func (f *standChatFixture) get(t *testing.T) standChatResponse {
	t.Helper()
	rec := standAPIRequest(f.server.Handler(), http.MethodGet, f.chatPath(""), "", nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"items":[`) {
		t.Fatalf("items must always be an array: %s", rec.Body.String())
	}
	chat := decodeStandAPIResponse[standChatResponse](t, rec)
	if _, err := time.Parse(time.RFC3339, chat.StartedAt); err != nil || chat.SessionID == "" {
		t.Fatalf("chat session = %q started %q (%v)", chat.SessionID, chat.StartedAt, err)
	}
	return chat
}

// say 对 Stand 说一句，等这一轮到 want 状态再返回。
func (f *standChatFixture) say(t *testing.T, content string, want InboxStatus) *InboxItem {
	t.Helper()
	rec := standAPIRequest(f.server.Handler(), http.MethodPost, f.chatPath(""), `{"content":`+fmt.Sprintf("%q", content)+`}`, ownerOrigin)
	requireStandAPIStatus(t, rec, http.StatusOK)
	created := decodeStandAPIResponse[InboxItem](t, rec)
	return f.waitItem(t, created.ID, want)
}

func (f *standChatFixture) waitItem(t *testing.T, id string, want InboxStatus) *InboxItem {
	t.Helper()
	waitFor(t, roundTestTimeout, func() bool {
		item := f.store.ItemSnapshot(id)
		return item != nil && item.Status == want
	}, fmt.Sprintf("round %s to reach %s", id, want))
	// 轮次收尾（记缓存会话、往工作子目录写一行）在状态落定之后
	drainEngine(f.engine)
	return f.store.ItemSnapshot(id)
}

func (f *standChatFixture) dwsSends(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(f.dwsCalls)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Count(string(data), "chat message send")
}

func answering(text string) []stubBehavior {
	return []stubBehavior{{respond: func(string) string { return text }}}
}

// 对一个 Stand 说话：这一轮由那个 Stand 处理（它的 Agent、它底下的「对话」目录、它的 AGENTS.md），
// 记在当前会话上；不动「我自己」对话的接管 CC，不进它的时间线，也不算进 CC 列表和 Stand 的 CC 数。
func TestStandChatRoundRunsInTheStand(t *testing.T) {
	f := newStandChatFixture(t, true)
	f.agent.behaviors = answering("Stand 的答复")
	f.self.behaviors = answering("自己的答复")
	handler := f.server.Handler()
	ccID := standChatCCID(f.stand.ID)
	takeover := mustTakeoverCC(t, f.store, "sub-self")
	realDir, _ := filepath.EvalSymlinks(f.dir)
	workDir := filepath.Join(realDir, "workspace", "评审", standChatFolder)

	// 没聊过：有会话、没有轮次；对话 CC 和「对话」目录到第一次说话才建
	chat := f.get(t)
	if len(chat.Items) != 0 || f.get(t).SessionID != chat.SessionID {
		t.Fatalf("first read = %+v", chat)
	}
	if _, found, _ := f.store.GetCC(ccID); found {
		t.Fatal("reading the chat created its cc")
	}
	if _, err := os.Stat(workDir); !os.IsNotExist(err) {
		t.Fatalf("reading the chat created the work folder: %v", err)
	}

	var seen sync.Map
	events := make(chan sseMessage, 256)
	f.server.clientsMu.Lock()
	f.server.clients[events] = true
	f.server.clientsMu.Unlock()
	go func() {
		for event := range events {
			if item, ok := event.Data.(*InboxItem); ok && item.ChatSession != "" {
				seen.Store(event.Event, true)
			}
		}
	}()
	t.Cleanup(func() {
		f.server.clientsMu.Lock()
		delete(f.server.clients, events)
		f.server.clientsMu.Unlock()
		close(events)
	})

	item := f.say(t, "帮我看看这个方案", StatusPendingReply)
	if item.StandID != f.stand.ID || item.CCID != ccID || item.CCID == takeover.ID || !item.ConsoleOrigin || !item.CCStacked ||
		item.ChatSession != chat.SessionID || item.SubscriptionID != standChatScopeID(f.stand.ID) || item.SendPolicy != dingconfig.SendPolicyApproval ||
		item.ReplyDraft != "Stand 的答复" || len(item.AllMessages()) != 0 {
		t.Fatalf("chat round = %+v", item)
	}
	for _, event := range []string{"inbox_created", "inbox_updated"} {
		if _, ok := seen.Load(event); !ok {
			t.Fatalf("chat round did not broadcast %s", event)
		}
	}
	if f.agent.promptCount() != 1 || f.self.promptCount() != 0 {
		t.Fatalf("prompts: stand %d self %d", f.agent.promptCount(), f.self.promptCount())
	}
	opts := f.captured.last()
	if opts["work_dir"] != workDir {
		t.Fatalf("work_dir = %v, want %s", opts["work_dir"], workDir)
	}
	system, _ := opts["system_prompt"].(string)
	for _, want := range []string{"Stand：评审", "只看评审相关的事", "直接和 Stand「评审」说话", workDir} {
		if !strings.Contains(system, want) {
			t.Fatalf("system prompt missing %q", want)
		}
	}
	if strings.Contains(system, "全局助手能力") || !strings.Contains(system, "| Control role | `standard` |") {
		t.Fatal("chat round inherited the self conversation's global role")
	}
	if first := f.agent.prompts[0]; !strings.Contains(first, "帮我看看这个方案") || !strings.Contains(first, "cc_work_dir") {
		t.Fatalf("first prompt should carry the instruction and the cold start context:\n%s", first)
	}
	if _, err := os.Stat(filepath.Join(workDir, "MEMORY.md")); err != nil {
		t.Fatalf("chat folder MEMORY.md: %v", err)
	}
	if log := mustReadFile(t, filepath.Join(workDir, "memory", naturalDate(time.Now())+".md")); !strings.Contains(log, "本人：帮我看看这个方案") || !strings.Contains(log, "回复：Stand 的答复") {
		t.Fatalf("round log = %q", log)
	}
	if got := f.get(t); got.SessionID != chat.SessionID || len(got.Items) != 1 || got.Items[0].ID != item.ID {
		t.Fatalf("chat after one round = %+v", got)
	}

	if last := f.server.subscriptionLastActiveAt("sub-self"); !last.IsZero() {
		t.Fatalf("a chat round counted as activity of the self conversation: %v", last)
	}

	// 「我自己」对话照旧：接管 CC 没变，补齐动作无事可做；控制台给它发的指令不带 chat_session
	if after := mustTakeoverCC(t, f.store, "sub-self"); after.ID != takeover.ID || after.StandID != tree.RootID {
		t.Fatalf("takeover changed: %+v", after)
	}
	self, _ := f.engine.rawSubscription("sub-self")
	if changed, err := f.engine.ensureConversationCC(self, ccSeedSubscription); err != nil || changed {
		t.Fatalf("ensure after a chat = %v, %v; want no change", changed, err)
	}
	rec := standAPIRequest(handler, http.MethodPost, "/api/subscriptions/sub-self/agent", `{"content":"今天有什么事"}`, ownerOrigin)
	requireStandAPIStatus(t, rec, http.StatusOK)
	console := f.waitItem(t, decodeStandAPIResponse[InboxItem](t, rec).ID, StatusPendingReply)
	if console.ChatSession != "" || console.CCID != takeover.ID || f.self.promptCount() != 1 {
		t.Fatalf("console round = cc %q chat %q, self prompts %d", console.CCID, console.ChatSession, f.self.promptCount())
	}

	// 时间线里只有它自己的轮次；处理记录和 Stand 的动态里有对话轮次
	rec = standAPIRequest(handler, http.MethodGet, "/api/subscriptions/sub-self/messages", "", nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	timeline := decodeStandAPIResponse[struct {
		Pending []*InboxItem `json:"pending"`
	}](t, rec)
	if len(timeline.Pending) != 1 || timeline.Pending[0].ID != console.ID {
		t.Fatalf("self timeline pending = %+v", timeline.Pending)
	}
	rec = standAPIRequest(handler, http.MethodGet, "/api/inbox", "", nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	inbox := map[string]string{}
	for _, listed := range decodeStandAPIResponse[[]*InboxItem](t, rec) {
		inbox[listed.ID] = listed.ChatSession
	}
	if len(inbox) != 2 || inbox[item.ID] != chat.SessionID || inbox[console.ID] != "" {
		t.Fatalf("inbox chat sessions = %v", inbox)
	}
	rec = standAPIRequest(handler, http.MethodGet, "/api/activity?stand_id="+f.stand.ID, "", nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), item.ID) {
		t.Fatalf("stand activity = %s", rec.Body.String())
	}

	// 对话 CC 是内部的：默认不列出、不计数，也不能经 /api/cc 改或删
	listCC := func(query string) []CCRule {
		rec := standAPIRequest(handler, http.MethodGet, "/api/cc"+query, "", nil)
		requireStandAPIStatus(t, rec, http.StatusOK)
		return decodeStandAPIResponse[struct {
			CC []CCRule `json:"cc"`
		}](t, rec).CC
	}
	if all := listCC(""); len(all) != 1 || all[0].ID != takeover.ID {
		t.Fatalf("GET /api/cc = %+v", all)
	}
	if byStand := listCC("?stand_id=" + f.stand.ID); len(byStand) != 0 {
		t.Fatalf("GET /api/cc?stand_id = %+v", byStand)
	}
	if chats := listCC("?source_kind=chat"); len(chats) != 1 || chats[0].ID != ccID || chats[0].Source.Ref != f.stand.ID || chats[0].Takeover {
		t.Fatalf("GET /api/cc?source_kind=chat = %+v", chats)
	}
	rec = standAPIRequest(handler, http.MethodGet, "/api/stands", "", nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	for _, stand := range decodeStandAPIResponse[struct {
		Stands []standView `json:"stands"`
	}](t, rec).Stands {
		if want := map[string]int{tree.RootID: 1}[stand.ID]; stand.ID != mustOwnStand(t, f.ws, "sub-self").ID && stand.CCCount != want {
			t.Fatalf("cc_count of %s = %d, want %d", stand.Name, stand.CCCount, want)
		}
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, "/api/cc/"+ccID, apiCCBody(ccID, f.stand.ID, "sub-self", false), nil), http.StatusConflict)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodDelete, "/api/cc/"+ccID, "", nil), http.StatusConflict)
	if rule, found, _ := f.store.GetCC(ccID); !found || rule.Source.Kind != CCSourceChat {
		t.Fatalf("chat cc after rejected writes = %+v found=%v", rule, found)
	}
}

// 新开会话：之前的轮次不再属于当前对话（但还在处理记录里），Agent 的缓存会话丢掉，下一轮冷启动。
func TestStandChatNewSessionStartsCold(t *testing.T) {
	f := newStandChatFixture(t, true)
	f.agent.behaviors = answering("好的")
	ccID := standChatCCID(f.stand.ID)
	first := f.say(t, "第一句", StatusPendingReply)
	second := f.say(t, "第二句", StatusPendingReply)
	chat := f.get(t)
	if len(chat.Items) != 2 || chat.Items[0].ID != first.ID || chat.Items[1].ID != second.ID {
		t.Fatalf("current session should list both rounds oldest first: %+v", chat.Items)
	}
	// 同一个会话里接着聊：第二轮不是冷启动
	if starts := f.agent.startedSessionIDs(); len(starts) == 0 || starts[0] != "" || strings.Contains(f.agent.prompts[1], "cc_work_dir") {
		t.Fatalf("second round should continue the cached session: starts %q", starts)
	}
	startsBefore := len(f.agent.startedSessionIDs())
	if _, found, err := f.store.GetCCSession(ccID); err != nil || !found {
		t.Fatalf("cached session not recorded: found=%v err=%v", found, err)
	}

	rec := standAPIRequest(f.server.Handler(), http.MethodPost, f.chatPath("/new"), "", ownerOrigin)
	requireStandAPIStatus(t, rec, http.StatusOK)
	if strings.Contains(rec.Body.String(), "items") {
		t.Fatalf("new session response = %s", rec.Body.String())
	}
	fresh := decodeStandAPIResponse[standChatResponse](t, rec)
	if fresh.SessionID == "" || fresh.SessionID == chat.SessionID || fresh.StartedAt == "" {
		t.Fatalf("new session = %+v, old %q", fresh, chat.SessionID)
	}
	if got := f.get(t); got.SessionID != fresh.SessionID || got.StartedAt != fresh.StartedAt || len(got.Items) != 0 {
		t.Fatalf("chat right after a new session = %+v", got)
	}
	if _, found, _ := f.store.GetCCSession(ccID); found {
		t.Fatal("new session kept the cached session record")
	}
	for _, old := range []*InboxItem{first, second} {
		if kept := f.store.ItemSnapshot(old.ID); kept == nil || kept.ChatSession != chat.SessionID {
			t.Fatalf("old round %s = %+v", old.ID, kept)
		}
	}

	third := f.say(t, "第三句", StatusPendingReply)
	starts := f.agent.startedSessionIDs()
	if len(starts) != startsBefore+1 || starts[len(starts)-1] != "" {
		t.Fatalf("round after a new session must start a cold agent session: starts %q (had %d)", starts, startsBefore)
	}
	// 冷启动只从文件接续：「对话」目录里的 MEMORY.md 和当天记录（每轮一行）还在
	if prompt := f.agent.prompts[2]; !strings.Contains(prompt, "cc_work_dir") || !strings.Contains(prompt, "本人：第二句") {
		t.Fatalf("round after a new session should be a cold start from the chat folder:\n%s", prompt)
	}
	if got := f.get(t); len(got.Items) != 1 || got.Items[0].ID != third.ID || third.ChatSession != fresh.SessionID {
		t.Fatalf("new session rounds = %+v", got.Items)
	}
	rec = standAPIRequest(f.server.Handler(), http.MethodGet, "/api/inbox", "", nil)
	if listed := decodeStandAPIResponse[[]*InboxItem](t, rec); len(listed) != 3 {
		t.Fatalf("old rounds should stay in the processing records: %d", len(listed))
	}
}

// 这一轮还在跑：新开会话返回 409，再说一句则排在后面；只有本人能说话和新开会话。
func TestStandChatBusyAndAuthorization(t *testing.T) {
	f := newStandChatFixture(t, true)
	release := make(chan struct{})
	f.agent.behaviors = []stubBehavior{
		{respond: func(string) string { <-release; return "第一轮答复" }},
		{respond: func(string) string { return "第二轮答复" }},
	}
	handler := f.server.Handler()
	asAgent := map[string]string{ProxySubscriptionHeader: "sub-self"}
	// 空闲时 Agent 带着自己的身份来也不行
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, f.chatPath(""), `{"content":"x"}`, asAgent), http.StatusForbidden)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, f.chatPath("/new"), "", asAgent), http.StatusForbidden)

	session := f.get(t).SessionID
	rec := standAPIRequest(handler, http.MethodPost, f.chatPath(""), `{"content":"第一句"}`, ownerOrigin)
	requireStandAPIStatus(t, rec, http.StatusOK)
	first := decodeStandAPIResponse[InboxItem](t, rec)
	waitFor(t, roundTestTimeout, func() bool { return f.agent.promptCount() == 1 }, "first chat round to reach the agent")

	rec = standAPIRequest(handler, http.MethodPost, f.chatPath("/new"), "", ownerOrigin)
	requireStandAPIStatus(t, rec, http.StatusConflict)
	if message := decodeStandAPIResponse[map[string]string](t, rec)["error"]; message != ErrStandChatBusy.Error() {
		t.Fatalf("busy error = %q", message)
	}
	if f.get(t).SessionID != session {
		t.Fatal("rejected new session still rotated the chat")
	}
	// 有 Agent 在跑时，不带本人凭据的请求（Agent 省掉自己的身份头）过不去
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, f.chatPath(""), `{"content":"x"}`, nil), http.StatusForbidden)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, f.chatPath("/new"), "", nil), http.StatusForbidden)

	rec = standAPIRequest(handler, http.MethodPost, f.chatPath(""), `{"content":"第二句"}`, ownerOrigin)
	requireStandAPIStatus(t, rec, http.StatusOK)
	second := decodeStandAPIResponse[InboxItem](t, rec)
	time.Sleep(100 * time.Millisecond)
	if queued := f.store.ItemSnapshot(second.ID); queued.Status != StatusQueued || f.agent.promptCount() != 1 {
		t.Fatalf("second round while busy = %s, prompts %d; want queued behind the first", queued.Status, f.agent.promptCount())
	}
	if items := f.get(t).Items; len(items) != 2 || items[0].ID != first.ID || items[1].ID != second.ID {
		t.Fatalf("chat while busy = %+v", items)
	}

	// 这时「我自己」对话来了消息：不并进对话轮次，由「我自己」的接管 CC 在它自己的队列上处理
	self, _ := f.engine.rawSubscription("sub-self")
	f.engine.EnqueueMessage(self, testMessage("m-self", "记一下明天开会"))
	time.Sleep(100 * time.Millisecond)

	close(release)
	if done := f.waitItem(t, first.ID, StatusPendingReply); done.ReplyDraft != "第一轮答复" || len(done.AllMessages()) != 0 {
		t.Fatalf("first round = %+v", done)
	}
	if done := f.waitItem(t, second.ID, StatusPendingReply); done.ReplyDraft != "第二轮答复" || done.ChatSession != session || len(done.AllMessages()) != 0 {
		t.Fatalf("second round = %+v", done)
	}
	waitFor(t, roundTestTimeout, func() bool { return f.self.promptCount() == 1 }, "the self conversation message to reach its own agent")
	drainEngine(f.engine)
	if f.agent.promptCount() != 2 || !strings.Contains(f.self.prompts[0], "记一下明天开会") || !f.store.MessageInInbox("sub-self", "m-self") {
		t.Fatalf("self conversation message: stand prompts %d, self prompts %d", f.agent.promptCount(), f.self.promptCount())
	}
	if items := f.get(t).Items; len(items) != 2 {
		t.Fatalf("self conversation round showed up in the chat: %+v", items)
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, f.chatPath("/new"), "", ownerOrigin), http.StatusOK)
}

// 各种聊不了的情况：Stand 不存在 404；没接 workspace 503。没有「我自己」对话（没连任何消息平台）不算：
// Stand 的对话是独立的范围，照样能说、能得到答复。
func TestStandChatUnavailable(t *testing.T) {
	f := newStandChatFixture(t, false)
	handler := f.server.Handler()
	for _, request := range [][2]string{{http.MethodGet, "/chat"}, {http.MethodPost, "/chat"}, {http.MethodPost, "/chat/new"}} {
		rec := standAPIRequest(handler, request[0], "/api/stands/missing"+request[1], `{"content":"在吗"}`, ownerOrigin)
		requireStandAPIStatus(t, rec, http.StatusNotFound)
		if message := decodeStandAPIResponse[map[string]string](t, rec)["error"]; message != "stand not found" {
			t.Fatalf("%s %s error = %q", request[0], request[1], message)
		}
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPut, f.chatPath(""), "", nil), http.StatusMethodNotAllowed)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, f.chatPath("/new"), "", nil), http.StatusMethodNotAllowed)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, f.chatPath("/other"), "", nil), http.StatusNotFound)

	// 没有「我自己」对话：这一轮记在 Stand 对话自己的范围上，由这个 Stand 的 Agent 处理
	f.agent.behaviors = answering("在的")
	chat := f.get(t)
	rec := standAPIRequest(handler, http.MethodPost, f.chatPath(""), `{"content":"在吗"}`, ownerOrigin)
	requireStandAPIStatus(t, rec, http.StatusOK)
	said := decodeStandAPIResponse[InboxItem](t, rec)
	if said.SubscriptionID != standChatScopeID(f.stand.ID) || said.ChatSession != chat.SessionID || said.StandID != f.stand.ID {
		t.Fatalf("chat round without a self conversation = %+v", said)
	}
	if done := f.waitItem(t, said.ID, StatusPendingReply); done.ReplyDraft != "在的" {
		t.Fatalf("chat round without a self conversation ended as %+v", done)
	}
	drainEngine(f.engine)
	if f.agent.promptCount() != 1 || f.self.promptCount() != 0 {
		t.Fatalf("prompts: stand %d, default agent %d; want the stand's own agent", f.agent.promptCount(), f.self.promptCount())
	}
	rec = standAPIRequest(handler, http.MethodPost, f.chatPath("/new"), "", ownerOrigin)
	requireStandAPIStatus(t, rec, http.StatusOK)
	if fresh := decodeStandAPIResponse[standChatResponse](t, rec); fresh.SessionID == chat.SessionID || f.get(t).SessionID != fresh.SessionID {
		t.Fatalf("new session without a self conversation = %+v", fresh)
	}

	f.server.SetWorkspace(nil)
	for _, request := range [][2]string{{http.MethodGet, ""}, {http.MethodPost, ""}, {http.MethodPost, "/new"}} {
		rec := standAPIRequest(handler, request[0], f.chatPath(request[1]), `{"content":"在吗"}`, ownerOrigin)
		requireStandAPIStatus(t, rec, http.StatusServiceUnavailable)
		if message := decodeStandAPIResponse[map[string]string](t, rec)["error"]; message != "workspace unavailable" {
			t.Fatalf("%s chat%s error = %q", request[0], request[1], message)
		}
	}
}

// 请求体和控制台给对话发指令的一样：空内容 400，可以带图片。
func TestStandChatAcceptsConsoleSubmission(t *testing.T) {
	f := newStandChatFixture(t, true)
	f.agent.behaviors = answering("看到了")
	handler := f.server.Handler()
	for _, body := range []string{`{"content":"  "}`, `{`, `{"content":"x","extra":1}`} {
		requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, f.chatPath(""), body, ownerOrigin), http.StatusBadRequest)
	}
	if uploadedFileCount(t, f.dir) != 0 || len(f.store.ListInbox()) != 0 {
		t.Fatal("rejected submissions left files or rounds behind")
	}
	request := consoleUploadRequest(t, f.chatPath(""), "看这张图", consoleTestImage(t))
	request.Header.Set("Origin", ownerOrigin["Origin"])
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, request)
	requireStandAPIStatus(t, rec, http.StatusOK)
	item := f.waitItem(t, decodeStandAPIResponse[InboxItem](t, rec).ID, StatusPendingReply)
	if len(item.Instructions) != 1 || item.Instructions[0].Content != "看这张图" || len(item.Instructions[0].Attachments) != 1 || item.ChatSession == "" {
		t.Fatalf("chat round with an image = %+v", item.Instructions)
	}
	f.agent.mu.Lock()
	images := append([]int(nil), f.agent.imageLens...)
	f.agent.mu.Unlock()
	if len(images) != 1 || images[0] != 1 {
		t.Fatalf("agent images = %v", images)
	}
}

// 对话里说的话不会自己发出去：「我自己」对话是 auto，同一个 Agent 动作在它那里直接发，在 Stand 对话里
// 只落成草稿，本人批准后才发；对话里的 Agent 也没有替本人批准的权限。
func TestStandChatCannotAutoSend(t *testing.T) {
	f := newStandChatFixture(t, true)
	handler := f.server.Handler()
	var capMu sync.Mutex
	capabilities := map[string]string{}
	f.engine.proxyTurnCapabilityForTest = func(itemID, capability string) {
		capMu.Lock()
		capabilities[itemID] = capability
		capMu.Unlock()
	}
	// 两个 Agent 做同样的事：先以自己这一轮的身份去批准，再提交一条回复
	approveStatus := map[string]int{}
	replyThenApprove := func(text string) []stubBehavior {
		return []stubBehavior{{respond: func(prompt string) string {
			itemID := extractTestItemID(prompt, f.engine)
			capMu.Lock()
			capability := capabilities[itemID]
			capMu.Unlock()
			rec := standAPIRequest(handler, http.MethodPost, "/api/inbox/"+itemID+"/approve", "", map[string]string{
				ProxySubscriptionHeader: "sub-self", ProxyTurnCapabilityHeader: capability,
			})
			capMu.Lock()
			approveStatus[itemID] = rec.Code
			capMu.Unlock()
			_, _ = f.engine.InternalReply(context.Background(), itemID, text, false, nil)
			return "已处理"
		}}}
	}
	f.self.behaviors = replyThenApprove("自己对话里发的")
	f.agent.behaviors = replyThenApprove("Stand 想发的")

	// 对照：「我自己」对话的控制台轮次，auto 直接发，Agent 有全局管理权限
	rec := standAPIRequest(handler, http.MethodPost, "/api/subscriptions/sub-self/agent", `{"content":"给我自己发一条"}`, ownerOrigin)
	requireStandAPIStatus(t, rec, http.StatusOK)
	console := f.waitItem(t, decodeStandAPIResponse[InboxItem](t, rec).ID, StatusSent)
	if f.dwsSends(t) != 1 || approveStatus[console.ID] == http.StatusForbidden {
		t.Fatalf("control: self conversation round sends %d, approve status %d", f.dwsSends(t), approveStatus[console.ID])
	}

	item := f.say(t, "把结论发给我", StatusDraft)
	if item.ReplyDraft != "Stand 想发的" || item.SentAt != nil || item.ActionPlan == nil || item.ActionPlanApproved || f.dwsSends(t) != 1 {
		t.Fatalf("chat round must stop at a draft: %+v, sends %d", item, f.dwsSends(t))
	}
	if approveStatus[item.ID] != http.StatusForbidden {
		t.Fatalf("chat agent approving its own round = %d, want 403", approveStatus[item.ID])
	}
	if live, _ := f.engine.subscriptionForItem(item); live.SendPolicy != dingconfig.SendPolicyApproval || live.IsGlobalAgent() {
		t.Fatalf("chat round config = policy %q global %v", live.SendPolicy, live.IsGlobalAgent())
	}
	if strings.Contains(f.agent.prompts[0], "自己对话里发的") {
		t.Fatalf("chat round saw what the self conversation sent:\n%s", f.agent.prompts[0])
	}
	// 按「我自己」对话清理待处理的，不带上对话里的草稿
	rec = standAPIRequest(handler, http.MethodPost, "/api/subscriptions/sub-self/dismiss-all", "", ownerOrigin)
	requireStandAPIStatus(t, rec, http.StatusOK)
	if dismissed := decodeStandAPIResponse[map[string]int](t, rec)["dismissed"]; dismissed != 0 || f.store.ItemSnapshot(item.ID).Status != StatusDraft {
		t.Fatalf("dismissing the self conversation touched the chat draft: dismissed %d", dismissed)
	}
	// 没批准就执行：不发；续接发送（要求 auto/always）：拒绝
	_ = f.engine.ExecuteActionPlan(context.Background(), item.ID)
	if _, err := f.engine.InternalTurnReply(context.Background(), item.ID, "再来一条", false, false, nil, false, "", true); err == nil {
		t.Fatal("chat round accepted a continued (auto) reply")
	}
	if got := f.store.ItemSnapshot(item.ID); got.Status != StatusDraft || got.SentAt != nil || f.dwsSends(t) != 1 {
		t.Fatalf("unapproved chat draft was sent: status %s, sends %d", got.Status, f.dwsSends(t))
	}

	// 本人批准之后才发
	approve := `{"plan_id":"` + item.ActionPlan.PlanID + `"}`
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/inbox/"+item.ID+"/approve", approve, ownerOrigin), http.StatusOK)
	if sent := f.waitItem(t, item.ID, StatusSent); sent.SentAt == nil || f.dwsSends(t) != 2 {
		t.Fatalf("approved chat draft = %+v, sends %d", sent.Status, f.dwsSends(t))
	}

	// 对着已经结束的对话轮次再说一句：另开的轮次还在这个对话里，照样只落成草稿
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/inbox/"+item.ID+"/instruction", `{"content":"再发一条"}`, ownerOrigin), http.StatusOK)
	var followUp *InboxItem
	waitFor(t, roundTestTimeout, func() bool {
		items := f.get(t).Items
		if len(items) != 2 {
			return false
		}
		followUp = items[1]
		return followUp.Status == StatusDraft
	}, "follow-up round in the same chat to stop at a draft")
	if followUp.CCID != item.CCID || followUp.StandID != f.stand.ID || followUp.ChatSession != item.ChatSession || !followUp.ConsoleOrigin || f.dwsSends(t) != 2 {
		t.Fatalf("follow-up round = %+v, sends %d", followUp, f.dwsSends(t))
	}
}

// 对话轮次发起的执行：结果和进度的轮次还在这个对话里。
func TestStandChatExecutionRoundsStayInTheChat(t *testing.T) {
	engine, sub := newRoundTestEngine(t, &stubAgent{})
	origin := newRoundItem(sub, nil, []UserInstruction{{Content: "跑一下", OwnerAuthored: true}})
	origin.ID, origin.CCID, origin.StandID, origin.CCStacked = "chat_origin", standChatCCID("stand_x"), "stand_x", true
	origin.ConsoleOrigin, origin.ChatSession = true, "chat_1"
	if err := engine.store.UpsertItem(origin); err != nil {
		t.Fatal(err)
	}
	w := engine.workerFor(sub)
	result := w.newExecutionResultRound(sub, ResultRoundInput{Event: ExecResultEvent{ExecID: "exec-1", ItemID: origin.ID}, ConsoleOrigin: true})
	progress := w.newExecutionProgressRound(sub, ExecutionProgressEvent{ExecID: "exec-1", ItemID: origin.ID}, origin)
	for _, next := range []*InboxItem{result, progress} {
		if next.ChatSession != "chat_1" || next.CCID != origin.CCID || !next.CCStacked || !next.ConsoleOrigin {
			t.Fatalf("execution round left the chat: %+v", next)
		}
	}
}

// Stand 改名（路径变、id 不变）和服务重启都不影响它的对话：还是那个会话、那些轮次。
func TestStandChatSurvivesRenameAndRestart(t *testing.T) {
	f := newStandChatFixture(t, true)
	f.agent.behaviors = answering("好的")
	first := f.say(t, "第一句", StatusPendingReply)
	session := f.get(t).SessionID

	rec := standAPIRequest(f.server.Handler(), http.MethodPatch, "/api/stands/"+f.stand.ID, `{"name":"评审二组"}`, ownerOrigin)
	requireStandAPIStatus(t, rec, http.StatusOK)
	second := f.say(t, "第二句", StatusPendingReply)
	realDir, _ := filepath.EvalSymlinks(f.dir)
	if workDir := filepath.Join(realDir, "workspace", "评审二组", standChatFolder); f.captured.last()["work_dir"] != workDir {
		t.Fatalf("work_dir after rename = %v, want %s", f.captured.last()["work_dir"], workDir)
	}
	if chat := f.get(t); chat.SessionID != session || len(chat.Items) != 2 || second.CCID != first.CCID || second.StandID != f.stand.ID {
		t.Fatalf("chat after rename = %+v", chat)
	}

	f.restart(t, true)
	chat := f.get(t)
	if chat.SessionID != session || len(chat.Items) != 2 || chat.Items[0].ID != first.ID || chat.Items[1].ID != second.ID {
		t.Fatalf("chat after restart = %+v", chat)
	}
	// 重启后接着聊：续上落盘的 Agent 会话
	third := f.say(t, "第三句", StatusPendingReply)
	if starts := f.agent.startedSessionIDs(); starts[len(starts)-1] != "stub-session" || third.ChatSession != session {
		t.Fatalf("round after restart should resume the persisted session: starts %q", starts)
	}

	// 重启后新开会话（内存里没有 runtime）：落盘的会话 id 当场清掉
	f.restart(t, true)
	key := ccSessionKey(standChatCCID(f.stand.ID))
	if f.store.Session(key) != "stub-session" {
		t.Fatalf("persisted chat session before the reset = %q", f.store.Session(key))
	}
	requireStandAPIStatus(t, standAPIRequest(f.server.Handler(), http.MethodPost, f.chatPath("/new"), "", ownerOrigin), http.StatusOK)
	if f.store.Session(key) != "" {
		t.Fatalf("new session kept the persisted agent session %q", f.store.Session(key))
	}
	if after := f.get(t); after.SessionID == session || len(after.Items) != 0 {
		t.Fatalf("chat after restart and new session = %+v", after)
	}
	f.restart(t, true)
	if len(f.get(t).Items) != 0 || len(f.store.ListInboxIncludingArchived()) != 3 {
		t.Fatal("old rounds should stay in the store and out of the current chat after a restart")
	}
}

// Stand 没了，它的对话记录和对话 CC 跟着清掉；「我自己」对话删掉不影响各 Stand 的对话，重启照常。
func TestStandChatCleanup(t *testing.T) {
	f := newStandChatFixture(t, true)
	f.agent.behaviors = answering("好的")
	handler := f.server.Handler()
	ccID := standChatCCID(f.stand.ID)
	item := f.say(t, "第一句", StatusPendingReply)

	// 还没起名的对话 Stand 有对话 CC 指着，也照样跟着对话一起删
	if _, err := f.server.withNarrowConfigCommit(func(cfg *dingconfig.Config) error {
		cfg.Subscriptions = append(cfg.Subscriptions, ccTestSubscription("sub-1", "张三", "user"))
		cfg.ApplyDefaults()
		return cfg.Validate()
	}); err != nil {
		t.Fatal(err)
	}
	peer, _ := f.engine.rawSubscription("sub-1")
	if _, err := f.engine.ensureConversationCC(peer, ccSeedDefaultRule); err != nil {
		t.Fatal(err)
	}
	own := mustOwnStand(t, f.ws, "sub-1")
	rec := standAPIRequest(handler, http.MethodPost, "/api/stands/"+own.ID+"/chat", `{"content":"你好"}`, ownerOrigin)
	requireStandAPIStatus(t, rec, http.StatusOK)
	f.waitItem(t, decodeStandAPIResponse[InboxItem](t, rec).ID, StatusPendingReply)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodDelete, "/api/subscriptions/sub-1", "", ownerOrigin), http.StatusOK)
	if _, err := f.ws.Stand(own.ID); err == nil {
		t.Fatal("placeholder stand survived because of its chat cc")
	}
	if _, found, _ := f.store.GetStandChat(own.ID); found {
		t.Fatal("chat of the removed stand remains")
	}
	if _, found, _ := f.store.GetCC(standChatCCID(own.ID)); found {
		t.Fatal("chat cc of the removed stand remains")
	}

	// 删掉「我自己」：对话 CC 不指着它，留着；Stand 的对话是独立的范围，照样能说；重启照常
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodDelete, "/api/subscriptions/sub-self", "", ownerOrigin), http.StatusOK)
	if _, found, _ := f.store.GetCC(ccID); !found {
		t.Fatal("deleting the self conversation removed the stand's chat cc")
	}
	again := f.say(t, "还在吗", StatusPendingReply)
	if again.SubscriptionID != standChatScopeID(f.stand.ID) || again.ReplyDraft != "好的" || again.Source.Target != "" {
		t.Fatalf("chat round after the self conversation is gone = %+v", again)
	}
	f.restart(t, false)
	handler = f.server.Handler()
	if chat := f.get(t); len(chat.Items) != 2 || chat.Items[0].ID != item.ID || chat.Items[1].ID != again.ID {
		t.Fatalf("chat after the self conversation is gone = %+v", chat)
	}

	// Stand 的目录没了：重读时清掉
	realDir, _ := filepath.EvalSymlinks(f.dir)
	if err := os.RemoveAll(filepath.Join(realDir, "workspace", "评审")); err != nil {
		t.Fatal(err)
	}
	f.server.reloadCCs()
	if _, found, _ := f.store.GetStandChat(f.stand.ID); found {
		t.Fatal("chat of the deleted stand remains")
	}
	if _, found, _ := f.store.GetCC(ccID); found {
		t.Fatal("chat cc of the deleted stand remains")
	}
	if f.store.ItemSnapshot(item.ID) == nil {
		t.Fatal("rounds of the deleted stand's chat should stay in the store")
	}
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodGet, f.chatPath(""), "", nil), http.StatusNotFound)
	f.restart(t, false)
}

// 从一条对话轮次上追加引导：留在这个对话里，不插进「我自己」对话正在跑的轮次。
func TestStandChatInstructionStaysInTheChat(t *testing.T) {
	f := newStandChatFixture(t, true)
	f.agent.behaviors = answering("好的")
	release := make(chan struct{})
	f.self.behaviors = []stubBehavior{{respond: func(string) string { <-release; return "自己的答复" }}}
	handler := f.server.Handler()
	first := f.say(t, "第一句", StatusPendingReply)

	rec := standAPIRequest(handler, http.MethodPost, "/api/subscriptions/sub-self/agent", `{"content":"查一下日程"}`, ownerOrigin)
	requireStandAPIStatus(t, rec, http.StatusOK)
	console := decodeStandAPIResponse[InboxItem](t, rec)
	waitFor(t, roundTestTimeout, func() bool { return f.self.promptCount() == 1 }, "self conversation round to reach its agent")

	// 「我自己」的轮次在跑，对着对话轮次追加一句：落回这条对话轮次，等它跑完再处理
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/inbox/"+first.ID+"/instruction", `{"content":"再补一句"}`, ownerOrigin), http.StatusOK)
	if running := f.store.ItemSnapshot(console.ID); len(running.Instructions) != 1 {
		t.Fatalf("chat instruction leaked into the self conversation round: %+v", running.Instructions)
	}
	// 排队的对话输入也不能并进「我自己」正在跑的轮次
	rec = standAPIRequest(handler, http.MethodPost, f.chatPath(""), `{"content":"排队的一句"}`, ownerOrigin)
	requireStandAPIStatus(t, rec, http.StatusOK)
	queued := decodeStandAPIResponse[InboxItem](t, rec)
	requireStandAPIStatus(t, standAPIRequest(handler, http.MethodPost, "/api/inbox/"+queued.ID+"/steer", `{"target_id":"`+console.ID+`"}`, ownerOrigin), http.StatusConflict)

	close(release)
	f.waitItem(t, console.ID, StatusPendingReply)
	f.waitItem(t, queued.ID, StatusPendingReply)
	waitFor(t, roundTestTimeout, func() bool {
		item := f.store.ItemSnapshot(first.ID)
		return item.Status != StatusProcessing && item.DeliveredInstrCount == 2
	}, "the appended instruction to be handled in its chat round")
	drainEngine(f.engine)
	if f.self.promptCount() != 1 || f.agent.promptCount() != 3 || !strings.Contains(strings.Join(f.agent.prompts, "\n"), "再补一句") {
		t.Fatalf("appended instruction should go to the stand's agent only: self %d stand %d", f.self.promptCount(), f.agent.promptCount())
	}
	for _, item := range f.get(t).Items {
		if item.CCID != first.CCID || item.StandID != f.stand.ID {
			t.Fatalf("chat round left its stand: %+v", item)
		}
	}
}

func TestStandChatStore(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.UnixMilli(1000)
	chat, err := s.EnsureStandChat("stand_a", "chat_1", t0)
	if err != nil || chat.SessionID != "chat_1" || !chat.StartedAt.Equal(t0) {
		t.Fatalf("ensure = %+v, %v", chat, err)
	}
	if again, err := s.EnsureStandChat("stand_a", "chat_other", t0.Add(time.Hour)); err != nil || again != chat {
		t.Fatalf("second ensure = %+v, %v; want the existing session", again, err)
	}
	// 对话 CC 不算进普通的 CC 列表
	conversation := mustNormalize(t, testCC("cc_conv", "sub_a"))
	conversation.StandID = "stand_a"
	rule := CCRule{ID: standChatCCID("stand_a"), StandID: "stand_a", Folder: standChatFolder, State: CCStateActive,
		Source: CCSource{Kind: CCSourceChat, Ref: "stand_a"}, CreatedBy: CCCreatedBySystem,
		Boundary: &CCBoundary{SendPolicy: dingconfig.SendPolicyAlways}}
	for _, r := range []CCRule{conversation, rule} {
		if _, err := s.PutCC(r, t0); err != nil {
			t.Fatal(err)
		}
	}
	if rule.EffectiveSendPolicy() != dingconfig.SendPolicyApproval {
		t.Fatal("a chat cc must always require approval")
	}
	if all, _ := s.ListCC(CCFilter{}); len(all) != 1 || all[0].ID != "cc_conv" {
		t.Fatalf("default listing = %+v", all)
	}
	if byStand, _ := s.ListCC(CCFilter{StandID: "stand_a"}); len(byStand) != 1 || byStand[0].ID != "cc_conv" {
		t.Fatalf("listing by stand = %+v", byStand)
	}
	if chats, _ := s.ListCC(CCFilter{SourceKind: CCSourceChat}); len(chats) != 1 || chats[0].ID != rule.ID {
		t.Fatalf("chat listing = %+v", chats)
	}
	if err := s.PutCCSession(CCSession{CCID: rule.ID, Agent: "stub", SessionID: "agent-1", LastActiveAt: 1}); err != nil {
		t.Fatal(err)
	}

	// 轮次按会话认，移出内存的也算
	for i, session := range []string{"chat_1", "chat_1", "chat_2", ""} {
		item := &InboxItem{ID: fmt.Sprintf("item-%d", i), SubscriptionID: "sub_self", Status: StatusIgnored, Revision: 1,
			CreatedAt: t0.Add(time.Duration(i) * time.Second), UpdatedAt: t0, ChatSession: session}
		if err := s.UpsertItem(item); err != nil {
			t.Fatal(err)
		}
	}
	if evicted, err := s.EvictTerminalInbox(t0.Add(time.Hour)); err != nil || evicted != 4 {
		t.Fatalf("evicted %d, %v", evicted, err)
	}
	items, err := s.ListInboxForChatSession(context.Background(), "chat_1")
	if err != nil || len(items) != 2 || items[0].ID != "item-0" || items[1].ID != "item-1" {
		t.Fatalf("rounds of chat_1 = %+v, %v", items, err)
	}

	rotated, err := s.RotateStandChat("stand_a", "chat_2", t0.Add(time.Minute))
	if err != nil || rotated.SessionID != "chat_2" || !rotated.StartedAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("rotate = %+v, %v", rotated, err)
	}
	if _, found, _ := s.GetCCSession(rule.ID); found {
		t.Fatal("rotating kept the cached agent session")
	}
	if current, found, _ := s.GetStandChat("stand_a"); !found || current != rotated {
		t.Fatalf("current = %+v found=%v", current, found)
	}

	// 退回第 8 版：去掉这张表和索引，重开后自动升上来，CC 还在
	removeV12ArchiveForLegacyFixture(t, s)
	if _, err := s.db.db.Exec("DROP INDEX idx_inbox_chat_session; DROP TABLE stand_chats; UPDATE meta SET value='8' WHERE key='schema_version'"); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if s, err = NewStore(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if v, _, err := s.db.metaGet(metaSchemaVersion); err != nil || v != sqliteSchemaVersion {
		t.Fatalf("schema version = %q, %v", v, err)
	}
	if chats, err := s.ListStandChats(); err != nil || len(chats) != 0 {
		t.Fatalf("migrated stand_chats = %+v, %v", chats, err)
	}
	if _, err := s.EnsureStandChat("stand_a", "chat_3", t0); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteStandChat("stand_a"); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := s.GetStandChat("stand_a"); found {
		t.Fatal("deleted chat remains")
	}
	if _, found, _ := s.GetCC(rule.ID); found {
		t.Fatal("deleting the chat kept its cc")
	}
	if _, found, _ := s.GetCC("cc_conv"); !found {
		t.Fatal("deleting the chat removed a conversation cc")
	}
	if raw, _ := json.Marshal(InboxItem{}); strings.Contains(string(raw), "chat_session") {
		t.Fatal("rounds outside a chat must not carry chat_session")
	}
}

// 各 Stand 的对话各走各的队列：一个 Stand 在跑长任务时，另一个 Stand 的对话和「我自己」对话照常处理；
// 两个对话同时在跑时，各自的 CLI 回调按自己的绑定值解析到自己的轮次。
func TestStandChatsDoNotWaitForEachOther(t *testing.T) {
	f := newStandChatFixture(t, true)
	other := &stubAgent{}
	otherType := fmt.Sprintf("stub-chat-other-%d", time.Now().UnixNano())
	registerTestAgent(t, otherType, func(map[string]any) (agentruntime.Agent, error) { return other, nil })
	product, err := f.ws.CreateStand("", "产品", "")
	if err != nil {
		t.Fatal(err)
	}
	if product, err = f.ws.UpdateStand(product.ID, tree.StandPatch{ProxyAgent: &otherType}); err != nil {
		t.Fatal(err)
	}
	releaseReview, releaseProduct := make(chan struct{}), make(chan struct{})
	f.agent.behaviors = []stubBehavior{{respond: func(string) string { <-releaseReview; return "评审的答复" }}}
	other.behaviors = []stubBehavior{{respond: func(string) string { <-releaseProduct; return "产品的答复" }}}
	f.self.behaviors = answering("自己的答复")
	handler := f.server.Handler()
	post := func(path, content string) InboxItem {
		t.Helper()
		rec := standAPIRequest(handler, http.MethodPost, path, `{"content":`+fmt.Sprintf("%q", content)+`}`, ownerOrigin)
		requireStandAPIStatus(t, rec, http.StatusOK)
		return decodeStandAPIResponse[InboxItem](t, rec)
	}
	status := func(id string) InboxStatus { return f.store.ItemSnapshot(id).Status }

	review := post(f.chatPath(""), "跑一个长任务")
	waitFor(t, roundTestTimeout, func() bool { return f.agent.promptCount() == 1 }, "the review stand to start")
	productItem := post("/api/stands/"+product.ID+"/chat", "你在吗")
	waitFor(t, roundTestTimeout, func() bool { return other.promptCount() == 1 }, "the product stand to start while the review stand is still busy")
	if review.SubscriptionID != standChatScopeID(f.stand.ID) || productItem.SubscriptionID != standChatScopeID(product.ID) {
		t.Fatalf("chat scopes: %q / %q", review.SubscriptionID, productItem.SubscriptionID)
	}

	// 两个对话同时在跑：各自的绑定值解析到各自的轮次
	for scope, want := range map[string]string{standChatScopeID(f.stand.ID): review.ID, standChatScopeID(product.ID): productItem.ID} {
		turn, err := f.engine.ResolveProxyTurnContext(scope)
		if err != nil || turn.ItemID != want || turn.Capability == "" {
			t.Fatalf("turn context of %s = %+v, %v; want item %s", scope, turn, err, want)
		}
	}

	// 「我自己」对话照常处理，不等它们
	console := post("/api/subscriptions/sub-self/agent", "今天有什么事")
	waitFor(t, roundTestTimeout, func() bool { return status(console.ID) == StatusPendingReply }, "the self conversation round to finish while both chats are busy")
	if status(review.ID) != StatusProcessing || status(productItem.ID) != StatusProcessing {
		t.Fatalf("chats while the self conversation finished: %s / %s", status(review.ID), status(productItem.ID))
	}

	close(releaseProduct)
	waitFor(t, roundTestTimeout, func() bool { return status(productItem.ID) == StatusPendingReply }, "the product chat to finish first")
	if status(review.ID) != StatusProcessing {
		t.Fatalf("review chat = %s while it is still blocked", status(review.ID))
	}
	close(releaseReview)
	if done := f.waitItem(t, review.ID, StatusPendingReply); done.ReplyDraft != "评审的答复" {
		t.Fatalf("review chat = %+v", done)
	}
	if done := f.store.ItemSnapshot(productItem.ID); done.ReplyDraft != "产品的答复" || done.StandID != product.ID {
		t.Fatalf("product chat = %+v", done)
	}
	if f.agent.promptCount() != 1 || other.promptCount() != 1 || f.self.promptCount() != 1 {
		t.Fatalf("prompts: review %d product %d self %d", f.agent.promptCount(), other.promptCount(), f.self.promptCount())
	}
}

// 和 Stand 的对话不读任何钉钉对话的资料：「我自己」对话目录里的画像和风格不进它的冷启动上下文，
// 它有自己的资料目录；「我自己」对话自己的轮次照常读得到。
func TestStandChatDoesNotReadTheSelfConversationProfile(t *testing.T) {
	f := newStandChatFixture(t, true)
	selfDir := ProxyWorkDir(f.dir, "sub-self")
	if err := os.MkdirAll(selfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"style.md": "风格标记-只属于自己单聊", "profile.md": "画像标记-只属于自己单聊"} {
		if err := os.WriteFile(filepath.Join(selfDir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.agent.behaviors = answering("好的")
	f.self.behaviors = answering("好的")

	item := f.say(t, "在吗", StatusPendingReply)
	if prompt := f.agent.prompts[0]; strings.Contains(prompt, "风格标记") || strings.Contains(prompt, "画像标记") {
		t.Fatalf("chat round read the self conversation's profile:\n%s", prompt)
	}
	system, _ := f.captured.last()["system_prompt"].(string)
	scopeDir := filepath.Join("subscriptions", standChatScopeID(f.stand.ID))
	if !strings.Contains(system, scopeDir) || strings.Contains(system, filepath.Join("subscriptions", "sub-self")) {
		t.Fatalf("chat round should point at its own state dir %s, not the self conversation's", scopeDir)
	}
	if _, err := os.Stat(filepath.Join(ProxyWorkDir(f.dir, standChatScopeID(f.stand.ID)), "memory")); err != nil {
		t.Fatalf("chat scope state dir: %v", err)
	}
	if item.Source.Target != "u-sub-self" && item.Source.TargetOpenID != "open-self" {
		t.Fatalf("chat round should keep the default account as its send target: %+v", item.Source)
	}

	// 对照：「我自己」对话的轮次读它自己的资料
	rec := standAPIRequest(f.server.Handler(), http.MethodPost, "/api/subscriptions/sub-self/agent", `{"content":"今天有什么事"}`, ownerOrigin)
	requireStandAPIStatus(t, rec, http.StatusOK)
	f.waitItem(t, decodeStandAPIResponse[InboxItem](t, rec).ID, StatusPendingReply)
	if prompt := f.self.prompts[0]; !strings.Contains(prompt, "风格标记") || !strings.Contains(prompt, "画像标记") {
		t.Fatalf("control: the self conversation round should read its own profile:\n%s", prompt)
	}
}

// 没有连接任何消息平台账号时：对话照常，system prompt 明说不能对外发送；提交对外动作被拒绝，不留草稿。
func TestStandChatWithoutAnAccountCannotSend(t *testing.T) {
	f := newStandChatFixture(t, false)
	var replyErr error
	f.agent.behaviors = []stubBehavior{{respond: func(prompt string) string {
		_, replyErr = f.engine.InternalReply(context.Background(), extractTestItemID(prompt, f.engine), "想发出去的", false, nil)
		return "现在发不出去，需要先连接消息平台"
	}}}
	item := f.say(t, "把结论发给我", StatusPendingReply)
	if replyErr == nil || item.ActionPlan != nil || item.ReplyDraft != "现在发不出去，需要先连接消息平台" || f.dwsSends(t) != 0 {
		t.Fatalf("send without an account: err=%v plan=%v draft=%q sends=%d", replyErr, item.ActionPlan != nil, item.ReplyDraft, f.dwsSends(t))
	}
	system, _ := f.captured.last()["system_prompt"].(string)
	if !strings.Contains(system, "没有连接任何消息平台的账号") {
		t.Fatal("system prompt should say that nothing can be sent without an account")
	}
	live, ok := f.engine.subscriptionForItem(item)
	if !ok || live.SendPolicy != dingconfig.SendPolicyApproval || live.IsGlobalAgent() || hasSendTarget(live) {
		t.Fatalf("chat scope config without an account = %+v ok=%v", live, ok)
	}
}

// 升级前建的 Stand 对话轮次记在「我自己」对话名下：对话页照常列出，仍在「我自己」那条队列上；
// 新说的话记在 Stand 对话自己的范围上。
func TestLegacyStandChatRoundsStayInTheChat(t *testing.T) {
	f := newStandChatFixture(t, true)
	f.agent.behaviors = answering("新的答复")
	chat := f.get(t)
	self, _ := f.engine.rawSubscription("sub-self")
	legacy := newRoundItem(self, nil, []UserInstruction{{At: time.Now().Add(-time.Hour), Content: "升级前说的", OwnerAuthored: true}})
	legacy.CreatedAt = time.Now().Add(-time.Hour)
	legacy.ConsoleOrigin, legacy.CCStacked = true, true
	legacy.CCID, legacy.StandID, legacy.ChatSession = standChatCCID(f.stand.ID), f.stand.ID, chat.SessionID
	legacy.Status, legacy.ReplyDraft = StatusPendingReply, "升级前的答复"
	if err := f.store.UpsertItem(legacy); err != nil {
		t.Fatal(err)
	}

	fresh := f.say(t, "升级后说的", StatusPendingReply)
	items := f.get(t).Items
	if len(items) != 2 || items[0].ID != legacy.ID || items[1].ID != fresh.ID {
		t.Fatalf("chat after the upgrade = %+v", items)
	}
	if items[0].SubscriptionID != "sub-self" || items[1].SubscriptionID != standChatScopeID(f.stand.ID) {
		t.Fatalf("round scopes: legacy %q, fresh %q", items[0].SubscriptionID, items[1].SubscriptionID)
	}
	sub, ok := f.engine.subscriptionForItem(legacy)
	if !ok || sub.ID != "sub-self" || sub.Lane != "" || sub.IsGlobalAgent() {
		t.Fatalf("legacy chat round config = %+v ok=%v", sub, ok)
	}
	if w := f.engine.workerForItem(sub, legacy.ID); w.subID != "sub-self" || w.lane != "" {
		t.Fatalf("legacy chat round worker = %q lane %q", w.subID, w.lane)
	}
	if last := f.server.subscriptionLastActiveAt("sub-self"); !last.IsZero() {
		t.Fatalf("a legacy chat round counted as activity of the self conversation: %v", last)
	}
}

// Stand 对话的范围不在 config.yaml 里：读得到现算的配置，但各种只遍历对话的流程碰不到它，
// 启动时认领走失轮次的动作也不会把它的轮次改到「我自己」名下。
func TestStandChatScopeIsNotAConversation(t *testing.T) {
	f := newStandChatFixture(t, true)
	f.agent.behaviors = answering("好的")
	item := f.say(t, "在吗", StatusPendingReply)
	scopeID := standChatScopeID(f.stand.ID)
	if standID, ok := standChatScopeStand(scopeID); !ok || standID != f.stand.ID {
		t.Fatalf("scope %q -> stand %q ok=%v", scopeID, standID, ok)
	}
	if _, ok := standChatScopeStand("sub-self"); ok {
		t.Fatal("a conversation id was taken for a chat scope")
	}
	scope, ok := f.engine.subscription(scopeID)
	if !ok || scope.ID != scopeID || scope.CCID != standChatCCID(f.stand.ID) || scope.ProxyAgent != f.types[1] ||
		scope.SendPolicy != dingconfig.SendPolicyApproval || scope.IsGlobalAgent() || scope.OwnerName != "" {
		t.Fatalf("chat scope config = %+v ok=%v", scope, ok)
	}
	for _, sub := range f.engine.Config().Subscriptions {
		if sub.ID == scopeID {
			t.Fatal("the chat scope leaked into the configured conversations")
		}
	}
	active := map[string]bool{"sub-self": true}
	stats, err := f.store.AdoptOrphanItems(active, func(dingconfig.SourceConfig) string { return "sub-self" })
	if err != nil || stats.Migrated != 0 {
		t.Fatalf("orphan adoption touched chat rounds: %+v, %v", stats, err)
	}
	if got := f.store.ItemSnapshot(item.ID); got.SubscriptionID != scopeID {
		t.Fatalf("chat round was re-attributed to %q", got.SubscriptionID)
	}
	rec := standAPIRequest(f.server.Handler(), http.MethodGet, "/api/subscriptions", "", nil)
	requireStandAPIStatus(t, rec, http.StatusOK)
	if strings.Contains(rec.Body.String(), scopeID) {
		t.Fatalf("the chat scope is listed as a conversation: %s", rec.Body.String())
	}
}
