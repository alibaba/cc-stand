package bridge

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
)

// 知识库文档变化 CC 的资料绑定接口（/api/knowledge/doc-cc）。
//
// 设计见 docs/knowledge-base-design.md 第 6 节：
//   - 文档 CC 仅通过本资料绑定接口管理，/api/cc 拒绝写入或修改 document 来源。
//   - 首版仅支持单篇普通知识文档，对目录或运行时文件返回 400。
//   - 创建前先对目标文档执行 EnsureSnapshot 建立基线，避免刚建 CC 就把已有正文当成变化触发；
//     若目标文档尚未在该 Stand 的资料范围内，一并加入其 .stand/knowledge.yaml 引用。

func (s *Server) handleKnowledgeDocCC(r *http.Request) (any, error) {
	if r.URL.Path == "/api/knowledge/doc-cc" {
		switch r.Method {
		case http.MethodGet:
			return s.listKnowledgeDocCC(r)
		case http.MethodPost:
			return s.createKnowledgeDocCC(r)
		default:
			return nil, methodNotAllowed()
		}
	}
	id, rest := splitAPIPath(r.URL.Path, "/api/knowledge/doc-cc/")
	if id == "" || rest != "" {
		return nil, httpError{status: http.StatusNotFound, msg: "not found"}
	}
	switch r.Method {
	case http.MethodPut:
		return s.updateKnowledgeDocCC(r, id)
	case http.MethodDelete:
		return s.deleteKnowledgeDocCC(r, id)
	default:
		return nil, methodNotAllowed()
	}
}

func (s *Server) listKnowledgeDocCC(r *http.Request) (any, error) {
	pathFilter := strings.TrimSpace(r.URL.Query().Get("path"))
	if pathFilter != "" {
		pathFilter = treePath(pathFilter)
	}
	filter := CCFilter{
		SourceKind: CCSourceDoc,
		SourceRef:  pathFilter,
		StandID:    strings.TrimSpace(r.URL.Query().Get("stand_id")),
	}
	rules, err := s.engine.store.ListCC(filter)
	if err != nil {
		return nil, err
	}
	if rules == nil {
		rules = []CCRule{}
	}
	statusByID := map[string]TriggerStatus{}
	if d := s.docTriggers.Load(); d != nil {
		for _, st := range d.Status() {
			statusByID[st.CCID] = st
		}
	}
	statuses := make([]TriggerStatus, 0, len(rules))
	for _, rule := range rules {
		if st, ok := statusByID[rule.ID]; ok {
			statuses = append(statuses, st)
		}
	}
	return map[string]any{"cc": rules, "statuses": statuses}, nil
}

func (s *Server) createKnowledgeDocCC(r *http.Request) (any, error) {
	if err := s.checkManagement(r, checkpoint.OpKnowledgeDocCCWrite); err != nil {
		return nil, err
	}
	workspace, err := s.workspaceOrError()
	if err != nil {
		return nil, err
	}
	var body struct {
		Path     string      `json:"path"`
		StandID  string      `json:"stand_id"`
		Folder   string      `json:"folder"`
		Prompt   string      `json:"prompt"`
		State    string      `json:"state"`
		Boundary *CCBoundary `json:"boundary"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
	}
	rawPath := strings.TrimSpace(body.Path)
	standID := strings.TrimSpace(body.StandID)
	if rawPath == "" || standID == "" {
		return nil, httpError{status: http.StatusBadRequest, msg: "path 和 stand_id 必填"}
	}
	if strings.HasPrefix(rawPath, "/") || filepath.IsAbs(rawPath) || slices.Contains(strings.Split(filepath.ToSlash(rawPath), "/"), "..") {
		return nil, httpError{status: http.StatusBadRequest, msg: "无效的文档路径"}
	}
	docPath := treePath(rawPath)
	if docPath == "" {
		return nil, httpError{status: http.StatusBadRequest, msg: "path 和 stand_id 必填"}
	}
	// 校验单篇普通知识文档（目录、符号链接或运行态文件返回 400）。
	_, isDir, err := workspace.LocalPath(docPath)
	if err != nil {
		return nil, treeAPIError(err)
	}
	if isDir {
		return nil, httpError{status: http.StatusBadRequest, msg: "文档变化 CC 仅支持单篇文档，不能选择文件夹"}
	}
	if tree.ImportSkip("", docPath) != "" {
		return nil, httpError{status: http.StatusBadRequest, msg: "只能为普通知识文档配置变化触发，不能选择记忆、技能或工作指南"}
	}
	if s.versions == nil {
		return nil, treeAPIError(tree.ErrVersions)
	}
	docPath, err = s.versions.CheckDoc(docPath)
	if err != nil {
		return nil, treeAPIError(err)
	}
	if _, err := workspace.Stand(standID); err != nil {
		return nil, treeAPIError(err)
	}

	// 若目标文档尚未在该 Stand 的资料范围内，顺手加入它的资料引用（#38）。
	scope, err := standKnowledgeScope(workspace, s.versions, standID)
	if err != nil && !errors.Is(err, tree.ErrVersions) {
		return nil, treeAPIError(err)
	}
	if err == nil && !scope.Has(docPath) {
		refs, refErr := workspace.Knowledge(standID)
		if refErr != nil {
			return nil, treeAPIError(refErr)
		}
		if !slices.Contains(refs, docPath) {
			if _, setErr := workspace.SetKnowledge(standID, append(refs, docPath)); setErr != nil {
				return nil, treeAPIError(setErr)
			}
			s.Broadcast("tree_changed", map[string]any{"paths": []string{docPath}})
		}
	}

	// 创建前先把当前未提交修改记成一版作为基线，避免刚建 CC 就触发。
	var baselineCommit string
	var baselineTime time.Time
	if s.versions != nil {
		ver, snapErr := s.versions.EnsureSnapshot(docPath)
		if snapErr != nil && !errors.Is(snapErr, tree.ErrVersions) {
			return nil, treeAPIError(snapErr)
		}
		baselineCommit = ver.Commit
		baselineTime = ver.Time
	}

	ccID, err := newDocCCID()
	if err != nil {
		return nil, err
	}
	folder := strings.TrimSpace(body.Folder)
	if folder == "" {
		folder = "文档跟进/" + ccID
	}
	boundary := body.Boundary
	if boundary == nil {
		// 默认保守边界：只整理信息不对外发动作，需要对外动作由本人显式放开。
		boundary = &CCBoundary{AllowedActions: []string{}, SendPolicy: dingconfig.SendPolicyApproval}
	}
	var when CCWhen
	if baselineCommit != "" {
		when.PluginParams = map[string]any{"baseline_commit": baselineCommit}
	}
	rule := CCRule{
		ID:        ccID,
		StandID:   standID,
		Folder:    folder,
		Takeover:  false,
		State:     firstNonEmpty(strings.TrimSpace(body.State), CCStateActive),
		Source:    CCSource{Kind: CCSourceDoc, Ref: docPath},
		When:      when,
		Prompt:    strings.TrimSpace(body.Prompt),
		Boundary:  boundary,
		CreatedBy: CCCreatedByUser,
	}
	if err := normalizeCC(&rule); err != nil {
		return nil, ccAPIError(err)
	}
	if err := validateCCWorkspace(workspace, rule); err != nil {
		return nil, ccAPIError(err)
	}
	now := time.Now()
	if !baselineTime.IsZero() && now.Before(baselineTime) {
		now = baselineTime
	}
	stored, err := s.engine.store.PutCC(rule, now)
	if err != nil {
		return nil, ccAPIError(err)
	}
	s.Broadcast("cc_changed", map[string]any{"id": stored.ID})
	s.reloadCCs()
	return stored, nil
}

func (s *Server) updateKnowledgeDocCC(r *http.Request, id string) (any, error) {
	if err := s.checkManagement(r, checkpoint.OpKnowledgeDocCCWrite); err != nil {
		return nil, err
	}
	current, found, err := s.engine.store.GetCC(id)
	if err != nil {
		return nil, err
	}
	if !found || current.Source.Kind != CCSourceDoc {
		return nil, httpError{status: http.StatusNotFound, msg: "document cc not found"}
	}
	var body struct {
		Prompt   *string     `json:"prompt"`
		State    *string     `json:"state"`
		Boundary *CCBoundary `json:"boundary"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
	}
	if body.Prompt != nil {
		current.Prompt = strings.TrimSpace(*body.Prompt)
	}
	if body.State != nil {
		current.State = strings.TrimSpace(*body.State)
	}
	if body.Boundary != nil {
		current.Boundary = body.Boundary
	}
	if err := normalizeCC(&current); err != nil {
		return nil, ccAPIError(err)
	}
	stored, err := s.engine.store.PutCC(current, time.Now())
	if err != nil {
		return nil, ccAPIError(err)
	}
	s.Broadcast("cc_changed", map[string]any{"id": stored.ID})
	s.reloadCCs()
	return stored, nil
}

func (s *Server) deleteKnowledgeDocCC(r *http.Request, id string) (any, error) {
	if err := s.checkManagement(r, checkpoint.OpKnowledgeDocCCWrite); err != nil {
		return nil, err
	}
	current, found, err := s.engine.store.GetCC(id)
	if err != nil {
		return nil, err
	}
	if !found || current.Source.Kind != CCSourceDoc {
		return nil, httpError{status: http.StatusNotFound, msg: "document cc not found"}
	}
	if err := s.engine.store.DeleteCC(id); err != nil {
		return nil, ccAPIError(err)
	}
	s.engine.discardCCSession(id)
	s.Broadcast("cc_changed", map[string]any{"id": id})
	s.reloadCCs()
	return map[string]string{"status": "ok"}, nil
}

func newDocCCID() (string, error) {
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate doc cc id: %w", err)
	}
	return "cc_doc_" + hex.EncodeToString(raw[:]), nil
}
