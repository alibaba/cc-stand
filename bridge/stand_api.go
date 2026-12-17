package bridge

import (
	"encoding/json"
	"net/http"
	"strings"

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
	if id == "" {
		return nil, httpError{status: http.StatusNotFound, msg: "not found"}
	}
	if rest == "" {
		if r.Method != http.MethodPatch {
			return nil, methodNotAllowed()
		}
		return s.patchStand(r, id)
	}
	if rest != "chat" {
		return nil, httpError{status: http.StatusNotFound, msg: "not found"}
	}
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	return nil, httpError{status: http.StatusNotImplemented, msg: "not implemented"}
}

// patchStand 改 Stand 用的 Agent；字段不传表示不改，传空串表示用默认。
func (s *Server) patchStand(r *http.Request, id string) (any, error) {
	if err := s.authorizeManualOrGlobalSubscriptionControl(r); err != nil {
		return nil, err
	}
	var body struct {
		ProxyAgent     *string `json:"proxy_agent"`
		ExecutionAgent *string `json:"execution_agent"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
	}
	agents := s.configSnapshot().Agents
	for _, name := range []*string{body.ProxyAgent, body.ExecutionAgent} {
		if name == nil || strings.TrimSpace(*name) == "" {
			continue
		}
		if _, ok := agents[strings.TrimSpace(*name)]; !ok && !agentTypeRegistered(strings.TrimSpace(*name)) {
			return nil, httpError{status: http.StatusBadRequest, msg: "unknown agent " + strings.TrimSpace(*name)}
		}
	}
	workspace, err := s.workspaceOrError()
	if err != nil {
		return nil, err
	}
	stand, err := workspace.UpdateStandAgents(id, body.ProxyAgent, body.ExecutionAgent)
	if err != nil {
		return nil, treeAPIError(err)
	}
	s.reloadCCs()
	s.Broadcast("tree_changed", map[string]any{"paths": []string{stand.Path}})
	return stand, nil
}

func (s *Server) handlePlugins(_ http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	return map[string]any{"plugins": []any{}}, nil
}
