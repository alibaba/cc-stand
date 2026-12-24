package bridge

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
)

// 执行授权的最小字段（原型）：一条 CC 至多一份，只有本人能改。单独一张表，CC 的写接口碰不到它。
// 目录授权的完整规则见 docs/mission-continuity-prototype.md「没有做的」。
const (
	grantActive    = "active"
	grantSuspended = "suspended"
	grantRevoked   = "revoked"

	grantAccessRead   = "read"
	grantAccessModify = "modify"

	answerBindingDirect  = "requester_direct" // 发起人说的直接生效
	answerBindingConfirm = "confirm_all"      // 一律要本人确认
)

type ExecutionGrant struct {
	ID         string    `json:"id"`
	CCID       string    `json:"cc_id"`
	Generation int64     `json:"generation"`
	State      string    `json:"state"`
	Dir        string    `json:"dir"`
	Access     string    `json:"access"`
	UpdatedAt  time.Time `json:"updated_at"`

	// 三个开关只管「要不要问本人」，改它们不升 Generation。
	ConfirmHandoff   bool   `json:"confirm_handoff"`
	AnswerBinding    string `json:"answer_binding"`
	ConfirmAgentSent bool   `json:"confirm_agent_sent"`
}

type ExecutionGrantRequest struct {
	State            string `json:"state,omitempty"`
	Dir              string `json:"dir,omitempty"`
	Access           string `json:"access,omitempty"`
	ConfirmHandoff   *bool  `json:"confirm_handoff,omitempty"`
	AnswerBinding    string `json:"answer_binding,omitempty"`
	ConfirmAgentSent *bool  `json:"confirm_agent_sent,omitempty"`
}

func readExecutionGrant(ctx context.Context, q missionQuerier, ccID string) (*ExecutionGrant, error) {
	var data string
	err := q.QueryRowContext(ctx, "SELECT data FROM execution_grants WHERE cc_id=?", ccID).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	grant := &ExecutionGrant{}
	return grant, json.Unmarshal([]byte(data), grant)
}

func (s *Store) ExecutionGrant(ctx context.Context, ccID string) (*ExecutionGrant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, ErrStoreClosed
	}
	return readExecutionGrant(ctx, s.db.db, ccID)
}

func (s *Store) putExecutionGrant(ctx context.Context, ccID string, req ExecutionGrantRequest) (*ExecutionGrant, error) {
	dir := ""
	if req.Dir != "" {
		var err error
		if dir, err = realDir(req.Dir); err != nil {
			return nil, errors.New("invalid grant dir")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	rule, ok, err := getCCTx(tx, ccID)
	if err != nil {
		return nil, err
	}
	if !ok || rule.Source.Kind != CCSourceConversation {
		return nil, errors.New("cc_not_found")
	}
	old, err := readExecutionGrant(ctx, tx, ccID)
	if err != nil {
		return nil, err
	}
	next := ExecutionGrant{CCID: ccID, State: grantActive, Access: grantAccessModify, ConfirmHandoff: true, AnswerBinding: answerBindingDirect}
	if old != nil {
		next = *old
	} else {
		next.ID = randomMissionID("grant_")
	}
	if dir != "" {
		next.Dir = dir
	}
	for _, v := range []struct {
		to      *string
		from    string
		allowed []string
	}{
		{&next.State, req.State, []string{grantActive, grantSuspended, grantRevoked}},
		{&next.Access, req.Access, []string{grantAccessRead, grantAccessModify}},
		{&next.AnswerBinding, req.AnswerBinding, []string{answerBindingDirect, answerBindingConfirm}},
	} {
		if v.from == "" {
			continue
		}
		if !containsMissionString(v.allowed, v.from) {
			return nil, errors.New("invalid grant")
		}
		*v.to = v.from
	}
	if req.ConfirmHandoff != nil {
		next.ConfirmHandoff = *req.ConfirmHandoff
	}
	if req.ConfirmAgentSent != nil {
		next.ConfirmAgentSent = *req.ConfirmAgentSent
	}
	if next.Dir == "" {
		return nil, errors.New("invalid grant dir")
	}
	if old == nil || old.Dir != next.Dir || old.Access != next.Access || old.State != next.State {
		next.Generation++
	}
	next.UpdatedAt = s.db.missionNow().UTC()
	data, err := json.Marshal(next)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO execution_grants(cc_id,data) VALUES(?,?) ON CONFLICT(cc_id) DO UPDATE SET data=excluded.data", ccID, string(data)); err != nil {
		return nil, err
	}
	return &next, tx.Commit()
}

// handleCCGrant 是 /api/cc/<id>/grant。
func (s *Server) handleCCGrant(r *http.Request, ccID string) (any, error) {
	if err := s.checkManagement(r, checkpoint.OpCCGrant); err != nil {
		return nil, err
	}
	switch r.Method {
	case http.MethodGet:
		grant, err := s.engine.store.ExecutionGrant(r.Context(), ccID)
		if err == nil && grant == nil {
			return nil, httpError{status: http.StatusNotFound, msg: "grant_required"}
		}
		return grant, err
	case http.MethodPut:
		var req ExecutionGrantRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
		}
		grant, err := s.engine.store.putExecutionGrant(r.Context(), ccID, req)
		if err != nil {
			return nil, missionAPIError(err)
		}
		s.engine.reconcileHandoffs(r.Context())
		return grant, nil
	default:
		return nil, methodNotAllowed()
	}
}

// reconcileHandoffs 在授权或 CC 改完之后，把它名下已经不成立的交接逐件结束。做到一半退出也不要紧：
// 每条交接命令开头都会再查一遍。
func (e *Engine) reconcileHandoffs(ctx context.Context) {
	ids, err := e.store.missionsWithOpenHandoff(ctx)
	if err != nil {
		return
	}
	for _, id := range ids {
		_ = e.missionCommand(ctx, missionTurn{}, id, func(m *missionTx) error { return nil })
	}
	e.recoverMissionEvents(ctx)
}

func (s *Store) missionsWithOpenHandoff(ctx context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, ErrStoreClosed
	}
	rows, err := s.db.db.QueryContext(ctx, "SELECT mission_id FROM mission_handoffs WHERE open=1 ORDER BY mission_id")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// grant 读这件事的来源 CC 此刻的授权；没有、或者不在用时返回拒绝原因。
func (m *missionTx) grant() (*ExecutionGrant, string, error) {
	if m.record.OriginCCID == "" {
		return nil, "mission_cc_required", nil
	}
	rule, ok, err := getCCTx(m.tx, m.record.OriginCCID)
	if err != nil {
		return nil, "", err
	}
	if !ok || rule.Source.Kind != CCSourceConversation || rule.StandID != m.record.OriginStandID {
		return nil, "mission_cc_required", nil // CC 删了，或者换成了别的 Stand
	}
	grant, err := readExecutionGrant(m.ctx, m.tx, rule.ID)
	switch {
	case err != nil:
		return nil, "", err
	case grant == nil || grant.State == grantRevoked:
		return nil, "grant_required", nil
	case grant.State != grantActive || m.rebound:
		return grant, "grant_suspended", nil
	}
	return grant, "", nil
}

func realDir(dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", errors.New("dir must be absolute")
	}
	return filepath.EvalSymlinks(filepath.Clean(dir))
}

func dirWithin(root, dir string) bool {
	rel, err := filepath.Rel(root, dir)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func randomMissionID(prefix string) string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic(err)
	}
	return prefix + hex.EncodeToString(raw[:])
}
