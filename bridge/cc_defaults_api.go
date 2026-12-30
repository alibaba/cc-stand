package bridge

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
)

// 新对话的默认规则：新私聊（direct）、新群聊（group_mentions）各一份 CC 形状的模板，
// 存在 config.yaml 的 runtime.default_subscriptions.<kind>。新对话建立时照着它建接管 CC；
// 改这里不回写已有的对话。

func (s *Server) handleCCDefaults(_ http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	defaults := s.configSnapshot().Runtime.DefaultSubscriptions
	return map[string]dingconfig.DefaultSubscriptionRule{
		dingconfig.DefaultSubscriptionKindDirect:        defaults.Direct,
		dingconfig.DefaultSubscriptionKindGroupMentions: defaults.GroupMentions,
	}, nil
}

func (s *Server) handleCCDefaultByKind(_ http.ResponseWriter, r *http.Request) (any, error) {
	kind, rest := splitAPIPath(r.URL.Path, "/api/cc-defaults/")
	if _, ok := s.configSnapshot().Runtime.DefaultSubscriptions.Rule(kind); !ok || rest != "" {
		return nil, httpError{status: http.StatusNotFound, msg: "not found"}
	}
	if r.Method != http.MethodPut {
		return nil, methodNotAllowed()
	}
	if err := s.checkManagement(r, checkpoint.OpCCDefaultsWrite); err != nil {
		return nil, err
	}
	// enabled 不传表示不改；其余整体替换。
	var body struct {
		Enabled  *bool                                  `json:"enabled"`
		StandID  string                                 `json:"stand_id"`
		When     CCWhen                                 `json:"when"`
		Prompt   string                                 `json:"prompt"`
		Boundary dingconfig.DefaultSubscriptionBoundary `json:"boundary"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
	}
	if err := validateCCWhen(body.When); err != nil {
		return nil, ccAPIError(err)
	}
	if err := validateCCBoundary(body.Boundary.AllowedActions, body.Boundary.SendPolicy); err != nil {
		return nil, ccAPIError(err)
	}
	standID := strings.TrimSpace(body.StandID)
	if standID != "" {
		workspace, err := s.workspaceOrError()
		if err != nil {
			return nil, err
		}
		if _, err := workspace.Stand(standID); err != nil {
			if errors.Is(err, tree.ErrNotFound) || errors.Is(err, tree.ErrNotStand) || errors.Is(err, tree.ErrInvalidPath) {
				return nil, httpError{status: http.StatusBadRequest, msg: "cc default stand not found"}
			}
			return nil, err
		}
	}
	committed, err := s.withNarrowConfigCommit(func(cfg *dingconfig.Config) error {
		rule, _ := cfg.Runtime.DefaultSubscriptions.Rule(kind)
		if body.Enabled != nil {
			rule.Enabled = *body.Enabled
		}
		rule.StandID, rule.When, rule.Prompt, rule.Boundary = standID, body.When, body.Prompt, body.Boundary
		cfg.Runtime.SetDefaultSubscriptionRule(kind, rule)
		cfg.ApplyDefaults()
		return cfg.Validate()
	})
	if err != nil {
		return nil, err
	}
	s.Broadcast("config_changed", committed)
	stored, _ := committed.Runtime.DefaultSubscriptions.Rule(kind)
	return stored, nil
}
