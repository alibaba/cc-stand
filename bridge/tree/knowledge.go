package tree

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/alibaba/cc-stand/dingconfig"
	"gopkg.in/yaml.v3"
)

// 本人指定给 Stand 查的资料，记在 <Stand 目录>/.stand/knowledge.yaml。同一份文档只存一份，可以指定给多个 Stand。
// 所有对话可用的那份名单记在根 Stand 的同一个文件里。
// 单独一个文件，不写进 stand.yaml：旧版本改写 stand.yaml 时会丢掉不认识的字段。

const knowledgeFileName = "knowledge.yaml"

type knowledgeList struct {
	Paths  []string `yaml:"paths,omitempty"`
	Shared []string `yaml:"shared,omitempty"` // 只有根 Stand 有
}

func (w *workspace) Knowledge(standID string) ([]string, error) {
	list, err := w.knowledgeOf(standID, nil)
	return list.Paths, err
}

func (w *workspace) SetKnowledge(standID string, paths []string) ([]string, error) {
	list, err := w.knowledgeOf(standID, func(list *knowledgeList) (err error) {
		list.Paths, err = w.replaceKnowledge(list.Paths, paths)
		return err
	})
	return list.Paths, err
}

func (w *workspace) SharedKnowledge() ([]string, error) {
	list, err := w.knowledgeOf(RootID, nil)
	return list.Shared, err
}

func (w *workspace) SetSharedKnowledge(paths []string) ([]string, error) {
	list, err := w.knowledgeOf(RootID, func(list *knowledgeList) (err error) {
		list.Shared, err = w.replaceKnowledge(list.Shared, paths)
		return err
	})
	return list.Shared, err
}

// knowledgeOf 读一个 Stand 的名单；change 不为空时改完写回去。
func (w *workspace) knowledgeOf(standID string, change func(*knowledgeList) error) (knowledgeList, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ensureRoot(); err != nil {
		return knowledgeList{}, err
	}
	stand, err := w.stand(standID)
	if err != nil {
		return knowledgeList{}, err
	}
	list, err := w.readKnowledge(stand)
	if err != nil || change == nil {
		return list, err
	}
	if err := change(&list); err != nil {
		return knowledgeList{}, err
	}
	return list, w.writeKnowledge(stand, list)
}

func (w *workspace) readKnowledge(stand Stand) (knowledgeList, error) {
	var list knowledgeList
	data, err := os.ReadFile(w.knowledgeFile(stand))
	if errors.Is(err, os.ErrNotExist) {
		return list, nil
	}
	if err != nil {
		return list, fmt.Errorf("tree: read assigned knowledge: %w", err)
	}
	if err := yaml.Unmarshal(data, &list); err != nil {
		return knowledgeList{}, fmt.Errorf("tree: read assigned knowledge: %w", err)
	}
	// 文件可能被手改过：越界的不认，也只认根 Stand 的 shared
	bad := func(path string) bool {
		rel, err := cleanRel(path)
		return err != nil || rel == "" || filepath.ToSlash(rel) != path
	}
	list.Paths, list.Shared = slices.DeleteFunc(list.Paths, bad), slices.DeleteFunc(list.Shared, bad)
	if stand.ID != RootID {
		list.Shared = nil
	}
	return list, nil
}

func (w *workspace) writeKnowledge(stand Stand, list knowledgeList) error {
	data, err := yaml.Marshal(list)
	if err != nil {
		return fmt.Errorf("tree: write assigned knowledge: %w", err)
	}
	if err := dingconfig.WriteFileAtomic(w.knowledgeFile(stand), data, 0o644); err != nil {
		return fmt.Errorf("tree: write assigned knowledge: %w", err)
	}
	return nil
}

func (w *workspace) knowledgeFile(stand Stand) string {
	return filepath.Join(w.root, stand.Path, standDirName, knowledgeFileName)
}

// replaceKnowledge 用 paths 换掉 before：去重、排序、校验新加的。
func (w *workspace) replaceKnowledge(before, paths []string) ([]string, error) {
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		rel, err := cleanRel(path)
		if err != nil {
			return nil, err
		}
		rel = filepath.ToSlash(rel)
		if slices.Contains(out, rel) {
			continue
		}
		// 原来就有的即使现在找不到也留着：可能只是临时移走了。
		if !slices.Contains(before, rel) {
			if err := w.checkKnowledge(rel); err != nil {
				return nil, err
			}
		}
		out = append(out, rel)
	}
	sort.Strings(out)
	return out, nil
}

// checkKnowledge 判断一份文档或一个文件夹能不能指定给 Stand。
func (w *workspace) checkKnowledge(rel string) error {
	if rel == "" {
		return fmt.Errorf("%w: cannot assign the whole workspace", ErrInvalidPath)
	}
	_, abs, err := w.resolve(rel, false)
	if err != nil {
		return err
	}
	if err := w.rejectSymlinkChain(rel); err != nil {
		return err
	}
	resolvedRel, err := filepath.Rel(w.root, abs)
	if err != nil || !pathInside(w.root, abs) {
		return fmt.Errorf("%w: %s", ErrInvalidPath, rel)
	}
	resolvedRel = filepath.ToSlash(resolvedRel)
	if resolvedRel == "" || resolvedRel == "." {
		return fmt.Errorf("%w: cannot assign the whole workspace", ErrInvalidPath)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return pathError(err, rel)
	}
	if runtimePath(w.root, rel, info.IsDir()) || runtimePath(w.root, resolvedRel, info.IsDir()) || (!info.IsDir() && filepath.Ext(resolvedRel) != ".md") {
		return fmt.Errorf("%w: %s is not a knowledge document", ErrInvalidPath, rel)
	}
	return nil
}

// rebaseKnowledge 在一项改名或移动之后，把名单里的旧路径换成新的。
// 没改成只记日志：正主已经挪好了，旧路径会显示成找不到，本人可以重新指定。
func (w *workspace) rebaseKnowledge(from, to string) {
	from, to = filepath.ToSlash(from), filepath.ToSlash(to)
	stands, err := w.stands()
	if err != nil {
		slog.Warn("tree: update assigned knowledge after a move", "error", err)
		return
	}
	rebase := func(paths []string) ([]string, bool) {
		changed := false
		for i, path := range paths {
			if inDir(path, from) {
				paths[i], changed = to+strings.TrimPrefix(path, from), true
			}
		}
		sort.Strings(paths)
		return slices.Compact(paths), changed
	}
	for _, stand := range stands {
		list, err := w.readKnowledge(stand)
		if err == nil {
			var paths, shared bool
			list.Paths, paths = rebase(list.Paths)
			list.Shared, shared = rebase(list.Shared)
			if paths || shared {
				err = w.writeKnowledge(stand, list)
			}
		}
		if err != nil {
			slog.Warn("tree: update assigned knowledge after a move", "stand", stand.ID, "error", err)
		}
	}
}

// unshare 把 rel 和它底下的从「所有对话可用」里拿掉，返回拿掉了哪些。
// 删除时用：不然以后在原处新建一份同名的，会不声不响地对所有对话公开。
func (w *workspace) unshare(rel string) ([]string, error) {
	root := Stand{ID: RootID}
	list, err := w.readKnowledge(root)
	if err != nil {
		return nil, err
	}
	var gone []string
	list.Shared = slices.DeleteFunc(list.Shared, func(path string) bool {
		if inDir(path, filepath.ToSlash(rel)) {
			gone = append(gone, path)
			return true
		}
		return false
	})
	if len(gone) == 0 {
		return nil, nil
	}
	return gone, w.writeKnowledge(root, list)
}

// reshare 撤销删除时放回去。
func (w *workspace) reshare(paths []string) error {
	root := Stand{ID: RootID}
	list, err := w.readKnowledge(root)
	if err != nil {
		return err
	}
	list.Shared = append(list.Shared, paths...)
	sort.Strings(list.Shared)
	list.Shared = slices.Compact(list.Shared)
	return w.writeKnowledge(root, list)
}
