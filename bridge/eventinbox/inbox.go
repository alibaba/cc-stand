// Package eventinbox 是事件收件箱：所有事件源写入的一张持久表。
//
// 规则：
//   - 事件源只做一件事：Put 一行。谁来处理、怎么处理由派发器（bridge/dispatch）决定，
//     事件源不直接启动处理。
//   - 一行事件 = 来源 + 来源内的类型 + 来源侧标识 + 范围键 + 发起人 + 内容 + 状态。
//     (来源, 来源侧标识) 唯一：重复提交不产生第二行。
//   - 状态只往前走：pending（已接收）→ held（已交给处理链，还在内存里等着进轮次）→ done / failed。
//     进程退出时留下的 pending 和 held 由派发器在下次启动时重新交付。
//   - 内容只为重新交付而留：一行结束（done / failed）时清掉内容，只剩元数据供排查。
//   - 这个包只管这张表，不认识任何具体的事件源或处理方；范围键对它是不透明的字符串。
//   - 表在 state.db 里，和处理记录共用一个写连接；调用方通过 Conn 借出连接，借出期间不能再借。
package eventinbox

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Status 是一行事件的状态。
type Status string

const (
	// 显式延迟的输入先进入 scheduled。到期领取与取消只能成功一个。
	StatusScheduled Status = "scheduled"
	StatusCancelled Status = "cancelled"
	// StatusPending：已接收，还没交给处理链。
	StatusPending Status = "pending"
	// StatusHeld：已交给处理链，但还在内存里（消息的聚合窗、等下一条触发消息一起处理的上下文），
	// 没有落到任何轮次上。进程退出后要重新交付。
	StatusHeld Status = "held"
	// StatusDone：处理链已经持久地接住（建出或并入了轮次），或确认不需要处理。
	StatusDone Status = "done"
	// StatusFailed：交付失败或过期，不再重试。
	StatusFailed Status = "failed"
)

// Finished 报告这个状态是不是终态。
func (s Status) Finished() bool { return s == StatusDone || s == StatusFailed || s == StatusCancelled }

// PutMode 决定来源侧标识已经存在时怎么办。
type PutMode int

const (
	// PutOnce：已存在就不动，返回已有的那一行（created=false）。用于「同一件事只处理一次」的来源，
	// 例如定时任务的某一次到期。
	PutOnce PutMode = iota
	// PutAgain：已存在就用新内容覆盖并回到 pending。用于来源自己负责去重、同一条内容可能合法地
	// 再交付一次的情况，例如平台消息的补充投递（附件补全、@ 验证后重投）。
	PutAgain
)

// Event 是收件箱里的一行。
type Event struct {
	ID int64 `json:"id"`
	// Source 是来源插件的名字（dingtalk、console、cron……），Kind 是来源内的事件类型。
	Source string `json:"source"`
	Kind   string `json:"kind"`
	// SourceKey 是来源侧的唯一标识，用于去重；空则由收件箱生成（不去重）。
	SourceKey string `json:"source_key"`
	// Scope 是范围键：这个事件「关于哪件事」。同一个范围上的事件由处理链排队。
	Scope string `json:"scope"`
	// NotBeforeMS 为零时立即派发。RequestHash 由来源对请求语义计算，清理正文后仍可检查同键冲突。
	NotBeforeMS int64  `json:"not_before_ms,omitempty"`
	RequestHash string `json:"-"`
	// Actor 是发起人：本人、某个对端、某条规则。只作记录，不参与路由。
	Actor   string          `json:"actor,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
	Status  Status          `json:"status"`
	// Outcome 是处理结果的引用（例如建出的轮次 id）；Error 是失败原因。
	Outcome   string    `json:"outcome,omitempty"`
	Error     string    `json:"error,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ErrInvalid：事件缺少必填项。
var ErrInvalid = errors.New("eventinbox: invalid event")

// ErrConflict 表示同一个幂等标识被用于不同请求。
var ErrConflict = errors.New("eventinbox: request conflict")

// Conn 借出 state.db 的写连接；release 归还。借出期间不能再次借出（同一把锁）。
type Conn func() (db *sql.DB, release func(), err error)

// Inbox 是收件箱的读写入口。零值不可用，用 New 创建。
type Inbox struct {
	conn Conn
	now  func() time.Time
}

// New 用一个借连接的函数创建收件箱。
func New(conn Conn) *Inbox {
	return &Inbox{conn: conn, now: time.Now}
}

// SetClockForTest 替换取当前时间的函数。
func (in *Inbox) SetClockForTest(now func() time.Time) { in.now = now }

// CreateSchemaTx 建表；由状态库的建库和升级路径在同一个事务里调用。
func CreateSchemaTx(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS events (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 source TEXT NOT NULL, kind TEXT NOT NULL, source_key TEXT NOT NULL, scope TEXT NOT NULL,
 actor TEXT NOT NULL DEFAULT '', payload TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL, outcome TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '',
 created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL,
 not_before_ms INTEGER NOT NULL DEFAULT 0, request_hash TEXT NOT NULL DEFAULT '');
 CREATE UNIQUE INDEX IF NOT EXISTS idx_events_source_key ON events(source, source_key);
 CREATE INDEX IF NOT EXISTS idx_events_status ON events(status, id);
 CREATE INDEX IF NOT EXISTS idx_events_scope ON events(scope);`)
	if err != nil {
		return err
	}
	return ensureDeliveryColumnsTx(tx)
}

const coreColumns = "id, source, kind, source_key, scope, actor, payload, status, outcome, error, created_at, updated_at"
const selectColumns = coreColumns + ", not_before_ms, request_hash"

func scan(row interface{ Scan(...any) error }) (Event, error) {
	var (
		ev               Event
		payload, status  string
		created, updated int64
	)
	if err := row.Scan(&ev.ID, &ev.Source, &ev.Kind, &ev.SourceKey, &ev.Scope, &ev.Actor, &payload, &status, &ev.Outcome, &ev.Error, &created, &updated, &ev.NotBeforeMS, &ev.RequestHash); err != nil {
		return Event{}, err
	}
	if payload != "" {
		ev.Payload = json.RawMessage(payload)
	}
	ev.Status = Status(status)
	ev.CreatedAt, ev.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
	return ev, nil
}

func newSourceKey() (string, error) {
	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("eventinbox: generate source key: %w", err)
	}
	return "auto:" + hex.EncodeToString(random[:]), nil
}

// Put 写入一行事件，返回落库后的那一行。created 报告这次调用是不是让它（重新）进入了 pending：
// 新建、或 PutAgain 覆盖已有行时为 true；PutOnce 遇到已有行时为 false，返回的是已有行。
// 返回时事件已经落盘。
func (in *Inbox) Put(ev Event, mode PutMode) (Event, bool, error) {
	db, release, err := in.conn()
	if err != nil {
		return Event{}, false, err
	}
	defer release()
	tx, err := db.Begin()
	if err != nil {
		return Event{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	stored, created, err := in.PutTx(context.Background(), tx, ev, mode)
	if err != nil {
		return Event{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Event{}, false, err
	}
	return stored, created, nil
}

// PutTx joins the caller's state.db transaction. It never acquires another
// connection or commits. The caller must only dispatch after a successful commit.
func (in *Inbox) PutTx(ctx context.Context, tx *sql.Tx, ev Event, mode PutMode) (Event, bool, error) {
	ev.Source, ev.Kind = strings.TrimSpace(ev.Source), strings.TrimSpace(ev.Kind)
	ev.SourceKey, ev.Scope = strings.TrimSpace(ev.SourceKey), strings.TrimSpace(ev.Scope)
	if ev.Source == "" || ev.Kind == "" {
		return Event{}, false, fmt.Errorf("%w: source and kind are required", ErrInvalid)
	}
	if ev.SourceKey == "" {
		key, err := newSourceKey()
		if err != nil {
			return Event{}, false, err
		}
		ev.SourceKey = key
	}
	now := in.now().UnixMilli()
	ev.Status = StatusPending
	if ev.NotBeforeMS > 0 {
		ev.Status = StatusScheduled
	}
	existing, scanErr := scan(tx.QueryRowContext(ctx, "SELECT "+selectColumns+" FROM events WHERE source=? AND source_key=?", ev.Source, ev.SourceKey))
	switch {
	case errors.Is(scanErr, sql.ErrNoRows):
		result, err := tx.ExecContext(ctx, `INSERT INTO events (source, kind, source_key, scope, actor, payload, status, created_at, updated_at, not_before_ms, request_hash)
 VALUES (?,?,?,?,?,?,?,?,?,?,?)`, ev.Source, ev.Kind, ev.SourceKey, ev.Scope, ev.Actor, string(ev.Payload), string(ev.Status), now, now, ev.NotBeforeMS, ev.RequestHash)
		if err != nil {
			return Event{}, false, err
		}
		if ev.ID, err = result.LastInsertId(); err != nil {
			return Event{}, false, err
		}
		ev.CreatedAt = time.UnixMilli(now)
	case scanErr != nil:
		return Event{}, false, scanErr
	case existing.RequestHash != ev.RequestHash:
		return Event{}, false, ErrConflict
	case mode == PutOnce:
		return existing, false, nil
	default:
		if _, err := tx.ExecContext(ctx, `UPDATE events SET kind=?, scope=?, actor=?, payload=?, status=?, outcome='', error='', not_before_ms=?, updated_at=? WHERE id=?`,
			ev.Kind, ev.Scope, ev.Actor, string(ev.Payload), string(ev.Status), ev.NotBeforeMS, now, existing.ID); err != nil {
			return Event{}, false, err
		}
		ev.ID = existing.ID
		ev.CreatedAt = existing.CreatedAt
	}
	ev.Outcome, ev.Error = "", ""
	ev.UpdatedAt = time.UnixMilli(now)
	return ev, true, nil
}

// ByKey 根据来源的稳定标识读回一行，不重投。
func (in *Inbox) ByKey(source, key string) (Event, bool, error) {
	db, release, err := in.conn()
	if err != nil {
		return Event{}, false, err
	}
	defer release()
	ev, err := scan(db.QueryRow("SELECT "+selectColumns+" FROM events WHERE source=? AND source_key=?", source, key))
	if errors.Is(err, sql.ErrNoRows) {
		return Event{}, false, nil
	}
	return ev, err == nil, err
}

// Get 读一行。
func (in *Inbox) Get(id int64) (Event, bool, error) {
	db, release, err := in.conn()
	if err != nil {
		return Event{}, false, err
	}
	defer release()
	ev, err := scan(db.QueryRow("SELECT "+selectColumns+" FROM events WHERE id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Event{}, false, nil
	}
	if err != nil {
		return Event{}, false, err
	}
	return ev, true, nil
}

// Mark 推进一行的状态。已经是终态的行不再改动（返回 false）。推进到终态时清掉内容。
func (in *Inbox) Mark(id int64, status Status, outcome, errText string) (bool, error) {
	db, release, err := in.conn()
	if err != nil {
		return false, err
	}
	defer release()
	query := `UPDATE events SET status=?, outcome=?, error=?, updated_at=? WHERE id=? AND status IN (?,?)`
	if status.Finished() {
		query = `UPDATE events SET status=?, outcome=?, error=?, updated_at=?, payload='' WHERE id=? AND status IN (?,?)`
	}
	result, err := db.Exec(query,
		string(status), outcome, errText, in.now().UnixMilli(), id, string(StatusPending), string(StatusHeld))
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}

// Settle 把一个来源下若干来源侧标识对应的、还没结束的行标成 done，outcome 记它们落到了哪里。
// 处理链在内存里的输入落到轮次上之后调用；标识不存在或已经结束的行不动。
func (in *Inbox) Settle(source string, sourceKeys []string, outcome string) (int, error) {
	if len(sourceKeys) == 0 {
		return 0, nil
	}
	db, release, err := in.conn()
	if err != nil {
		return 0, err
	}
	defer release()
	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	now := in.now().UnixMilli()
	settled := 0
	for _, key := range sourceKeys {
		if key == "" {
			continue
		}
		result, err := tx.Exec(`UPDATE events SET status=?, outcome=?, error='', updated_at=?, payload='' WHERE source=? AND source_key=? AND status IN (?,?)`,
			string(StatusDone), outcome, now, source, key, string(StatusPending), string(StatusHeld))
		if err != nil {
			return 0, err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return 0, err
		}
		settled += int(n)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return settled, nil
}

// Unfinished 列出还没结束的行（pending 和 held），按接收顺序。
func (in *Inbox) Unfinished() ([]Event, error) {
	db, release, err := in.conn()
	if err != nil {
		return nil, err
	}
	defer release()
	rows, err := db.Query("SELECT "+selectColumns+" FROM events WHERE status IN (?,?) ORDER BY id", string(StatusPending), string(StatusHeld))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Event
	for rows.Next() {
		ev, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// PendingIDs 查指定来源中超过一次短暂交付窗口的 pending 行。
// 不重新投递 held 行，避免刷新其他通道的聚合计时器。
func (in *Inbox) PendingIDs(source string, since, before time.Time, limit int) ([]int64, error) {
	db, release, err := in.conn()
	if err != nil {
		return nil, err
	}
	defer release()
	rows, err := db.Query(`SELECT id FROM events WHERE source=? AND status='pending'
 AND max(created_at,not_before_ms)>=? AND updated_at<=? ORDER BY id LIMIT ?`, source, since.UnixMilli(), before.UnixMilli(), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ForSource 返回一个来源的全部未到期等待和最近的活动。不读其他来源的正文。
func (in *Inbox) ForSource(source string, recent int) ([]Event, error) {
	db, release, err := in.conn()
	if err != nil {
		return nil, err
	}
	defer release()
	rows, err := db.Query("SELECT "+selectColumns+` FROM events
 WHERE source=? AND (status='scheduled' OR id IN
 (SELECT id FROM events WHERE source=? AND status<>'scheduled' ORDER BY updated_at DESC,id DESC LIMIT ?))
 ORDER BY updated_at DESC,id DESC`, source, source, recent)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var events []Event
	for rows.Next() {
		ev, err := scan(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, ev)
	}
	return events, rows.Err()
}

// Counts 按状态统计行数，供状态页和诊断使用。
func (in *Inbox) Counts() (map[Status]int, error) {
	db, release, err := in.conn()
	if err != nil {
		return nil, err
	}
	defer release()
	rows, err := db.Query("SELECT status, COUNT(*) FROM events GROUP BY status")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[Status]int{}
	for rows.Next() {
		var status string
		var n int
		if err := rows.Scan(&status, &n); err != nil {
			return nil, err
		}
		out[Status(status)] = n
	}
	return out, rows.Err()
}

// Prune 删掉 finishedBefore 之前结束的行，并把 unfinishedBefore 之前接收、至今没结束的行标成过期失败。
// 两个时间为零值时对应的那一步不做。返回删掉和过期的行数。
func (in *Inbox) Prune(finishedBefore, unfinishedBefore time.Time) (deleted, expired int, err error) {
	db, release, err := in.conn()
	if err != nil {
		return 0, 0, err
	}
	defer release()
	if !unfinishedBefore.IsZero() {
		result, err := db.Exec(`UPDATE events SET status=?, error=?, updated_at=?, payload='' WHERE status IN (?,?) AND max(created_at,not_before_ms)<?`,
			string(StatusFailed), "expired before it was processed", in.now().UnixMilli(), string(StatusPending), string(StatusHeld), unfinishedBefore.UnixMilli())
		if err != nil {
			return 0, 0, err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return 0, 0, err
		}
		expired = int(n)
	}
	if !finishedBefore.IsZero() {
		result, err := db.Exec(`DELETE FROM events WHERE status IN (?,?,?) AND updated_at<?`,
			string(StatusDone), string(StatusFailed), string(StatusCancelled), finishedBefore.UnixMilli())
		if err != nil {
			return 0, expired, err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return 0, expired, err
		}
		deleted = int(n)
	}
	return deleted, expired, nil
}

// DeleteScope 删掉一个范围下的全部行：范围本身被清理（对话被删除并清数据）时调用。
func (in *Inbox) DeleteScope(scope string) (int, error) {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return 0, nil
	}
	db, release, err := in.conn()
	if err != nil {
		return 0, err
	}
	defer release()
	result, err := db.Exec("DELETE FROM events WHERE scope=?", scope)
	if err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	return int(n), err
}

// MigrateSourceTx visits a source in bounded batches during a Store migration.
// A blank scope visits all scopes, including finished evidence. A named scope
// visits only its unfinished deliveries. Callers may update the key, scope and
// payload of an unfinished event. Its ID, lifecycle and replay age never change.
// Finish each SELECT before the callback writes through the same transaction.
func MigrateSourceTx(tx *sql.Tx, source, scope string, visit func(*Event) error) error {
	const size = 128
	// Schema 11 的 IM 受理凭证在消息归档升级时导入，此时接力字段尚未创建。
	// 新库上的重命名仍要让调用方看到完整事件。
	columns := selectColumns
	var hasTiming bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('events') WHERE name='not_before_ms')").Scan(&hasTiming); err != nil {
		return err
	}
	if !hasTiming {
		columns = coreColumns + ", 0, ''"
	}
	query := "SELECT " + columns + " FROM events WHERE source=? AND id>?"
	if scope != "" {
		query += " AND scope=? AND status IN ('pending','held')"
	}
	query += " ORDER BY id LIMIT ?"
	var after int64
	for {
		args := []any{source, after}
		if scope != "" {
			args = append(args, scope)
		}
		rows, err := tx.Query(query, append(args, size)...)
		if err != nil {
			return err
		}
		var batch []Event
		for rows.Next() {
			ev, err := scan(rows)
			if err != nil {
				return errors.Join(err, rows.Close())
			}
			batch = append(batch, ev)
		}
		if err := rows.Err(); err != nil {
			return errors.Join(err, rows.Close())
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, ev := range batch {
			after = ev.ID
			current := ev
			if err := visit(&current); err != nil {
				return err
			}
			if ev.Status.Finished() || ev.Scope == current.Scope && ev.SourceKey == current.SourceKey && string(current.Payload) == string(ev.Payload) {
				continue
			}
			if _, err := tx.Exec("UPDATE events SET scope=?,source_key=?,payload=? WHERE id=?", current.Scope, current.SourceKey, string(current.Payload), ev.ID); err != nil {
				return err
			}
		}
		if len(batch) < size {
			return nil
		}
	}
}
