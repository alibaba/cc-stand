package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

const (
	richReadTimeout        = 30 * time.Second
	richReadMaxChars       = 50000
	richDreamRefMaxChars   = 5000
	richDreamTotalMaxChars = 60000
	richErrorCacheTTL      = 30 * time.Minute
	richStandaloneScope    = "_standalone"
)

type RichHandle struct {
	Handle    string              `json:"handle"`
	MessageID string              `json:"message_id"`
	MessageAt string              `json:"message_at,omitempty"`
	Sender    string              `json:"sender,omitempty"`
	Ref       platformapi.RichRef `json:"ref"`
	ReadHint  string              `json:"read_hint,omitempty"`
}

type RichReadOptions struct {
	Platform string
	Source   platformapi.Source
	Refresh  bool
	Full     bool
	MaxChars int
}

type RichReadResult struct {
	Status    string                  `json:"status"`
	Handle    string                  `json:"handle,omitempty"`
	MessageID string                  `json:"message_id,omitempty"`
	Ref       platformapi.RichRef     `json:"ref"`
	Content   platformapi.RichContent `json:"content,omitempty"`
	Cached    bool                    `json:"cached,omitempty"`
	Error     string                  `json:"error,omitempty"`
	Hint      string                  `json:"hint,omitempty"`
}

type richCacheEntry struct {
	Ref       platformapi.RichRef     `json:"ref"`
	Content   platformapi.RichContent `json:"content,omitempty"`
	FetchedAt time.Time               `json:"fetched_at,omitempty"`
	Error     string                  `json:"error,omitempty"`
	ErrorAt   time.Time               `json:"error_at,omitempty"`
}

func (e *Engine) RichList(itemID string) ([]RichHandle, error) {
	return e.richList(itemID, false)
}

func (e *Engine) RichListImplicit(itemID string) ([]RichHandle, error) {
	return e.richList(itemID, true)
}

func (e *Engine) richList(itemID string, implicit bool) ([]RichHandle, error) {
	item := e.store.Item(itemID)
	if item == nil {
		return nil, fmt.Errorf("item %q not found", itemID)
	}
	return richHandlesForMessages(item.AllMessages(), itemID, item.SubscriptionID, implicit), nil
}

func (e *Engine) RichReadItem(ctx context.Context, itemID, handle string, opts RichReadOptions) (*RichReadResult, error) {
	item := e.store.Item(itemID)
	if item == nil {
		return nil, fmt.Errorf("item %q not found", itemID)
	}
	handles := richHandlesForMessages(item.AllMessages(), itemID, item.SubscriptionID, false)
	for _, h := range handles {
		if h.Handle == handle || h.Ref.ID == handle || h.MessageID+":"+h.Ref.ID == handle {
			sub, ok := e.subscriptionForItem(item)
			if !ok {
				return nil, fmt.Errorf("subscription %q not found", item.SubscriptionID)
			}
			res := e.resolveRich(ctx, sub, h.Ref, opts)
			res.Handle = h.Handle
			res.MessageID = h.MessageID
			return res, nil
		}
	}
	return nil, fmt.Errorf("rich ref %q not found in item %q", handle, itemID)
}

func (e *Engine) RichReadMessage(ctx context.Context, subID, messageID, refID string, opts RichReadOptions) (*RichReadResult, error) {
	sub, ok := e.subscription(subID)
	if !ok {
		return nil, fmt.Errorf("subscription %q not found", subID)
	}
	msgs, err := e.store.storedMessages(ctx, subID, []string{messageID}, true)
	if err != nil {
		return nil, err
	}
	for _, msg := range msgs {
		if msg.ID != messageID && msg.OpenMessageID != messageID {
			continue
		}
		for _, ref := range msg.RichRefs {
			if ref.ID == refID {
				res := e.resolveRich(ctx, sub, ref, opts)
				res.MessageID = msg.ID
				return res, nil
			}
		}
	}
	return nil, fmt.Errorf("rich ref %q not found on message %q", refID, messageID)
}

func (e *Engine) RichReadDirect(ctx context.Context, ref platformapi.RichRef, opts RichReadOptions) (*RichReadResult, error) {
	instance := firstNonEmpty(opts.Platform, "dingtalkdws")
	adapter := capabilityFor[platformapi.Resources](e, instance)
	if adapter == nil {
		return nil, fmt.Errorf("platform %q: %w", instance, platformapi.ErrUnsupported)
	}
	scope := richSourceScope(instance, opts.Source, richStandaloneScope)
	return e.resolveRichWithReader(ctx, scope, ref, opts, func(ctx context.Context, ref platformapi.RichRef, full bool, maxChars int) (platformapi.RichContent, error) {
		return adapter.ReadRichForSource(ctx, opts.Source, ref, full, maxChars)
	}), nil
}

func (e *Engine) RichSearch(ctx context.Context, kind, query string, limit int) ([]platformapi.RichSearchResult, error) {
	return e.RichSearchFor(ctx, "dingtalkdws", platformapi.Source{}, kind, query, limit)
}
func (e *Engine) RichSearchFor(ctx context.Context, instance string, source platformapi.Source, kind, query string, limit int) ([]platformapi.RichSearchResult, error) {
	instance = firstNonEmpty(instance, "dingtalkdws")
	adapter := capabilityFor[platformapi.ResourceSearch](e, instance)
	if adapter == nil {
		return nil, fmt.Errorf("platform %q: %w", instance, platformapi.ErrUnsupported)
	}
	ctx, cancel := context.WithTimeout(ctx, richReadTimeout)
	defer cancel()
	return adapter.SearchRichForSource(ctx, source, kind, query, limit)
}
func richSourceScope(instance string, source platformapi.Source, scope string) string {
	return platformapi.AccountKey(platformapi.AccountKey(firstNonEmpty(instance, "dingtalkdws"), source.Profile), scope)
}

func richHandlesForMessages(msgs []platformapi.Message, itemID, subID string, implicit bool) []RichHandle {
	var out []RichHandle
	for mi, msg := range msgs {
		for _, ref := range msg.RichRefs {
			handle := fmt.Sprintf("msg%d_%s", mi+1, ref.ID)
			h := RichHandle{
				Handle:    handle,
				MessageID: firstNonEmpty(msg.ID, msg.OpenMessageID),
				MessageAt: msg.CreateTime,
				Sender:    msg.Sender,
				Ref:       ref,
			}
			if implicit {
				h.ReadHint = fmt.Sprintf("cc-stand rich read %s", handle)
			} else if itemID != "" {
				h.ReadHint = fmt.Sprintf("cc-stand rich read %s %s", itemID, handle)
			} else if subID != "" && h.MessageID != "" {
				h.ReadHint = fmt.Sprintf("cc-stand rich read --subscription %s --message %s %s", subID, h.MessageID, ref.ID)
			}
			out = append(out, h)
		}
	}
	return out
}

func (e *Engine) resolveRich(ctx context.Context, sub dingconfig.SubscriptionConfig, ref platformapi.RichRef, opts RichReadOptions) *RichReadResult {
	adapter := capabilityFor[platformapi.Resources](e, sub.Platform)
	if adapter == nil {
		res := &RichReadResult{Status: "error", Ref: ref}
		res.Error = fmt.Sprintf("platform %q not available", sub.Platform)
		res.Hint = richErrorHint(ref)
		return res
	}
	return e.resolveRichWithReader(ctx, richSourceScope(sub.Platform, sub.Source, sub.ID), ref, opts, func(ctx context.Context, ref platformapi.RichRef, full bool, maxChars int) (platformapi.RichContent, error) {
		return adapter.ReadRichForSource(ctx, sub.Source, ref, full, maxChars)
	})
}

func (e *Engine) resolveRichWithReader(ctx context.Context, cacheScope string, ref platformapi.RichRef, opts RichReadOptions, read func(context.Context, platformapi.RichRef, bool, int) (platformapi.RichContent, error)) *RichReadResult {
	maxChars := opts.MaxChars
	if maxChars <= 0 {
		maxChars = richReadMaxChars
	}
	cacheScope = fmt.Sprintf("%s:full=%t:chars=%d", cacheScope, opts.Full, maxChars)
	res := &RichReadResult{Status: "ok", Ref: ref}
	if !opts.Refresh {
		if entry, ok := e.readRichCache(cacheScope, ref); ok {
			res.Cached = true
			if entry.Error != "" {
				res.Status = "error"
				res.Error = entry.Error
				res.Hint = richErrorHint(ref)
				return res
			}
			res.Content = entry.Content
			return res
		}
	}
	rctx, cancel := context.WithTimeout(ctx, richReadTimeout)
	defer cancel()
	content, err := read(rctx, ref, opts.Full, maxChars)
	if err != nil {
		res.Status = "error"
		res.Error = err.Error()
		res.Hint = richErrorHint(ref)
		_ = e.writeRichCache(cacheScope, ref, richCacheEntry{Ref: ref, Error: err.Error(), ErrorAt: time.Now()})
		return res
	}
	res.Content = content
	_ = e.writeRichCache(cacheScope, ref, richCacheEntry{Ref: ref, Content: content, FetchedAt: time.Now()})
	return res
}

func (e *Engine) readRichCache(subID string, ref platformapi.RichRef) (richCacheEntry, bool) {
	data, err := os.ReadFile(e.richCachePath(subID, ref))
	if err != nil {
		return richCacheEntry{}, false
	}
	var entry richCacheEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return richCacheEntry{}, false
	}
	if entry.Error != "" && time.Since(entry.ErrorAt) > richErrorCacheTTL {
		return richCacheEntry{}, false
	}
	return entry, true
}

func (e *Engine) writeRichCache(subID string, ref platformapi.RichRef, entry richCacheEntry) error {
	path := e.richCachePath(subID, ref)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return err
	}
	return agentruntime.AtomicWriteFile(path, data, 0o600)
}

func (e *Engine) richCachePath(subID string, ref platformapi.RichRef) string {
	// Cache v2 includes instance, account, subscription and read budget. Old
	// derived caches are left cold because their standalone account was unknown.
	sum := sha256.Sum256([]byte(platformapi.AccountKey(subID, richCacheKey(ref))))
	return filepath.Join(e.runtimeConfigSnapshot().DataDir, "rich", "v2", hex.EncodeToString(sum[:])+".json")
}

func richCacheKey(ref platformapi.RichRef) string {
	return strings.Join([]string{ref.Kind, ref.NodeID, ref.MinutesID, ref.URL}, "|")
}

func richErrorHint(ref platformapi.RichRef) string {
	switch ref.Kind {
	case "doc":
		return "请确认钉钉文档权限、链接或登录态；当前版本只支持 dws doc read。"
	case "minutes":
		return "请确认听记 taskUuid、权限或登录态；缺少明确 ID 时可先用 cc-stand rich search minutes 查询候选。"
	default:
		return "当前版本暂不支持读取该富媒体类型。"
	}
}

func renderRichReadText(res *RichReadResult) string {
	var sb strings.Builder
	sb.WriteString("[")
	sb.WriteString(res.Ref.Kind)
	if res.Handle != "" {
		sb.WriteString(" ")
		sb.WriteString(res.Handle)
	} else if res.Ref.ID != "" {
		sb.WriteString(" ")
		sb.WriteString(res.Ref.ID)
	}
	sb.WriteString("]")
	title := firstNonEmpty(res.Content.Title, res.Ref.Title)
	if title != "" {
		sb.WriteString(" ")
		sb.WriteString(title)
	}
	sb.WriteString("\n")
	if res.MessageID != "" {
		sb.WriteString("source_message: ")
		sb.WriteString(res.MessageID)
		sb.WriteString("\n")
	}
	if res.Ref.URL != "" {
		sb.WriteString("url: ")
		sb.WriteString(res.Ref.URL)
		sb.WriteString("\n")
	}
	if res.Cached {
		sb.WriteString("cached: true\n")
	}
	if res.Status != "ok" {
		sb.WriteString("status: error\nerror: ")
		sb.WriteString(res.Error)
		if res.Hint != "" {
			sb.WriteString("\nhint: ")
			sb.WriteString(res.Hint)
		}
		sb.WriteString("\n")
		return sb.String()
	}
	if res.Content.Truncated {
		sb.WriteString("truncated: true\n")
	}
	sb.WriteString("\n")
	sb.WriteString(strings.TrimSpace(res.Content.Text))
	sb.WriteString("\n")
	return sb.String()
}

func renderRichListText(handles []RichHandle) string {
	if len(handles) == 0 {
		return "（无富媒体引用）\n"
	}
	var sb strings.Builder
	for _, h := range handles {
		sb.WriteString("- handle=")
		sb.WriteString(h.Handle)
		sb.WriteString(" message_id=")
		sb.WriteString(h.MessageID)
		sb.WriteString(" kind=")
		sb.WriteString(h.Ref.Kind)
		if h.Ref.Title != "" {
			sb.WriteString(" title=")
			sb.WriteString(strconv.Quote(h.Ref.Title))
		}
		if h.Ref.URL != "" {
			sb.WriteString(" url=")
			sb.WriteString(h.Ref.URL)
		}
		if h.Ref.NodeID != "" {
			sb.WriteString(" node_id=")
			sb.WriteString(h.Ref.NodeID)
		}
		if h.Ref.MinutesID != "" {
			sb.WriteString(" minutes_id=")
			sb.WriteString(h.Ref.MinutesID)
		}
		if h.ReadHint != "" {
			sb.WriteString("\n  read: ")
			sb.WriteString(h.ReadHint)
		}
		sb.WriteString("\n")
	}
	return sb.String()
}

func (e *Engine) dreamRichContext(ctx context.Context, sub dingconfig.SubscriptionConfig, msgs []platformapi.Message, trace *memoryRunTrace) string {
	remaining := richDreamTotalMaxChars
	var sb strings.Builder
	for _, msg := range msgs {
		for _, ref := range msg.RichRefs {
			if remaining <= 0 {
				sb.WriteString("\n...（富媒体摘录总预算已耗尽）\n")
				return sb.String()
			}
			opts := RichReadOptions{MaxChars: minInt(richDreamRefMaxChars, remaining)}
			res := e.resolveRich(ctx, sub, ref, opts)
			sb.WriteString("\n--- rich ")
			sb.WriteString(ref.Kind)
			sb.WriteString(" ")
			sb.WriteString(ref.ID)
			if msg.ID != "" {
				sb.WriteString(" message_id=")
				sb.WriteString(msg.ID)
			}
			if ref.Title != "" {
				sb.WriteString(" title=")
				sb.WriteString(strconv.Quote(ref.Title))
			}
			sb.WriteString(" ---\n")
			if res.Status != "ok" {
				sb.WriteString("读取失败: ")
				sb.WriteString(res.Error)
				sb.WriteString("\n")
				e.recordMemoryRunText(trace, "富媒体读取失败："+ref.Kind+" "+ref.ID+" "+res.Error)
				continue
			}
			text := strings.TrimSpace(res.Content.Text)
			if text == "" {
				sb.WriteString("（空内容）\n")
				continue
			}
			sb.WriteString(text)
			if res.Content.Truncated {
				sb.WriteString("\n（富媒体正文已截断）")
			}
			sb.WriteString("\n")
			remaining -= len([]rune(text))
		}
	}
	return strings.TrimSpace(sb.String())
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// Proxy tool calls inherit their subscription's account; standalone calls may
// explicitly select an instance/account, with legacy DWS as the manual default.
func (s *Server) richRequestScope(r *http.Request, instance, account string) (string, platformapi.Source, error) {
	if id := strings.TrimSpace(r.Header.Get(ProxySubscriptionHeader)); id != "" {
		sub, ok := s.engine.subscription(id)
		if !ok {
			return "", platformapi.Source{}, fmt.Errorf("subscription %q not found", id)
		}
		if (instance != "" && instance != sub.Platform) || (account != "" && account != sub.Source.Profile) {
			return "", platformapi.Source{}, httpError{status: http.StatusBadRequest, msg: "rich resource scope conflicts with active subscription"}
		}
		return sub.Platform, sub.Source, nil
	}
	return firstNonEmpty(instance, "dingtalkdws"), platformapi.Source{Profile: account}, nil
}
