package bridge

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"
)

// stand_chats 记每个 Stand 的对话当前是哪个会话：一个 Stand 一行。
// 新开会话只换这一行的会话 id；旧会话的轮次留在 inbox 里，按 chat_session 认（inbox 上有这一项的索引）。
// 对话用的内部 CC 在 cc 表里（source_kind 为 chat、source_ref 为 Stand 的 id），和这一行一起删。

// StandChat 是一个 Stand 的对话当前所在的会话。
type StandChat struct {
	StandID   string
	SessionID string
	StartedAt time.Time
}

func createStandChatSchemaTx(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS stand_chats (
 stand_id TEXT PRIMARY KEY, session_id TEXT NOT NULL, started_at INTEGER NOT NULL);
 CREATE INDEX IF NOT EXISTS idx_inbox_chat_session ON inbox (json_extract(data, '$.chat_session'));`)
	return err
}

func (b *sqliteBackend) migrateSQLiteV8ToV9() error {
	tx, err := b.beginTx()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = createStandChatSchemaTx(tx); err != nil {
		return err
	}
	result, err := tx.Exec("UPDATE meta SET value='9' WHERE key=? AND value='8'", metaSchemaVersion)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("bridge: stand chat migration lost schema version fence")
	}
	return tx.Commit()
}

func scanStandChat(row interface{ Scan(...any) error }) (StandChat, error) {
	var chat StandChat
	var startedAt int64
	if err := row.Scan(&chat.StandID, &chat.SessionID, &startedAt); err != nil {
		return StandChat{}, err
	}
	chat.StartedAt = time.UnixMilli(startedAt)
	return chat, nil
}

// GetStandChat 读这个 Stand 当前的对话会话；还没聊过则 found=false。
func (s *Store) GetStandChat(standID string) (StandChat, bool, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return StandChat{}, false, err
	}
	defer unlock()
	chat, err := scanStandChat(db.db.QueryRow("SELECT stand_id,session_id,started_at FROM stand_chats WHERE stand_id=?", standID))
	if errors.Is(err, sql.ErrNoRows) {
		return StandChat{}, false, nil
	}
	return chat, err == nil, err
}

// EnsureStandChat 返回这个 Stand 当前的对话会话；还没有就用 sessionID 建一条。
func (s *Store) EnsureStandChat(standID, sessionID string, now time.Time) (StandChat, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return StandChat{}, err
	}
	defer unlock()
	if _, err := db.db.Exec("INSERT INTO stand_chats(stand_id,session_id,started_at) VALUES(?,?,?) ON CONFLICT(stand_id) DO NOTHING",
		standID, sessionID, now.UnixMilli()); err != nil {
		return StandChat{}, err
	}
	return scanStandChat(db.db.QueryRow("SELECT stand_id,session_id,started_at FROM stand_chats WHERE stand_id=?", standID))
}

// RotateStandChat 给这个 Stand 的对话换一个新会话，并删掉对话 CC 记下的缓存会话。
func (s *Store) RotateStandChat(standID, sessionID string, now time.Time) (StandChat, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return StandChat{}, err
	}
	defer unlock()
	tx, err := db.beginTx()
	if err != nil {
		return StandChat{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec("DELETE FROM console_surfaces WHERE scope=?", standChatScopeID(standID)); err != nil {
		return StandChat{}, err
	}
	if _, err := tx.Exec(`INSERT INTO stand_chats(stand_id,session_id,started_at) VALUES(?,?,?)
 ON CONFLICT(stand_id) DO UPDATE SET session_id=excluded.session_id, started_at=excluded.started_at`,
		standID, sessionID, now.UnixMilli()); err != nil {
		return StandChat{}, err
	}
	if _, err := tx.Exec("DELETE FROM cc_sessions WHERE cc_id IN (SELECT id FROM cc WHERE source_kind=? AND source_ref=?)", CCSourceChat, standID); err != nil {
		return StandChat{}, err
	}
	if err := tx.Commit(); err != nil {
		return StandChat{}, err
	}
	return StandChat{StandID: standID, SessionID: sessionID, StartedAt: time.UnixMilli(now.UnixMilli())}, nil
}

// ListStandChats 列全部 Stand 的对话会话。
func (s *Store) ListStandChats() ([]StandChat, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return nil, err
	}
	defer unlock()
	rows, err := db.db.Query("SELECT stand_id,session_id,started_at FROM stand_chats ORDER BY stand_id")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []StandChat
	for rows.Next() {
		chat, err := scanStandChat(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, chat)
	}
	return out, rows.Err()
}

// DeleteStandChat 删掉一个 Stand 的对话：会话记录、对话 CC 和它的缓存会话（Stand 没了时用）。
// 已有的轮次留在 inbox 里。
func (s *Store) DeleteStandChat(standID string) error {
	db, unlock, err := s.lockDB()
	if err != nil {
		return err
	}
	defer unlock()
	tx, err := db.beginTx()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec("DELETE FROM cc_sessions WHERE cc_id IN (SELECT id FROM cc WHERE source_kind=? AND source_ref=?)", CCSourceChat, standID); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM cc WHERE source_kind=? AND source_ref=?", CCSourceChat, standID); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM console_surfaces WHERE scope=?", standChatScopeID(standID)); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM stand_chats WHERE stand_id=?", standID); err != nil {
		return err
	}
	return tx.Commit()
}

// ListInboxForChatSession 列一个 Stand 对话会话的全部轮次（含已经移出内存的），旧的在前。
// 和 listInboxMergedContext 一样先读库、再用内存里的覆盖，读库时不占着 Store 的锁。
func (s *Store) ListInboxForChatSession(ctx context.Context, sessionID string) ([]*InboxItem, error) {
	if err := s.mu.LockContext(ctx); err != nil {
		return nil, err
	}
	db := s.db
	s.mu.Unlock()
	merged := map[string]*InboxItem{}
	if db != nil {
		archived, err := db.queryInboxItemsContext(ctx, "SELECT id, data FROM inbox WHERE json_extract(data, '$.chat_session') = ?", sessionID)
		if err != nil {
			return nil, err
		}
		merged = archived
	}
	if err := s.mu.LockContext(ctx); err != nil {
		return nil, err
	}
	for id, item := range s.state.Inbox {
		if item == nil {
			continue
		}
		if item.ChatSession != sessionID {
			delete(merged, id)
			continue
		}
		cp := *item
		merged[id] = &cp
	}
	s.mu.Unlock()
	items := make([]*InboxItem, 0, len(merged))
	for _, item := range merged {
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].ID < items[j].ID
		}
		return items[i].CreatedAt.Before(items[j].CreatedAt)
	})
	return items, nil
}
