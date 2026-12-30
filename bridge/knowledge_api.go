package bridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/bridge/tree"
)

// versionReceipt 附在改动文档的响应里，说明这次改动有没有记下版本；不归版本管的文件三个字段都没有。
type versionReceipt struct {
	Recorded *bool  `json:"version_recorded,omitempty"`
	Commit   string `json:"commit_sha,omitempty"`
	Error    string `json:"commit_error,omitempty"`
}

func versionReceiptOf(record *tree.Record) versionReceipt {
	if record == nil {
		return versionReceipt{}
	}
	recorded := record.Err == nil
	receipt := versionReceipt{Recorded: &recorded, Commit: record.Commit}
	if !recorded {
		receipt.Error = record.Err.Error()
	}
	return receipt
}

// changeActor 是这次改动记在谁名下。带轮次凭证能走到这里的，只有带全局管理身份的 Stand（见检查点的策略）。
func (s *Server) changeActor(r *http.Request) tree.Actor {
	if (requestFacts{server: s, request: r}).TurnCapability() {
		return tree.ActorStand
	}
	return tree.ActorOwner
}

func (s *Server) handleKnowledge(w http.ResponseWriter, r *http.Request) (any, error) {
	switch r.URL.Path {
	case "/api/knowledge/history":
		return s.handleKnowledgeHistory(r)
	case "/api/knowledge/revert":
		return s.handleKnowledgeRevert(w, r)
	case "/api/knowledge/remove":
		return s.handleKnowledgeRemove(r)
	case "/api/knowledge/unremove":
		return s.handleKnowledgeUnremove(r)
	case "/api/knowledge/import":
		return s.handleKnowledgeImport(w, r)
	case "/api/knowledge/open":
		return s.handleKnowledgeOpen(r)
	case "/api/knowledge/shared":
		return s.handleSharedKnowledge(r)
	case "/api/knowledge/origin":
		return s.handleKnowledgeOrigin(r)
	case "/api/knowledge/recent-changes":
		return s.handleKnowledgeRecentChanges(r)
	case "/api/knowledge/snapshot":
		return s.handleKnowledgeSnapshot(r)
	case "/api/knowledge/distill-draft":
		return s.handleKnowledgeDistillDraft(r)
	}
	if r.URL.Path == "/api/knowledge/doc-cc" || strings.HasPrefix(r.URL.Path, "/api/knowledge/doc-cc/") {
		return s.handleKnowledgeDocCC(r)
	}
	if strings.HasPrefix(r.URL.Path, "/api/knowledge/proposals") {
		return s.handleKnowledgeProposals(r)
	}
	return nil, httpError{status: http.StatusNotFound, msg: "not found"}
}

// handleKnowledgeHistory 列一份文档的版本；带 commit_sha 时取那一版的正文和改动。
func (s *Server) handleKnowledgeHistory(r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	path := r.URL.Query().Get("path")
	if strings.TrimSpace(path) == "" {
		return nil, httpError{status: http.StatusBadRequest, msg: "path is required"}
	}
	if commit := r.URL.Query().Get("commit_sha"); commit != "" {
		version, content, diff, err := s.versions.Show(path, commit)
		if err != nil {
			return nil, treeAPIError(err)
		}
		return struct {
			tree.Version
			Path    string `json:"path"`
			Content string `json:"content"`
			Diff    string `json:"diff"`
		}{version, path, content, diff}, nil
	}
	limit := 50
	if value := r.URL.Query().Get("limit"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "limit must be an integer"}
		}
		limit = min(max(parsed, 1), 200)
	}
	versions, versioned, err := s.versions.History(path, limit)
	if err != nil {
		return nil, treeAPIError(err)
	}
	if versions == nil {
		versions = []tree.Version{}
	}
	return map[string]any{"path": path, "versioned": versioned, "versions": versions}, nil
}

// handleKnowledgeRevert 把一份文档恢复成某个版本的内容，并记成新的一版。
func (s *Server) handleKnowledgeRevert(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	if err := s.checkManagement(r, checkpoint.OpKnowledgeRevert); err != nil {
		return nil, err
	}
	workspace, err := s.workspaceOrError()
	if err != nil {
		return nil, err
	}
	var body struct {
		Path   string `json:"path"`
		Commit string `json:"commit_sha"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
	}
	ifMatch := r.Header.Get("If-Match")
	if body.Path == "" || body.Commit == "" || ifMatch == "" {
		return nil, httpError{status: http.StatusBadRequest, msg: "path, commit_sha and If-Match are required"}
	}
	var etag string
	record, err := s.versions.Restore(body.Path, body.Commit, s.changeActor(r), func(data []byte) (err error) {
		etag, err = workspace.WriteFile(body.Path, data, ifMatch)
		return err
	})
	if err != nil {
		return nil, treeAPIError(err)
	}
	w.Header().Set("ETag", etag)
	s.wakeDocumentTriggers()
	s.Broadcast("tree_changed", map[string]any{"paths": []string{body.Path}})
	return struct {
		Path         string `json:"path"`
		ETag         string `json:"etag"`
		RestoredFrom string `json:"restored_from"`
		versionReceipt
	}{body.Path, etag, body.Commit, versionReceiptOf(record)}, nil
}

// knowledgeChange 是几个改动接口共同的开头：只收 POST，过检查点，解析请求体。
func (s *Server) knowledgeChange(r *http.Request, op checkpoint.Operation, body any) (tree.Workspace, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	if err := s.checkManagement(r, op); err != nil {
		return nil, err
	}
	if err := json.NewDecoder(r.Body).Decode(body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
	}
	return s.workspaceOrError()
}

// handleKnowledgeRemove 删除一份文档或一个文件夹：移到回收目录，返回的 trash_id 用来撤销。
func (s *Server) handleKnowledgeRemove(r *http.Request) (any, error) {
	var body struct {
		Path string `json:"path"`
	}
	workspace, err := s.knowledgeChange(r, checkpoint.OpKnowledgeRemove, &body)
	if err != nil {
		return nil, err
	}
	var trashID string
	record, err := s.versions.Track(body.Path, "删除", s.changeActor(r), func() (_ string, err error) {
		trashID, err = workspace.Remove(body.Path)
		return body.Path, err
	})
	if err != nil {
		return nil, treeAPIError(err)
	}
	if record != nil && record.Err == nil && record.Commit != "" && record.Before != "" {
		if anchorErr := workspace.SetTrashAnchor(trashID, record.Before); anchorErr != nil {
			slog.Warn("knowledge: save trash anchor", "trash_id", trashID, "error", anchorErr)
		}
	}
	s.Broadcast("tree_changed", map[string]any{"paths": []string{body.Path}})
	return struct {
		TrashID string `json:"trash_id"`
		versionReceipt
	}{trashID, versionReceiptOf(record)}, nil
}

func (s *Server) handleKnowledgeUnremove(r *http.Request) (any, error) {
	var body struct {
		TrashID string `json:"trash_id"`
	}
	workspace, err := s.knowledgeChange(r, checkpoint.OpKnowledgeRemove, &body)
	if err != nil {
		return nil, err
	}
	var entry tree.Entry
	record, err := s.versions.TrackUnremove(s.changeActor(r), func() (string, string, error) {
		var anchor string
		var err error
		entry, anchor, err = workspace.Unremove(body.TrashID)
		return entry.Path, anchor, err
	})
	if err != nil {
		return nil, treeAPIError(err)
	}
	s.Broadcast("tree_changed", map[string]any{"paths": []string{entry.Path}})
	return struct {
		tree.Entry
		versionReceipt
	}{entry, versionReceiptOf(record)}, nil
}

const (
	knowledgeImportMaxBytes = 64 << 20
	knowledgeImportMaxFiles = 2000
)

type knowledgeImportSkip struct {
	Path   string `json:"path"`
	Reason string `json:"reason"` // exists、runtime 或 invalid
}

// handleKnowledgeImport 把一批 Markdown 文档放到 target 目录下，记成一版。已经有的不覆盖，跳过的逐个说明。
func (s *Server) handleKnowledgeImport(w http.ResponseWriter, r *http.Request) (any, error) {
	r.Body = http.MaxBytesReader(w, r.Body, knowledgeImportMaxBytes)
	var body struct {
		Target string `json:"target"`
		Files  []struct {
			Path    string `json:"path"` // 相对 target
			Content string `json:"content"`
		} `json:"files"`
	}
	workspace, err := s.knowledgeChange(r, checkpoint.OpKnowledgeImport, &body)
	if err != nil {
		return nil, err
	}
	if len(body.Files) == 0 || len(body.Files) > knowledgeImportMaxFiles {
		return nil, httpError{status: http.StatusBadRequest, msg: "一次导入 1 到 2000 份文档"}
	}
	if tree.RuntimeDir(body.Target) {
		return nil, httpError{status: http.StatusBadRequest, msg: "「" + body.Target + "」里放的是 Stand 自己的记忆或技能，请换一个文件夹"}
	}
	dataDir := s.configSnapshot().Runtime.DataDir
	imported, skipped := []string{}, []knowledgeImportSkip{}
	for _, file := range body.Files {
		target := path.Join(body.Target, file.Path)
		reason := tree.ImportSkip(dataDir, target)
		if !filepath.IsLocal(filepath.FromSlash(file.Path)) {
			reason = "invalid"
		}
		if reason == "" {
			switch _, err := workspace.WriteNewFile(target, []byte(file.Content)); {
			case errors.Is(err, tree.ErrExists):
				reason = "exists"
			case errors.Is(err, tree.ErrInvalidPath):
				reason = "invalid"
			case err != nil:
				// 磁盘写不进这类问题不逐个跳过；已经写进去的照样记下来，再报错。
				s.versions.Add(imported, "导入", s.changeActor(r))
				s.Broadcast("tree_changed", map[string]any{"paths": imported})
				return nil, fmt.Errorf("import %s after %d files: %w", target, len(imported), err)
			}
		}
		if reason != "" {
			skipped = append(skipped, knowledgeImportSkip{Path: target, Reason: reason})
			continue
		}
		imported = append(imported, target)
	}
	record := s.versions.Add(imported, "导入", s.changeActor(r))
	if len(imported) > 0 {
		s.Broadcast("tree_changed", map[string]any{"paths": imported})
	}
	return struct {
		Imported []string              `json:"imported"`
		Skipped  []knowledgeImportSkip `json:"skipped"`
		versionReceipt
	}{imported, skipped, versionReceiptOf(record)}, nil
}

// handleKnowledgeOpen 在运行服务的这台机器上打开文档，或在文件管理器里显示它。
func (s *Server) handleKnowledgeOpen(r *http.Request) (any, error) {
	var body struct {
		Path   string `json:"path"`
		Reveal bool   `json:"reveal"`
	}
	workspace, err := s.knowledgeChange(r, checkpoint.OpKnowledgeOpen, &body)
	if err != nil {
		return nil, err
	}
	// 从别的机器访问控制台时，打开的是服务器上的窗口，用的人看不到。
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return nil, httpError{status: http.StatusForbidden, msg: "只能在运行 cc-stand 的这台电脑上打开"}
	}
	abs, dir, err := workspace.LocalPath(body.Path)
	if err != nil {
		return nil, treeAPIError(err)
	}
	// 目录只在文件管理器里显示：直接打开的话，名字以 .app 结尾的目录会被当成程序运行。
	if err := revealLocal(abs, body.Reveal || dir); err != nil {
		return nil, httpError{status: http.StatusBadGateway, msg: "没能打开：" + err.Error()}
	}
	return map[string]string{"status": "opened"}, nil
}

// treeItemPath 把「路径或 Stand id」换成路径：Workspace.Rename 两种都收。
func treeItemPath(workspace tree.Workspace, pathOrID string) string {
	if stand, err := workspace.Stand(pathOrID); err == nil {
		return stand.Path
	}
	return pathOrID
}
