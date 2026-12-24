package eventinbox

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// 旧库和新库走同一入口。声明只来自编译期常量。
func ensureDeliveryColumnsTx(tx *sql.Tx) error {
	for _, col := range []struct{ name, definition string }{
		{"not_before_ms", "INTEGER NOT NULL DEFAULT 0"},
		{"request_hash", "TEXT NOT NULL DEFAULT ''"},
	} {
		var found bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('events') WHERE name=?)", col.name).Scan(&found); err != nil {
			return err
		}
		if !found {
			if _, err := tx.Exec("ALTER TABLE events ADD COLUMN " + col.name + " " + col.definition); err != nil {
				return err
			}
		}
	}
	_, err := tx.Exec("CREATE INDEX IF NOT EXISTS idx_events_due ON events(not_before_ms,id) WHERE status='scheduled'")
	return err
}

// ReleaseDue 在同一事务内按到期顺序领取有限批次。进程在提交后退出时，
// 已经领取的事件和普通 pending 一样可以恢复，不存在先消费再提交的间隙。
func (in *Inbox) ReleaseDue(now time.Time, replayWindow time.Duration, limit int) ([]int64, error) {
	if limit <= 0 || replayWindow <= 0 {
		return nil, ErrInvalid
	}
	db, release, err := in.conn()
	if err != nil {
		return nil, err
	}
	defer release()
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.Query(`SELECT id,not_before_ms FROM events WHERE status='scheduled' AND not_before_ms<=? ORDER BY not_before_ms,id LIMIT ?`, now.UnixMilli(), limit)
	if err != nil {
		return nil, err
	}
	var due, expired []int64
	for rows.Next() {
		var id, at int64
		if err := rows.Scan(&id, &at); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		if at < now.Add(-replayWindow).UnixMilli() {
			expired = append(expired, id)
		} else {
			due = append(due, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, errors.Join(err, rows.Close())
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(expired)+len(due) == 0 {
		return nil, nil
	}
	for _, id := range expired {
		if _, err := tx.Exec(`UPDATE events SET status='failed',error='expired before it was processed',payload='',updated_at=? WHERE id=? AND status='scheduled'`, now.UnixMilli(), id); err != nil {
			return nil, err
		}
	}
	for _, id := range due {
		res, err := tx.Exec(`UPDATE events SET status='pending',updated_at=? WHERE id=? AND status='scheduled'`, now.UnixMilli(), id)
		if err != nil {
			return nil, err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return nil, fmt.Errorf("eventinbox: scheduled event %d has changed", id)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return due, nil
}

// CancelScheduledTx 与来源权限复核在同一事务提交。领取后不允许撤回。
func CancelScheduledTx(tx *sql.Tx, id int64, now time.Time) (bool, error) {
	res, err := tx.Exec(`UPDATE events SET status='cancelled',payload='',updated_at=? WHERE id=? AND status='scheduled'`, now.UnixMilli(), id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
