package bridge

import (
	"database/sql"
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
	return err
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
	if err := row.Scan(&rec.ID, &installedInt, &enabledInt, &permsJSON, &standsJSON, &rec.SourceURL, &updatedAt); err != nil {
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
	rows, err := db.db.Query("SELECT id,installed,enabled,granted_permissions_json,stand_ids_json,source_url,updated_at FROM plugins ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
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
		"SELECT id,installed,enabled,granted_permissions_json,stand_ids_json,source_url,updated_at FROM plugins WHERE id=?",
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
	_, err = db.db.Exec(`INSERT INTO plugins(id,installed,enabled,granted_permissions_json,stand_ids_json,source_url,updated_at)
 VALUES(?,?,?,?,?,?,?)
 ON CONFLICT(id) DO UPDATE SET
  installed=excluded.installed,
  enabled=excluded.enabled,
  granted_permissions_json=excluded.granted_permissions_json,
  stand_ids_json=excluded.stand_ids_json,
  source_url=excluded.source_url,
  updated_at=excluded.updated_at`,
		rec.ID, installedInt, enabledInt, string(permsBytes), standsVal, strings.TrimSpace(rec.SourceURL), updatedAt.UnixMilli())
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
