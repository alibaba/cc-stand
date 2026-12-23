package bridge

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// PluginStateRecord 存放在 state.db 的 plugins 表中：
// 只记录用户的安装态、启停开关、已授权限快照、Stand 白名单与来源地址，
// 与磁盘上 plugins/<id>/plugin.yaml 的静态声明物理分离。
type PluginStateRecord struct {
	ID                 string
	Installed          bool
	Enabled            bool
	GrantedPermissions []string
	// ApprovedDigest 是本人安装或重新确认时插件目录的摘要，见 plugins_digest.go。
	ApprovedDigest string
	// StandIDs 为 nil 表示允许全部 Stand；非 nil（含空切片）表示仅允许列表内的 Stand。
	StandIDs  *[]string
	SourceURL string
	UpdatedAt time.Time
}

func createPluginsSchemaTx(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS plugins (
 id TEXT PRIMARY KEY,
 installed INTEGER NOT NULL DEFAULT 0,
 enabled INTEGER NOT NULL DEFAULT 0,
 granted_permissions_json TEXT NOT NULL DEFAULT '[]',
 approved_digest TEXT NOT NULL DEFAULT '',
 stand_ids_json TEXT,
 source_url TEXT NOT NULL DEFAULT '',
 updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS plugin_trigger_runs (
 dedup_key TEXT PRIMARY KEY,
 cc_id TEXT NOT NULL,
 plugin_id TEXT NOT NULL,
 trigger_id TEXT NOT NULL,
 entity_id TEXT NOT NULL,
 occurrence_time TEXT NOT NULL,
 fired_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_plugin_trigger_runs_cc ON plugin_trigger_runs(cc_id);`)
	if err != nil {
		return err
	}
	return createPluginApprovalsSchemaTx(tx)
}

func createPluginApprovalsSchemaTx(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS plugin_action_approvals (
 id TEXT PRIMARY KEY,
 plugin_id TEXT NOT NULL,
 plugin_name TEXT NOT NULL,
 action_id TEXT NOT NULL,
 action_title TEXT NOT NULL,
 stand_id TEXT NOT NULL DEFAULT '',
 cc_id TEXT NOT NULL DEFAULT '',
 item_id TEXT NOT NULL DEFAULT '',
 subscription_id TEXT NOT NULL DEFAULT '',
 params_json TEXT NOT NULL DEFAULT '{}',
 summary TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL DEFAULT 'pending',
 result_json TEXT NOT NULL DEFAULT '',
 error TEXT NOT NULL DEFAULT '',
 created_at INTEGER NOT NULL,
 updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_plugin_action_approvals_status ON plugin_action_approvals(status, created_at DESC);`)
	return err
}

// migrateSQLiteV13ToV14 补上插件外发审批单的表，并给 plugins 加上文件摘要列。
// 之前装的插件没有摘要，非官方插件升级后要本人重新确认一次。
func (b *sqliteBackend) migrateSQLiteV13ToV14() error {
	tx, err := b.beginTx()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = createPluginApprovalsSchemaTx(tx); err != nil {
		return err
	}
	var hasDigest int
	if err = tx.QueryRow("SELECT COUNT(*) FROM pragma_table_info('plugins') WHERE name='approved_digest'").Scan(&hasDigest); err != nil {
		return err
	}
	if hasDigest == 0 {
		if _, err = tx.Exec("ALTER TABLE plugins ADD COLUMN approved_digest TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	result, err := tx.Exec("UPDATE meta SET value=? WHERE key=? AND value=?", sqliteSchemaVersion, metaSchemaVersion, sqliteV13SchemaVersion)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("bridge: plugin approvals migration lost schema version fence")
	}
	return tx.Commit()
}

func (b *sqliteBackend) migrateSQLiteV9ToV10() error {
	tx, err := b.beginTx()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = createPluginsSchemaTx(tx); err != nil {
		return err
	}
	result, err := tx.Exec("UPDATE meta SET value='10' WHERE key=? AND value='9'", metaSchemaVersion)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("bridge: plugins migration lost schema version fence")
	}
	return tx.Commit()
}

func scanPluginStateRecord(row interface{ Scan(...any) error }) (PluginStateRecord, error) {
	var rec PluginStateRecord
	var installedInt, enabledInt int
	var permsJSON string
	var standsJSON sql.NullString
	var updatedAt int64
	if err := row.Scan(&rec.ID, &installedInt, &enabledInt, &permsJSON, &rec.ApprovedDigest, &standsJSON, &rec.SourceURL, &updatedAt); err != nil {
		return PluginStateRecord{}, err
	}
	rec.Installed = installedInt != 0
	rec.Enabled = enabledInt != 0
	if strings.TrimSpace(permsJSON) != "" {
		if err := json.Unmarshal([]byte(permsJSON), &rec.GrantedPermissions); err != nil {
			return PluginStateRecord{}, fmt.Errorf("decode granted_permissions_json for %s: %w", rec.ID, err)
		}
	}
	if standsJSON.Valid {
		var ids []string
		if err := json.Unmarshal([]byte(standsJSON.String), &ids); err != nil {
			return PluginStateRecord{}, fmt.Errorf("decode stand_ids_json for %s: %w", rec.ID, err)
		}
		if ids == nil {
			ids = []string{}
		}
		rec.StandIDs = &ids
	}
	rec.UpdatedAt = time.UnixMilli(updatedAt)
	return rec, nil
}

func (s *Store) ListPluginStates() (map[string]PluginStateRecord, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return nil, err
	}
	defer unlock()
	rows, err := db.db.Query("SELECT id,installed,enabled,granted_permissions_json,approved_digest,stand_ids_json,source_url,updated_at FROM plugins ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]PluginStateRecord)
	for rows.Next() {
		rec, err := scanPluginStateRecord(rows)
		if err != nil {
			return nil, err
		}
		out[rec.ID] = rec
	}
	return out, rows.Err()
}

func (s *Store) GetPluginState(id string) (PluginStateRecord, bool, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return PluginStateRecord{}, false, err
	}
	defer unlock()
	rec, err := scanPluginStateRecord(db.db.QueryRow(
		"SELECT id,installed,enabled,granted_permissions_json,approved_digest,stand_ids_json,source_url,updated_at FROM plugins WHERE id=?",
		id,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return PluginStateRecord{}, false, nil
	}
	return rec, err == nil, err
}

func (s *Store) PutPluginState(rec PluginStateRecord) error {
	db, unlock, err := s.lockDB()
	if err != nil {
		return err
	}
	defer unlock()
	perms := normalizeStringList(rec.GrantedPermissions)
	permsBytes, err := json.Marshal(perms)
	if err != nil {
		return err
	}
	var standsVal any
	if rec.StandIDs != nil {
		copied := normalizeStringList(*rec.StandIDs)
		b, err := json.Marshal(copied)
		if err != nil {
			return err
		}
		standsVal = string(b)
	}
	installedInt := 0
	if rec.Installed {
		installedInt = 1
	}
	enabledInt := 0
	if rec.Enabled {
		enabledInt = 1
	}
	updatedAt := rec.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now()
	}
	_, err = db.db.Exec(`INSERT INTO plugins(id,installed,enabled,granted_permissions_json,approved_digest,stand_ids_json,source_url,updated_at)
 VALUES(?,?,?,?,?,?,?,?)
 ON CONFLICT(id) DO UPDATE SET
  installed=excluded.installed,
  enabled=excluded.enabled,
  granted_permissions_json=excluded.granted_permissions_json,
  approved_digest=excluded.approved_digest,
  stand_ids_json=excluded.stand_ids_json,
  source_url=excluded.source_url,
  updated_at=excluded.updated_at`,
		rec.ID, installedInt, enabledInt, string(permsBytes), rec.ApprovedDigest, standsVal, strings.TrimSpace(rec.SourceURL), updatedAt.UnixMilli())
	return err
}

func (s *Store) DeletePluginState(id string) error {
	db, unlock, err := s.lockDB()
	if err != nil {
		return err
	}
	defer unlock()
	_, err = db.db.Exec("DELETE FROM plugins WHERE id=?", id)
	return err
}

// HasPluginTriggerFired 检查 (cc_id, plugin_id, trigger_id, entity_id, occurrence_time) 去重键是否已触发过。
func (s *Store) HasPluginTriggerFired(dedupKey string) (bool, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return false, err
	}
	defer unlock()
	var exists int
	err = db.db.QueryRow("SELECT 1 FROM plugin_trigger_runs WHERE dedup_key=?", dedupKey).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// MarkPluginTriggerFired 原子记录一次插件触发，防止同一日程/待办时间点重复触发。
// 若已存在则返回 inserted=false。
func (s *Store) MarkPluginTriggerFired(dedupKey, ccID, pluginID, triggerID, entityID, occurrenceTime string, firedAt time.Time) (bool, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return false, err
	}
	defer unlock()
	if firedAt.IsZero() {
		firedAt = time.Now()
	}
	res, err := db.db.Exec(`INSERT INTO plugin_trigger_runs(dedup_key,cc_id,plugin_id,trigger_id,entity_id,occurrence_time,fired_at)
 VALUES(?,?,?,?,?,?,?) ON CONFLICT(dedup_key) DO NOTHING`,
		dedupKey, ccID, pluginID, triggerID, entityID, occurrenceTime, firedAt.UnixMilli())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// PluginActionApproval 表示一条等待或已处理完毕的插件对外写入动作审批单。
// 当 CC 的 send_policy 为 approval（默认）时，Stand 发起的 external_write 动作不会直接执行，
// 而是持久化到这里并呈现在「待你处理」卡片中，经本人批准后再真正执行。
type PluginActionApproval struct {
	ID             string         `json:"id"`
	PluginID       string         `json:"plugin_id"`
	PluginName     string         `json:"plugin_name"`
	ActionID       string         `json:"action_id"`
	ActionTitle    string         `json:"action_title"`
	StandID        string         `json:"stand_id"`
	CCID           string         `json:"cc_id,omitempty"`
	ItemID         string         `json:"item_id,omitempty"`
	SubscriptionID string         `json:"subscription_id,omitempty"`
	Params         map[string]any `json:"params"`
	Summary        string         `json:"summary"`
	Status         string         `json:"status"` // pending | executing | executed | rejected | failed | unknown
	Result         any            `json:"result,omitempty"`
	Error          string         `json:"error,omitempty"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
}

func newPluginApprovalID() string {
	var buf [6]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return "pact_" + hex.EncodeToString(buf[:])
	}
	return fmt.Sprintf("pact_%d", time.Now().UnixNano())
}

func scanPluginActionApproval(row interface{ Scan(...any) error }) (PluginActionApproval, error) {
	var rec PluginActionApproval
	var paramsJSON, resultJSON string
	var createdMs, updatedMs int64
	if err := row.Scan(
		&rec.ID, &rec.PluginID, &rec.PluginName, &rec.ActionID, &rec.ActionTitle,
		&rec.StandID, &rec.CCID, &rec.ItemID, &rec.SubscriptionID,
		&paramsJSON, &rec.Summary, &rec.Status, &resultJSON, &rec.Error,
		&createdMs, &updatedMs,
	); err != nil {
		return PluginActionApproval{}, err
	}
	rec.Params = map[string]any{}
	if strings.TrimSpace(paramsJSON) != "" {
		_ = json.Unmarshal([]byte(paramsJSON), &rec.Params)
	}
	if strings.TrimSpace(resultJSON) != "" {
		var parsed any
		if err := json.Unmarshal([]byte(resultJSON), &parsed); err == nil {
			rec.Result = parsed
		}
	}
	rec.CreatedAt = time.UnixMilli(createdMs)
	rec.UpdatedAt = time.UnixMilli(updatedMs)
	return rec, nil
}

func (s *Store) CreatePluginActionApproval(rec PluginActionApproval) (PluginActionApproval, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return PluginActionApproval{}, err
	}
	defer unlock()
	now := time.Now()
	if strings.TrimSpace(rec.ID) == "" {
		rec.ID = newPluginApprovalID()
	}
	if rec.Status == "" {
		rec.Status = "pending"
	}
	if rec.Params == nil {
		rec.Params = map[string]any{}
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	rec.UpdatedAt = now
	paramsBytes, err := json.Marshal(rec.Params)
	if err != nil {
		return PluginActionApproval{}, fmt.Errorf("encode approval params: %w", err)
	}
	_, err = db.db.Exec(`INSERT INTO plugin_action_approvals(
 id,plugin_id,plugin_name,action_id,action_title,stand_id,cc_id,item_id,subscription_id,
 params_json,summary,status,result_json,error,created_at,updated_at
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		rec.ID, rec.PluginID, rec.PluginName, rec.ActionID, rec.ActionTitle,
		rec.StandID, rec.CCID, rec.ItemID, rec.SubscriptionID,
		string(paramsBytes), rec.Summary, rec.Status, "", "",
		rec.CreatedAt.UnixMilli(), rec.UpdatedAt.UnixMilli(),
	)
	if err != nil {
		return PluginActionApproval{}, err
	}
	return rec, nil
}

func (s *Store) GetPluginActionApproval(id string) (PluginActionApproval, bool, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return PluginActionApproval{}, false, err
	}
	defer unlock()
	rec, err := scanPluginActionApproval(db.db.QueryRow(`SELECT
 id,plugin_id,plugin_name,action_id,action_title,stand_id,cc_id,item_id,subscription_id,
 params_json,summary,status,result_json,error,created_at,updated_at
 FROM plugin_action_approvals WHERE id=?`, strings.TrimSpace(id)))
	if errors.Is(err, sql.ErrNoRows) {
		return PluginActionApproval{}, false, nil
	}
	return rec, err == nil, err
}

// ListPluginActionApprovals 按状态列审批单，新的在前。还没了结的（待批准、执行中、待核对）全部返回，
// limit 只限制已了结的历史：否则较早的待批准单会被挤出「待你处理」。
func (s *Store) ListPluginActionApprovals(status string, limit int) ([]PluginActionApproval, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return nil, err
	}
	defer unlock()
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	status = strings.TrimSpace(strings.ToLower(status))
	if status == "all" {
		status = ""
	}
	const open = `status IN ('pending','executing','unknown')`
	rows, err := db.db.Query(`SELECT
 id,plugin_id,plugin_name,action_id,action_title,stand_id,cc_id,item_id,subscription_id,
 params_json,summary,status,result_json,error,created_at,updated_at
 FROM plugin_action_approvals
 WHERE (?='' OR status=?) AND (`+open+` OR id IN (
  SELECT id FROM plugin_action_approvals WHERE (?='' OR status=?) AND NOT `+open+` ORDER BY created_at DESC LIMIT ?
 )) ORDER BY created_at DESC`, status, status, status, status, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]PluginActionApproval, 0)
	for rows.Next() {
		rec, err := scanPluginActionApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// ClaimPluginActionApproval 原子把 pending 状态推进为 executing，防止双击重复执行。
func (s *Store) ClaimPluginActionApproval(id string, now time.Time) (PluginActionApproval, bool, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return PluginActionApproval{}, false, err
	}
	defer unlock()
	if now.IsZero() {
		now = time.Now()
	}
	res, err := db.db.Exec(
		`UPDATE plugin_action_approvals SET status='executing', updated_at=? WHERE id=? AND status='pending'`,
		now.UnixMilli(), strings.TrimSpace(id),
	)
	if err != nil {
		return PluginActionApproval{}, false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return PluginActionApproval{}, false, err
	}
	rec, err := scanPluginActionApproval(db.db.QueryRow(`SELECT
 id,plugin_id,plugin_name,action_id,action_title,stand_id,cc_id,item_id,subscription_id,
 params_json,summary,status,result_json,error,created_at,updated_at
 FROM plugin_action_approvals WHERE id=?`, strings.TrimSpace(id)))
	if err != nil {
		return PluginActionApproval{}, false, err
	}
	return rec, true, nil
}

// RecoverExecutingPluginApprovals 在启动时把上一个进程没执行完的审批单转为 unknown：
// 外部操作可能已经生效，只能由本人核对后归档，不自动重做。
func (s *Store) RecoverExecutingPluginApprovals(now time.Time) (int, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return 0, err
	}
	defer unlock()
	res, err := db.db.Exec(
		`UPDATE plugin_action_approvals SET status='unknown', error=?, updated_at=? WHERE status='executing'`,
		"执行期间服务退出，外部操作可能已生效，请核对目标平台后再确认结果", now.UnixMilli(),
	)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

func (s *Store) ResolvePluginActionApproval(id, status string, result any, errMsg string, now time.Time) (PluginActionApproval, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return PluginActionApproval{}, err
	}
	defer unlock()
	if now.IsZero() {
		now = time.Now()
	}
	var resultJSON string
	if result != nil {
		if b, mErr := json.Marshal(result); mErr == nil {
			resultJSON = string(b)
		}
	}
	_, err = db.db.Exec(
		`UPDATE plugin_action_approvals SET status=?, result_json=?, error=?, updated_at=? WHERE id=?`,
		status, resultJSON, strings.TrimSpace(errMsg), now.UnixMilli(), strings.TrimSpace(id),
	)
	if err != nil {
		return PluginActionApproval{}, err
	}
	return scanPluginActionApproval(db.db.QueryRow(`SELECT
 id,plugin_id,plugin_name,action_id,action_title,stand_id,cc_id,item_id,subscription_id,
 params_json,summary,status,result_json,error,created_at,updated_at
 FROM plugin_action_approvals WHERE id=?`, strings.TrimSpace(id)))
}

func (s *Store) RejectPluginActionApproval(id string, now time.Time) (PluginActionApproval, bool, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return PluginActionApproval{}, false, err
	}
	defer unlock()
	if now.IsZero() {
		now = time.Now()
	}
	res, err := db.db.Exec(
		`UPDATE plugin_action_approvals SET status='rejected', updated_at=? WHERE id=? AND status='pending'`,
		now.UnixMilli(), strings.TrimSpace(id),
	)
	if err != nil {
		return PluginActionApproval{}, false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return PluginActionApproval{}, false, err
	}
	rec, err := scanPluginActionApproval(db.db.QueryRow(`SELECT
 id,plugin_id,plugin_name,action_id,action_title,stand_id,cc_id,item_id,subscription_id,
 params_json,summary,status,result_json,error,created_at,updated_at
 FROM plugin_action_approvals WHERE id=?`, strings.TrimSpace(id)))
	if err != nil {
		return PluginActionApproval{}, false, err
	}
	return rec, true, nil
}
