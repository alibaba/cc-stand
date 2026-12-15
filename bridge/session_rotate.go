package bridge

// session_rotate.go — proxy session 自动轮转的辅助工具。
//
// 背景与决策见 docs/session-auto-rotate.md。
// 三层机制入口在 engine.go 的 runAgentTurn 包装层。

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

const (
	// rotationReasonSizeThreshold: 层 1 命中 — jsonl 超过配置的 threshold_bytes。
	rotationReasonSizeThreshold = "size_threshold"
	// rotationReasonAPIBodyLimit: 层 3 命中 — Anthropic API 返回 6MB body 超限。
	rotationReasonAPIBodyLimit = "api_body_limit"

	// handoffToolResultTruncateBytes: 抽 handoff 输入时,单个 tool_result 超此字节
	// 只保留头尾摘要,避免图片/大文件读入把 handoff prompt 也撑爆。
	handoffToolResultTruncateBytes = 500
)

// isBodySizeExceededError 检测 Anthropic API 返回的 request body 超 6MB 的错误。
//
// Claude Code CLI 会把这类错误原样透传给 stderr / event.error,典型形式:
//
//	API Error: 400 Exceeded limit on max bytes to request body : 6291456
//
// 匹配两个关键短语以兼容将来 API 措辞小变化。
func isBodySizeExceededError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	if strings.Contains(msg, "max bytes to request body") {
		return true
	}
	if strings.Contains(msg, "Exceeded limit on max bytes") {
		return true
	}
	return false
}

// sessionJSONLPath 返回 Claude Code CLI 存储 sessionID 对应会话的 jsonl 完整路径。
//
// Claude Code 目录结构:~/.claude/projects/<projectKey>/<sessionID>.jsonl
// projectKey 由 workDir 编码而成(见 agent/claudecode/claudecode.go:encodeClaudeProjectKey),
// 但为避免跨包依赖私有函数,这里直接用 glob 兜底 — 本机 project 数量在几十级,
// readdir 开销毫秒级,不构成瓶颈。
//
// sessionID 为空或未找到 → 返回 "" 和 os.ErrNotExist 兼容包装错误。
func sessionJSONLPath(homeDir, sessionID string) (string, error) {
	if sessionID == "" {
		return "", os.ErrNotExist
	}
	pattern := filepath.Join(homeDir, ".claude", "projects", "*", sessionID+".jsonl")
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return "", fmt.Errorf("glob session jsonl: %w", err)
	}
	if len(matches) == 0 {
		return "", os.ErrNotExist
	}
	// 多匹配理论上不该发生(session UUID 全局唯一);取第一个并 log。
	if len(matches) > 1 {
		slog.Warn("session jsonl matched multiple project dirs",
			"session_id", sessionID, "count", len(matches))
	}
	return matches[0], nil
}

// statSessionJSONL 返回 sessionID 对应 jsonl 的字节数。
// 文件不存在 → 返回 (0, nil),视为空 session,不触发 rotate。
// 其他错误(权限等)→ 返回 (0, err)。
func statSessionJSONL(homeDir, sessionID string) (int64, error) {
	path, err := sessionJSONLPath(homeDir, sessionID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	return info.Size(), nil
}

// collectRecentTurnsFromJSONL 从 Claude Code CLI 的 session jsonl 抽最近 n 条
// user/assistant 消息的浓缩文本,用于 DreamHandoff 输入。
//
// 处理规则:
//   - 剔除 content[].type == "image" 的 block(base64 图片,通常几 MB)
//   - 单条 tool_result 内容超 handoffToolResultTruncateBytes 只保留头尾 + [truncated]
//   - 每条消息序列化为一行简明文本 "[HH:MM role]: text"
//   - 只取最后 n 条,保持时间顺序
//
// 出错(文件不存在等)返回空字符串 + err,由调用方决定是否降级。
func collectRecentTurnsFromJSONL(path string, n int) (string, error) {
	if n <= 0 {
		n = 30
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open jsonl: %w", err)
	}
	defer f.Close()

	// 单行可能很大(base64 图片),扩大 bufio 缓冲区上限到 32MB。
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 32*1024*1024)

	// 用环形缓冲保留最后 n 条。
	type turnLine struct {
		ts   string
		role string
		text string
	}
	buf := make([]turnLine, 0, n)
	appendTurn := func(t turnLine) {
		if len(buf) < n {
			buf = append(buf, t)
			return
		}
		copy(buf, buf[1:])
		buf[n-1] = t
	}

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var evt map[string]any
		if err := json.Unmarshal(line, &evt); err != nil {
			continue // 忽略无法 parse 的行
		}
		msg, ok := evt["message"].(map[string]any)
		if !ok {
			continue
		}
		role, _ := msg["role"].(string)
		if role != "user" && role != "assistant" {
			continue
		}
		text := extractTextFromContent(msg["content"])
		text, ok = normalizeHandoffTurn(role, text)
		if !ok {
			continue
		}
		text = truncatePromptRunes(text, 4000)
		ts := ""
		if s, ok := evt["timestamp"].(string); ok {
			if t, err := time.Parse(time.RFC3339, s); err == nil {
				ts = t.Format("15:04")
			}
		}
		appendTurn(turnLine{ts: ts, role: role, text: text})
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("scan jsonl: %w", err)
	}

	var b strings.Builder
	for _, t := range buf {
		if t.ts != "" {
			fmt.Fprintf(&b, "[%s %s] ", t.ts, t.role)
		} else {
			fmt.Fprintf(&b, "[%s] ", t.role)
		}
		b.WriteString(t.text)
		b.WriteString("\n\n")
	}
	return b.String(), nil
}

func collectRecentTurnsFromProvider(ctx context.Context, provider agentruntime.HistoryProvider, sessionID string, n int) (string, error) {
	if n <= 0 {
		n = 30
	}
	entries, err := provider.GetSessionHistory(ctx, sessionID, n)
	if err != nil {
		return "", err
	}
	if len(entries) > n {
		entries = entries[len(entries)-n:]
	}

	var b strings.Builder
	for _, entry := range entries {
		role := strings.TrimSpace(entry.Role)
		if role != "user" && role != "assistant" {
			continue
		}
		content, ok := normalizeHandoffTurn(role, entry.Content)
		if !ok {
			continue
		}
		content = truncatePromptRunes(content, 4000)
		if entry.Timestamp.IsZero() {
			fmt.Fprintf(&b, "[%s] %s\n\n", role, content)
		} else {
			fmt.Fprintf(&b, "[%s %s] %s\n\n", entry.Timestamp.Format("15:04"), role, content)
		}
	}
	return b.String(), nil
}

func normalizeHandoffTurn(role, content string) (string, bool) {
	content = strings.TrimSpace(strings.ToValidUTF8(content, "�"))
	if content == "" {
		return "", false
	}
	if role == "assistant" && content == "READY" {
		return "", false
	}
	if role == "user" && strings.HasPrefix(content, "{") && strings.Contains(content, `"protocol"`) && strings.Contains(content, proxyTurnInputProtocol) {
		input, err := parseProxyTurnInput(content)
		if err != nil {
			return "", false
		}
		input.SessionBootstrap = proxySessionBootstrap{}
		filtered := input.TurnDirectives.Directives[:0]
		for _, directive := range input.TurnDirectives.Directives {
			if directive.Kind != "session_bootstrap" && directive.Kind != "context_priority" {
				filtered = append(filtered, directive)
			}
		}
		input.TurnDirectives.Directives = filtered
		content = mustRenderProxyTurnInput(input)
	}
	if role == "user" && strings.HasPrefix(content, proxySessionColdStartHeader) {
		idx := strings.Index(content, proxySessionCurrentTaskHeader)
		if idx < 0 {
			return "", false
		}
		content = strings.TrimSpace(content[idx+len(proxySessionCurrentTaskHeader):])
		if content == "" || strings.Contains(content, "手动重置后的初始化轮次") {
			return "", false
		}
	}
	return content, true
}

// extractTextFromContent 把 Anthropic Messages API 的 content 字段(可为字符串或
// content-block 数组)转成纯文本,过程中:
//   - 跳过 type=image 的 block(base64 图片)
//   - 对 type=tool_result / type=tool_use 大 payload 做截断
func extractTextFromContent(content any) string {
	switch v := content.(type) {
	case nil:
		return ""
	case string:
		return v
	case []any:
		var b strings.Builder
		for _, item := range v {
			block, ok := item.(map[string]any)
			if !ok {
				continue
			}
			blockType, _ := block["type"].(string)
			switch blockType {
			case "image":
				b.WriteString("[image omitted]\n")
			case "text":
				if s, ok := block["text"].(string); ok {
					b.WriteString(s)
					b.WriteString("\n")
				}
			case "tool_use":
				name, _ := block["name"].(string)
				fmt.Fprintf(&b, "[tool_use %s]\n", name)
			case "tool_result":
				body := stringifyToolResultContent(block["content"])
				if len(body) > handoffToolResultTruncateBytes {
					head := body[:handoffToolResultTruncateBytes/2]
					tail := body[len(body)-handoffToolResultTruncateBytes/2:]
					body = head + "\n…[truncated " + fmt.Sprint(len(body)-handoffToolResultTruncateBytes) + " bytes]…\n" + tail
				}
				b.WriteString("[tool_result] ")
				b.WriteString(body)
				b.WriteString("\n")
			default:
				// 其他类型(如 thinking)保留一个占位
				fmt.Fprintf(&b, "[%s]\n", blockType)
			}
		}
		return b.String()
	default:
		// 其他类型转 json 字符串兜底
		if data, err := json.Marshal(v); err == nil {
			return string(data)
		}
		return fmt.Sprintf("%v", v)
	}
}

// stringifyToolResultContent 把 tool_result 的 content(可为字符串或 block 数组)
// 展平成一段纯文本,同样跳过 image。
func stringifyToolResultContent(content any) string {
	switch v := content.(type) {
	case nil:
		return ""
	case string:
		return v
	case []any:
		var b strings.Builder
		for _, item := range v {
			block, ok := item.(map[string]any)
			if !ok {
				continue
			}
			blockType, _ := block["type"].(string)
			if blockType == "image" {
				b.WriteString("[image omitted]\n")
				continue
			}
			if s, ok := block["text"].(string); ok {
				b.WriteString(s)
			}
		}
		return b.String()
	default:
		if data, err := json.Marshal(v); err == nil {
			return string(data)
		}
		return fmt.Sprintf("%v", v)
	}
}

// readTodayArchiveForHandoff 读取当天 archive/raw-YYYY-MM-DD.jsonl 的浓缩文本。
// 用于 handoff 补上"今日早段还没进入当前 session 的消息"。
// 文件不存在返回空字符串 + nil。
//
// 优化:用 seek 只读文件尾部 maxBytes 字节,避免把整个 archive(可能几十 MB)全量读入
// 内存再截断。活跃订阅的 raw-YYYY-MM-DD.jsonl 可能含 base64 图片,体积较大。
func readTodayArchiveForHandoff(proxyDir string, date time.Time, maxBytes int) (string, error) {
	if maxBytes <= 0 {
		maxBytes = 32 * 1024 // 32KB 上限,避免 handoff prompt 自己爆
	}
	dateKey := date.Format("2006-01-02")
	archivePath := filepath.Join(proxyDir, "archive", "raw-"+dateKey+".jsonl")

	f, err := os.Open(archivePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("open archive: %w", err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("stat archive: %w", err)
	}

	fileSize := info.Size()
	if fileSize <= int64(maxBytes) {
		// 文件小于阈值,全量读取
		data, err := io.ReadAll(f)
		if err != nil {
			return "", fmt.Errorf("read archive: %w", err)
		}
		return strings.ToValidUTF8(string(data), "�"), nil
	}

	// 文件较大,seek 到尾部只读 maxBytes 字节
	truncatedBytes := fileSize - int64(maxBytes)
	if _, err := f.Seek(-int64(maxBytes), io.SeekEnd); err != nil {
		return "", fmt.Errorf("seek archive: %w", err)
	}

	buf := make([]byte, maxBytes)
	n, err := io.ReadFull(f, buf)
	if err != nil && err != io.ErrUnexpectedEOF {
		return "", fmt.Errorf("read archive tail: %w", err)
	}

	tail := strings.ToValidUTF8(string(buf[:n]), "�")
	if newline := strings.IndexByte(tail, '\n'); newline >= 0 {
		tail = tail[newline+1:]
	}
	return "…[" + fmt.Sprint(truncatedBytes) + " bytes truncated from head]…\n" + tail, nil
}

// markPendingRotation 记录某订阅需在下一 proxy turn 前 rotate。
// 幂等:重复标记以最后一次为准。
func (e *Engine) markPendingRotation(subID, reason string) {
	if subID == "" {
		return
	}
	e.pendingRotationsMu.Lock()
	defer e.pendingRotationsMu.Unlock()
	e.pendingRotations[subID] = reason
}

// consumePendingRotation 原子性地读取 + 清除 pending 标记。
// 返回 (reason, true) 表示有 pending;("", false) 表示无 pending。
func (e *Engine) consumePendingRotation(subID string) (string, bool) {
	e.pendingRotationsMu.Lock()
	defer e.pendingRotationsMu.Unlock()
	reason, ok := e.pendingRotations[subID]
	if !ok {
		return "", false
	}
	delete(e.pendingRotations, subID)
	return reason, true
}

// hasPendingRotation 无副作用地查询是否 pending。
func (e *Engine) hasPendingRotation(subID string) bool {
	e.pendingRotationsMu.Lock()
	defer e.pendingRotationsMu.Unlock()
	_, ok := e.pendingRotations[subID]
	return ok
}

// markPendingRotationIfLarge 在每次 proxy turn 结束后 stat 对应 jsonl 大小,
// 超过配置阈值则标记下一 turn 前 rotate。
//
// 禁用时短路,无操作。任何 stat 错误只 log,不影响 turn 结果。
// sessionID 为空(session 尚未落盘)也短路。
func (e *Engine) markPendingRotationIfLarge(subID, sessionID string) {
	rotateConfig := e.runtimeConfigSnapshot().SessionRotate
	if !rotateConfig.IsEnabled() {
		return
	}
	if subID == "" || sessionID == "" {
		return
	}
	threshold := rotateConfig.ThresholdBytes
	if threshold <= 0 {
		return
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		slog.Warn("session_rotate: resolve home dir", "err", err)
		return
	}
	size, err := statSessionJSONL(homeDir, sessionID)
	if err != nil {
		slog.Warn("session_rotate: stat jsonl",
			"sub_id", subID, "session_id", sessionID, "err", err)
		return
	}
	if size < threshold {
		return
	}
	slog.Info("session_rotate: marking pending rotation",
		"sub_id", subID, "session_id", sessionID,
		"size_bytes", size, "threshold_bytes", threshold)
	e.markPendingRotation(subID, rotationReasonSizeThreshold)
}

// doProxySessionRotation 执行一次 proxy session 完整轮转:
//  1. 采样 handoff 输入(最近 N 轮对话 + 当天 archive)
//  2. 调 DreamHandoff 原子覆盖有界的 memory/session-handoff.md
//  3. 清 store 里的 session-id,并停掉 old runtime + agent 进程
//  4. 下一 runAgentTurn 会 lazy 建新 runtime + 新 session
//
// 失败降级:handoff 失败也继续清 session — 长期记忆丢一段总比整个 subscription 卡死好。
// caller 保证 role == "proxy" 且 SessionRotate.Enabled。
func (e *Engine) doProxySessionRotation(ctx context.Context, sub dingconfig.SubscriptionConfig, reason string) error {
	runtimeConfig := e.runtimeConfigSnapshot()
	sKey := e.runtimeKey(sub, "proxy")
	if err := e.runtimeLifecycleMu.RLockContext(ctx); err != nil {
		return err
	}
	lifecycle := e.runtimeLifecycleLock(sKey)
	if err := lifecycle.LockContext(ctx); err != nil {
		e.runtimeLifecycleMu.RUnlock()
		return err
	}
	defer lifecycle.Unlock()
	// 从 store 拿当前 sessionID。同时通过 runtimeFor 拿 promptHash/agentType 才能
	// 正确 lookup 依赖完整的 prompt/agent/runtime fingerprint fence。
	rt, _, rtErr := e.runtimeForWithLifecycleHeldContext(ctx, sub, "proxy")
	var sessionID string
	var agentType string
	if rtErr == nil && rt != nil {
		agentType = rt.agentType
		sessionID = e.store.SessionWithRuntimeMetadata(sKey, rt.promptHash, rt.agentType, rt.configHash)
	}

	// 采集 handoff 输入(尽力而为,失败传空字符串给 agent)
	var recentTurns, archive string
	if sessionID != "" && rt != nil {
		n := runtimeConfig.SessionRotate.HandoffRecentTurns
		if provider, ok := rt.agent.(agentruntime.HistoryProvider); ok {
			if txt, terr := collectRecentTurnsFromProvider(ctx, provider, sessionID, n); terr == nil {
				recentTurns = txt
			} else {
				slog.Warn("session_rotate: collect recent turns from agent failed",
					"sub_id", sub.ID, "agent_type", rt.agentType, "err", terr)
			}
		}
		if recentTurns == "" {
			homeDir, err := os.UserHomeDir()
			if err == nil {
				if jsonlPath, perr := sessionJSONLPath(homeDir, sessionID); perr == nil {
					if txt, terr := collectRecentTurnsFromJSONL(jsonlPath, n); terr == nil {
						recentTurns = txt
					}
				}
			}
		}
	}
	proxyDir := ProxyWorkDir(runtimeConfig.DataDir, sub.ID)
	if a, aerr := readTodayArchiveForHandoff(proxyDir, time.Now(), 32*1024); aerr == nil {
		archive = a
	}
	// Keep the per-key lock so no new turn can start, but release the global
	// config-reset barrier before the potentially long memory consolidation.
	e.runtimeLifecycleMu.RUnlock()

	// 触发 handoff dream(同步,memory agent 独立小上下文,不会撞 6MB)
	if err := e.DreamHandoff(ctx, sub.ID, DreamHandoffInput{
		RecentTurnsText:   recentTurns,
		TodayArchiveText:  archive,
		Reason:            reason,
		PreviousSessionID: sessionID,
		PreviousAgentType: agentType,
	}); err != nil {
		slog.Warn("session_rotate: DreamHandoff failed, continuing with session swap",
			"sub_id", sub.ID, "reason", reason, "err", err)
	}

	// 清 session-id + 停 old runtime(下次 turn 起新 session)
	oldRt, err := e.removeRuntimeSessionContext(ctx, sKey, rt, true)
	if err != nil {
		return fmt.Errorf("clear rotated proxy session: %w", err)
	}

	if err := e.stopAgentRuntime(oldRt); err != nil {
		slog.Warn("session_rotate: stop old runtime failed after session close",
			"sub_id", sub.ID, "old_session_id", sessionID, "err", err)
	}
	slog.Info("session_rotate: swap complete",
		"sub_id", sub.ID, "reason", reason, "old_session_id", sessionID)
	return nil
}
