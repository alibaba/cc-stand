package bridge

import (
	"encoding/json"
	"errors"
	"net/http"
	pathpkg "path"
	"strconv"
	"strings"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/bridge/tree"
)

func (s *Server) SetWorkspace(w tree.Workspace) {
	s.workspace = w
	if s.engine != nil {
		s.engine.SetWorkspace(w)
	}
}

// reloadCCs 在 CC 或树变化后让引擎重读 CC。
func (s *Server) reloadCCs() {
	if s.engine != nil {
		s.engine.reloadCCs()
	}
	s.refreshPluginTriggers()
	s.refreshDocumentTriggers()
}

func (s *Server) workspaceOrError() (tree.Workspace, error) {
	if s.workspace == nil {
		return nil, httpError{status: http.StatusServiceUnavailable, msg: "workspace unavailable"}
	}
	return s.workspace, nil
}

func (s *Server) handleTree(w http.ResponseWriter, r *http.Request) (any, error) {
	switch r.URL.Path {
	case "/api/tree":
		return s.handleTreeList(r)
	case "/api/tree/file":
		return s.handleTreeFile(w, r)
	case "/api/tree/recent":
		return s.handleTreeRecent(r)
	case "/api/tree/nodes":
		return s.handleTreeCreateNode(r)
	case "/api/tree/move":
		return s.handleTreeMove(r)
	case "/api/tree/reveal":
		return s.handleTreeReveal(r)
	case "/api/tree/rename":
		return s.handleTreeRename(r)
	default:
		return nil, httpError{status: http.StatusNotFound, msg: "not found"}
	}
}

func (s *Server) handleTreeList(r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	workspace, err := s.workspaceOrError()
	if err != nil {
		return nil, err
	}
	entries, err := workspace.List(r.URL.Query().Get("path"))
	if err != nil {
		return nil, treeAPIError(err)
	}
	if entries == nil {
		entries = []tree.Entry{}
	}
	return map[string]any{"entries": entries}, nil
}

// handleTreeRecent 列最近改过的文档；limit 缺省 20，收到 1..100 之间。
func (s *Server) handleTreeRecent(r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	workspace, err := s.workspaceOrError()
	if err != nil {
		return nil, err
	}
	limit := 20
	if value := r.URL.Query().Get("limit"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "limit must be an integer"}
		}
		limit = min(max(parsed, 1), 100)
	}
	files, err := workspace.Recent(limit)
	if err != nil {
		return nil, treeAPIError(err)
	}
	if files == nil {
		files = []tree.RecentFile{}
	}
	return map[string]any{"files": files}, nil
}

func (s *Server) handleTreeFile(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet && r.Method != http.MethodPut {
		return nil, methodNotAllowed()
	}
	workspace, err := s.workspaceOrError()
	if err != nil {
		return nil, err
	}
	path := r.URL.Query().Get("path")
	switch r.Method {
	case http.MethodGet:
		content, etag, err := workspace.ReadFile(path)
		if err != nil {
			return nil, treeAPIError(err)
		}
		w.Header().Set("ETag", etag)
		response := map[string]any{"path": path, "content": string(content), "etag": etag}
		if s.versions.Unversioned(path) {
			response["unversioned"] = true
		}
		return response, nil
	case http.MethodPut:
		if err := s.checkManagement(r, checkpoint.OpTreeFileWrite); err != nil {
			return nil, err
		}
		var body struct {
			Content string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
		}
		if err := s.rejectDirectKnowledgeWrite(r, path); err != nil {
			return nil, err
		}
		var etag string
		record, err := s.versions.Track(path, "保存", s.changeActor(r), func() (_ string, err error) {
			etag, err = workspace.WriteFile(path, []byte(body.Content), r.Header.Get("If-Match"))
			return path, err
		})
		if err != nil {
			return nil, treeAPIError(err)
		}
		w.Header().Set("ETag", etag)
		s.reloadCCs()
		s.wakeDocumentTriggers()
		s.Broadcast("tree_changed", map[string]any{"paths": []string{path}})
		return struct {
			Path string `json:"path"`
			ETag string `json:"etag"`
			versionReceipt
		}{path, etag, versionReceiptOf(record)}, nil
	default:
		return nil, methodNotAllowed()
	}
}

func (s *Server) handleTreeCreateNode(r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	if err := s.checkManagement(r, checkpoint.OpTreeNodeCreate); err != nil {
		return nil, err
	}
	workspace, err := s.workspaceOrError()
	if err != nil {
		return nil, err
	}
	var body struct {
		Parent string `json:"parent"`
		Name   string `json:"name"`
		Kind   string `json:"kind"`
		Agents string `json:"agents"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
	}
	var result any
	var path string
	switch body.Kind {
	case string(tree.KindStand):
		stand, err := workspace.CreateStand(body.Parent, body.Name, body.Agents)
		if err != nil {
			return nil, treeAPIError(err)
		}
		result, path = stand, stand.Path
	case string(tree.KindFolder):
		entry, err := workspace.CreateFolder(body.Parent, body.Name)
		if err != nil {
			return nil, treeAPIError(err)
		}
		result, path = entry, entry.Path
	case string(tree.KindFile):
		if err := s.rejectDirectKnowledgeWrite(r, pathpkg.Join(body.Parent, body.Name)); err != nil {
			return nil, err
		}
		entry, err := workspace.CreateFile(body.Parent, body.Name)
		if err != nil {
			return nil, treeAPIError(err)
		}
		record := s.versions.Add([]string{entry.Path}, "新建", s.changeActor(r))
		result, path = struct {
			tree.Entry
			versionReceipt
		}{entry, versionReceiptOf(record)}, entry.Path
	default:
		return nil, httpError{status: http.StatusBadRequest, msg: "kind must be stand, folder or file"}
	}
	s.reloadCCs()
	s.Broadcast("tree_changed", map[string]any{"paths": []string{body.Parent, path}})
	return result, nil
}

func (s *Server) handleTreeMove(r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	if err := s.checkManagement(r, checkpoint.OpTreeMove); err != nil {
		return nil, err
	}
	workspace, err := s.workspaceOrError()
	if err != nil {
		return nil, err
	}
	var body struct {
		Path      string `json:"path"`
		NewParent string `json:"new_parent"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
	}
	var entry tree.Entry
	record, err := s.versions.Track(body.Path, "改名或移动", s.changeActor(r), func() (_ string, err error) {
		from := treePath(body.Path)
		err = s.relocate(workspace, from, treePath(body.NewParent+"/"+pathpkg.Base(from)), func() (err error) {
			entry, err = workspace.Move(body.Path, body.NewParent)
			return err
		}, func() error {
			_, err := workspace.Move(entry.Path, treePath(pathpkg.Dir(from)))
			return err
		})
		return entry.Path, err
	})
	if err != nil {
		return nil, treeAPIError(err)
	}
	s.renameDocCCPaths(treePath(body.Path), entry.Path)
	s.reloadCCs()
	s.Broadcast("tree_changed", map[string]any{"paths": []string{body.Path, body.NewParent, entry.Path}})
	return struct {
		tree.Entry
		versionReceipt
	}{entry, versionReceiptOf(record)}, nil
}

func (s *Server) handleTreeRename(r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	if err := s.checkManagement(r, checkpoint.OpTreeRename); err != nil {
		return nil, err
	}
	workspace, err := s.workspaceOrError()
	if err != nil {
		return nil, err
	}
	var body struct {
		Path    string `json:"path"`
		NewName string `json:"new_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
	}
	origPath := treeItemPath(workspace, body.Path)
	from := treePath(origPath)
	var entry tree.Entry
	record, err := s.versions.Track(origPath, "改名或移动", s.changeActor(r), func() (_ string, err error) {
		err = s.relocate(workspace, from, treePath(pathpkg.Dir(from)+"/"+body.NewName), func() (err error) {
			entry, err = workspace.Rename(body.Path, body.NewName)
			return err
		}, func() error {
			_, err := workspace.Rename(entry.Path, pathpkg.Base(from))
			return err
		})
		return entry.Path, err
	})
	if err != nil {
		return nil, treeAPIError(err)
	}
	s.renameDocCCPaths(from, entry.Path)
	s.reloadCCs()
	s.Broadcast("tree_changed", map[string]any{"paths": []string{body.Path, entry.Path}})
	return struct {
		tree.Entry
		versionReceipt
	}{entry, versionReceiptOf(record)}, nil
}

// treePath 把请求里的路径写成树里的样子：相对 workspace 根目录，根为 ""。
func treePath(path string) string {
	return strings.TrimPrefix(pathpkg.Clean("/"+path), "/")
}

// relocate 改名或移动树里的一项，用着它的 CC 一起改过去；undo 在 CC 没改成时把它放回原处。
func (s *Server) relocate(workspace tree.Workspace, from, to string, move, undo func() error) error {
	if s.engine == nil {
		return move()
	}
	moved, err := s.engine.relocateCCFolders(workspace, from, to, move, undo)
	for _, id := range moved {
		s.Broadcast("cc_changed", map[string]any{"id": id})
	}
	return err
}

// renameDocCCPaths 在文档或目录改名、移动成功后，把指向它的文档变化 CC 同步更新到新路径。
func (s *Server) renameDocCCPaths(from, to string) {
	if s.engine == nil || s.engine.store == nil || from == "" || to == "" || from == to {
		return
	}
	if n, err := s.engine.store.RenameDocCCPaths(from, to); err == nil && n > 0 {
		s.Broadcast("cc_changed", map[string]any{"path": to})
	}
}

func treeAPIError(err error) error {
	var status int
	switch {
	case errors.Is(err, tree.ErrInvalidPath), errors.Is(err, tree.ErrNotStand):
		status = http.StatusBadRequest
	case errors.Is(err, tree.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, tree.ErrExists), errors.Is(err, tree.ErrConflict), errors.Is(err, ErrCCFolderConflict):
		status = http.StatusConflict
	case errors.Is(err, tree.ErrVersions):
		status = http.StatusServiceUnavailable
	default:
		return err
	}
	return httpError{status: status, msg: err.Error()}
}
