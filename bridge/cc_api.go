package bridge

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/alibaba/cc-stand/bridge/tree"
)

func (s *Server) handleCC(_ http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	filter := CCFilter{
		SourceKind: r.URL.Query().Get("source_kind"),
		SourceRef:  r.URL.Query().Get("source_ref"),
		StandID:    r.URL.Query().Get("stand_id"),
	}
	if value := r.URL.Query().Get("takeover"); value != "" {
		switch value {
		case "true":
			takeover := true
			filter.Takeover = &takeover
		case "false":
			takeover := false
			filter.Takeover = &takeover
		default:
			return nil, httpError{status: http.StatusBadRequest, msg: "takeover must be true or false"}
		}
	}
	rules, err := s.engine.store.ListCC(filter)
	if err != nil {
		return nil, err
	}
	return map[string]any{"cc": rules}, nil
}

func (s *Server) handleCCByID(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, rest := splitAPIPath(r.URL.Path, "/api/cc/")
	if id == "" || rest != "" {
		return nil, httpError{status: http.StatusNotFound, msg: "not found"}
	}
	switch r.Method {
	case http.MethodGet:
		rule, found, err := s.engine.store.GetCC(id)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, httpError{status: http.StatusNotFound, msg: "cc not found"}
		}
		return rule, nil
	case http.MethodPut:
		return s.putCC(r, id)
	case http.MethodDelete:
		if err := s.authorizeManualOrGlobalSubscriptionControl(r); err != nil {
			return nil, err
		}
		if err := s.engine.store.DeleteCC(id); err != nil {
			return nil, ccAPIError(err)
		}
		s.engine.discardCCSession(id)
		s.reloadCCs()
		s.Broadcast("cc_changed", map[string]any{"id": id})
		return map[string]string{"status": "ok"}, nil
	default:
		return nil, methodNotAllowed()
	}
}

func (s *Server) putCC(r *http.Request, id string) (any, error) {
	if err := s.authorizeManualOrGlobalSubscriptionControl(r); err != nil {
		return nil, err
	}
	var rule CCRule
	if err := json.NewDecoder(r.Body).Decode(&rule); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
	}
	rule.ID = id
	if err := normalizeCC(&rule); err != nil {
		return nil, ccAPIError(err)
	}
	found := false
	for _, sub := range s.configSnapshot().Subscriptions {
		if sub.ID == rule.Source.Ref {
			found = true
			break
		}
	}
	if !found {
		return nil, httpError{status: http.StatusBadRequest, msg: "cc source subscription not found"}
	}
	workspace, err := s.workspaceOrError()
	if err != nil {
		return nil, err
	}
	if _, err := workspace.Stand(rule.StandID); err != nil {
		if errors.Is(err, tree.ErrNotFound) || errors.Is(err, tree.ErrNotStand) || errors.Is(err, tree.ErrInvalidPath) {
			return nil, httpError{status: http.StatusBadRequest, msg: "cc stand not found"}
		}
		return nil, err
	}
	if _, err := workspace.Abs(rule.StandID, rule.Folder); err != nil {
		if errors.Is(err, tree.ErrInvalidPath) || errors.Is(err, tree.ErrNotFound) {
			return nil, httpError{status: http.StatusBadRequest, msg: "cc folder is not usable: " + err.Error()}
		}
		return nil, err
	}
	old, existed, _ := s.engine.store.GetCC(rule.ID)
	stored, err := s.engine.store.PutCC(rule, time.Now())
	if err != nil {
		return nil, ccAPIError(err)
	}
	if existed && (old.Source != rule.Source || old.StandID != rule.StandID || old.Folder != rule.Folder) {
		// 换了来源、Stand 或工作子目录：旧会话不再接续。
		s.engine.discardCCSession(rule.ID)
	}
	s.reloadCCs()
	s.Broadcast("cc_changed", map[string]any{"id": id})
	return stored, nil
}

func ccAPIError(err error) error {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, ErrCCInvalid):
		status = http.StatusBadRequest
	case errors.Is(err, ErrCCNotFound):
		status = http.StatusNotFound
	case errors.Is(err, ErrCCTakeoverExists):
		status = http.StatusConflict
	default:
		return err
	}
	return httpError{status: status, msg: err.Error()}
}
