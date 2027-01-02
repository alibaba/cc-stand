package bridge

import (
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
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

func (s *Server) handleStandByID(w http.ResponseWriter, r *http.Request) (any, error) {
	id, rest := splitAPIPath(r.URL.Path, "/api/stands/")
	if id == "" {
		return nil, httpError{status: http.StatusNotFound, msg: "not found"}
	}
	switch rest {
	case "":
		if r.Method != http.MethodPatch {
			return nil, methodNotAllowed()
		}
		return s.patchStand(r, id)
	case "knowledge":
		return s.handleStandKnowledge(r, id)
	case "chat":
		switch r.Method {
		case http.MethodGet:
			return s.standChat(r, id)
		case http.MethodPost:
			return s.postStandChat(w, r, id)
		}
		return nil, methodNotAllowed()
	case "chat/new":
		if r.Method != http.MethodPost {
			return nil, methodNotAllowed()
		}
		if err := s.checkManagement(r, checkpoint.OpStandChatNewSession); err != nil {
			return nil, err
		}
		chat, err := s.engine.NewStandChatSession(id)
		if err != nil {
			return nil, standChatAPIError(err)
		}
		return newStandChatSession(chat), nil
	}
	return nil, httpError{status: http.StatusNotFound, msg: "not found"}
}

// standChatSession 是 Stand 对话当前会话的标识和开始时间。
type standChatSession struct {
	SessionID string `json:"session_id"`
	StartedAt string `json:"started_at"`
}

func newStandChatSession(chat StandChat) standChatSession {
	return standChatSession{SessionID: chat.SessionID, StartedAt: chat.StartedAt.Format(time.RFC3339Nano)}
}

// standChat 返回这个 Stand 的对话当前会话和其中的轮次（旧的在前）；没聊过就记一个空会话。
func (s *Server) standChat(r *http.Request, id string) (any, error) {
	chat, err := s.engine.StandChat(id)
	if err != nil {
		return nil, standChatAPIError(err)
	}
	items, err := s.engine.StandChatItems(r.Context(), chat.SessionID)
	if err != nil {
		return nil, err
	}
	return struct {
		standChatSession
		Items []*InboxItem `json:"items"`
	}{newStandChatSession(chat), items}, nil
}

// postStandChat 把本人说的一句话交给这个 Stand。请求体和控制台给对话发指令的一样（文字加图片），
// 权限也一样：只给本人用。
func (s *Server) postStandChat(w http.ResponseWriter, r *http.Request, id string) (any, error) {
	if err := s.checkManagement(r, checkpoint.OpStandChatSay); err != nil {
		return nil, err
	}
	// 先确认能聊再读请求体，免得图片落了盘才发现聊不了。
	if _, err := s.engine.StandChat(id); err != nil {
		return nil, standChatAPIError(err)
	}
	input, err := s.readConsoleSubmission(w, r)
	if err != nil {
		return nil, err
	}
	if input.Target != nil || input.ContextIDs != nil {
		input.cleanup()
		return nil, httpError{status: http.StatusBadRequest, msg: "独立 Stand 对话不接受定向交办"}
	}
	if err := r.Context().Err(); err != nil {
		input.cleanup()
		return nil, err
	}
	item, err := s.engine.StartStandChat(id, input.Content, input.Attachments...)
	if err != nil {
		input.cleanup()
		return nil, standChatAPIError(err)
	}
	return item, nil
}

func standChatAPIError(err error) error {
	switch {
	case errors.Is(err, errCCWorkspaceUnavailable):
		return httpError{status: http.StatusServiceUnavailable, msg: "workspace unavailable"}
	case errors.Is(err, tree.ErrNotFound):
		return httpError{status: http.StatusNotFound, msg: "stand not found"}
	case errors.Is(err, ErrStandChatBusy):
		return httpError{status: http.StatusConflict, msg: err.Error()}
	}
	return treeAPIError(err)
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

// patchStand 改 Stand 用的 Agent、形象和名字；字段不传表示不改，Agent 和形象传空串表示用默认。
// 改名字时，还没起名的对话 Stand 从 conversations/ 移到根下并转正，其余 Stand 原地改名。
func (s *Server) patchStand(r *http.Request, id string) (any, error) {
	if err := s.checkManagement(r, checkpoint.OpStandWrite); err != nil {
		return nil, err
	}
	var body struct {
		ProxyAgent     *string `json:"proxy_agent"`
		ExecutionAgent *string `json:"execution_agent"`
		Character      *string `json:"character"`
		Name           *string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
	}
	agents := s.configSnapshot().Agents
	for _, name := range []*string{body.ProxyAgent, body.ExecutionAgent} {
		if name == nil || strings.TrimSpace(*name) == "" {
			continue
		}
		if agents[strings.TrimSpace(*name)].Type == dingconfig.APIOnly {
			return nil, httpError{status: http.StatusBadRequest, msg: "仅 API 配置只能用于语义匹配"}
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
	paths := []string{}
	if body.Name != nil {
		// 改名会挪目录：原来的位置也要通知到
		if before, err := workspace.Stand(id); err == nil && (before.Placeholder || strings.TrimSpace(*body.Name) != before.Name) {
			paths = append(paths, before.Path)
		}
	}
	var stand tree.Stand
	update := func() (_ string, err error) {
		stand, err = workspace.UpdateStand(id, tree.StandPatch{ProxyAgent: body.ProxyAgent, ExecutionAgent: body.ExecutionAgent, Character: body.Character, Name: body.Name})
		return stand.Path, err
	}
	var record *tree.Record
	if len(paths) > 0 {
		// 目录挪了，里面的知识文档要接上原来的版本；只改 Agent 和形象不碰版本库。
		record, err = s.versions.Track(paths[0], "改名或移动", s.changeActor(r), update)
	} else {
		_, err = update()
	}
	if err != nil {
		return nil, treeAPIError(err)
	}
	if len(paths) > 0 && paths[0] != stand.Path {
		s.renameDocCCPaths(treePath(paths[0]), treePath(stand.Path))
	}
	if len(paths) == 0 || paths[0] != stand.Path {
		paths = append(paths, stand.Path)
	}
	// CC 引用的是 Stand 的 id，改名、挪位置之后重读一遍，工作目录跟着变，旧会话自然失配。
	s.reloadCCs()
	s.Broadcast("tree_changed", map[string]any{"paths": paths})
	return struct {
		tree.Stand
		versionReceipt
	}{stand, versionReceiptOf(record)}, nil
}
