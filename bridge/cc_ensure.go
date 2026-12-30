package bridge

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
)

// 每个对话始终有一条接管 CC。
//
// 产品里不再有「对话没交给任何 Stand」这种状态。对话一建立，就有一个为它建的 Stand
// （.stand/stand.yaml 里的 conversation_id 记着它；起名之前放在 workspace 的 conversations/ 下），
// 和一条把它整体交出去的接管 CC。ensureConversationCC 把这两样补齐，可以反复调用：
//
//   - 启动时对全部对话：之前就有的对话照它原来的触发条件和发送策略建，行为不变；
//   - 对话刚建立（手动添加、自动发现）：照这类对话的默认规则建；
//   - 接管 CC 被删，或它指向的 Stand 没了：重新建一条，回到对话自己的 Stand；
//   - 别的入口建的对话（Fork、群命令、整份配置保存）：每个轮询周期开头和轮次开始时补上。
//
// 没接 Stand 树（workspace 打不开、只起引擎不起 server）时补不了，对话仍走旧的订阅路径。

// ccSeed 说明新建的接管 CC 交给谁、触发条件和边界从哪来。
type ccSeed int

const (
	// ccSeedDefaultRule：新对话，照这类对话的默认规则（runtime.default_subscriptions.<kind>）。
	ccSeedDefaultRule ccSeed = iota
	// ccSeedSubscription：接手已有的对话，照对话配置上原来的触发条件和发送策略，交给它自己的 Stand。
	ccSeedSubscription
	// ccSeedOwnStand：接管 CC 被删或它的 Stand 没了，回到对话自己的 Stand；其余照默认规则。
	ccSeedOwnStand
)

var errCCWorkspaceUnavailable = errors.New("workspace unavailable")

// defaultSubscriptionKindFor 是一个对话适用哪一类默认规则：群聊是 group_mentions，其余是 direct。
func defaultSubscriptionKindFor(sub dingconfig.SubscriptionConfig) string {
	if sub.Source.Type == "group" {
		return dingconfig.DefaultSubscriptionKindGroupMentions
	}
	return dingconfig.DefaultSubscriptionKindDirect
}

// isSelfConversation：「我自己」这个对话（订阅上记着 owner_name）。
func isSelfConversation(sub dingconfig.SubscriptionConfig) bool {
	return strings.TrimSpace(sub.OwnerName) != ""
}

// conversationFolder 由对话名得到接管 CC 的工作子目录名。
func conversationFolder(name string) string {
	if folder := tree.SanitizeName(name); folder != "" {
		return folder
	}
	return "对话"
}

func newCCID() (string, error) {
	var random [6]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("generate cc id: %w", err)
	}
	return "cc_" + hex.EncodeToString(random[:]), nil
}

// ensureConversationCC 保证一个对话有自己的 Stand 和一条接管 CC，返回这次有没有改动。
// 幂等，并发调用串行执行；调用方不能持有 pollMu。
func (e *Engine) ensureConversationCC(sub dingconfig.SubscriptionConfig, seed ccSeed) (bool, error) {
	e.ccs.ensureMu.Lock()
	defer e.ccs.ensureMu.Unlock()
	changed, errs := e.ensureConversationCCsLocked([]dingconfig.SubscriptionConfig{sub}, seed)
	if changed {
		e.reloadCCsEnsureLocked()
	}
	return changed, errs[0]
}

// ensureConversationCCs 给一批对话补齐，失败的只记日志。full 为 true 时连「自己的 Stand 还在不在」
// 一起查（启动时用，扫一遍树）；否则只看缓存里有没有接管 CC，都有就不碰磁盘（每个轮询周期开头用）。
func (e *Engine) ensureConversationCCs(subs []dingconfig.SubscriptionConfig, seed ccSeed, full bool) {
	ws := e.ccWorkspace()
	if ws == nil || e.store == nil {
		return
	}
	hasOwnStand := map[string]bool{}
	if full {
		stands, err := ws.Stands()
		if err != nil {
			slog.Warn("cc: list stands before ensuring takeover cc", "error", err)
			return
		}
		for _, stand := range stands {
			if stand.ConversationID != "" {
				hasOwnStand[stand.ConversationID] = true
			}
		}
	}
	var pending []dingconfig.SubscriptionConfig
	e.ccs.mu.RLock()
	for _, sub := range subs {
		b, ok := e.ccs.byCC[e.ccs.takeover[sub.ID]]
		if ok && !b.standMissing && (!full || hasOwnStand[sub.ID]) {
			continue
		}
		pending = append(pending, sub)
	}
	e.ccs.mu.RUnlock()
	if len(pending) == 0 {
		return
	}
	e.ccs.ensureMu.Lock()
	defer e.ccs.ensureMu.Unlock()
	changed, errs := e.ensureConversationCCsLocked(pending, seed)
	if e.ccs.ensureErrs == nil {
		e.ccs.ensureErrs = map[string]string{}
	}
	for i, sub := range pending {
		// 同一个对话同一个原因只报一次，免得每个轮询周期都刷一条
		reason := ""
		if errs[i] != nil {
			reason = errs[i].Error()
		}
		if reason != "" && e.ccs.ensureErrs[sub.ID] != reason {
			slog.Warn("cc: ensure takeover cc", "subscription", sub.ID, "error", errs[i])
		}
		e.ccs.ensureErrs[sub.ID] = reason
	}
	if changed {
		e.reloadCCsEnsureLocked()
	}
}

// ensureConversationCCsLocked 给一批对话补齐，调用方持有 ensureMu。不管多少个对话，树只扫两遍：
// 建 Stand 时一遍，建完取快照一遍。返回有没有改动，以及和入参一一对应的错误。
func (e *Engine) ensureConversationCCsLocked(subs []dingconfig.SubscriptionConfig, seed ccSeed) (bool, []error) {
	errs := make([]error, len(subs))
	fail := func(err error) (bool, []error) {
		for i := range errs {
			errs[i] = err
		}
		return false, errs
	}
	ws := e.ccWorkspace()
	if ws == nil || e.store == nil {
		return fail(errCCWorkspaceUnavailable)
	}
	conversations := make([]tree.ConversationRef, len(subs))
	for i, sub := range subs {
		conversations[i] = tree.ConversationRef{ID: sub.ID, Name: sub.Name}
	}
	own, created, err := ws.EnsureConversationStands(conversations)
	if err != nil {
		return fail(fmt.Errorf("conversation stand: %w", err))
	}
	changed := false
	paths := []string{tree.ConversationsDir}
	for i := range created {
		if created[i] {
			paths = append(paths, own[i].Path)
		}
	}
	if len(paths) > 1 {
		changed = true
		e.emit("tree_changed", map[string]any{"paths": paths})
	}
	view := ccTreeView(ws)
	for i, sub := range subs {
		one, err := e.ensureTakeoverLocked(view, sub, own[i], seed)
		changed = changed || one
		errs[i] = err
	}
	return changed, errs
}

// ensureTakeoverLocked 保证一个对话有接管 CC；own 是它自己的 Stand，view 是建好 Stand 之后的快照。
func (e *Engine) ensureTakeoverLocked(view tree.View, sub dingconfig.SubscriptionConfig, own tree.Stand, seed ccSeed) (bool, error) {
	old, found, err := e.store.TakeoverCC(sub.ID)
	if err != nil {
		return false, err
	}
	state := CCStateActive
	if found {
		_, err := view.Stand(old.StandID)
		if err == nil {
			return false, nil
		}
		if !errors.Is(err, tree.ErrNotFound) {
			return false, err
		}
		// 接管 CC 指向的 Stand 没了：换一条，回到对话自己的 Stand。原来暂停着的仍然暂停。
		seed, state = ccSeedOwnStand, old.State
	}
	rule, err := e.newConversationCC(view, sub, own, seed)
	if err != nil {
		return false, err
	}
	rule.State = state
	changed := false
	if found {
		// 新的那条拼得出来才删旧的，不让对话落到一条接管 CC 都没有。
		if err := e.store.DeleteCC(old.ID); err != nil && !errors.Is(err, ErrCCNotFound) {
			return false, err
		}
		e.discardCCSession(old.ID)
		e.emit("cc_changed", map[string]any{"id": old.ID})
		changed = true
	}
	stored, err := e.store.PutCC(rule, time.Now())
	if errors.Is(err, ErrCCTakeoverExists) {
		// 别处刚给它建了一条
		return changed, nil
	}
	if err != nil {
		return changed, err
	}
	e.emit("cc_changed", map[string]any{"id": stored.ID})
	return true, nil
}

// newConversationCC 拼出一条系统建的接管 CC（还没存）。
func (e *Engine) newConversationCC(ws tree.View, sub dingconfig.SubscriptionConfig, own tree.Stand, seed ccSeed) (CCRule, error) {
	id, err := newCCID()
	if err != nil {
		return CCRule{}, err
	}
	rule := CCRule{
		ID: id, StandID: own.ID, Folder: conversationFolder(sub.Name), Takeover: true,
		Source: CCSource{Kind: CCSourceConversation, Ref: sub.ID}, CreatedBy: CCCreatedBySystem,
	}
	var boundary CCBoundary
	self := isSelfConversation(sub)
	switch {
	case seed == ccSeedSubscription:
		rule.When = CCWhen{
			TriggerScope: sub.EffectiveTriggerScope(), TriggerKeywords: sub.TriggerKeywords,
			TriggerMatch: sub.TriggerMatch, ReactionEmoji: sub.ReactionEmoji,
		}.Clone()
		boundary.SendPolicy = sub.SendPolicy
	case self:
		// 「我自己」：什么消息都处理，给自己的回复不等批准。
		rule.When = CCWhen{TriggerScope: dingconfig.TriggerScopeAll}
		boundary.SendPolicy = dingconfig.SendPolicyAuto
	default:
		def, _ := e.runtimeConfigSnapshot().DefaultSubscriptions.Rule(defaultSubscriptionKindFor(sub))
		def = def.Clone()
		rule.When, rule.Prompt = def.When, def.Prompt
		boundary = CCBoundary{AllowedActions: def.Boundary.AllowedActions, SendPolicy: def.Boundary.SendPolicy}
		if seed == ccSeedDefaultRule && def.StandID != "" {
			// 默认规则指定的 Stand 还在就交给它，不在了交给对话自己的 Stand。
			if _, err := ws.Stand(def.StandID); err == nil {
				rule.StandID = def.StandID
			} else if !errors.Is(err, tree.ErrNotFound) {
				return CCRule{}, err
			}
		}
	}
	if self && seed != ccSeedOwnStand {
		rule.StandID = tree.RootID
	}
	if boundary.SendPolicy == dingconfig.SendPolicyApproval {
		boundary.SendPolicy = ""
	}
	if boundary.AllowedActions != nil || boundary.SendPolicy != "" {
		rule.Boundary = &boundary
	}
	if err := normalizeCC(&rule); err != nil {
		return CCRule{}, err
	}
	// 接手旧订阅时，对话名也可能与 Stand 里的文件（如 AGENTS.md）重名。
	// 与已有 Stand 冲突时一样，用对话短 ID 区分，已有接管 CC 的目录保持不变。
	dir, err := ws.Abs(rule.StandID, rule.Folder)
	if err == nil && seed == ccSeedSubscription {
		if info, statErr := os.Stat(dir); statErr == nil && info.Mode().IsRegular() {
			err = tree.ErrInvalidPath
		}
	}
	if errors.Is(err, tree.ErrInvalidPath) {
		sum := sha256.Sum256([]byte(sub.ID))
		rule.Folder += "-" + hex.EncodeToString(sum[:4])
		if _, err := ws.Abs(rule.StandID, rule.Folder); err != nil {
			return CCRule{}, fmt.Errorf("folder %s: %w", rule.Folder, err)
		}
	} else if err != nil {
		return CCRule{}, fmt.Errorf("folder %s: %w", rule.Folder, err)
	}
	return rule, nil
}

// removePlaceholderConversationStand 在对话被删之后收掉它还没起名的 Stand；起过名的留着。
// 还有别的 CC 指着它时也留着，不删别的对话正在用的目录。返回删掉的路径（没删为空）。
func (e *Engine) removePlaceholderConversationStand(subID string) (string, error) {
	ws := e.ccWorkspace()
	if ws == nil || e.store == nil {
		return "", nil
	}
	stands, err := ws.Stands()
	if err != nil {
		return "", err
	}
	for _, stand := range stands {
		if stand.ConversationID != subID || !stand.Placeholder {
			continue
		}
		rules, err := e.store.ListCC(CCFilter{StandID: stand.ID})
		if err != nil {
			return "", err
		}
		if len(rules) > 0 {
			return "", nil
		}
		if err := ws.RemovePlaceholderStand(stand.ID); err != nil {
			return "", err
		}
		return stand.Path, nil
	}
	return "", nil
}
