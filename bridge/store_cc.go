package bridge

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// CC 存在 state.db：数量可能很大（Stand 也能建）、要按来源和 Stand 查、触发时要和处理记录在同一个事务里。
// 查询用的字段单独成列，其余整条放 JSON，和 inbox 的行内 JSON 一致。
// cc_sessions 只是缓存：一条 CC 最多一个缓存会话，整张清空不影响任何 CC。

func createCCSchemaTx(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS cc (
 id TEXT PRIMARY KEY, stand_id TEXT NOT NULL, folder TEXT NOT NULL, takeover INTEGER NOT NULL DEFAULT 0,
 state TEXT NOT NULL, source_kind TEXT NOT NULL, source_ref TEXT NOT NULL, created_by TEXT NOT NULL,
 data TEXT NOT NULL, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
 CREATE INDEX IF NOT EXISTS idx_cc_source ON cc(source_kind, source_ref);
 CREATE INDEX IF NOT EXISTS idx_cc_stand ON cc(stand_id);
 CREATE UNIQUE INDEX IF NOT EXISTS idx_cc_one_takeover ON cc(source_kind, source_ref) WHERE takeover = 1;
 CREATE TABLE IF NOT EXISTS cc_sessions (
 cc_id TEXT PRIMARY KEY, agent TEXT NOT NULL, session_id TEXT NOT NULL, last_active_at INTEGER NOT NULL);`)
	return err
}

const metaPendingSubscriptionMemory = "subscription_memory_v3_pending"

func (b *sqliteBackend) migrateSQLiteV7ToV8(fromV3 bool) error {
	tx, err := b.beginTx()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = createCCSchemaTx(tx); err != nil {
		return err
	}
	result, err := tx.Exec("UPDATE meta SET value='8' WHERE key=? AND value='7'", metaSchemaVersion)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("bridge: cc migration lost schema version fence")
	}
	// 只有直接从 3.x 升级才导入。此时 Stand 树还没接入，留给 server 在恢复轮次前完成。
	if fromV3 {
		if _, err := tx.Exec("INSERT INTO meta(key, value) VALUES (?, '1')", metaPendingSubscriptionMemory); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) subscriptionMemoryPending() (bool, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return false, err
	}
	defer unlock()
	_, pending, err := db.metaGet(metaPendingSubscriptionMemory)
	return pending, err
}

func (s *Store) completeSubscriptionMemoryMigration() error {
	db, unlock, err := s.lockDB()
	if err != nil {
		return err
	}
	defer unlock()
	_, err = db.db.Exec("DELETE FROM meta WHERE key=?", metaPendingSubscriptionMemory)
	return err
}

// ErrCCTakeoverExists：一个来源只能有一条接管 CC。
var ErrCCTakeoverExists = errors.New("source already has a takeover cc")

// ErrCCNotFound：没有这条 CC。
var ErrCCNotFound = errors.New("cc not found")

// ErrCCFolderConflict：目录迁移期间关联的 CC 被并发删除、改挂目录或新增冲突项。
var ErrCCFolderConflict = errors.New("目录关联的对话规则同时被修改，已取消移动，请重试")

const metaPendingCCRelocation = "cc_relocate_pending"

// CCFolderMove 描述目录迁移时单条 CC 需要同步更新的工作子目录。
type CCFolderMove struct {
	ID         string `json:"id"`
	StandID    string `json:"stand_id"`
	FromFolder string `json:"from_folder"`
	ToFolder   string `json:"to_folder"`
	Version    string `json:"version,omitempty"` // 正常迁移带迁移前版本；崩溃恢复时留空表示幂等重放
}

// PendingCCRelocation 记录目录改名/移动前写下的迁移意图，用于进程在磁盘移动与数据库提交之间退出后的启动恢复。
type PendingCCRelocation struct {
	From  string         `json:"from"`
	To    string         `json:"to"`
	Moves []CCFolderMove `json:"moves"`
}

func (s *Store) lockDB() (*sqliteBackend, func(), error) {
	s.mu.Lock()
	if s.db == nil {
		s.mu.Unlock()
		return nil, nil, ErrStoreClosed
	}
	return s.db, s.mu.Unlock, nil
}

// ListCC 按条件列 CC，按创建时间排序。
func (s *Store) ListCC(f CCFilter) ([]CCRule, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return nil, err
	}
	defer unlock()
	var where []string
	var args []any
	if f.SourceKind != "" {
		where, args = append(where, "source_kind=?"), append(args, f.SourceKind)
	} else {
		where, args = append(where, "source_kind<>?"), append(args, CCSourceChat)
	}
	if f.SourceRef != "" {
		where, args = append(where, "source_ref=?"), append(args, f.SourceRef)
	}
	if f.StandID != "" {
		where, args = append(where, "stand_id=?"), append(args, f.StandID)
	}
	if f.Takeover != nil {
		v := 0
		if *f.Takeover {
			v = 1
		}
		where, args = append(where, "takeover=?"), append(args, v)
	}
	query := "SELECT data FROM cc"
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY created_at, id"
	rows, err := db.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []CCRule{}
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var rule CCRule
		if err := decodeStoredCC([]byte(data), &rule); err != nil {
			return nil, fmt.Errorf("bridge: decode cc: %w", err)
		}
		out = append(out, rule)
	}
	return out, rows.Err()
}

// GetCC 读一条 CC。
func (s *Store) GetCC(id string) (CCRule, bool, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return CCRule{}, false, err
	}
	defer unlock()
	return getCCTx(db.db, id)
}

type queryRower interface {
	QueryRow(query string, args ...any) *sql.Row
}

func getCCTx(q queryRower, id string) (CCRule, bool, error) {
	var data string
	err := q.QueryRow("SELECT data FROM cc WHERE id=?", id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return CCRule{}, false, nil
	}
	if err != nil {
		return CCRule{}, false, err
	}
	var rule CCRule
	if err := decodeStoredCC([]byte(data), &rule); err != nil {
		return CCRule{}, false, fmt.Errorf("bridge: decode cc: %w", err)
	}
	return rule, true, nil
}

// PutCC 新增或替换一条 CC（已做过 normalizeCC）。替换时保留创建时间；
// 换了 Stand 或工作子目录时，丢掉它的缓存会话（换 Stand 不继承状态）。
func (s *Store) PutCC(rule CCRule, now time.Time) (CCRule, error) {
	return s.putCC(rule, now, nil)
}

func (s *Store) putCC(rule CCRule, now time.Time, version *string) (CCRule, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return CCRule{}, err
	}
	defer unlock()
	return db.putCCLocked(rule, now, version)
}

var errTimerChanged = errors.New("定时 CC 已修改或删除，请刷新后再操作")

func (db *sqliteBackend) putCCLocked(rule CCRule, now time.Time, version *string) (CCRule, error) {
	tx, err := db.beginTx()
	if err != nil {
		return CCRule{}, err
	}
	defer func() { _ = tx.Rollback() }()
	old, exists, err := getCCTx(tx, rule.ID)
	if err != nil {
		return CCRule{}, err
	}
	// 脚本只能以待确认草案写入。之后仅允许本人控制和检查结果事务变更运行状态。
	if old.Source.Kind == CCSourceScript || rule.Source.Kind == CCSourceScript {
		if exists || rule.State != CCStatePaused || rule.ScriptRun != nil {
			return CCRule{}, ccInvalid("脚本 CC 只能创建待确认的草案")
		}
		if err := validateTimerCC(rule); err != nil {
			return CCRule{}, err
		}
	}
	rule.UpdatedAt = now.UnixMilli()
	if exists {
		rule.CreatedAt = old.CreatedAt
		if old.Source.Kind == CCSourceTimer || rule.Source.Kind == CCSourceTimer {
			// 和替换共用一次事务，避免并发 PUT 改挂来源。订阅 ID 迁移另走 RenameCCSource。
			if old.Source != rule.Source {
				return CCRule{}, ccInvalid("不能切换定时 CC 的触发类型或所属对话")
			}
			rule.CreatedBy = old.CreatedBy
		}
		if old.StandID != rule.StandID || old.Folder != rule.Folder || old.Source != rule.Source {
			if _, err := tx.Exec("DELETE FROM cc_sessions WHERE cc_id=?", rule.ID); err != nil {
				return CCRule{}, err
			}
		}
	} else {
		rule.CreatedAt = rule.UpdatedAt
	}
	// 面板提交读取时的版本。空版本只允许新建，旧页面不能重新创建已删除的任务。
	if version != nil {
		current := ""
		if exists {
			current = ccVersion(old)
		}
		if current != *version {
			return CCRule{}, errTimerChanged
		}
	}
	if rule.Takeover {
		var other string
		err := tx.QueryRow("SELECT id FROM cc WHERE source_kind=? AND source_ref=? AND takeover=1 AND id<>?",
			rule.Source.Kind, rule.Source.Ref, rule.ID).Scan(&other)
		if err == nil {
			return CCRule{}, fmt.Errorf("%w: %s", ErrCCTakeoverExists, other)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return CCRule{}, err
		}
	}
	data, err := encodeStoredCC(rule)
	if err != nil {
		return CCRule{}, err
	}
	takeover := 0
	if rule.Takeover {
		takeover = 1
	}
	_, err = tx.Exec(`INSERT INTO cc(id,stand_id,folder,takeover,state,source_kind,source_ref,created_by,data,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(id) DO UPDATE SET stand_id=excluded.stand_id, folder=excluded.folder, takeover=excluded.takeover,
 state=excluded.state, source_kind=excluded.source_kind, source_ref=excluded.source_ref, created_by=excluded.created_by,
 data=excluded.data, updated_at=excluded.updated_at`,
		rule.ID, rule.StandID, rule.Folder, takeover, rule.State, rule.Source.Kind, rule.Source.Ref, rule.CreatedBy,
		string(data), rule.CreatedAt, rule.UpdatedAt)
	if err != nil {
		return CCRule{}, err
	}
	if err := tx.Commit(); err != nil {
		return CCRule{}, err
	}
	return rule, nil
}

// DeleteCC 删除一条 CC 和它的缓存会话。
func (s *Store) DeleteCC(id string) error {
	db, unlock, err := s.lockDB()
	if err != nil {
		return err
	}
	defer unlock()
	return db.deleteCCLocked(id)
}

func (db *sqliteBackend) deleteCCLocked(id string) error {
	tx, err := db.beginTx()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	result, err := tx.Exec("DELETE FROM cc WHERE id=?", id)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrCCNotFound
	}
	if _, err := tx.Exec("DELETE FROM cc_sessions WHERE cc_id=?", id); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteCCBySource 删除指向某个来源的全部 CC（比如对话被删除时）。
func (s *Store) DeleteCCBySource(kind, ref string) (int, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return 0, err
	}
	defer unlock()
	tx, err := db.beginTx()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec("DELETE FROM cc_sessions WHERE cc_id IN (SELECT id FROM cc WHERE source_kind=? AND source_ref=?)", kind, ref); err != nil {
		return 0, err
	}
	if kind == CCSourceConversation {
		// 对话里也可以有本人手工创建、没有 CC 的界面。
		if _, err := tx.Exec("DELETE FROM console_surfaces WHERE scope=?", ref); err != nil {
			return 0, err
		}
	}
	result, err := tx.Exec("DELETE FROM cc WHERE source_kind=? AND source_ref=?", kind, ref)
	if err != nil {
		return 0, err
	}
	n, _ := result.RowsAffected()
	return int(n), tx.Commit()
}

// RenameCCSource 把指向某个来源的 CC 改指新的来源引用（比如订阅 ID 迁移后）。
func (s *Store) RenameCCSource(kind, oldRef, newRef string) (int, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return 0, err
	}
	defer unlock()
	tx, err := db.beginTx()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.Query("SELECT data FROM cc WHERE source_kind=? AND source_ref=?", kind, oldRef)
	if err != nil {
		return 0, err
	}
	var rules []CCRule
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			_ = rows.Close()
			return 0, err
		}
		var rule CCRule
		if err := decodeStoredCC([]byte(data), &rule); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("bridge: decode cc: %w", err)
		}
		rules = append(rules, rule)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, rule := range rules {
		rule.Source.Ref = newRef
		data, err := encodeStoredCC(rule)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec("UPDATE cc SET source_ref=?, data=? WHERE id=?", newRef, string(data), rule.ID); err != nil {
			return 0, err
		}
	}
	return len(rules), tx.Commit()
}

// RenameDocCCPaths 在知识库文档或目录改名、移动后，把对应文档变化 CC 的 source.ref 同步改过去。
func (s *Store) RenameDocCCPaths(fromPath, toPath string) (int, error) {
	fromPath = strings.Trim(strings.TrimSpace(fromPath), "/")
	toPath = strings.Trim(strings.TrimSpace(toPath), "/")
	if fromPath == "" || toPath == "" || fromPath == toPath {
		return 0, nil
	}
	db, unlock, err := s.lockDB()
	if err != nil {
		return 0, err
	}
	defer unlock()
	tx, err := db.beginTx()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.Query("SELECT data FROM cc WHERE source_kind=?", CCSourceDoc)
	if err != nil {
		return 0, err
	}
	var updated []CCRule
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			_ = rows.Close()
			return 0, err
		}
		var rule CCRule
		if err := decodeStoredCC([]byte(data), &rule); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("bridge: decode doc cc: %w", err)
		}
		ref := strings.Trim(strings.TrimSpace(rule.Source.Ref), "/")
		var next string
		switch {
		case ref == fromPath:
			next = toPath
		case strings.HasPrefix(ref, fromPath+"/"):
			next = toPath + strings.TrimPrefix(ref, fromPath)
		default:
			continue
		}
		rule.Source.Ref = next
		rule.UpdatedAt = time.Now().UnixMilli()
		updated = append(updated, rule)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, rule := range updated {
		data, err := encodeStoredCC(rule)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec("UPDATE cc SET source_ref=?, updated_at=?, data=? WHERE id=?", rule.Source.Ref, rule.UpdatedAt, string(data), rule.ID); err != nil {
			return 0, err
		}
	}
	return len(updated), tx.Commit()
}

// SavePendingCCRelocation 在移动磁盘目录前持久化迁移意图，防止进程在移动与提交之间退出导致目录和数据库脱节。
func (s *Store) SavePendingCCRelocation(pending PendingCCRelocation) error {
	data, err := json.Marshal(pending)
	if err != nil {
		return err
	}
	db, unlock, err := s.lockDB()
	if err != nil {
		return err
	}
	defer unlock()
	_, err = db.db.Exec("INSERT OR REPLACE INTO meta(key, value) VALUES(?, ?)", metaPendingCCRelocation, string(data))
	return err
}

// PendingCCRelocation 读取尚未提交的目录迁移意图；没有时返回 nil, nil。
func (s *Store) PendingCCRelocation() (*PendingCCRelocation, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return nil, err
	}
	defer unlock()
	var raw string
	err = db.db.QueryRow("SELECT value FROM meta WHERE key=?", metaPendingCCRelocation).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out PendingCCRelocation
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("bridge: decode pending cc relocation: %w", err)
	}
	return &out, nil
}

// ClearPendingCCRelocation 清理未提交的目录迁移意图。
func (s *Store) ClearPendingCCRelocation() error {
	db, unlock, err := s.lockDB()
	if err != nil {
		return err
	}
	defer unlock()
	_, err = db.db.Exec("DELETE FROM meta WHERE key=?", metaPendingCCRelocation)
	return err
}

// RelocateCCFolders 在同一个 SQLite 事务内更新所有受目录迁移影响的 CC：
// 每条重新读取最新记录并只修改 Folder 与 UpdatedAt（保留期间并发暂停、规则修改等非目录字段），
// 同时清掉对应的会话缓存并在同一事务内清除待恢复意图；任一条发生目录/删除冲突或 verifyNoNew 拒绝时整批回滚。
func (s *Store) RelocateCCFolders(moves []CCFolderMove, now time.Time, verifyNoNew func(all []CCRule) error) ([]string, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return nil, err
	}
	defer unlock()
	tx, err := db.beginTx()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if verifyNoNew != nil {
		rows, err := tx.Query("SELECT data FROM cc")
		if err != nil {
			return nil, err
		}
		var all []CCRule
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				_ = rows.Close()
				return nil, err
			}
			var rule CCRule
			if err := decodeStoredCC([]byte(raw), &rule); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("bridge: decode cc: %w", err)
			}
			all = append(all, rule)
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if err := verifyNoNew(all); err != nil {
			return nil, err
		}
	}

	updated := make([]string, 0, len(moves))
	ts := now.UnixMilli()
	for _, m := range moves {
		recovery := m.Version == ""
		cur, exists, err := getCCTx(tx, m.ID)
		if err != nil {
			return nil, err
		}
		if !exists {
			if recovery {
				continue
			}
			return nil, fmt.Errorf("%w: %s removed", ErrCCFolderConflict, m.ID)
		}
		if recovery && cur.StandID == m.StandID && cur.Folder == m.ToFolder {
			continue
		}
		if cur.StandID != m.StandID || cur.Folder != m.FromFolder || cur.Source.Kind == CCSourceChat {
			if recovery {
				continue
			}
			return nil, fmt.Errorf("%w: %s folder or stand changed", ErrCCFolderConflict, m.ID)
		}
		cur.Folder = m.ToFolder
		cur.UpdatedAt = ts
		data, err := encodeStoredCC(cur)
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec("UPDATE cc SET folder=?, data=?, updated_at=? WHERE id=?", cur.Folder, string(data), cur.UpdatedAt, cur.ID); err != nil {
			return nil, err
		}
		if _, err := tx.Exec("DELETE FROM cc_sessions WHERE cc_id=?", cur.ID); err != nil {
			return nil, err
		}
		updated = append(updated, cur.ID)
	}
	if _, err := tx.Exec("DELETE FROM meta WHERE key=?", metaPendingCCRelocation); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return updated, nil
}

// TakeoverCC 返回接管这个对话的 CC；没有则 found=false，对话走旧体系。
func (s *Store) TakeoverCC(subID string) (CCRule, bool, error) {
	takeover := true
	rules, err := s.ListCC(CCFilter{SourceKind: CCSourceConversation, SourceRef: subID, Takeover: &takeover})
	if err != nil || len(rules) == 0 {
		return CCRule{}, false, err
	}
	return rules[0], true, nil
}

// CCSession 是一条 CC 的缓存会话。
type CCSession struct {
	CCID         string `json:"cc_id"`
	Agent        string `json:"agent"`
	SessionID    string `json:"session_id"`
	LastActiveAt int64  `json:"last_active_at"`
}

func (s *Store) GetCCSession(ccID string) (CCSession, bool, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return CCSession{}, false, err
	}
	defer unlock()
	var out CCSession
	err = db.db.QueryRow("SELECT cc_id,agent,session_id,last_active_at FROM cc_sessions WHERE cc_id=?", ccID).
		Scan(&out.CCID, &out.Agent, &out.SessionID, &out.LastActiveAt)
	if errors.Is(err, sql.ErrNoRows) {
		return CCSession{}, false, nil
	}
	return out, err == nil, err
}

func (s *Store) PutCCSession(sess CCSession) error {
	db, unlock, err := s.lockDB()
	if err != nil {
		return err
	}
	defer unlock()
	_, err = db.db.Exec(`INSERT INTO cc_sessions(cc_id,agent,session_id,last_active_at) VALUES(?,?,?,?)
 ON CONFLICT(cc_id) DO UPDATE SET agent=excluded.agent, session_id=excluded.session_id, last_active_at=excluded.last_active_at`,
		sess.CCID, sess.Agent, sess.SessionID, sess.LastActiveAt)
	return err
}

func (s *Store) DeleteCCSession(ccID string) error {
	db, unlock, err := s.lockDB()
	if err != nil {
		return err
	}
	defer unlock()
	_, err = db.db.Exec("DELETE FROM cc_sessions WHERE cc_id=?", ccID)
	return err
}

func encodeStoredCC(rule CCRule) ([]byte, error) {
	if err := rule.When.ValidateSemantic(); err != nil {
		return nil, err
	}
	var scope *string
	if rule.When.Semantic != nil && len(rule.When.TriggerKeywords) == 0 {
		original := rule.When.TriggerScope
		scope = &original
		rule.When.TriggerScope = "none"
	}
	return json.Marshal(struct {
		CCRule
		Scope *string `json:"semantic_scope_v1,omitempty"`
	}{rule, scope})
}

func decodeStoredCC(data []byte, rule *CCRule) error {
	var stored struct {
		CCRule
		Scope *string `json:"semantic_scope_v1,omitempty"`
	}
	if err := json.Unmarshal(data, &stored); err != nil {
		return err
	}
	*rule = stored.CCRule
	if stored.Scope != nil {
		if rule.When.TriggerScope != "none" || rule.When.Semantic == nil || len(rule.When.TriggerKeywords) > 0 {
			return errors.New("invalid stored semantic scope")
		}
		rule.When.TriggerScope = *stored.Scope
	}
	if rule.scheduled() {
		return validateTimerCC(*rule)
	}
	return validateCCWhen(rule.When)
}
