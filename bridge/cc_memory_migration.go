package bridge

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
)

// 只识别 3.x defaultLongTermMemory 的完整初始模板。订阅名、ID 和初始化时间会变化，
// 一旦用户或 Agent 改过正文，就按有效记忆保留。
var emptyV3Memory = regexp.MustCompile(`^# Long-Term Memory\n\n订阅：[^\n]*\n\n初始化范围：[0-9 :\-]+ 至 [0-9 :\-]+。\n\n## Stable Facts\n\n- 待从自然日总结和 dream 巩固。\n\n## Open Threads\n\n- 待补充。$`)

// migrateSubscriptionMemory 只在 3.x 直接升级后、恢复轮次前执行。文件无法和 SQLite
// 一起提交，全部处理完才清标记，中断后可重试。
func (e *Engine) migrateSubscriptionMemory(subs []dingconfig.SubscriptionConfig) error {
	pending, err := e.store.subscriptionMemoryPending()
	if err != nil || !pending {
		return err
	}
	root, err := os.OpenRoot(e.store.dataDir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	ws := e.ccWorkspace()
	for _, sub := range subs {
		src, err := readSubscriptionMemory(root, sub.ID)
		if err != nil {
			return fmt.Errorf("订阅 %s：%w", sub.ID, err)
		}
		// 未初始化或只有空模板的订阅无需使用工作目录。
		if src.empty() {
			continue
		}
		if ws == nil {
			return errCCWorkspaceUnavailable
		}
		b, ok := e.activeCCTakeover(sub.ID)
		if !ok {
			return fmt.Errorf("订阅 %s 的接管 CC 尚未就绪", sub.ID)
		}
		own := b.stand.ConversationID == sub.ID || (isSelfConversation(sub) && b.stand.ID == tree.RootID)
		if !own || b.rule.CreatedBy != CCCreatedBySystem {
			return fmt.Errorf("无法确认订阅 %s 的记忆归属", sub.ID)
		}
		shared, err := e.sharedSelfFolder(b, subs)
		if err != nil {
			return fmt.Errorf("订阅 %s 的工作目录：%w", sub.ID, err)
		}
		if shared {
			slog.Warn("多个订阅共用工作目录，旧记忆保留在各自的订阅目录", "subscription_id", sub.ID)
			continue
		}
		if err := importSubscriptionMemory(root, ws, b, src); err != nil {
			return fmt.Errorf("订阅 %s：%w", sub.ID, err)
		}
	}
	return e.store.completeSubscriptionMemoryMigration()
}

// 只有“我自己”可能共用根 Stand。即使另一条订阅没有旧记忆，也不能让它读到这一份。
// 目录是否相同由文件系统决定，不能靠大小写或 Unicode 形式推测。
func (e *Engine) sharedSelfFolder(b ccBinding, subs []dingconfig.SubscriptionConfig) (bool, error) {
	if b.stand.ID != tree.RootID {
		return false, nil
	}
	dir, err := os.Stat(b.workDir)
	if err != nil {
		return false, err
	}
	for _, sub := range subs {
		if sub.ID == b.rule.Source.Ref || !isSelfConversation(sub) {
			continue
		}
		other, ok := e.activeCCTakeover(sub.ID)
		if !ok || other.stand.ID != tree.RootID {
			continue
		}
		info, err := os.Stat(other.workDir)
		if err != nil {
			return false, err
		}
		if os.SameFile(dir, info) {
			return true, nil
		}
	}
	return false, nil
}

type subscriptionMemory struct {
	text     string
	archives map[string][]byte
}

func (m subscriptionMemory) empty() bool {
	return m.text == "" && len(m.archives) == 0
}

// 迁移只读取普通文件。逐层固定目录，拒绝指向其他对话的符号链接。
func readMigrationFile(root *os.Root, path string) ([]byte, error) {
	parent, name, err := openLocalParent(root, path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = parent.Close() }()
	return readRegularFile(parent, name)
}

func readSubscriptionMemory(root *os.Root, id string) (subscriptionMemory, error) {
	src := subscriptionMemory{archives: make(map[string][]byte)}
	if !filepath.IsLocal(id) || id == "." || filepath.Base(id) != id || strings.Contains(id, "\\") {
		return src, errors.New("订阅 ID 无效")
	}
	for _, name := range []string{"memory.md", "memory/session-summary.md", "memory/session-handoff.md"} {
		data, err := readMigrationFile(root, filepath.Join("subscriptions", id, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return src, fmt.Errorf("读取 %s：%w", name, err)
		}
		if name == "memory.md" {
			text := strings.TrimSpace(string(data))
			if !emptyV3Memory.MatchString(strings.ReplaceAll(text, "\r\n", "\n")) {
				src.text = text
			}
		} else if len(bytes.TrimSpace(data)) > 0 {
			src.archives[filepath.Base(name)] = data
		}
	}
	return src, nil
}

func importSubscriptionMemory(root *os.Root, ws tree.Workspace, b ccBinding, src subscriptionMemory) error {
	dir := filepath.Join(b.stand.Path, b.rule.Folder)
	// Workspace 允许树内链接。先检查目标本身，再通过 Workspace 读取正文和 ETag。
	name := filepath.Join(dir, "MEMORY.md")
	parent, leaf, err := openLocalParent(root, filepath.Join("workspace", name))
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	info, err := parent.Lstat(leaf)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("记忆目标必须是普通文件")
	}
	current, etag, err := ws.ReadFile(name)
	if err != nil {
		return err
	}

	// 先归档再写索引。交接资料只供回查，不进入每日记录，也不恢复旧会话。
	for file, content := range src.archives {
		target := filepath.Join(dir, "memory", "旧版资料", file)
		existing, err := readMigrationFile(root, filepath.Join("workspace", target))
		switch {
		case errors.Is(err, os.ErrNotExist):
			if _, err := ws.WriteNewFile(target, content); err != nil {
				return err
			}
		case err != nil:
			return err
		case !bytes.Equal(existing, content):
			return fmt.Errorf("旧版资料中已有不同内容的 %s", file)
		}
	}

	initial := initialCCMemory(b.rule.Folder)
	body := initial + "\n## 从 3.x 迁入的对话记忆\n"
	if len(src.archives) > 0 {
		body += "\n旧版会话资料保存在 `memory/旧版资料/`，仅供回查。\n"
	}
	if src.text != "" {
		body += "\n" + src.text + "\n"
	}
	switch string(current) {
	case body:
		return nil
	case initial:
		_, err = ws.WriteFile(name, []byte(body), etag)
		return err
	default:
		slog.Warn("保留工作目录中已有的长期记忆，原记忆仍在订阅目录", "subscription_id", b.rule.Source.Ref)
		return nil
	}
}
