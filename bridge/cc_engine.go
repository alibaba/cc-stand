package bridge

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
)

// 接管 CC 的处理路径。
//
// 对话有接管 CC 时，这个对话的轮次改按 CC 指向的 Stand 去跑：读订阅配置的唯一入口
// （subscriptionWithConfigLockHeld）在原配置上叠一层覆盖——触发条件用 CC 的、
// Agent 用 Stand 的、工作目录是 Stand 底下的工作子目录、发送策略用 CC 的——
// 其余流程（worker、轮次、CLI 回调、草稿与批准）原样复用。没有接管 CC 的对话不受影响。
//
// 会话只是缓存：Stand 的说明、交办说明和工作目录都进 system prompt 和 runtime 指纹，
// 换 Stand、换工作子目录、接管或撤销接管都会让旧会话失配，下一轮自然开新会话，不继承状态；
// 状态只靠工作子目录里的文件同步。CC 轮次不做会话轮换。

// ccTakeover 是一条接管 CC 解析好的结果；引擎在锁内只读它，不碰文件系统。
type ccTakeover struct {
	rule    CCRule
	stand   tree.Stand
	workDir string     // 工作子目录的绝对路径
	agents  []tree.Doc // 从根到这个 Stand 的 AGENTS.md
	broken  string     // 解析失败的原因；非空时这个对话不触发
}

type ccTakeoverCache struct {
	mu        sync.RWMutex
	workspace tree.Workspace
	bySub     map[string]ccTakeover
}

// SetWorkspace 接上 Stand 树，并载入全部接管 CC。
func (e *Engine) SetWorkspace(ws tree.Workspace) {
	e.ccTakeovers.mu.Lock()
	e.ccTakeovers.workspace = ws
	e.ccTakeovers.mu.Unlock()
	e.reloadCCTakeovers()
}

func (e *Engine) ccWorkspace() tree.Workspace {
	e.ccTakeovers.mu.RLock()
	defer e.ccTakeovers.mu.RUnlock()
	return e.ccTakeovers.workspace
}

// reloadCCTakeovers 重新读全部接管 CC 并解析 Stand；CC 或树变化后调用。
func (e *Engine) reloadCCTakeovers() {
	ws := e.ccWorkspace()
	next := map[string]ccTakeover{}
	if ws != nil && e.store != nil {
		takeover := true
		rules, err := e.store.ListCC(CCFilter{SourceKind: CCSourceConversation, Takeover: &takeover})
		if err != nil {
			slog.Warn("cc: load takeover rules", "error", err)
			return
		}
		for _, rule := range rules {
			next[rule.Source.Ref] = resolveCCTakeover(ws, rule)
		}
	}
	e.ccTakeovers.mu.Lock()
	e.ccTakeovers.bySub = next
	e.ccTakeovers.mu.Unlock()
}

// refreshCCTakeover 在轮次开始时重读一个对话的接管 CC，跟上 Stand 改名、移动和 AGENTS.md 的修改。
func (e *Engine) refreshCCTakeover(subID string) (ccTakeover, bool) {
	ws := e.ccWorkspace()
	if ws == nil || e.store == nil {
		return ccTakeover{}, false
	}
	rule, ok, err := e.store.TakeoverCC(subID)
	if err != nil {
		slog.Warn("cc: load takeover rule", "subscription", subID, "error", err)
		return e.ccTakeoverFor(subID)
	}
	e.ccTakeovers.mu.Lock()
	defer e.ccTakeovers.mu.Unlock()
	if e.ccTakeovers.bySub == nil {
		e.ccTakeovers.bySub = map[string]ccTakeover{}
	}
	if !ok {
		delete(e.ccTakeovers.bySub, subID)
		return ccTakeover{}, false
	}
	resolved := resolveCCTakeover(ws, rule)
	e.ccTakeovers.bySub[subID] = resolved
	return resolved, true
}

func (e *Engine) ccTakeoverFor(subID string) (ccTakeover, bool) {
	e.ccTakeovers.mu.RLock()
	defer e.ccTakeovers.mu.RUnlock()
	t, ok := e.ccTakeovers.bySub[subID]
	return t, ok
}

// resolveCCTakeover 找到 Stand、算出工作子目录（不存在就建好，并放一份 MEMORY.md）、读 AGENTS.md 链。
func resolveCCTakeover(ws tree.Workspace, rule CCRule) ccTakeover {
	t := ccTakeover{rule: rule}
	if rule.State != CCStateActive {
		t.broken = "cc paused"
		return t
	}
	stand, err := ws.Stand(rule.StandID)
	if err != nil {
		t.broken = fmt.Sprintf("stand %s: %v", rule.StandID, err)
		slog.Warn("cc: takeover stand unavailable; conversation will not trigger", "cc", rule.ID, "error", err)
		return t
	}
	t.stand = stand
	workDir, err := ws.Abs(rule.StandID, rule.Folder)
	if err == nil && !filepath.IsAbs(workDir) {
		err = fmt.Errorf("work dir %q is not absolute", workDir)
	}
	if err == nil {
		err = initCCFolder(workDir, rule.Folder)
	}
	if err != nil {
		t.broken = fmt.Sprintf("folder %s: %v", rule.Folder, err)
		slog.Warn("cc: takeover folder unavailable; conversation will not trigger", "cc", rule.ID, "error", err)
		return t
	}
	t.workDir = workDir
	t.agents, err = ws.AgentsChain(rule.StandID)
	if err != nil {
		slog.Warn("cc: read AGENTS.md chain", "cc", rule.ID, "error", err)
	}
	return t
}

// initCCFolder 第一次用到工作子目录时建好它，并放一份空的 MEMORY.md 和 memory/。
func initCCFolder(workDir, folder string) error {
	if err := os.MkdirAll(filepath.Join(workDir, "memory"), 0o755); err != nil {
		return err
	}
	memoryPath := filepath.Join(workDir, "MEMORY.md")
	if _, err := os.Stat(memoryPath); errors.Is(err, os.ErrNotExist) {
		body := "# " + filepath.Base(folder) + "\n\n这类事情的长期记录：结论、约定、待跟进。\n"
		return dingconfig.WriteFileAtomic(memoryPath, []byte(body), 0o644)
	} else if err != nil {
		return err
	}
	return nil
}

// applyCCTakeover 在订阅配置上叠加接管 CC 的覆盖；没有接管 CC 时原样返回。可重复调用。
func (e *Engine) applyCCTakeover(sub dingconfig.SubscriptionConfig) dingconfig.SubscriptionConfig {
	t, ok := e.ccTakeoverFor(sub.ID)
	if !ok {
		return sub
	}
	if t.broken != "" {
		sub.TriggerScope = dingconfig.TriggerScopeNone
		return sub
	}
	when := t.rule.When
	if when.TriggerScope != "" {
		sub.TriggerScope = when.TriggerScope
	}
	if len(when.TriggerKeywords) > 0 {
		sub.TriggerKeywords = when.TriggerKeywords
	}
	if when.TriggerMatch != nil {
		sub.TriggerMatch = when.TriggerMatch
	}
	if when.ReactionEmoji != "" {
		sub.ReactionEmoji = when.ReactionEmoji
	}
	if t.stand.ProxyAgent != "" {
		sub.ProxyAgent = t.stand.ProxyAgent
	}
	if t.stand.ExecutionAgent != "" {
		sub.ExecutionAgent = t.stand.ExecutionAgent
	}
	sub.Proxy.WorkDir = t.workDir
	sub.SendPolicy = t.rule.EffectiveSendPolicy()
	return sub
}

// ccStandPrompt 是接到 system prompt 末尾的 Stand 说明；没有接管 CC 时为空。
func (e *Engine) ccStandPrompt(subID string) string {
	t, ok := e.ccTakeoverFor(subID)
	if !ok || t.broken != "" {
		return ""
	}
	return buildCCStandPrompt(t)
}

func buildCCStandPrompt(t ccTakeover) string {
	var sb strings.Builder
	writePromptHeading(&sb, 2, "Stand："+t.stand.Name)
	sb.WriteString(fmt.Sprintf("这个对话已经交给 Stand「%s」处理（CC `%s`）。身份、安全和发送边界仍以上文为准；怎么做事以下面为准。\n\n", t.stand.Name, t.rule.ID))
	writePromptBullet(&sb, fmt.Sprintf("工作目录是 `%s`，这一类事情的状态都放在这里。", t.workDir))
	writePromptBullet(&sb, "开工前先读工作目录里的 MEMORY.md 和 memory/ 下最近两天的记录；形成的结论、约定和待跟进写回 MEMORY.md，过程追加到 memory/YYYY-MM-DD.md。")
	writePromptBullet(&sb, "会话随时可能换新，没写进文件的东西下次就没了；不要依赖会话里的记忆。")
	if allowed := t.rule.Boundary; allowed != nil && allowed.AllowedActions != nil {
		if len(allowed.AllowedActions) == 0 {
			writePromptBullet(&sb, "这条 CC 只整理信息，不对外做任何动作：用 ignore 收尾。")
		} else {
			writePromptBullet(&sb, "这条 CC 只允许这些对外动作："+strings.Join(allowed.AllowedActions, "、")+"。")
		}
	}
	if prompt := strings.TrimSpace(t.rule.Prompt); prompt != "" {
		writePromptHeading(&sb, 3, "交办说明")
		sb.WriteString(prompt)
		sb.WriteString("\n")
	}
	if len(t.agents) > 0 {
		writePromptHeading(&sb, 3, "AGENTS.md（从根到这个 Stand，下层更具体）")
		for _, doc := range t.agents {
			writePromptHeading(&sb, 4, doc.Path)
			sb.WriteString(strings.TrimSpace(doc.Content))
			sb.WriteString("\n")
		}
	}
	return sb.String()
}

// ccActionAllowed 检查 CC 轮次的对外动作是否在这条 CC 的边界内。
func (e *Engine) ccActionAllowed(item *InboxItem, actions ...ActionType) error {
	if item == nil || item.CCID == "" {
		return nil
	}
	t, ok := e.ccTakeoverFor(item.SubscriptionID)
	if !ok || t.rule.ID != item.CCID || t.rule.Boundary == nil || t.rule.Boundary.AllowedActions == nil {
		return nil
	}
	allowed := make(map[ActionType]bool, len(t.rule.Boundary.AllowedActions))
	for _, a := range t.rule.Boundary.AllowedActions {
		allowed[ActionType(a)] = true
	}
	for _, a := range actions {
		if !allowed[a] {
			return fmt.Errorf("cc %s does not allow action %q", item.CCID, a)
		}
	}
	return nil
}

// beginCCRound 在轮次开始时判断这个对话此刻是否被接管；是就给轮次打上 Stand 和 CC。
func (e *Engine) beginCCRound(subID, itemID string) (ccTakeover, bool) {
	t, ok := e.refreshCCTakeover(subID)
	if !ok || t.broken != "" {
		return ccTakeover{}, false
	}
	_, _ = e.store.MutateItem(itemID, func(i *InboxItem) {
		i.StandID, i.CCID = t.rule.StandID, t.rule.ID
	})
	return t, true
}

// finishCCRound 在 CC 轮次结束后记下缓存会话，并往工作子目录的当天记录追加一行。
func (e *Engine) finishCCRound(sub dingconfig.SubscriptionConfig, t ccTakeover, itemID string) {
	now := time.Now()
	key := sessionKey(sub.ID, "proxy")
	if sid := e.store.Session(key); sid != "" {
		if err := e.store.PutCCSession(CCSession{CCID: t.rule.ID, Agent: e.store.SessionAgent(key), SessionID: sid, LastActiveAt: now.UnixMilli()}); err != nil {
			slog.Warn("cc: record session", "cc", t.rule.ID, "error", err)
		}
	}
	item := e.store.ItemSnapshot(itemID)
	if item == nil {
		return
	}
	line := ccRoundLogLine(sub, item, now)
	path := filepath.Join(t.workDir, "memory", now.Format("2006-01-02")+".md")
	if err := appendFile(path, line); err != nil {
		slog.Warn("cc: append round log", "cc", t.rule.ID, "path", path, "error", err)
	}
}

func ccRoundLogLine(sub dingconfig.SubscriptionConfig, item *InboxItem, now time.Time) string {
	name := firstNonEmpty(sub.Name, sub.ID)
	line := fmt.Sprintf("- %s 「%s」%d 条消息 → %s", now.Format("15:04"), name, len(item.AllMessages()), item.Status)
	if reply := oneLine(item.ReplyDraft, 80); reply != "" {
		line += "；回复：" + reply
	}
	if item.Error != "" {
		line += "；错误：" + oneLine(item.Error, 80)
	}
	return line + "\n"
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max]) + "…"
}

func appendFile(path, text string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(text); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
