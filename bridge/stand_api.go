package bridge

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/alibaba/cc-stand/bridge/tree"
)

type standView struct {
	tree.Stand
	CCCount     int    `json:"cc_count"`
	Description string `json:"description,omitempty"`
}

const standDescriptionMaxRunes = 120

// standCharacterPattern 是形象标识允许的写法；空串表示清掉。
var standCharacterPattern = regexp.MustCompile(`^[a-z0-9_-]{0,32}$`)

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
		views = append(views, standView{Stand: stand, CCCount: counts[stand.ID], Description: standDescription(workspace, stand)})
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

// standDescription 取 Stand 的 AGENTS.md 里第一行正文当简介；没有或读不到就是空。
func standDescription(workspace tree.Workspace, stand tree.Stand) string {
	content, _, err := workspace.ReadFile(filepath.Join(stand.Path, "AGENTS.md"))
	if err != nil {
		return ""
	}
	return firstBodyLine(string(content), standDescriptionMaxRunes)
}

// firstBodyLine 返回第一行正文：去掉行首的列表和引用标记后非空、不是标题，最多 maxRunes 个字。
func firstBodyLine(content string, maxRunes int) string {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		for len(line) >= 2 && strings.IndexByte("-*>", line[0]) >= 0 && line[1] == ' ' {
			line = strings.TrimSpace(line[2:])
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if runes := []rune(line); len(runes) > maxRunes {
			return string(runes[:maxRunes])
		}
		return line
	}
	return ""
}

// patchStand 改 Stand 用的 Agent 和形象；字段不传表示不改，传空串表示用默认。
func (s *Server) patchStand(r *http.Request, id string) (any, error) {
	if err := s.authorizeManualOrGlobalSubscriptionControl(r); err != nil {
		return nil, err
	}
	var body struct {
		ProxyAgent     *string `json:"proxy_agent"`
		ExecutionAgent *string `json:"execution_agent"`
		Character      *string `json:"character"`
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
	if body.Character != nil && !standCharacterPattern.MatchString(strings.TrimSpace(*body.Character)) {
		return nil, httpError{status: http.StatusBadRequest, msg: "character must match [a-z0-9_-]{0,32}"}
	}
	workspace, err := s.workspaceOrError()
	if err != nil {
		return nil, err
	}
	stand, err := workspace.UpdateStand(id, tree.StandPatch{ProxyAgent: body.ProxyAgent, ExecutionAgent: body.ExecutionAgent, Character: body.Character})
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
