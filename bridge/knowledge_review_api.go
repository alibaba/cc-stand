package bridge

import (
	"encoding/json"
	"net/http"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
)

// 本人这一侧：看 Stand 读到的是什么、批准或拒绝修改建议、给 Stand 指定资料。

// handleKnowledgeSnapshot 取一份资料在 Stand 查阅时的内容，并说明现在还是不是这样。
func (s *Server) handleKnowledgeSnapshot(r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	doc, commit := r.URL.Query().Get("path"), r.URL.Query().Get("commit_sha")
	content, err := s.versions.At(doc, commit)
	if err != nil {
		return nil, treeAPIError(err)
	}
	workspace, err := s.workspaceOrError()
	if err != nil {
		return nil, err
	}
	now, _, readErr := workspace.ReadFile(doc)
	return map[string]any{
		"path": doc, "commit_sha": commit, "content": content,
		"exists": readErr == nil, "current": readErr == nil && string(now) == content,
	}, nil
}

// handleKnowledgeProposals 处理 /api/knowledge/proposals 和它底下的路径。
func (s *Server) handleKnowledgeProposals(r *http.Request) (any, error) {
	id, action := splitAPIPath(r.URL.Path, "/api/knowledge/proposals/")
	switch {
	case r.URL.Path == "/api/knowledge/proposals" && r.Method == http.MethodGet:
		proposals, err := s.versions.Proposals(r.URL.Query().Get("item_id"))
		if err != nil {
			return nil, treeAPIError(err)
		}
		if proposals == nil {
			proposals = []tree.Proposal{}
		}
		return map[string]any{"proposals": proposals}, nil
	case id != "" && action == "" && r.Method == http.MethodGet:
		proposal, content, diff, err := s.versions.Proposal(id)
		if err != nil {
			return nil, treeAPIError(err)
		}
		return struct {
			tree.Proposal
			Content string `json:"content"`
			Diff    string `json:"diff"`
		}{proposal, content, diff}, nil
	case id != "" && action == "decision" && r.Method == http.MethodPost:
		return s.decideKnowledgeProposal(r, id)
	}
	return nil, httpError{status: http.StatusNotFound, msg: "not found"}
}

func (s *Server) decideKnowledgeProposal(r *http.Request, id string) (any, error) {
	var body struct {
		Decision string `json:"decision"`
	}
	workspace, err := s.knowledgeChange(r, checkpoint.OpKnowledgeDecide, &body)
	if err != nil {
		return nil, err
	}
	var proposal tree.Proposal
	var record *tree.Record
	switch body.Decision {
	case "approve":
		proposal, record, err = s.versions.Approve(id, func(path string, data []byte, ifMatch string) error {
			_, err := workspace.WriteFile(path, data, ifMatch)
			return err
		})
	case "reject":
		proposal, err = s.versions.Reject(id)
	default:
		return nil, httpError{status: http.StatusBadRequest, msg: "decision must be approve or reject"}
	}
	if err != nil {
		return nil, proposalAPIError(err)
	}
	s.knowledgeProposalsChanged(proposal)
	if proposal.Status == tree.ProposalApplied {
		s.wakeDocumentTriggers()
		s.Broadcast("tree_changed", map[string]any{"paths": []string{proposal.Path}})
	}
	return struct {
		tree.Proposal
		versionReceipt
	}{proposal, versionReceiptOf(record)}, nil
}

type standKnowledgeRef struct {
	Path    string `json:"path"`
	Folder  bool   `json:"folder,omitempty"`
	Missing bool   `json:"missing,omitempty"`
}

// handleStandKnowledge 看或换掉一个 Stand 能查的资料。
func (s *Server) handleStandKnowledge(r *http.Request, id string) (any, error) {
	workspace, err := s.workspaceOrError()
	if err != nil {
		return nil, err
	}
	switch r.Method {
	case http.MethodGet:
	case http.MethodPut:
		if err := s.checkManagement(r, checkpoint.OpStandKnowledgeWrite); err != nil {
			return nil, err
		}
		var body struct {
			Paths []string `json:"paths"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
		}
		if _, err := workspace.SetKnowledge(id, body.Paths); err != nil {
			return nil, treeAPIError(err)
		}
		s.refreshDocumentTriggers()
		s.Broadcast("tree_changed", map[string]any{"paths": body.Paths})
	default:
		return nil, methodNotAllowed()
	}
	refs, err := workspace.Knowledge(id)
	if err != nil {
		return nil, treeAPIError(err)
	}
	scope, err := s.standDocs(id)
	if err != nil {
		return nil, treeAPIError(err)
	}
	shared, err := workspace.SharedKnowledge()
	if err != nil {
		return nil, treeAPIError(err)
	}
	autoSend, err := s.standSendsAutomatically(id)
	if err != nil {
		return nil, err
	}
	docs := scope.Docs
	if docs == nil {
		docs = []string{}
	}
	return map[string]any{"docs": docs, "refs": knowledgeRefs(workspace, refs), "shared": knowledgeRefs(workspace, shared), "auto_send": autoSend}, nil
}

func knowledgeRefs(workspace tree.Workspace, paths []string) []standKnowledgeRef {
	views := make([]standKnowledgeRef, 0, len(paths))
	for _, path := range paths {
		_, dir, err := workspace.LocalPath(path)
		views = append(views, standKnowledgeRef{Path: path, Folder: dir, Missing: err != nil})
	}
	return views
}

// handleSharedKnowledge 看或换掉所有对话可用的资料。
func (s *Server) handleSharedKnowledge(r *http.Request) (any, error) {
	workspace, err := s.workspaceOrError()
	if err != nil {
		return nil, err
	}
	switch r.Method {
	case http.MethodGet:
	case http.MethodPut:
		if err := s.checkManagement(r, checkpoint.OpKnowledgeShare); err != nil {
			return nil, err
		}
		var body struct {
			Paths []string `json:"paths"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
		}
		if _, err := workspace.SetSharedKnowledge(body.Paths); err != nil {
			return nil, treeAPIError(err)
		}
		s.refreshDocumentTriggers()
		s.Broadcast("tree_changed", map[string]any{"paths": body.Paths})
	default:
		return nil, methodNotAllowed()
	}
	shared, err := workspace.SharedKnowledge()
	if err != nil {
		return nil, treeAPIError(err)
	}
	autoSend, err := s.standSendsAutomatically("")
	if err != nil {
		return nil, err
	}
	return map[string]any{"refs": knowledgeRefs(workspace, shared), "auto_send": autoSend}, nil
}

// handleKnowledgeOrigin 说明一份文档从哪来：谁添加的，最近谁改的。不记版本的文件两个都为空。
func (s *Server) handleKnowledgeOrigin(r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	created, updated, err := s.versions.Origin(r.URL.Query().Get("path"))
	if err != nil {
		return nil, treeAPIError(err)
	}
	return map[string]any{"created": created, "updated": updated}, nil
}

// handleKnowledgeRecentChanges 给「动态」用：最近改动里每份文档最后一次是谁改的、为什么。
func (s *Server) handleKnowledgeRecentChanges(r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	changes, err := s.versions.RecentChanges()
	if err != nil {
		return nil, treeAPIError(err)
	}
	if changes == nil {
		changes = map[string]tree.Version{}
	}
	return map[string]any{"changes": changes}, nil
}

// standSendsAutomatically 报告这个 Stand（为空时是所有 Stand）有没有不经批准就发送的对话：资料内容可能直接进到回复里，指定时要提醒本人。
func (s *Server) standSendsAutomatically(standID string) (bool, error) {
	rules, err := s.engine.store.ListCC(CCFilter{StandID: standID})
	if err != nil {
		return false, err
	}
	for _, rule := range rules {
		switch rule.EffectiveSendPolicy() {
		case dingconfig.SendPolicyAuto, dingconfig.SendPolicyAlways:
			if rule.State == CCStateActive {
				return true, nil
			}
		}
	}
	return false, nil
}
