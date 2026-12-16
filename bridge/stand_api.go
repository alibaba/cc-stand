package bridge

import (
	"net/http"

	"github.com/alibaba/cc-stand/bridge/tree"
)

type standView struct {
	tree.Stand
	CCCount int `json:"cc_count"`
}

func (s *Server) handleStands(_ http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	workspace, err := s.workspaceOrError()
	if err != nil {
		return nil, err
	}
	stands, err := workspace.Stands()
	if err != nil {
		return nil, treeAPIError(err)
	}
	rules, err := s.engine.store.ListCC(CCFilter{})
	if err != nil {
		return nil, err
	}
	counts := make(map[string]int, len(rules))
	for _, rule := range rules {
		counts[rule.StandID]++
	}
	views := make([]standView, 0, len(stands))
	for _, stand := range stands {
		views = append(views, standView{Stand: stand, CCCount: counts[stand.ID]})
	}
	return map[string]any{"stands": views}, nil
}

func (s *Server) handleStandByID(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, rest := splitAPIPath(r.URL.Path, "/api/stands/")
	if id == "" || rest != "chat" {
		return nil, httpError{status: http.StatusNotFound, msg: "not found"}
	}
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	return nil, httpError{status: http.StatusNotImplemented, msg: "not implemented"}
}

func (s *Server) handlePlugins(_ http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	return map[string]any{"plugins": []any{}}, nil
}
