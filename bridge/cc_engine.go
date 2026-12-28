package bridge

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// CC 的处理路径。
//
// 每条 CC 解析成一份 ccBinding（Stand、工作子目录、AGENTS.md 链、边界）。一个 CC 轮次按
// 「对话配置 + 这条 CC 的覆盖」跑：触发条件用 CC 的、Agent 用 Stand 的、工作目录是 Stand
// 底下的工作子目录、发送策略和允许动作用 CC 的；覆盖后的配置带着 CCID，会话 key 是
// cc:<id>:proxy，所以每条 CC 有自己的缓存会话，和对话原来的会话互不相干。
// worker、轮次、CLI 回调、草稿与批准、执行回投都原样复用。
//
//   - 接管 CC：每个对话始终有一条（见 cc_ensure.go），对话的消息整体由它处理。读订阅配置的唯一
//     入口（subscriptionWithConfigLockHeld）直接叠上它的覆盖；轮次开始时打上它的 Stand 和 CC。
//   - 叠加 CC：分派后在自己的通道上排队（见 lane.go），不进对话的消息去重索引。
//     纯规则逐条开轮，开启语义匹配的 CC 可聚合和续接本通道命中的消息。
//   - 旧的订阅路径只剩没接 Stand 树（workspace 打不开、只起引擎）时还会走到；它同时是 CC 轮次
//     叠加覆盖的底子。
//
// 用不了（暂停、工作子目录或规则读不到、库读失败）的 CC 不处理：接管 CC 让整个对话停下，不回退
// 旧体系或根 Stand；叠加 CC 只是不触发。接管 CC 指向的 Stand 没了是例外：对话回到它自己的 Stand。
//
//   - Stand 对话的 CC（来源 kind 为 chat，见 stand_chat.go）：不由消息触发，本人在控制台里对 Stand
//     说一句就建一个轮次，照叠加 CC 的轮次跑；它不进 takeover 和 stacked 两张表。它所在的范围是
//     Stand 对话自己的（standChatScopeID），不是任何对话。
//
// 会话只是缓存：Stand 说明、交办说明和工作目录都进 system prompt 和 runtime 指纹，换 Stand、
// 换工作子目录、改说明都会让旧会话失配，下一轮自然开新会话；冷启动只读对话资料和工作子目录。
// CC 轮次不做会话轮换，执行一个任务一个会话。

// ccBinding 是一条 CC 解析好的结果；引擎在锁内只读它，不碰文件系统。
type ccBinding struct {
	rule    CCRule
	stand   tree.Stand
	workDir string     // 工作子目录的绝对路径
	agents  []tree.Doc // 从根到这个 Stand 的 AGENTS.md
	broken  string     // 用不了的原因；非空时不处理
	// standMissing：用不了是因为 Stand 找不到了。接管 CC 遇到这种情况会回到对话自己的 Stand。
	standMissing bool
}

type ccCache struct {
	// ensureMu 串行化「给对话补接管 CC」（见 cc_ensure.go）。
	// 锁顺序：ensureMu → reloadMu → mu；持有 pollMu 时不获取 ensureMu 和 reloadMu。
	ensureMu sync.Mutex
	// ensureErrs 记每个对话上一次补失败的原因，同一个原因只报一次。由 ensureMu 保护。
	ensureErrs map[string]string
	// reloadMu 串行化重读（读库、读树都在它里面做），较慢的旧快照不会盖掉较新的。
	reloadMu sync.Mutex
	// chatMu 串行化 Stand 对话的「建轮次」和「新开会话」，轮次不会落到刚换掉的会话上。
	// 它在最外层：持有 pollMu、ensureMu 或 reloadMu 时不获取。
	chatMu    sync.Mutex
	mu        sync.RWMutex
	workspace tree.Workspace
	byCC      map[string]ccBinding // 全部对话来源的 CC，加上各 Stand 对话的 CC
	takeover  map[string]string    // 对话 → 接管 CC
	semantic  map[string][]string
	stacked   map[string][]string // 对话 → 叠加 CC（只含 active）
	// pinned 是正在跑的 CC 轮次固定下来的那份解析：一轮从开始到结束只按一份配置跑，
	// 中途改 CC 只影响下一轮。running 记每个范围自己那条通道上此刻在跑哪条 CC 的轮次
	// （一条通道同一时间只跑一个轮次）；叠加 CC 的通道不记在这里（见 lane.go）。
	pinned  map[string]ccBinding
	running map[string]string
}

func ccSessionKey(ccID string) string {
	return "cc:" + ccID + ":proxy"
}

// SetWorkspace 接上 Stand 树，并载入全部 CC。
func (e *Engine) SetWorkspace(ws tree.Workspace) {
	e.ccs.mu.Lock()
	e.ccs.workspace = ws
	e.ccs.mu.Unlock()
	e.reloadCCs()
}

// SetPluginManager 为 Engine 装配插件管理器，使 Stand 提示词可按权限注入插件 Skills 与受控动作。
func (e *Engine) SetPluginManager(pm *PluginManager) {
	e.plugins.Store(pm)
}

// SetVersions 为 Engine 装配知识库版本库，供文档变化 CC 核对资料范围与修订。
func (e *Engine) SetVersions(v *tree.Versions) {
	e.versions.Store(v)
}

func (e *Engine) knowledgeVersions() *tree.Versions {
	return e.versions.Load()
}

func (e *Engine) ccWorkspace() tree.Workspace {
	e.ccs.mu.RLock()
	defer e.ccs.mu.RUnlock()
	return e.ccs.workspace
}

// reloadCCs 重新读全部 CC 并解析 Stand；CC 或树变化后调用。
// 接管 CC 指向的 Stand 已经不在的对话，顺手回到它自己的 Stand。调用方不能持有 pollMu。
func (e *Engine) reloadCCs() {
	e.ccs.ensureMu.Lock()
	e.reloadCCsEnsureLocked()
	e.ccs.ensureMu.Unlock()
	e.dropInvalidRoutes()
}

// reloadCCsEnsureLocked 是 reloadCCs 的本体，调用方持有 ensureMu。
func (e *Engine) reloadCCsEnsureLocked() {
	defer e.syncTimerCCs()
	// 回落之后要再读一遍才生效；回落建的 CC 指向对话自己的 Stand，第二遍不会再有要回落的。
	for range 2 {
		var gone []dingconfig.SubscriptionConfig
		standGone, chatGone := e.loadCCs()
		e.dropStandChats(chatGone)
		for _, subID := range standGone {
			if sub, ok := e.rawSubscription(subID); ok {
				gone = append(gone, sub)
			}
		}
		if len(gone) == 0 {
			return
		}
		repaired, errs := e.ensureConversationCCsLocked(gone, ccSeedOwnStand)
		for i, err := range errs {
			if err != nil {
				slog.Warn("cc: takeover stand is gone and the conversation could not fall back to its own stand", "subscription", gone[i].ID, "error", err)
			}
		}
		if !repaired {
			return
		}
	}
}

// loadCCs 是重读里读库、读树的那一步；返回接管 CC 指向的 Stand 已经不在的对话，
// 以及有对话记录但已经不在的 Stand。
func (e *Engine) loadCCs() (standGone, chatGone []string) {
	e.ccs.reloadMu.Lock()
	defer e.ccs.reloadMu.Unlock()
	ws := e.ccWorkspace()
	byCC := map[string]ccBinding{}
	takeover := map[string]string{}
	stacked := map[string][]string{}
	semantic := map[string][]string{}
	if ws != nil && e.store != nil {
		e.recoverPendingCCRelocation(ws)
		rules, err := e.store.ListCC(CCFilter{SourceKind: CCSourceConversation})
		if err != nil {
			// 读不到就让已知的 CC 全部停下，不能当成「没有 CC」放回旧体系。
			slog.Warn("cc: load rules", "error", err)
			e.ccs.mu.Lock()
			for id, b := range e.ccs.byCC {
				b.broken = "load cc rules: " + err.Error()
				e.ccs.byCC[id] = b
			}
			e.ccs.mu.Unlock()
			return nil, nil
		}
		// 整批 CC 对着同一份 Stand 快照解析，树只扫一遍。
		view := ccTreeView(ws)
		chatGone = e.loadStandChatCCs(view, byCC)
		// 插件、文档和定时轮次按 CC ID 找配置，不参与消息匹配。分开加载，单个来源损坏不影响其他来源。
		for _, kind := range []string{CCSourcePlugin, CCSourceDoc, CCSourceTimer, CCSourceScript} {
			triggered, err := e.store.ListCC(CCFilter{SourceKind: kind})
			if err != nil {
				slog.Warn("cc: load trigger rules", "kind", kind, "error", err)
				continue
			}
			for _, rule := range triggered {
				if _, chat := standChatScopeStand(rule.Source.Ref); rule.scheduled() && chat {
					continue
				}
				byCC[rule.ID] = resolveCC(view, rule)
			}
		}
		for _, rule := range rules {
			b := resolveCC(view, rule)
			byCC[rule.ID] = b
			if rule.When.Semantic != nil && b.broken == "" && rule.State == CCStateActive {
				semantic[rule.Source.Ref] = append(semantic[rule.Source.Ref], rule.ID)
			}
			if rule.Takeover {
				takeover[rule.Source.Ref] = rule.ID
				if b.standMissing {
					standGone = append(standGone, rule.Source.Ref)
				}
			} else if rule.State == CCStateActive {
				stacked[rule.Source.Ref] = append(stacked[rule.Source.Ref], rule.ID)
			}
		}
	}
	e.ccs.mu.Lock()
	e.ccs.semantic = semantic
	e.ccs.byCC, e.ccs.takeover, e.ccs.stacked = byCC, takeover, stacked
	e.ccs.mu.Unlock()
	return standGone, chatGone
}

// ccBinding 返回一条 CC 的解析（正在跑的轮次优先用固定下来的那份）。
func (e *Engine) ccBinding(ccID string) (ccBinding, bool) {
	e.ccs.mu.RLock()
	defer e.ccs.mu.RUnlock()
	if b, ok := e.ccs.pinned[ccID]; ok {
		return b, true
	}
	b, ok := e.ccs.byCC[ccID]
	return b, ok
}

// ccTakeoverFor 返回这个对话的接管 CC（可能用不了）。
// Stand 对话的范围只有一条 CC（它的对话 CC），整个范围由它处理；这条 CC 还没建或还没载入时
// 返回 false，读到的就是范围自己的配置。
func (e *Engine) ccTakeoverFor(subID string) (ccBinding, bool) {
	if standID, isChat := standChatScopeStand(subID); isChat {
		b, found := e.ccBinding(standChatCCID(standID))
		return b, found
	}
	e.ccs.mu.RLock()
	id, ok := e.ccs.takeover[subID]
	e.ccs.mu.RUnlock()
	if !ok {
		return ccBinding{}, false
	}
	b, found := e.ccBinding(id)
	if !found {
		return ccBinding{rule: CCRule{ID: id}, broken: "cc not loaded"}, true
	}
	return b, true
}

// activeCCTakeover 只返回可用的接管 CC。
func (e *Engine) activeCCTakeover(subID string) (ccBinding, bool) {
	b, ok := e.ccTakeoverFor(subID)
	if !ok || b.broken != "" {
		return ccBinding{}, false
	}
	return b, true
}

// ccTreeView 取一份 Stand 快照来解析 CC；快照取不到（比如树里有重复的 Stand id）时直接对着树解析，
// 每条 CC 各自得到同样的错误。
func ccTreeView(ws tree.Workspace) tree.View {
	view, err := ws.View()
	if err != nil {
		return ws
	}
	return view
}

// resolveCC 找到 Stand、算出工作子目录（不存在就建好，并放一份 MEMORY.md）、读 AGENTS.md 链。
// 任何一步失败都记成 broken：宁可不处理，也不在缺规则或缺目录的情况下处理。
func resolveCC(ws tree.View, rule CCRule) ccBinding {
	b := ccBinding{rule: rule}
	fail := func(format string, args ...any) ccBinding {
		b.broken = fmt.Sprintf(format, args...)
		slog.Warn("cc: unusable; it will not process", "cc", rule.ID, "takeover", rule.Takeover, "reason", b.broken)
		return b
	}
	stand, err := ws.Stand(rule.StandID)
	if err != nil {
		b.standMissing = errors.Is(err, tree.ErrNotFound)
		if rule.State != CCStateActive {
			b.broken = "cc paused"
			return b
		}
		return fail("stand %s: %v", rule.StandID, err)
	}
	if rule.State != CCStateActive {
		b.broken = "cc paused"
		return b
	}
	b.stand = stand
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
	b.workDir = workDir
	if b.agents, err = ws.AgentsChain(rule.StandID); err != nil {
		return fail("AGENTS.md chain: %v", err)
	}
	return b
}

func initialCCMemory(folder string) string {
	return "# " + filepath.Base(folder) + "\n\n这类事情的长期记录：结论、约定、待跟进。\n"
}

// initCCFolder 第一次用到工作子目录时建好它，并放一份空的 MEMORY.md 和 memory/。
func initCCFolder(workDir, folder string) error {
	if err := os.MkdirAll(filepath.Join(workDir, "memory"), 0o755); err != nil {
		return err
	}
	memoryPath := filepath.Join(workDir, "MEMORY.md")
	if _, err := os.Stat(memoryPath); errors.Is(err, os.ErrNotExist) {
		return dingconfig.WriteFileAtomic(memoryPath, []byte(initialCCMemory(folder)), 0o644)
	} else if err != nil {
		return err
	}
	return nil
}

// 额外消息、插件和定时触发都使用触发 CC 的独立通道和发送策略。
func (item *InboxItem) bindTriggeredCC(rule *CCRule) {
	item.CCID, item.StandID, item.CCStacked = rule.ID, rule.StandID, true
	item.SendPolicy = rule.EffectiveSendPolicy()
}

// 追问、执行进度和结果回到原 CC。定时轮次保留原计划点、检查结果和收件目标。
func (item *InboxItem) inheritCCRoute(origin *InboxItem) {
	item.CCID, item.StandID, item.CCStacked = origin.CCID, origin.StandID, origin.CCStacked
	item.ChatSession = origin.ChatSession
	if origin.isTimer() {
		item.TimerDueAt, item.SendPolicy, item.Source = origin.TimerDueAt, origin.SendPolicy, origin.Source
		item.ScriptResult, item.ScriptHitEventID = origin.ScriptResult, origin.ScriptHitEventID
	}
}

// relocateCCFolders 用 move 把树里的一项从 from 改名或移动到 to，用着它（或它里面的目录）的 CC 一起改过去。
// CC 按名字记着工作子目录，不跟过去的话，重读时会在旧名字下建一个空的，这类事以前的记忆就断了。
// 返回改过的 CC；跟不过去的在动文件之前拒绝。Stand 自己被移动时不用管：工作子目录是相对它的。
func (e *Engine) relocateCCFolders(ws tree.Workspace, from, to string, move, undo func() error) ([]string, error) {
	moved, err := e.relocateCCFoldersLocked(ws, from, to, move, undo)
	for _, id := range moved {
		e.discardCCSession(id)
	}
	return moved, err
}

func (e *Engine) relocateCCFoldersLocked(ws tree.Workspace, from, to string, move, undo func() error) (moved []string, err error) {
	// 挡住重读和补建 CC：它们会在改到一半时按旧名字把目录建回来。
	e.ccs.ensureMu.Lock()
	defer e.ccs.ensureMu.Unlock()
	e.ccs.reloadMu.Lock()
	defer e.ccs.reloadMu.Unlock()
	if e.store == nil {
		return nil, move()
	}
	refuse := func(msg string) ([]string, error) {
		return nil, httpError{status: http.StatusUnprocessableEntity, msg: msg}
	}
	inside := func(path, dir string) bool { return path == dir || strings.HasPrefix(path, dir+"/") }
	stands, err := ws.Stands()
	if err != nil {
		return nil, err
	}
	standByID := make(map[string]tree.Stand, len(stands))
	for _, st := range stands {
		standByID[st.ID] = st
	}
	var moves []CCFolderMove
	expectedIDs := make(map[string]bool)
	for _, kind := range []string{"", CCSourceChat} {
		rules, err := e.store.ListCC(CCFilter{SourceKind: kind})
		if err != nil {
			return nil, err
		}
		for _, rule := range rules {
			stand, ok := standByID[rule.StandID]
			if !ok || inside(stand.Path, from) {
				continue
			}
			if folder := path.Join(stand.Path, rule.Folder); inside(folder, from) {
				if kind == CCSourceChat {
					return refuse("这是和 Stand 对话用的目录，位置是固定的")
				}
				e.ccs.mu.RLock()
				_, busy := e.ccs.pinned[rule.ID]
				e.ccs.mu.RUnlock()
				if busy {
					return refuse("有对话正在用这个目录处理消息，等它处理完再试")
				}
				next := to + strings.TrimPrefix(folder, from)
				if stand.Path != "" && !inside(next, stand.Path) {
					return refuse("这是「" + stand.Name + "」处理对话用的目录，不能移到它外面")
				}
				nextFolder := strings.TrimPrefix(strings.TrimPrefix(next, stand.Path), "/")
				if _, err := ws.Abs(rule.StandID, nextFolder); err != nil {
					return refuse("这是「" + stand.Name + "」处理对话用的目录，不能放到这里")
				}
				moves = append(moves, CCFolderMove{
					ID:         rule.ID,
					StandID:    rule.StandID,
					FromFolder: rule.Folder,
					ToFolder:   nextFolder,
					Version:    ccVersion(rule),
				})
				expectedIDs[rule.ID] = true
			}
		}
	}
	if len(moves) == 0 {
		return nil, move()
	}
	if err := e.store.SavePendingCCRelocation(PendingCCRelocation{From: from, To: to, Moves: moves}); err != nil {
		return nil, err
	}
	if err := move(); err != nil {
		_ = e.store.ClearPendingCCRelocation()
		return nil, err
	}
	verifyNoNew := func(all []CCRule) error {
		for _, rule := range all {
			if expectedIDs[rule.ID] {
				continue
			}
			stand, ok := standByID[rule.StandID]
			if !ok || inside(stand.Path, from) {
				continue
			}
			if folder := path.Join(stand.Path, rule.Folder); inside(folder, from) {
				return fmt.Errorf("%w: new cc %s targets %s", ErrCCFolderConflict, rule.ID, from)
			}
		}
		return nil
	}
	moved, err = e.store.RelocateCCFolders(moves, time.Now(), verifyNoNew)
	if err != nil {
		undoErr := undo()
		if undoErr == nil {
			_ = e.store.ClearPendingCCRelocation()
		}
		return nil, errors.Join(err, undoErr)
	}
	return moved, nil
}

// recoverPendingCCRelocation 在重读 CC 并初始化目录前检查上次是否残留未提交的目录迁移：
// 若磁盘已经移到 to 且 from 已不在，则在事务内幂等补齐所有受影响 CC 的 Folder，避免 initCCFolder 按旧名重建空目录。
func (e *Engine) recoverPendingCCRelocation(ws tree.Workspace) {
	if e.store == nil || ws == nil {
		return
	}
	pending, err := e.store.PendingCCRelocation()
	if err != nil {
		slog.Warn("cc: read pending folder relocation", "error", err)
		return
	}
	if pending == nil {
		return
	}
	_, _, fromErr := ws.LocalPath(pending.From)
	_, _, toErr := ws.LocalPath(pending.To)
	if errors.Is(fromErr, tree.ErrNotFound) && toErr == nil {
		recovery := make([]CCFolderMove, len(pending.Moves))
		for i, m := range pending.Moves {
			m.Version = ""
			recovery[i] = m
		}
		updated, recErr := e.store.RelocateCCFolders(recovery, time.Now(), nil)
		if recErr != nil {
			slog.Warn("cc: recover pending folder relocation", "from", pending.From, "to", pending.To, "error", recErr)
			return
		}
		slog.Info("cc: recovered pending folder relocation", "from", pending.From, "to", pending.To, "updated", len(updated))
		return
	}
	if clearErr := e.store.ClearPendingCCRelocation(); clearErr != nil {
		slog.Warn("cc: clear stale pending folder relocation", "error", clearErr)
	}
}

// deriveCCSub 在对话配置上叠加一条 CC 的覆盖，结果带着 CCID。
func deriveCCSub(base dingconfig.SubscriptionConfig, b ccBinding) dingconfig.SubscriptionConfig {
	sub := base
	sub.CCID = b.rule.ID
	if b.rule.Source.Kind == CCSourceChat || b.rule.scheduled() {
		// 定时轮次始终以普通身份执行。Stand 对话借「我自己」对话的账号和平台设置，但不带它的全局管理身份：
		// 对话里的 Agent 不能替本人批准草稿、改对话和 CC。
		sub.OwnerName, sub.AgentRole = "", dingconfig.AgentRoleStandard
	}
	if b.broken != "" {
		sub.TriggerScope = dingconfig.TriggerScopeNone
		sub.SendPolicy = dingconfig.SendPolicyApproval
		return sub
	}
	// 触发条件整组取 CC 的；CC 一项都没写才沿用对话原来的。
	if when := b.rule.When; !when.IsZero() {
		sub.TriggerScope = when.TriggerScope
		sub.TriggerKeywords = when.TriggerKeywords
		sub.TriggerMatch = when.TriggerMatch
		sub.ReactionEmoji = when.ReactionEmoji
	}
	if b.stand.ProxyAgent != "" {
		sub.ProxyAgent = b.stand.ProxyAgent
	}
	if b.stand.ExecutionAgent != "" {
		sub.ExecutionAgent = b.stand.ExecutionAgent
	}
	sub.Proxy.WorkDir = b.workDir
	sub.SendPolicy = b.rule.EffectiveSendPolicy()
	return sub
}

// applyCCTakeover 在对话配置上叠加接管 CC 的覆盖；没有接管 CC 或已经是某条 CC 的配置时原样返回。
func (e *Engine) applyCCTakeover(sub dingconfig.SubscriptionConfig) dingconfig.SubscriptionConfig {
	if sub.CCID != "" {
		return sub
	}
	b, ok := e.ccTakeoverFor(sub.ID)
	if !ok {
		return sub
	}
	return deriveCCSub(sub, b)
}

// subscriptionForItem 返回处理某个轮次时用的配置：属于某条 CC 的轮次按那条 CC 叠加，
// 其余按对话（有接管就叠加接管）。
func (e *Engine) subscriptionForItem(item *InboxItem) (dingconfig.SubscriptionConfig, bool) {
	e.pollMu.RLock()
	defer e.pollMu.RUnlock()
	return e.subscriptionForItemLocked(item)
}

func (e *Engine) subscriptionForItemLocked(item *InboxItem) (dingconfig.SubscriptionConfig, bool) {
	if item == nil {
		return dingconfig.SubscriptionConfig{}, false
	}
	base, ok := e.rawSubscriptionLocked(item.SubscriptionID)
	if !ok {
		return base, false
	}
	if item.UIActor != "" {
		base.AgentRole, base.OwnerName = dingconfig.AgentRoleStandard, ""
		base.ExecutionPolicy = dingconfig.ExecutionPolicyDisabled
		base.AllowCrossSubscriptionCoordination = new(bool)
	}
	if item.CCID == "" {
		if item.UIInstanceID != "" {
			return base, true
		}
		return e.applyCCTakeover(base), true
	}
	b, found := e.ccBinding(item.CCID)
	if !found {
		b = ccBinding{rule: CCRule{ID: item.CCID}, broken: "cc not found"}
	}
	sub := deriveCCSub(base, b)
	if item.isTimer() || item.ConsoleOrigin && item.CCVersion != "" || item.continuationInternalOnly() {
		sub.AgentRole, sub.OwnerName = dingconfig.AgentRoleStandard, ""
	}
	if item.scriptAlert() {
		sub.ExecutionPolicy = dingconfig.ExecutionPolicyDisabled
		sub.AllowCrossSubscriptionCoordination = new(bool)
	}
	// 通道以轮次自己为准：叠加 CC 的轮次在它那条 CC 的通道上（见 lane.go）。
	sub.Lane = itemLane(item)
	return sub, true
}

// proxyRuntimeKey 找某个对话（某个轮次）此刻对应的 Proxy runtime：轮次属于 CC 就是 CC 的会话；
// 不知道轮次时，看这个对话正在跑的 CC 轮次，再看接管 CC，最后是对话原来的会话。
func (e *Engine) proxyRuntimeKey(subID, itemID string) string {
	subID = proxyBindingScope(subID) // 调用方手里可能是 Proxy 会话的绑定值（处理键）
	if itemID != "" {
		if item := e.store.ItemSnapshot(itemID); item != nil && item.SubscriptionID == subID {
			if item.CCID != "" {
				return ccSessionKey(item.CCID)
			}
			return sessionKey(subID, "proxy")
		}
	}
	e.ccs.mu.RLock()
	running, takeover := e.ccs.running[subID], e.ccs.takeover[subID]
	e.ccs.mu.RUnlock()
	if standID, isChat := standChatScopeStand(subID); isChat {
		// Stand 对话的范围只有它的对话 CC 这一个会话。
		return ccSessionKey(standChatCCID(standID))
	}
	if running != "" {
		return ccSessionKey(running)
	}
	if takeover != "" {
		return ccSessionKey(takeover)
	}
	return sessionKey(subID, "proxy")
}

// discardCCSession 丢掉一条 CC 的实际会话（runtime 和持久化的会话 id）：删 CC、改来源时调用，
// 同 id 重建或换了来源都不能接续旧会话。
func (e *Engine) discardCCSession(ccID string) {
	for _, key := range []string{ccSessionKey(ccID), "execution:cc:" + ccID} {
		if err := e.discardRuntimeSessionAtBoundary(key); err != nil {
			slog.Warn("cc: discard session", "cc", ccID, "key", key, "error", err)
		}
	}
}

// ccStandPrompt 是接到 system prompt 末尾的 Stand 说明；不是 CC 的配置或 CC 用不了时为空。
// command 是这个 Agent 调用 cc-stand 的命令前缀。
func (e *Engine) ccStandPrompt(sub dingconfig.SubscriptionConfig, command string) string {
	if sub.CCID == "" {
		return ""
	}
	b, ok := e.ccBinding(sub.CCID)
	if !ok || b.broken != "" {
		return ""
	}
	var base string
	if b.rule.Source.Kind == CCSourceChat && !hasSendTarget(sub) {
		// 没有连接任何消息平台账号的 Stand 对话：明说不能对外发送，免得 Agent 反复提交被拒绝的动作。
		base = buildCCStandPrompt(b, "现在没有连接任何消息平台的账号：这个对话里不能对外发送消息、表情或待办，提交这类动作会被拒绝。本人要求对外发送时，直接告诉本人需要先在控制台连接消息平台（例如登录钉钉）。")
	} else if (b.rule.Source.Kind == CCSourcePlugin || b.rule.Source.Kind == CCSourceDoc) && !hasSendTarget(sub) {
		base = buildCCStandPrompt(b, "现在没有连接任何消息平台的账号：不能对外发送消息、表情或待办，提交这类动作会被拒绝。需要对外发送时，在输出里告诉本人先在控制台连接消息平台（例如登录钉钉）。")
	} else {
		base = buildCCStandPrompt(b)
	}
	if pm := e.plugins.Load(); pm != nil {
		if extra := buildStandPluginPromptSection(pm, b, command); extra != "" {
			return base + "\n" + extra
		}
	}
	return base
}

func buildStandPluginPromptSection(pm *PluginManager, b ccBinding, command string) string {
	if pm == nil {
		return ""
	}
	actions := pm.AllowedActionsForCC(b.stand.ID, b.rule.Boundary)
	skills := pm.ActiveSkillsForStand(b.stand.ID)
	if len(actions) == 0 && len(skills) == 0 {
		return ""
	}
	var sb strings.Builder
	writePromptHeading(&sb, 3, "可用插件能力（已通过插件授权与当前 CC 边界）")
	if len(actions) > 0 {
		writePromptBullet(&sb, fmt.Sprintf("可通过 `%s plugin act <plugin>:<action> --params '<json>'` 调用以下受控动作（按当前轮次的身份执行，后端会再次校验权限与 CC 边界）：", command))
		if slices.ContainsFunc(actions, func(a StandPluginActionSummary) bool { return a.WritesExternally }) {
			// 不按当前策略增减动作：系统提示词对三档发送策略相同，切换策略不换会话（见 docs/send-policy-design.md）。
			if b.rule.Source.Kind == CCSourceChat {
				writePromptBullet(&sb, "标着「对外写入」的动作在这个对话里不能执行：Stand 对话的发送策略固定为请求批准，不能改。不要调用，也不要建议本人切换策略，把要做的内容告诉本人，由本人在控制台操作。")
			} else {
				writePromptBullet(&sb, "标着「对外写入」的动作只有本轮 `send_policy` 是 `auto` 或 `always` 时才能执行，执行后立即生效。是 `approval` 时会被拒绝：不要调用，把要做的内容告诉本人，由本人在控制台操作。")
			}
		}
		for _, item := range actions {
			var params []string
			for _, p := range item.Action.Params {
				req := ""
				if p.Required {
					req = "*"
				}
				params = append(params, p.Name+req)
			}
			paramHint := ""
			if len(params) > 0 {
				paramHint = "，参数：" + strings.Join(params, ", ")
			}
			effect := ""
			if item.WritesExternally {
				effect = " · 对外写入"
			}
			writePromptBullet(&sb, fmt.Sprintf("`%s`（%s · %s%s）：%s%s", item.CommandRef, item.PluginName, item.Action.Name, effect, item.Action.Description, paramHint))
		}
	}
	if len(skills) > 0 {
		writePromptHeading(&sb, 4, "插件 Skills 指南")
		for _, sk := range skills {
			content := truncatePromptRunes(strings.TrimSpace(sk.Content), 1200)
			if content == "" {
				continue
			}
			fmt.Fprintf(&sb, "##### %s / %s\n%s\n\n", sk.PluginName, sk.Path, content)
		}
	}
	return strings.TrimSpace(sb.String()) + "\n"
}

// hasSendTarget 报告一份配置有没有对外发送的目标（对话、对端或账号）。
func hasSendTarget(sub dingconfig.SubscriptionConfig) bool {
	source := sub.Source
	return strings.TrimSpace(source.Target) != "" || strings.TrimSpace(source.TargetOpenID) != "" || strings.TrimSpace(source.ConversationID) != ""
}

// buildCCStandPrompt 拼出接到 system prompt 末尾的 Stand 说明；notes 是追加在工作约定里的额外条目。
func buildCCStandPrompt(b ccBinding, notes ...string) string {
	var sb strings.Builder
	writePromptHeading(&sb, 2, "Stand："+b.stand.Name)
	if b.rule.Source.Kind == CCSourceChat {
		fmt.Fprintf(&sb, "这是本人在控制台里直接和 Stand「%s」说话（CC `%s`），不属于任何钉钉对话：上文的订阅只提供账号和平台设置，它的消息不是这次对话的上下文。直接输出就是给本人的答复；只有本人在这一轮明确要求对外发送时才提交动作，提交后要等本人批准才会发出。身份、安全和发送边界仍以上文为准；怎么做事以下面为准。\n\n", b.stand.Name, b.rule.ID)
	} else if b.rule.Source.Kind == CCSourcePlugin {
		fmt.Fprintf(&sb, "这是插件触发器交给 Stand「%s」的事（CC `%s`），不属于任何钉钉对话：上文的订阅只提供账号和平台设置，它的消息不是这件事的上下文。直接输出的内容会留给本人查看。身份、安全和发送边界仍以上文为准；怎么做事以下面为准。\n\n", b.stand.Name, b.rule.ID)
	} else if b.rule.Source.Kind == CCSourceDoc {
		fmt.Fprintf(&sb, "这是知识库文档变化触发交给 Stand「%s」的事（CC `%s`），不属于任何钉钉对话：上文的订阅只提供账号和平台设置，它的消息不是这件事的上下文。直接输出的内容会留给本人查看。身份、安全和发送边界仍以上文为准；怎么做事以下面为准。\n\n", b.stand.Name, b.rule.ID)
	} else if b.rule.scheduled() {
		fmt.Fprintf(&sb, "定时 CC `%s` 由 Stand「%s」处理。默认直接向本人汇报。仅在定时规则或本人本轮指令明确要求且当前权限允许时执行对外动作。\n\n", b.rule.ID, b.stand.Name)
	} else if b.rule.Takeover {
		fmt.Fprintf(&sb, "这个对话已经交给 Stand「%s」处理（CC `%s`）。身份、安全和发送边界仍以上文为准；怎么做事以下面为准。\n\n", b.stand.Name, b.rule.ID)
	} else {
		fmt.Fprintf(&sb, "这个对话里命中 CC `%s` 的消息交给 Stand「%s」处理；对话本身另有处理方，你只管这条 CC 交办的事。身份、安全和发送边界仍以上文为准；怎么做事以下面为准。\n\n", b.rule.ID, b.stand.Name)
	}
	writePromptBullet(&sb, fmt.Sprintf("工作目录是 `%s`，这一类事情的状态都放在这里。", b.workDir))
	writePromptBullet(&sb, "开工前先读工作目录里的 MEMORY.md 和 memory/ 下最近两天的记录；形成的结论、约定和待跟进写回 MEMORY.md，过程追加到 memory/YYYY-MM-DD.md。")
	writePromptBullet(&sb, "上文提到的订阅状态目录只用来读对话资料（profile.md、style.md）；这件事的记忆不要写到那里，也不要从那里的旧记忆接续。")
	writePromptBullet(&sb, "会话随时可能换新，没写进文件的东西下次就没了；不要依赖会话里的记忆。")
	if allowed := b.rule.Boundary; allowed != nil && allowed.AllowedActions != nil {
		if len(allowed.AllowedActions) == 0 && b.rule.scheduled() {
			writePromptBullet(&sb, "这条定时 CC 不允许任何对外动作。完成后直接输出正文向本人汇报。")
		} else if len(allowed.AllowedActions) == 0 {
			writePromptBullet(&sb, "这条 CC 只整理信息，不对外做任何动作：用 ignore 收尾。")
		} else {
			writePromptBullet(&sb, "这条 CC 只允许这些对外动作："+strings.Join(allowed.AllowedActions, "、")+"。")
		}
	}
	for _, note := range notes {
		writePromptBullet(&sb, note)
	}
	// 定时任务随该期 timer_task 交付。放进系统提示会让追问或修改要求时的会话因提示词变化而重建。
	if prompt := strings.TrimSpace(b.rule.Prompt); prompt != "" && !b.rule.scheduled() {
		writePromptHeading(&sb, 3, "交办说明")
		sb.WriteString(prompt)
		sb.WriteString("\n")
	}
	if len(b.agents) > 0 {
		writePromptHeading(&sb, 3, "AGENTS.md（从根到这个 Stand，下层更具体）")
		for _, doc := range b.agents {
			writePromptHeading(&sb, 4, doc.Path)
			sb.WriteString(strings.TrimSpace(doc.Content))
			sb.WriteString("\n")
		}
	}
	return sb.String()
}

// ccBindingForItem 返回轮次所属 CC 的可用解析。
func (e *Engine) ccBindingForItem(itemID string) (ccBinding, bool) {
	item := e.store.ItemSnapshot(itemID)
	if item == nil || item.CCID == "" {
		return ccBinding{}, false
	}
	b, ok := e.ccBinding(item.CCID)
	if !ok || b.broken != "" {
		return ccBinding{}, false
	}
	return b, true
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
	return e.checkCCActions(item, false, actions...)
}

func (e *Engine) checkCCActions(item *InboxItem, approved bool, actions ...ActionType) error {
	if item.continuationInternalOnly() {
		return errContinuationInternal
	}
	if item == nil || item.CCID == "" {
		return nil
	}
	rule, ok := CCRule{}, false
	// 点名、语义匹配、接力和定时轮次都固定了目标，要读最新的 CC 核对，不用缓存。
	if b, found := e.ccBinding(item.CCID); !item.isTimer() && item.CCVersion == "" && item.Continuation == nil && found && b.rule.Source.Ref != "" {
		rule, ok = b.rule, true
	}
	if !ok {
		stored, found, err := e.store.GetCC(item.CCID)
		if err != nil {
			return fmt.Errorf("cc %s: %w", item.CCID, err)
		}
		if !found {
			return fmt.Errorf("cc %s no longer exists; this round cannot act externally", item.CCID)
		}
		rule = stored
	}
	if !compatibleTarget(item, rule) || item.isTimer() && !item.sameTimerTarget(rule) {
		return fmt.Errorf("cc binding changed")
	}
	if item.Continuation != nil && !item.Continuation.To.matches(rule) {
		return errContinuationChanged
	}
	for _, a := range actions {
		if err := rule.checkRoundAction(item, a, approved && len(actions) == 1); err != nil {
			return err
		}
	}
	return nil
}

// ccCandidate 标识一条消息对应的 CC。策略不能改绑 Stand 或改写匹配结果。
type ccCandidate struct {
	subID, messageID, ccID string
	takeover               bool
}

// ccDispatchPolicy 只筛选已命中项。零值是独立处理，所有命中项立即获准交付。
// 启动后固定，可并发调用；同一消息可能重放，判断须无副作用且不等待其他 CC。
type ccDispatchPolicy func(ccCandidate) bool

type ccDispatchAction uint8

const (
	ccIgnore ccDispatchAction = iota
	ccContextOnly
	ccTrigger
)

// decide 在规则或语义结果就绪后调用。接管通道即使不触发，仍负责上下文和原事件结算。
// 策略只能从命中项中筛选，不能把未命中、跳过或失败提升为一次触发。
func (p ccDispatchPolicy) decide(c ccCandidate, hit bool) ccDispatchAction {
	if hit && (p == nil || p(c)) {
		return ccTrigger
	}
	if c.takeover {
		return ccContextOnly
	}
	return ccIgnore
}

// dispatchStackedCCs 只处理纯规则叠加 CC，选中的每条消息各开一个独立轮次。
func (e *Engine) dispatchStackedCCs(base dingconfig.SubscriptionConfig, msg platformapi.Message, verifiedMention, isSelf bool, identityErr error) error {
	e.ccs.mu.RLock()
	ids := append([]string(nil), e.ccs.stacked[base.ID]...)
	e.ccs.mu.RUnlock()
	if len(ids) == 0 {
		return nil
	}
	msgKey := firstNonEmpty(msg.ID, msg.OpenMessageID)
	if msgKey == "" {
		return nil
	}
	var errs []error
	for _, id := range ids {
		b, ok := e.ccBinding(id)
		if !ok || b.broken != "" {
			continue
		}
		// 只看 CC 建立之后的消息：历史同步重放的旧消息不补触发。
		if msg.CreateTimeUnixMilli > 0 && msg.CreateTimeUnixMilli < b.rule.CreatedAt {
			continue
		}
		// 语义 CC 的规则命中也由该通道聚合。
		if b.rule.When.Semantic != nil {
			continue
		}
		ccSub := deriveCCSub(base, b)
		if ccSub.EffectiveTriggerScope() == dingconfig.TriggerScopeNone {
			continue
		}
		hit := e.messageTriggers(ccSub, msg, verifiedMention, isSelf, identityErr)
		candidate := ccCandidate{subID: base.ID, messageID: msgKey, ccID: id}
		if e.ccPolicy.decide(candidate, hit) != ccTrigger {
			continue
		}
		if err := e.startStackedCCRound(base, b, msg, msgKey); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func stackedRoundID(ccID, subID, msgKey string) string {
	sum := sha256.Sum256([]byte(ccID + "\x00" + subID + "\x00" + msgKey))
	return "cc_" + hex.EncodeToString(sum[:12])
}

func (e *Engine) startStackedCCRound(base dingconfig.SubscriptionConfig, b ccBinding, msg platformapi.Message, msgKey string) error {
	// Switching a CC back to rule-only must not make a replay of an earlier
	// routed message eligible for a second round.
	rows, err := e.store.routes("sub_id=? AND msg_id=? AND cc_id=?", base.ID, msgKey, b.rule.ID)
	if err != nil {
		return fmt.Errorf("check prior route for cc %s: %w", b.rule.ID, err)
	}
	if len(rows) > 0 {
		return nil
	}
	item := newRoundItem(base, []platformapi.Message{msg}, nil)
	item.ID = stackedRoundID(b.rule.ID, base.ID, msgKey)
	item.bindTriggeredCC(&b.rule)
	if msg.ID != "" {
		item.TriggeredMessageIDs = []string{msg.ID}
	}
	created, err := e.store.InsertItem(item)
	if err != nil {
		return fmt.Errorf("create stacked round for cc %s: %w", b.rule.ID, err)
	}
	if !created {
		return nil // 同一条消息已经为这条 CC 开过轮次
	}
	e.emit("inbox_created", item)
	// 叠加 CC 的轮次在这条 CC 自己的通道上排队：不等对话自己的轮次，也不等别的叠加 CC。
	laneSub := deriveCCSub(base, b)
	laneSub.Lane = itemLane(item)
	w := e.workerFor(laneSub)
	if w.beginRound(item.ID) {
		w.launchClaimedRound(w.subscriptionSnapshot(), item.ID)
	}
	return nil
}

type ccRoundState int

const (
	ccRoundLegacy  ccRoundState = iota // 不属于任何 CC：走旧体系
	ccRoundActive                      // 属于一条可用的 CC：按 Stand 跑
	ccRoundBlocked                     // 属于一条 CC 但用不了：停下
)

// beginCCRound 在轮次开始时决定它归谁：叠加 CC 的轮次归它自己的 CC；其余看对话此刻有没有接管 CC，
// 有就打上它的 Stand 和 CC。可用的 CC 会固定到轮次结束。
func (e *Engine) beginCCRound(subID, itemID string) (ccBinding, ccRoundState, string) {
	item := e.store.ItemSnapshot(itemID)
	// 没有绑定 CC 的卡片沿用原订阅，排队期间新建的 CC 不能接收它的输入。
	if item != nil && item.UIInstanceID != "" && item.CCID == "" {
		if _, found, err := e.store.TakeoverCC(subID); err != nil || found {
			return ccBinding{}, ccRoundBlocked, "界面所属对话的接管 CC 已变化"
		}
		return ccBinding{}, ccRoundLegacy, ""
	}
	// fixed：轮次已经指定了 CC（叠加、点名、语义匹配或接力），不改由当前的接管 CC 处理。
	fixed := item != nil && (item.CCStacked || item.CCVersion != "" || item.Continuation != nil)
	ws := e.ccWorkspace()
	if e.store == nil {
		return ccBinding{}, ccRoundLegacy, ""
	}
	if ws == nil {
		// 树不可用时，只有确认这个对话没有接管 CC 才能走旧体系。
		if fixed {
			return ccBinding{}, ccRoundBlocked, "workspace unavailable"
		}
		if _, found, err := e.store.TakeoverCC(subID); err != nil || found {
			return ccBinding{}, ccRoundBlocked, "workspace unavailable"
		}
		return ccBinding{}, ccRoundLegacy, ""
	}
	followup := item.timerFollowup()
	if followup {
		// 允许暂停，但同一订阅 ID 已换到别的账号或对话时，不能把旧汇报带过去。
		if sub, ok := e.rawSubscription(subID); !ok || subID != item.SubscriptionID || !item.sameRoundSource(sub.Source) {
			return ccBinding{}, ccRoundBlocked, "定时 CC 所属对话已变更"
		}
	}
	// lookup 重读这个轮次归属的 CC 并解析（跟上 Stand 改名、移动和 AGENTS.md 修改）。
	lookup := func() (b ccBinding, found bool, err error) {
		e.ccs.reloadMu.Lock()
		defer e.ccs.reloadMu.Unlock()
		var rule CCRule
		if fixed {
			rule, found, err = e.store.GetCC(item.CCID)
		} else {
			rule, found, err = e.store.TakeoverCC(subID)
		}
		if err == nil && found {
			if followup {
				if !item.sameTimerTarget(rule) {
					return ccBinding{rule: rule, broken: "定时 CC 已改派"}, true, nil
				}
				// 只为本次续接解析工作目录和 Agent，不能把临时启用的副本写回调度索引。
				resume := rule
				resume.State = CCStateActive
				b = resolveCC(ccTreeView(ws), resume)
				b.rule.State = rule.State
				return b, true, nil
			}
			b = resolveCC(ccTreeView(ws), rule)
			e.ccs.mu.Lock()
			if e.ccs.byCC == nil {
				e.ccs.byCC = map[string]ccBinding{}
			}
			e.ccs.byCC[rule.ID] = b
			e.ccs.mu.Unlock()
		}
		return b, found, err
	}
	b, found, err := lookup()
	if err == nil && !fixed && (!found || b.standMissing) {
		// 对话还没有接管 CC（别的入口刚建的），或它指向的 Stand 没了：补齐再开始，不走旧体系。
		if sub, ok := e.rawSubscription(subID); ok {
			if _, ensureErr := e.ensureConversationCC(sub, ccSeedSubscription); ensureErr != nil {
				return ccBinding{}, ccRoundBlocked, "ensure takeover cc: " + ensureErr.Error()
			}
			b, found, err = lookup()
		}
	}
	switch {
	case err != nil:
		// 读不到 CC 时不知道该谁处理：停下，不当成「没有 CC」。
		return ccBinding{}, ccRoundBlocked, "load cc: " + err.Error()
	case !found && fixed:
		return ccBinding{}, ccRoundBlocked, "cc " + item.CCID + " deleted"
	case !found:
		return ccBinding{}, ccRoundLegacy, ""
	case item.isTimer() && !followup && !e.timerRoundValid(item, b.rule):
		return b, ccRoundBlocked, "定时 CC 已变更或已停用"
	case item != nil && !compatibleTarget(item, b.rule):
		return b, ccRoundBlocked, "CC 已变化，请重新选择"
	case item != nil && item.Continuation != nil && !item.Continuation.To.matches(b.rule):
		return b, ccRoundBlocked, "原接力通道已变更"
	case b.broken != "":
		return b, ccRoundBlocked, b.broken
	}
	if !fixed {
		if _, err := e.store.MutateItem(itemID, func(i *InboxItem) {
			i.StandID, i.CCID = b.rule.StandID, b.rule.ID
		}); err != nil {
			return b, ccRoundBlocked, "record cc attribution: " + err.Error()
		}
	}
	e.ccs.mu.Lock()
	if e.ccs.pinned == nil {
		e.ccs.pinned = map[string]ccBinding{}
		e.ccs.running = map[string]string{}
	}
	e.ccs.pinned[b.rule.ID] = b
	// running 记的是范围自己那条通道上此刻在跑的 CC（不知道轮次时用它找会话）。
	// 叠加 CC 的通道和它并行，不能记进同一格里互相覆盖。
	if itemLane(item) == "" {
		e.ccs.running[subID] = b.rule.ID
	}
	e.ccs.mu.Unlock()
	return b, ccRoundActive, ""
}

// blockCCRound 结束无法执行的轮次。已经交付的定时汇报只记下追问失败原因。
func (e *Engine) blockCCRound(itemID, reason string) {
	slog.Warn("cc: round stopped because its cc is unusable", "item", itemID, "reason", reason)
	e.updateItem(itemID, func(i *InboxItem) {
		if !isTerminalStatus(i.Status) {
			// 追问因删除或改派被拒绝时，保留已经交付的私人汇报。
			if !i.isTimer() || i.Status != StatusPendingReply {
				i.Status = StatusIgnored
			}
			i.Error = "CC 不可用：" + reason
			i.UpdatedAt = time.Now()
		}
	})
}

// finishCCRound 在 CC 轮次结束后解除固定、记下缓存会话，并往工作子目录的当天记录追加一行。
func (e *Engine) finishCCRound(sub dingconfig.SubscriptionConfig, b ccBinding, itemID string) {
	e.ccs.mu.Lock()
	delete(e.ccs.pinned, b.rule.ID)
	if e.ccs.running[sub.ID] == b.rule.ID {
		delete(e.ccs.running, sub.ID)
	}
	e.ccs.mu.Unlock()

	now := time.Now()
	key := ccSessionKey(b.rule.ID)
	if sid := e.store.Session(key); sid != "" {
		if err := e.store.PutCCSession(CCSession{CCID: b.rule.ID, Agent: e.store.SessionAgent(key), SessionID: sid, LastActiveAt: now.UnixMilli()}); err != nil {
			slog.Warn("cc: record session", "cc", b.rule.ID, "error", err)
		}
	}
	item := e.store.ItemSnapshot(itemID)
	if item == nil {
		return
	}
	line := ccRoundLogLine(sub, item, now)
	path := filepath.Join(b.workDir, "memory", naturalDate(now)+".md")
	if err := appendFile(path, line); err != nil {
		slog.Warn("cc: append round log", "cc", b.rule.ID, "path", path, "error", err)
	}
}

func ccRoundLogLine(sub dingconfig.SubscriptionConfig, item *InboxItem, now time.Time) string {
	if item.UIInstanceID != "" {
		source := "本人操作"
		if item.UIActor == "renderer" {
			source = "渲染器回传"
		} else if item.UIActor != "" {
			source = "来客操作"
		}
		return fmt.Sprintf("- %s 界面%s → %s\n", now.Format("15:04"), source, item.Status)
	}
	if item.isTimer() {
		return fmt.Sprintf("- %s 定时 CC（计划 %s）→ %s\n", now.Format("15:04"), item.TimerDueAt.Format(time.RFC3339), item.Status)
	}
	if item.Continuation != nil {
		// 接力包含其他 Stand 的工作资料，不把它写成本人指令，也不将交接正文复制到每日日志。
		label := "内部委托"
		switch item.Continuation.Kind {
		case continuationResult:
			label = "接力回传"
		case continuationWake:
			label = "定时唤醒"
		}
		return fmt.Sprintf("- %s %s → %s\n", now.Format("15:04"), label, item.Status)
	}
	name := firstNonEmpty(sub.Name, sub.ID)
	line := fmt.Sprintf("- %s 「%s」%d 条消息 → %s", now.Format("15:04"), name, len(item.AllMessages()), item.Status)
	if item.ChatSession != "" {
		said := ""
		if n := len(item.Instructions); n > 0 {
			said = oneLine(item.Instructions[n-1].Content, 80)
		}
		line = fmt.Sprintf("- %s 本人：%s → %s", now.Format("15:04"), said, item.Status)
	}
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
		_ = f.Close()
		return err
	}
	return f.Close()
}
