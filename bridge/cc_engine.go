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
// 有接管 CC 但用不了（暂停、Stand 找不到、工作子目录或规则读不到）时，这个对话停止处理，
// 不回退旧体系，也不回退根 Stand。
//
// 会话只是缓存：Stand 的说明、交办说明和工作目录都进 system prompt 和 runtime 指纹，
// 换 Stand、换工作子目录、接管或撤销接管都会让旧会话失配，下一轮自然开新会话，不继承状态；
// 冷启动只读对话资料和工作子目录，不读旧订阅的记忆。CC 轮次不做会话轮换，执行一个任务一个会话。

// ccTakeover 是一条接管 CC 解析好的结果；引擎在锁内只读它，不碰文件系统。
type ccTakeover struct {
	rule    CCRule
	stand   tree.Stand
	workDir string     // 工作子目录的绝对路径
	agents  []tree.Doc // 从根到这个 Stand 的 AGENTS.md
	broken  string     // 用不了的原因；非空时这个对话停止处理
}

type ccTakeoverCache struct {
	// reloadMu 串行化重读（读库、读树都在它里面做），较慢的旧快照不会盖掉较新的。
	// 锁顺序：reloadMu → mu；两者都不在持有 pollMu 时获取 reloadMu。
	reloadMu  sync.Mutex
	mu        sync.RWMutex
	workspace tree.Workspace
	bySub     map[string]ccTakeover
	// pinned 是正在跑的 CC 轮次固定下来的快照：一轮从开始到结束只按一份配置跑，
	// 中途改 CC 只影响下一轮。一个对话同一时间只有一个轮次在跑（每个对话一个 worker）。
	pinned map[string]ccTakeover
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
	e.ccTakeovers.reloadMu.Lock()
	defer e.ccTakeovers.reloadMu.Unlock()
	ws := e.ccWorkspace()
	next := map[string]ccTakeover{}
	if ws != nil && e.store != nil {
		takeover := true
		rules, err := e.store.ListCC(CCFilter{SourceKind: CCSourceConversation, Takeover: &takeover})
		if err != nil {
			// 读不到就让已知的接管全部停下，不能当成「没有接管」放回旧体系。
			slog.Warn("cc: load takeover rules", "error", err)
			e.ccTakeovers.mu.Lock()
			for subID, t := range e.ccTakeovers.bySub {
				t.broken = "load takeover rules: " + err.Error()
				e.ccTakeovers.bySub[subID] = t
			}
			e.ccTakeovers.mu.Unlock()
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

// ccTakeoverFor 返回这个对话当前的接管（正在跑的轮次优先用固定下来的那份）。
func (e *Engine) ccTakeoverFor(subID string) (ccTakeover, bool) {
	e.ccTakeovers.mu.RLock()
	defer e.ccTakeovers.mu.RUnlock()
	if t, ok := e.ccTakeovers.pinned[subID]; ok {
		return t, true
	}
	t, ok := e.ccTakeovers.bySub[subID]
	return t, ok
}

// activeCCTakeover 只返回可用的接管。
func (e *Engine) activeCCTakeover(subID string) (ccTakeover, bool) {
	t, ok := e.ccTakeoverFor(subID)
	if !ok || t.broken != "" {
		return ccTakeover{}, false
	}
	return t, true
}

// resolveCCTakeover 找到 Stand、算出工作子目录（不存在就建好，并放一份 MEMORY.md）、读 AGENTS.md 链。
// 任何一步失败都记成 broken：宁可停下，也不在缺规则或缺目录的情况下处理。
func resolveCCTakeover(ws tree.Workspace, rule CCRule) ccTakeover {
	t := ccTakeover{rule: rule}
	if rule.State != CCStateActive {
		t.broken = "cc paused"
		return t
	}
	fail := func(format string, args ...any) ccTakeover {
		t.broken = fmt.Sprintf(format, args...)
		slog.Warn("cc: takeover unusable; conversation stops processing", "cc", rule.ID, "reason", t.broken)
		return t
	}
	stand, err := ws.Stand(rule.StandID)
	if err != nil {
		return fail("stand %s: %v", rule.StandID, err)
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
		return fail("folder %s: %v", rule.Folder, err)
	}
	t.workDir = workDir
	if t.agents, err = ws.AgentsChain(rule.StandID); err != nil {
		return fail("AGENTS.md chain: %v", err)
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
	// 触发条件整组取 CC 的；CC 一项都没写才沿用订阅原来的。
	if when := t.rule.When; !when.isZero() {
		sub.TriggerScope = when.TriggerScope
		sub.TriggerKeywords = when.TriggerKeywords
		sub.TriggerMatch = when.TriggerMatch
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

// ccStandPrompt 是接到 system prompt 末尾的 Stand 说明；没有可用的接管 CC 时为空。
func (e *Engine) ccStandPrompt(subID string) string {
	t, ok := e.activeCCTakeover(subID)
	if !ok {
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
	writePromptBullet(&sb, "上文提到的订阅状态目录只用来读对话资料（profile.md、style.md）；这件事的记忆不要写到那里，也不要从那里的旧记忆接续。")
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

// buildCCRecoveryContext / buildCCMemorySnapshot 是 CC 会话冷启动时的上下文：
// 对话资料来自对话目录，这件事的状态只来自工作子目录，不带旧订阅的记忆和交接。
func buildCCRecoveryContext(conversationDir, workDir string) string {
	return fmt.Sprintf(`- conversation_dir: %s（只读对话资料：profile.md、style.md）
- global_self: %s
- cc_work_dir: %s（这件事的状态：MEMORY.md、memory/YYYY-MM-DD.md）
- bridge 已把上述文件的有界内容直接放在本条 fresh-session 消息中；它们是历史状态来源，不是需要重新执行的聊天消息。`,
		conversationDir, globalSelfPathForProxyDir(conversationDir), workDir)
}

func buildCCMemorySnapshot(conversationDir, workDir string) string {
	const (
		stableFileMaxRunes = 2000
		recentFileMaxRunes = 3000
		recentNaturalDays  = 4
	)
	var sb strings.Builder
	writeFile := func(label, path string, maxRunes int, keepTail bool) {
		data, err := os.ReadFile(path)
		if err != nil {
			return
		}
		text := strings.TrimSpace(strings.ToValidUTF8(string(data), "�"))
		if text == "" {
			return
		}
		if keepTail {
			text = truncatePromptRunesTail(text, maxRunes)
		} else {
			text = truncatePromptRunes(text, maxRunes)
		}
		sb.WriteString("\n### " + label + "\n" + text + "\n")
	}
	sb.WriteString("- conversation_dir: " + conversationDir + "\n")
	sb.WriteString("- cc_work_dir: " + workDir + "\n")
	writeFile("global self.md", globalSelfPathForProxyDir(conversationDir), stableFileMaxRunes, false)
	writeFile("style.md", filepath.Join(conversationDir, "style.md"), stableFileMaxRunes, false)
	writeFile("profile.md", filepath.Join(conversationDir, "profile.md"), stableFileMaxRunes, false)
	writeFile("MEMORY.md", filepath.Join(workDir, "MEMORY.md"), stableFileMaxRunes, false)
	now := time.Now()
	for i := 0; i < recentNaturalDays; i++ {
		dateKey := naturalDate(now.AddDate(0, 0, -i))
		writeFile("memory/"+dateKey+".md", filepath.Join(workDir, "memory", dateKey+".md"), recentFileMaxRunes, true)
	}
	return strings.TrimSpace(sb.String())
}

// ccActionAllowed 检查 CC 轮次的对外动作是否在这条 CC 的边界内。
// 轮次属于某条 CC 但这条 CC 已经查不到时，一律拒绝，不按旧订阅放行。
func (e *Engine) ccActionAllowed(item *InboxItem, actions ...ActionType) error {
	if item == nil || item.CCID == "" {
		return nil
	}
	var rule CCRule
	if t, ok := e.ccTakeoverFor(item.SubscriptionID); ok && t.rule.ID == item.CCID {
		rule = t.rule
	} else {
		stored, found, err := e.store.GetCC(item.CCID)
		if err != nil {
			return fmt.Errorf("cc %s: %w", item.CCID, err)
		}
		if !found {
			return fmt.Errorf("cc %s no longer exists; this round cannot act externally", item.CCID)
		}
		rule = stored
	}
	for _, a := range actions {
		if !rule.allows(a) {
			return fmt.Errorf("cc %s does not allow action %q", item.CCID, a)
		}
	}
	return nil
}

type ccRoundState int

const (
	ccRoundLegacy  ccRoundState = iota // 没有接管 CC：走旧体系
	ccRoundActive                      // 有可用的接管 CC：按 Stand 跑
	ccRoundBlocked                     // 有接管 CC 但用不了：停下
)

// beginCCRound 在轮次开始时判断这个对话此刻是否被接管；可用就给轮次打上 Stand 和 CC，
// 并把这份接管固定到轮次结束。
func (e *Engine) beginCCRound(subID, itemID string) (ccTakeover, ccRoundState, string) {
	ws := e.ccWorkspace()
	if ws == nil || e.store == nil {
		return ccTakeover{}, ccRoundLegacy, ""
	}
	e.ccTakeovers.reloadMu.Lock()
	rule, found, err := e.store.TakeoverCC(subID)
	var t ccTakeover
	if err == nil && found {
		t = resolveCCTakeover(ws, rule)
	}
	e.ccTakeovers.mu.Lock()
	if e.ccTakeovers.bySub == nil {
		e.ccTakeovers.bySub = map[string]ccTakeover{}
	}
	switch {
	case err != nil:
		// 读不到接管 CC 时不知道该谁处理：停下，不当成「没有接管」。
		e.ccTakeovers.mu.Unlock()
		e.ccTakeovers.reloadMu.Unlock()
		return ccTakeover{}, ccRoundBlocked, "load takeover cc: " + err.Error()
	case !found:
		delete(e.ccTakeovers.bySub, subID)
	default:
		e.ccTakeovers.bySub[subID] = t
	}
	e.ccTakeovers.mu.Unlock()
	e.ccTakeovers.reloadMu.Unlock()
	if !found {
		return ccTakeover{}, ccRoundLegacy, ""
	}
	if t.broken != "" {
		return t, ccRoundBlocked, t.broken
	}
	if _, err := e.store.MutateItem(itemID, func(i *InboxItem) {
		i.StandID, i.CCID = t.rule.StandID, t.rule.ID
	}); err != nil {
		return t, ccRoundBlocked, "record cc attribution: " + err.Error()
	}
	e.ccTakeovers.mu.Lock()
	if e.ccTakeovers.pinned == nil {
		e.ccTakeovers.pinned = map[string]ccTakeover{}
	}
	e.ccTakeovers.pinned[subID] = t
	e.ccTakeovers.mu.Unlock()
	return t, ccRoundActive, ""
}

// blockCCRound 把用不了接管 CC 的轮次收成 ignored，并写明原因。
func (e *Engine) blockCCRound(itemID, reason string) {
	slog.Warn("cc: round stopped because takeover cc is unusable", "item", itemID, "reason", reason)
	e.updateItem(itemID, func(i *InboxItem) {
		if !isTerminalStatus(i.Status) {
			i.Status = StatusIgnored
			i.Error = "接管 CC 不可用：" + reason
			i.UpdatedAt = time.Now()
		}
	})
}

// finishCCRound 在 CC 轮次结束后解除固定、记下缓存会话，并往工作子目录的当天记录追加一行。
func (e *Engine) finishCCRound(sub dingconfig.SubscriptionConfig, t ccTakeover, itemID string) {
	e.ccTakeovers.mu.Lock()
	delete(e.ccTakeovers.pinned, sub.ID)
	e.ccTakeovers.mu.Unlock()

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
	path := filepath.Join(t.workDir, "memory", naturalDate(now)+".md")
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
