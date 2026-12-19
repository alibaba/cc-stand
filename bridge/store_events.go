package bridge

import (
	"database/sql"
	"fmt"

	"github.com/alibaba/cc-stand/bridge/eventinbox"
)

// 事件收件箱（bridge/eventinbox）的表在 state.db 里，和处理记录共用唯一的写连接：
// 事件落盘和轮次落盘因此有同样的持久性保证（每次提交都 fsync）。
// 这里只负责建表、升级，以及把写连接借给收件箱；表里的内容由 eventinbox 包自己读写。

func (b *sqliteBackend) migrateSQLiteV9ToV10() error {
	tx, err := b.beginTx()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = eventinbox.CreateSchemaTx(tx); err != nil {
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
		return fmt.Errorf("bridge: event inbox migration lost schema version fence")
	}
	return tx.Commit()
}

// EventInbox 返回建在这个状态库上的事件收件箱。
// 借出的连接受 Store 的锁保护：不能在 Store 的变更回调里调用收件箱的方法。
func (s *Store) EventInbox() *eventinbox.Inbox {
	return eventinbox.New(func() (*sql.DB, func(), error) {
		db, unlock, err := s.lockDB()
		if err != nil {
			return nil, nil, err
		}
		return db.db, unlock, nil
	})
}
