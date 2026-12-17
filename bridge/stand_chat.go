package bridge

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// Stand 对话：本人在控制台里选一个 Stand 直接说话，和钉钉里的对话无关。
//
// 每个 Stand 有一条内部的对话 CC（来源 kind 为 chat、ref 是 Stand 的 id，CC 的 id 由 Stand 的 id
// 算出，第一次说话时才建）。本人说一句就是一个控制台发起的轮次，打上这条 CC 后照叠加 CC 的
// 轮次跑：Stand 的 AGENTS.md 链、Stand 底下的「对话」目录、这条 CC 自己的缓存会话
// （cc:<id>:proxy），不接收任何对话的消息。
//
// 账号、平台和默认 Agent 借「我自己」对话的配置，所以轮次记在它名下、在它的 worker 里排队；
// 但不带它的全局管理身份，发送策略固定为请求批准（见 deriveCCSub、EffectiveSendPolicy）。
//
// 当前会话记在 state.db 的 stand_chats。新开会话是换一个会话 id 并丢掉缓存会话：
// 旧会话的轮次留在处理记录里，只是不再属于当前对话；Stand 的文件和记忆不动。
// Stand 没了，重读 CC 时把这一行和对话 CC 一起清掉。

// standChatFolder 是对话 CC 的工作子目录：Stand 底下的「对话」。
const standChatFolder = "对话"

var (
	// ErrStandChatNoSelf：没有「我自己」对话，Stand 对话借不到账号和 Agent 设置。
	ErrStandChatNoSelf = errors.New("还没有「我自己」对话，Stand 对话要借它的账号和 Agent 设置；登录钉钉、等它建好后再试")
	// ErrStandChatBusy：这个 Stand 的对话还有轮次没跑完，不能新开会话。
	ErrStandChatBusy = errors.New("这个对话还有一轮在处理，等它结束或中断后再新开会话")
)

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

// StartStandChat 把本人说的一句话交给这个 Stand：建一个控制台发起的轮次，记到当前会话上。
// 和控制台给对话发指令一样立即返回，处理异步进行；「我自己」对话的 worker 正忙时排在后面。
func (e *Engine) StartStandChat(standID, content string, attachments ...platformapi.Attachment) (*InboxItem, error) {
	content = strings.TrimSpace(content)
	if content == "" && len(attachments) == 0 {
		return nil, fmt.Errorf("console instruction is empty")
	}
	ws, err := e.standChatWorkspace(standID)
	if err != nil {
		return nil, err
	}
	base, ok := e.standChatBase()
	if !ok {
		return nil, ErrStandChatNoSelf
	}
	e.ccs.chatMu.Lock()
	defer e.ccs.chatMu.Unlock()
	chat, err := e.currentStandChat(standID)
	if err != nil {
		return nil, err
	}
	rule, err := e.ensureStandChatCC(ws, standID)
	if err != nil {
		return nil, err
	}
	return e.startConsoleRound(base, content, attachments, func(item *InboxItem) {
		item.CCID, item.StandID, item.CCStacked = rule.ID, standID, true
		item.ChatSession = chat.SessionID
		item.SendPolicy = rule.EffectiveSendPolicy()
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

// standChatBase 是 Stand 对话借配置的那个对话：「我自己」（叠着它的接管 CC，和别处读到的一致）。
func (e *Engine) standChatBase() (dingconfig.SubscriptionConfig, bool) {
	e.pollMu.RLock()
	defer e.pollMu.RUnlock()
	for _, sub := range e.cfg.Subscriptions {
		if isSelfConversation(sub) {
			return e.applyCCTakeover(sub), true
		}
	}
	return dingconfig.SubscriptionConfig{}, false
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
// 记到这个 Stand 当前的会话上（它就是在当前会话的上下文里跑的）。origin 不是 Stand 对话时不动。
func (e *Engine) continueStandChat(next, origin *InboxItem) {
	if origin == nil || origin.ChatSession == "" {
		return
	}
	next.CCID, next.StandID, next.CCStacked = origin.CCID, origin.StandID, true
	next.ChatSession, next.SendPolicy = origin.ChatSession, dingconfig.SendPolicyApproval
	if chat, found, err := e.store.GetStandChat(origin.StandID); err == nil && found {
		next.ChatSession = chat.SessionID
	}
}

// sameStandChat 报告两个轮次是不是同一路：同属一个 Stand 的对话，或都不是 Stand 对话。
// Stand 对话和「我自己」对话共用一个 worker，引导和排队的输入只在同一路里转。
func sameStandChat(a, b *InboxItem) bool {
	lane := func(item *InboxItem) string {
		if item == nil || item.ChatSession == "" {
			return ""
		}
		return item.CCID
	}
	return lane(a) == lane(b)
}
