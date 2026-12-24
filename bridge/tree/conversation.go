package tree

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/alibaba/cc-stand/dingconfig"
)

// 对话自己的 Stand。
//
// 每个对话有一个为它建的 Stand，.stand/stand.yaml 里的 conversation_id 记着是哪个对话。
// 起名之前它是占位的（placeholder），放在根下的保留目录 conversations/ 里，不出现在知识库的列表中；
// 起名之后移到根下，成为普通的 Stand，conversation_id 仍然保留。

const nameMaxRunes = 60

// SanitizeName 把任意显示名收成一个合法的目录名：路径分隔符和各平台文件名不允许的字符换成空格，
// 收起连续空白，去掉开头的点和首尾的空格、结尾的点，最多 60 个字；什么都不剩时返回空串。
func SanitizeName(raw string) string {
	var sb strings.Builder
	for _, r := range raw {
		if unicode.IsControl(r) || strings.ContainsRune(`/\:*?"<>|`, r) {
			sb.WriteRune(' ')
			continue
		}
		sb.WriteRune(r)
	}
	name := strings.TrimLeft(strings.Join(strings.Fields(sb.String()), " "), ". ")
	if runes := []rune(name); len(runes) > nameMaxRunes {
		name = string(runes[:nameMaxRunes])
	}
	return strings.TrimRight(name, ". ")
}

// isReservedDir 判断一个相对路径是不是根下的保留目录本身（不分大小写，文件系统可能不分）。
func isReservedDir(rel string) bool {
	return strings.EqualFold(rel, ConversationsDir)
}

// reservedTop 返回一个路径落在保留目录底下的哪一项里（conversations/<目录名>）；不在保留目录底下返回空。
func reservedTop(rel string) string {
	parts := strings.SplitN(filepath.ToSlash(rel), "/", 3)
	if len(parts) < 2 || !isReservedDir(parts[0]) {
		return ""
	}
	return ConversationsDir + "/" + parts[1]
}

// rejectReservedTarget 不让新建、改名、移动的结果落在保留目录本身或它的直接下一层：
// 那一层只放对话自己的 Stand，由系统建立。根下的 USER.md 也不行：它读写都落到 self.md，树里的同名文件看不见。
func rejectReservedTarget(rel string) error {
	if isReservedDir(rel) || isReservedDir(filepath.Dir(rel)) {
		return fmt.Errorf("%w: %s is reserved", ErrInvalidPath, ConversationsDir)
	}
	if strings.EqualFold(rel, "USER.md") {
		return fmt.Errorf("%w: USER.md is reserved", ErrInvalidPath)
	}
	return nil
}

// rejectReservedSource 不让保留目录本身和还没起名的对话 Stand 被直接改名、移动；起名走 UpdateStand。
func rejectReservedSource(rel string) error {
	if isReservedDir(rel) || isReservedDir(filepath.Dir(rel)) {
		return fmt.Errorf("%w: %s is reserved; name the stand instead", ErrInvalidPath, ConversationsDir)
	}
	return nil
}

func (w *workspace) EnsureConversationStand(conversationID, name string) (Stand, bool, error) {
	stands, created, err := w.EnsureConversationStands([]ConversationRef{{ID: conversationID, Name: name}})
	if err != nil {
		return Stand{}, false, err
	}
	return stands[0], created[0], nil
}

func (w *workspace) EnsureConversationStands(conversations []ConversationRef) ([]Stand, []bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return nil, nil, err
	}
	existing, err := w.stands()
	if err != nil {
		return nil, nil, err
	}
	byConversation := make(map[string]Stand, len(existing))
	for _, stand := range existing {
		if _, seen := byConversation[stand.ConversationID]; stand.ConversationID != "" && !seen {
			byConversation[stand.ConversationID] = stand
		}
	}
	stands := make([]Stand, len(conversations))
	created := make([]bool, len(conversations))
	for i, conversation := range conversations {
		id := strings.TrimSpace(conversation.ID)
		if id == "" {
			return nil, nil, fmt.Errorf("%w: conversation id is required", ErrInvalidPath)
		}
		stand, ok := byConversation[id]
		if !ok {
			if stand, err = w.createConversationStand(id, conversation.Name); err != nil {
				return nil, nil, err
			}
			byConversation[id] = stand
			created[i] = true
		}
		stands[i] = stand
	}
	return stands, created, nil
}

// createConversationStand 在保留目录下给一个对话建还没起名的 Stand；调用方已确认它还没有。
func (w *workspace) createConversationStand(conversationID, name string) (Stand, error) {
	// 保留目录必须是 workspace 里真实的目录：是文件或符号链接都不往里建。
	parentAbs := filepath.Join(w.root, ConversationsDir)
	if err := os.Mkdir(parentAbs, 0o755); err != nil && !os.IsExist(err) {
		return Stand{}, fmt.Errorf("tree: create %s: %w", ConversationsDir, err)
	}
	if info, err := os.Lstat(parentAbs); err != nil {
		return Stand{}, pathError(err, ConversationsDir)
	} else if !info.IsDir() {
		return Stand{}, fmt.Errorf("%w: %s is not a real directory", ErrInvalidPath, ConversationsDir)
	}
	// 目录名取对话的显示名；重名时带上对话的短 id，再重就往后排号。
	sum := sha256.Sum256([]byte(conversationID))
	shortID := hex.EncodeToString(sum[:4])
	title := strings.TrimSpace(name)
	base := SanitizeName(title)
	if base == "" {
		base = "对话-" + shortID
	}
	if title == "" {
		title = base
	}
	dirName := base
	for attempt := 1; ; attempt++ {
		if _, err := os.Lstat(filepath.Join(parentAbs, dirName)); os.IsNotExist(err) {
			break
		} else if err != nil {
			return Stand{}, fmt.Errorf("tree: check conversation stand: %w", err)
		}
		dirName = base + "-" + shortID
		if attempt > 1 {
			dirName += "-" + strconv.Itoa(attempt)
		}
	}
	id, err := newStandID()
	if err != nil {
		return Stand{}, err
	}
	abs := filepath.Join(parentAbs, dirName)
	if err := os.MkdirAll(filepath.Join(abs, standDirName), 0o755); err != nil {
		return Stand{}, fmt.Errorf("tree: create conversation stand: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(abs)
		}
	}()
	stand := Stand{
		ID: id, Name: dirName, Path: joinRel(ConversationsDir, dirName), ParentID: w.nearestParentID(parentAbs),
		ConversationID: conversationID, Placeholder: true,
	}
	if err := writeStandMetadataFull(abs, metadataOf(stand)); err != nil {
		return Stand{}, err
	}
	agents := "# " + title + "\n\n负责处理「" + title + "」这个对话。\n"
	if err := dingconfig.WriteFileAtomic(filepath.Join(abs, "AGENTS.md"), []byte(agents), 0o644); err != nil {
		return Stand{}, fmt.Errorf("tree: write AGENTS.md: %w", err)
	}
	ok = true
	return stand, nil
}

func (w *workspace) RenameConversation(oldID, newID string) (int, error) {
	oldID, newID = strings.TrimSpace(oldID), strings.TrimSpace(newID)
	if oldID == "" || newID == "" {
		return 0, fmt.Errorf("%w: conversation id is required", ErrInvalidPath)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return 0, err
	}
	stands, err := w.stands()
	if err != nil {
		return 0, err
	}
	changed := 0
	for _, stand := range stands {
		if stand.ConversationID != oldID {
			continue
		}
		_, abs, err := w.resolve(stand.Path, false)
		if err != nil {
			return changed, err
		}
		stand.ConversationID = newID
		if err := writeStandMetadataFull(abs, metadataOf(stand)); err != nil {
			return changed, err
		}
		changed++
	}
	return changed, nil
}

func (w *workspace) RemovePlaceholderStand(standID string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return err
	}
	stand, err := w.stand(standID)
	if err != nil {
		return err
	}
	// 只删保留目录直接下一层、仍是占位的 Stand；别的一律不碰。
	if !stand.Placeholder || !isReservedDir(filepath.Dir(stand.Path)) {
		return fmt.Errorf("%w: stand %s is not a placeholder under %s", ErrInvalidPath, standID, ConversationsDir)
	}
	// 沿途不能有符号链接：删的必须是 workspace 里真实的那个目录。
	for _, rel := range []string{filepath.Dir(stand.Path), stand.Path} {
		info, err := os.Lstat(filepath.Join(w.root, rel))
		if err != nil {
			return pathError(err, rel)
		}
		if !info.IsDir() {
			return fmt.Errorf("%w: %s is not a real directory", ErrInvalidPath, rel)
		}
	}
	if err := os.RemoveAll(filepath.Join(w.root, stand.Path)); err != nil {
		return fmt.Errorf("tree: remove placeholder stand %s: %w", stand.Path, err)
	}
	return nil
}
