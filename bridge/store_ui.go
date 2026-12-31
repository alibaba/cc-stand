package bridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/alibaba/cc-stand/bridge/eventinbox"
)

// 新库与已有库在完成主库升级后统一建表。state.db 关闭了外键约束，
// 用触发器在关闭界面、换会话、改绑 CC 和清理处理记录时一起清理答卷。
const uiSchema = `CREATE TABLE IF NOT EXISTS console_surfaces (
 instance_id TEXT PRIMARY KEY, scope TEXT NOT NULL, cc_id TEXT NOT NULL,
 surface_id TEXT NOT NULL, version INTEGER NOT NULL, data TEXT NOT NULL,
 UNIQUE(scope, cc_id, surface_id));
CREATE TABLE IF NOT EXISTS console_ui_operations (
 caller TEXT NOT NULL, op TEXT NOT NULL, result TEXT NOT NULL, created_at INTEGER NOT NULL,
 PRIMARY KEY(caller, op));
CREATE TABLE IF NOT EXISTS console_ui_submissions (
 instance_id TEXT NOT NULL, participant TEXT NOT NULL, op TEXT NOT NULL, result TEXT NOT NULL, data TEXT NOT NULL,
 PRIMARY KEY(instance_id, participant));
CREATE TRIGGER IF NOT EXISTS delete_ui_submissions AFTER DELETE ON console_surfaces BEGIN
 DELETE FROM console_ui_submissions WHERE instance_id=OLD.instance_id;
 DELETE FROM console_ui_operations WHERE caller GLOB OLD.instance_id || ':*';
END;
CREATE TRIGGER IF NOT EXISTS delete_cc_surfaces AFTER DELETE ON cc BEGIN
 DELETE FROM console_surfaces WHERE cc_id=OLD.id;
END;
CREATE TRIGGER IF NOT EXISTS rebind_cc_surfaces AFTER UPDATE ON cc
WHEN OLD.stand_id<>NEW.stand_id OR OLD.folder<>NEW.folder OR OLD.takeover<>NEW.takeover
 OR OLD.source_kind<>NEW.source_kind OR OLD.source_ref<>NEW.source_ref BEGIN
 DELETE FROM console_surfaces WHERE cc_id=OLD.id;
END;
CREATE TABLE IF NOT EXISTS console_ui_invitations (
 instance_id TEXT PRIMARY KEY, guest_id TEXT NOT NULL, token TEXT NOT NULL UNIQUE, public_paths TEXT NOT NULL);
CREATE TRIGGER IF NOT EXISTS delete_ui_invitation AFTER DELETE ON console_surfaces BEGIN
 DELETE FROM console_ui_invitations WHERE instance_id=OLD.instance_id;
END;
CREATE INDEX IF NOT EXISTS idx_ui_operations_created ON console_ui_operations(created_at);`

type uiReceipt struct {
	Accepted   bool   `json:"accepted"`
	InstanceID string `json:"instance_id"`
	SurfaceID  string `json:"surface_id"`
	Version    int    `json:"version"`
	EventID    int64  `json:"event_id,omitempty"`
	ItemID     string `json:"item_id,omitempty"`
}

// participant 留空时只读公共快照，供派发、更新和轮次工具使用。
func (s *Store) uiSurfaces(scope, instanceID, participant string) ([]UISurface, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return nil, err
	}
	defer unlock()
	q, arg := "s.scope=?", scope
	if instanceID != "" {
		q, arg = "s.instance_id=?", instanceID
	}
	rows, err := db.db.Query(`SELECT s.data, f.data FROM console_surfaces s
 LEFT JOIN console_ui_submissions f ON s.instance_id=f.instance_id AND f.participant=?
 WHERE `+q+" ORDER BY s.rowid", participant, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	surfaces := []UISurface{}
	for rows.Next() {
		var raw, submission []byte
		var surface UISurface
		if err := rows.Scan(&raw, &submission); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &surface); err != nil {
			return nil, err
		}
		if submission != nil {
			if err := json.Unmarshal(submission, &surface.Submission); err != nil {
				return nil, err
			}
		}
		surfaces = append(surfaces, surface)
	}
	return surfaces, rows.Err()
}

func (s *Store) uiDeleteReceipt(caller string, req UIEmitRequest, surfaceID string) (uiReceipt, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return uiReceipt{}, err
	}
	defer unlock()
	var raw []byte
	err = db.db.QueryRow("SELECT result FROM console_ui_operations WHERE caller=? AND op=?", caller, req.OperationID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return uiReceipt{}, uiGone()
	}
	if err != nil {
		return uiReceipt{}, err
	}
	var receipt uiReceipt
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return uiReceipt{}, err
	}
	if receipt.Version != req.Version+1 || surfaceID != "" && surfaceID != receipt.SurfaceID {
		return uiReceipt{}, uiConflict()
	}
	return receipt, nil
}

type uiAction struct {
	guestID     string
	event       eventinbox.Event
	participant string
	submission  *UISubmission
	formAction  bool
	replay      bool
}

// commitUI 将状态、交互事件和回执一起提交。CAS 防止旧表单覆盖新一轮的数据。
// 调用方在事务外完成身份和归属检查，提交以后才可以通知页面、派发事件。
func (s *Store) commitUI(surface *UISurface, caller, op string, version int, turn *InboxItem, action *uiAction) (uiReceipt, error) {
	var receipt uiReceipt
	db, unlock, err := s.lockDB()
	if err != nil {
		return receipt, err
	}
	defer unlock()
	if turn != nil && (!s.missionTurnCurrentLocked(surface.SubscriptionID, turn.ID, turn.CurrentRevision()) ||
		s.state.Inbox[turn.ID].Status != StatusProcessing || !uiInTurn(surface, s.state.Inbox[turn.ID])) {
		return receipt, httpError{status: 403, msg: "轮次已变化，无法发布界面"}
	}
	tx, err := db.beginTx()
	if err != nil {
		return receipt, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := checkUIInvitation(tx, surface, action); err != nil {
		return receipt, err
	}
	if action != nil && action.participant != "" {
		var oldOp string
		var result []byte
		err := tx.QueryRow("SELECT op,result FROM console_ui_submissions WHERE instance_id=? AND participant=?",
			surface.InstanceID, action.participant).Scan(&oldOp, &result)
		if err == nil {
			if oldOp != op {
				return receipt, httpError{status: 409, msg: "这份表单已经提交，请刷新查看"}
			}
			action.replay = true
			err = json.Unmarshal(result, &receipt)
			return receipt, err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return receipt, err
		}
		caller = surface.InstanceID + ":" + action.participant
	}
	if op != "" {
		var previous []byte
		err := tx.QueryRow("SELECT result FROM console_ui_operations WHERE caller=? AND op=?", caller, op).Scan(&previous)
		if err == nil {
			err = json.Unmarshal(previous, &receipt)
			if action != nil && action.submission != nil || receipt.SurfaceID != surface.SurfaceID ||
				surface.Version != 0 && receipt.InstanceID != surface.InstanceID {
				return uiReceipt{}, uiConflict()
			}
			if action != nil {
				action.replay = true
				// 普通回执先于派发落库。补上已交付的轮次，不再广播或重派。
				if err := tx.QueryRow("SELECT outcome FROM events WHERE id=?", receipt.EventID).Scan(&receipt.ItemID); err != nil && !errors.Is(err, sql.ErrNoRows) {
					return uiReceipt{}, err
				}
			}
			return receipt, err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return receipt, err
		}
	}
	if version != surface.Version {
		return receipt, uiConflict()
	}
	receipt = uiReceipt{Accepted: true, InstanceID: surface.InstanceID, SurfaceID: surface.SurfaceID, Version: surface.Version}
	if action != nil {
		stored, _, err := s.EventInbox().PutTx(context.Background(), tx, action.event, eventinbox.PutOnce)
		if err != nil {
			return receipt, err
		}
		receipt.EventID = stored.ID
		if action.submission != nil {
			// 单独保存答卷，不改写题面和版本。
			data, err := json.Marshal(action.submission)
			if err != nil {
				return receipt, err
			}
			body, err := json.Marshal(receipt)
			if err != nil {
				return receipt, err
			}
			result, err := tx.Exec(`INSERT INTO console_ui_submissions(instance_id,participant,op,result,data)
 SELECT instance_id,?,?,?,? FROM console_surfaces WHERE instance_id=? AND version=?`,
				action.participant, op, string(body), string(data), surface.InstanceID, version)
			if err != nil {
				return receipt, err
			}
			if err := requireUIChange(result); err != nil {
				return receipt, err
			}
			return receipt, tx.Commit()
		}
	}
	previous := surface.Version
	// 表单预览等中间动作只派发事件，保留当前题面版本。
	// 保留下面的版本条件，拒绝基于过期题目的操作。
	if action == nil || !action.formAction {
		surface.Version++
	}
	receipt.Version = surface.Version
	raw, err := json.Marshal(surface)
	if err != nil {
		return receipt, err
	}
	var result sql.Result
	switch {
	case len(surface.Messages) == 0:
		result, err = tx.Exec("DELETE FROM console_surfaces WHERE instance_id=? AND version=?", surface.InstanceID, previous)
	case previous == 0:
		result, err = tx.Exec(`INSERT INTO console_surfaces(instance_id,scope,cc_id,surface_id,version,data)
 VALUES(?,?,?,?,?,?) ON CONFLICT DO NOTHING`, surface.InstanceID, surface.SubscriptionID, surface.CCID, surface.SurfaceID, surface.Version, string(raw))
	default:
		result, err = tx.Exec("UPDATE console_surfaces SET version=?,data=? WHERE instance_id=? AND version=?",
			surface.Version, string(raw), surface.InstanceID, previous)
	}
	if err != nil {
		return receipt, err
	}
	if err := requireUIChange(result); err != nil {
		return receipt, err
	}
	if op != "" {
		body, err := json.Marshal(receipt)
		if err != nil {
			return receipt, err
		}
		now := time.Now()
		if _, err := tx.Exec("DELETE FROM console_ui_operations WHERE created_at<?", now.Add(-eventRetention).Unix()); err != nil {
			return receipt, err
		}
		if _, err := tx.Exec("INSERT INTO console_ui_operations(caller,op,result,created_at) VALUES(?,?,?,?)",
			caller, op, string(body), now.Unix()); err != nil {
			return receipt, err
		}
	}
	return receipt, tx.Commit()
}

func requireUIChange(result sql.Result) error {
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return uiConflict()
	}
	return err
}
