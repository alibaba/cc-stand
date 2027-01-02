package bridge

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// Stand 对话：本人在控制台里选一个 Stand 直接说话，和钉钉里的对话无关。
//
// 每个 Stand 的对话是一个独立的范围（standChatScopeID），不记在任何消息平台的对话名下：
// 有自己的队列、自己的 Agent 会话、自己的资料目录，不依赖任何平台连接。
//
// 每个 Stand 有一条内部的对话 CC（来源 kind 为 chat、ref 是 Stand 的 id，CC 的 id 由 Stand 的 id
// 算出，第一次说话时才建）。本人说一句是一个事件（见 events.go），派发器为它建一个控制台发起的轮次，
// 打上这条 CC 后照叠加 CC 的轮次跑：Stand 的 AGENTS.md 链、Stand 底下的「对话」目录、这条 CC
// 自己的缓存会话（cc:<id>:proxy）。
//
// 这个范围的配置不在 config.yaml 里，由 standChatScopeLocked 现算：Agent 取全局默认（Stand 自己
// 配了就用 Stand 的），发送策略固定为请求批准，不带全局管理身份。对话里需要对外发送时沿用本人
// 当前的默认账号（「我自己」对话所在的平台和账号）；没有连接任何平台时照样能对话，只是不能对外发送。
//
// 当前会话记在 state.db 的 stand_chats。新开会话是换一个会话 id 并丢掉缓存会话：
// 旧会话的轮次留在处理记录里，只是不再属于当前对话；Stand 的文件和记忆不动。
// Stand 没了，重读 CC 时把这一行和对话 CC 一起清掉。
//
// 升级前建的 Stand 对话轮次记在「我自己」对话名下（SubscriptionID 是它的 id、带 ChatSession），
// 不迁移：按 ChatSession 仍能在 Stand 对话页看到，各处用 ChatSession 把它们从「我自己」的视图里排除。

// standChatFolder 是对话 CC 的工作子目录：Stand 底下的「对话」。
const standChatFolder = "对话"

// ErrStandChatBusy：这个 Stand 的对话还有轮次没跑完，不能新开会话。
var ErrStandChatBusy = errors.New("这个对话还有一轮在处理，等它结束或中断后再新开会话")

// standChatScopePrefix 是 Stand 对话这类范围的 id 前缀；后面跟 Stand 的 id。
// 对话的 id 都是 sub_ 开头，两者不会撞。
const standChatScopePrefix = "standchat_"

// standChatScopeID 是一个 Stand 的对话的范围键：轮次的 SubscriptionID、队列、会话绑定都用它。
func standChatScopeID(standID string) string {
	return standChatScopePrefix + standID
}

// standChatScopeStand 从范围键取出 Stand 的 id；不是 Stand 对话的范围时返回 false。
func standChatScopeStand(scopeID string) (string, bool) {
	standID, ok := strings.CutPrefix(scopeID, standChatScopePrefix)
	return standID, ok && standID != ""
}

// standChatScopeLocked 现算一个 Stand 对话范围的配置；调用方持有 pollMu。
// 它是 rawSubscriptionLocked 的一部分：别处按 id 读「对话配置」时，Stand 对话的范围和
// config.yaml 里的对话走同一个入口，但它不在 cfg.Subscriptions 里，所以轮询、补历史、账号修复、
// 合并、清理这些只遍历 cfg.Subscriptions 的平台流程都碰不到它。
func (e *Engine) standChatScopeLocked(id string) (dingconfig.SubscriptionConfig, bool) {
	if _, ok := standChatScopeStand(id); !ok {
		return dingconfig.SubscriptionConfig{}, false
	}
	sub := dingconfig.SubscriptionConfig{
		ID:              id,
		Name:            "Stand 对话",
		Mode:            dingconfig.ModeTranslatePrivate,
		SendPolicy:      dingconfig.SendPolicyApproval,
		ExecutionPolicy: dingconfig.ExecutionPolicyAuto,
		ReactionScope:   dingconfig.ReactionScopeTriggered,
		ReplyMode:       dingconfig.ReplyModeResultOnly,
		AgentRole:       dingconfig.AgentRoleStandard,
		Source:          platformapi.Source{Type: "user"},
		// 和新建的对话一样：允许没有消息锚点的发送。发不发得出去由发送目标和批准决定。
		AllowExtendedSend: true,
	}
	if e.cfg == nil {
		return sub, true
	}
	sub.ProxyAgent = e.cfg.DefaultAgentName("proxy")
	sub.ExecutionAgent = e.cfg.DefaultAgentName("execution")
	// 对外发送沿用本人当前的默认账号：「我自己」对话所在的平台、账号和发送目标，
	// 以及它在这个目标上的发送设置。
	for _, self := range e.cfg.Subscriptions {
		if isSelfConversation(self) {
			sub.Platform, sub.Source = self.Platform, self.Source
			sub.AllowExtendedSend = self.AllowExtendedSend
			sub.ReplyDisclaimer, sub.ReplyDisclaimerText = self.ReplyDisclaimer, self.ReplyDisclaimerText
			break
		}
	}
	return sub, true
}

func standChatCCID(standID string) string {
	sum := sha256.Sum256([]byte(standID))
	return "cc_chat_" + hex.EncodeToString(sum[:6])
}

func newStandChatSessionID() (string, error) {
	var random [6]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("generate chat session id: %w", err)
	}
	return "chat_" + hex.EncodeToString(random[:]), nil
}

// standChatWorkspace 返回 Stand 树，并确认这个 Stand 存在（不存在是 tree.ErrNotFound）。
func (e *Engine) standChatWorkspace(standID string) (tree.Workspace, error) {
	ws := e.ccWorkspace()
	if ws == nil || e.store == nil {
		return nil, errCCWorkspaceUnavailable
	}
	if _, err := ws.Stand(standID); err != nil {
		return nil, err
	}
	return ws, nil
}

// StandChat 返回这个 Stand 的对话当前所在的会话；没聊过就记一条。
// 只是 stand_chats 里的一行，对话 CC 和「对话」目录到第一次说话时才建。
func (e *Engine) StandChat(standID string) (StandChat, error) {
	if _, err := e.standChatWorkspace(standID); err != nil {
		return StandChat{}, err
	}
	return e.currentStandChat(standID)
}

func (e *Engine) currentStandChat(standID string) (StandChat, error) {
	sessionID, err := newStandChatSessionID()
	if err != nil {
		return StandChat{}, err
	}
	return e.store.EnsureStandChat(standID, sessionID, time.Now())
}

// StandChatItems 列一个会话里的轮次，旧的在前。
func (e *Engine) StandChatItems(ctx context.Context, sessionID string) ([]*InboxItem, error) {
	items, err := e.store.ListInboxForChatSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	for i, item := range items {
		items[i] = e.markSelfInboxItem(item)
	}
	return items, nil
}

type uiChatInput struct {
	session, actor, instanceID string
}

// openStandChatRound 为本人对这个 Stand 说的一句话建一个控制台发起的轮次，记到当前会话上；
// eventID 是开出它的事件。只由派发器的处理方调用；入口是 StartStandChat（见 events.go）。
func (e *Engine) openStandChatRound(standID, content string, attachments []platformapi.Attachment, eventID int64, ui *uiChatInput) (*InboxItem, error) {
	content = strings.TrimSpace(content)
	if content == "" && len(attachments) == 0 {
		return nil, fmt.Errorf("console instruction is empty")
	}
	ws, err := e.standChatWorkspace(standID)
	if err != nil {
		return nil, err
	}
	scope, ok := e.rawSubscription(standChatScopeID(standID))
	if !ok {
		return nil, fmt.Errorf("stand chat scope for %q is unavailable", standID)
	}
	e.ccs.chatMu.Lock()
	defer e.ccs.chatMu.Unlock()
	chat, err := e.currentStandChat(standID)
	if err != nil {
		return nil, err
	}
	if ui != nil && ui.session != chat.SessionID {
		return nil, uiGone()
	}
	rule, err := e.ensureStandChatCC(ws, standID)
	if err != nil {
		return nil, err
	}
	// 这个范围自己的资料目录（和对话的 subscriptions/<id>/ 同一个位置规则）：会话绑定文件放在这里，
	// 里面没有任何平台对话的画像和风格。
	if dataDir := e.runtimeConfigSnapshot().DataDir; strings.TrimSpace(dataDir) != "" {
		if err := os.MkdirAll(filepath.Join(ProxyWorkDir(dataDir, scope.ID), "memory"), 0o755); err != nil {
			return nil, fmt.Errorf("prepare stand chat scope dir: %w", err)
		}
	}
	if stand, err := ws.Stand(standID); err == nil && stand.Name != "" {
		scope.Name = "Stand 对话 · " + stand.Name
	}
	return e.openConsoleRound(scope, content, attachments, func(item *InboxItem) {
		item.CCID, item.StandID, item.CCStacked = rule.ID, standID, true
		item.ChatSession = chat.SessionID
		item.SendPolicy = rule.EffectiveSendPolicy()
		item.EventID = eventID
		if ui != nil {
			markUIActor(item, ui.actor, ui.instanceID)
		}
	})
}

// NewStandChatSession 给这个 Stand 的对话新开一个会话：换会话 id，丢掉缓存会话，下一轮冷启动。
// 这个 Stand 的对话还有轮次在排队或处理时返回 ErrStandChatBusy，不打断它。
func (e *Engine) NewStandChatSession(standID string) (StandChat, error) {
	if _, err := e.standChatWorkspace(standID); err != nil {
		return StandChat{}, err
	}
	e.ccs.chatMu.Lock()
	defer e.ccs.chatMu.Unlock()
	ccID := standChatCCID(standID)
	// 没跑完的轮次都还在内存里，不用查归档。
	for _, item := range e.store.ListInboxFor(InboxReadPurposeGuard) {
		if item.ChatSession != "" && item.CCID == ccID && (item.Status == StatusQueued || item.Status == StatusProcessing) {
			return StandChat{}, ErrStandChatBusy
		}
	}
	sessionID, err := newStandChatSessionID()
	if err != nil {
		return StandChat{}, err
	}
	chat, err := e.store.RotateStandChat(standID, sessionID, time.Now())
	if err != nil {
		return StandChat{}, err
	}
	e.discardCCSession(ccID)
	return chat, nil
}

// ensureStandChatCC 保证这个 Stand 有对话 CC；工作子目录是 Stand 底下的「对话」，
// 那个名字已经是另一个 Stand 时换成带短 id 的。调用方持有 chatMu。
func (e *Engine) ensureStandChatCC(ws tree.Workspace, standID string) (CCRule, error) {
	id := standChatCCID(standID)
	folder := standChatFolder
	if _, err := ws.Abs(standID, folder); errors.Is(err, tree.ErrInvalidPath) {
		folder += "-" + strings.TrimPrefix(id, "cc_chat_")[:8]
		if _, err := ws.Abs(standID, folder); err != nil {
			return CCRule{}, fmt.Errorf("folder %s: %w", folder, err)
		}
	} else if err != nil {
		return CCRule{}, fmt.Errorf("folder %s: %w", folder, err)
	}
	old, found, err := e.store.GetCC(id)
	if err != nil {
		return CCRule{}, err
	}
	if found && old.Folder == folder {
		return old, nil
	}
	stored, err := e.store.PutCC(CCRule{
		ID: id, StandID: standID, Folder: folder, State: CCStateActive,
		Source: CCSource{Kind: CCSourceChat, Ref: standID}, CreatedBy: CCCreatedBySystem,
	}, time.Now())
	if err != nil {
		return CCRule{}, err
	}
	if found {
		// 工作子目录换了，旧会话不再接续。
		e.discardCCSession(id)
	}
	return stored, nil
}

// loadStandChatCCs 把各 Stand 对话的 CC 解析进 byCC，返回有对话记录或对话 CC、但已经不在的 Stand。
// 调用方持有 reloadMu；清记录留给调用方在这把锁外面做（dropStandChats）。
func (e *Engine) loadStandChatCCs(view tree.View, byCC map[string]ccBinding) (gone []string) {
	chats, err := e.store.ListStandChats()
	if err != nil {
		slog.Warn("cc: load stand chats", "error", err)
		return nil
	}
	rules, err := e.store.ListCC(CCFilter{SourceKind: CCSourceChat})
	if err != nil {
		slog.Warn("cc: load stand chat rules", "error", err)
		return nil
	}
	missing := map[string]bool{}
	check := func(standID string) bool {
		if isMissing, checked := missing[standID]; checked {
			return isMissing
		}
		_, err := view.Stand(standID)
		missing[standID] = errors.Is(err, tree.ErrNotFound)
		if missing[standID] {
			gone = append(gone, standID)
		}
		return missing[standID]
	}
	for _, chat := range chats {
		check(chat.StandID)
	}
	for _, rule := range rules {
		if !check(rule.StandID) {
			byCC[rule.ID] = resolveCC(view, rule)
		}
	}
	return gone
}

// dropStandChats 清掉已经不在的 Stand 的对话：会话记录、对话 CC 和缓存会话。已有的轮次留在处理记录里。
func (e *Engine) dropStandChats(standIDs []string) {
	for _, standID := range standIDs {
		if err := e.store.DeleteStandChat(standID); err != nil {
			slog.Warn("cc: drop the chat of a stand that is gone", "stand", standID, "error", err)
			continue
		}
		e.discardCCSession(standChatCCID(standID))
	}
}

// continueStandChat 让从一条 Stand 对话轮次上另开的轮次留在这个对话里：同一条对话 CC，
// 记到这个 Stand 当前的会话上。对话内点名或由额外 CC 产生的引导也须留在该 CC 的通道。
func (e *Engine) continueStandChat(next, origin *InboxItem) {
	if origin != nil && origin.ChatSession == "" && (origin.CCStacked || origin.CCVersion != "") {
		next.inheritCCRoute(origin)
		next.CCVersion, next.SendPolicy = origin.CCVersion, origin.SendPolicy
	}
	if origin == nil || origin.ChatSession == "" {
		return
	}
	next.CCID, next.StandID, next.CCStacked = origin.CCID, origin.StandID, true
	next.ChatSession, next.SendPolicy = origin.ChatSession, dingconfig.SendPolicyApproval
	if chat, found, err := e.store.GetStandChat(origin.StandID); err == nil && found {
		next.ChatSession = chat.SessionID
	}
}

// sameStandChat 判断引导能否转入另一轮。定时结果按期隔离，Stand 对话按 Stand 隔离。
// 每个 Stand 的对话有自己的范围和 worker；升级前建的 Stand 对话轮次还记在「我自己」对话名下、
// 和它共用 worker，这个判断保证引导和排队的输入只在同一路里转。
func sameStandChat(a, b *InboxItem) bool {
	// 同一条定时 CC 的各期共用通道，追问只能进入指定的一期，不能转给当前活跃的另一期。
	if a.isTimer() || b.isTimer() {
		return a != nil && b != nil && a.ID == b.ID
	}
	lane := func(item *InboxItem) string {
		if item == nil || item.ChatSession == "" {
			return ""
		}
		return item.CCID
	}
	return lane(a) == lane(b)
}
