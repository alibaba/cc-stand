package bridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/mission"
)

// 事项台账：只追加，只由 bridge 写，和引起它的那次事项变化在同一个事务里提交。
// 序号在写入时分配，在一件事里单调递增。规则在 bridge/mission，见 docs/cross-subscription-mission-design.md。

// createMissionLedgerTx 建台账表。handoff_id 和 event_id 一起认出重放，没有外部上报时 handoff_id 为空；
// round_item_id 是为这条记录起过的那一轮，属于投递状态，不属于记录内容。
func createMissionLedgerTx(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS mission_ledger(
 mission_id TEXT NOT NULL, seq INTEGER NOT NULL CHECK(seq>0), kind TEXT NOT NULL,
 handoff_id TEXT NOT NULL DEFAULT '', event_id TEXT NOT NULL DEFAULT '', body_digest TEXT NOT NULL DEFAULT '',
 data TEXT NOT NULL, round_item_id TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL,
 PRIMARY KEY(mission_id,seq)) WITHOUT ROWID;
 CREATE UNIQUE INDEX IF NOT EXISTS mission_ledger_event ON mission_ledger(mission_id,handoff_id,event_id) WHERE event_id<>'';`)
	return err
}

// 早期开发版建过同名的表，没有升版本号。它的记录留下，表按现在的样子重建。
func (b *sqliteBackend) migrateSQLiteV14ToV15() error {
	tx, err := b.beginTx()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var existing int
	if err = tx.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='mission_ledger'").Scan(&existing); err != nil {
		return err
	}
	if existing > 0 {
		if _, err = tx.Exec("DROP INDEX IF EXISTS mission_ledger_event; ALTER TABLE mission_ledger RENAME TO mission_ledger_old"); err != nil {
			return err
		}
	}
	if err = createMissionLedgerTx(tx); err != nil {
		return err
	}
	if existing > 0 {
		if _, err = tx.Exec(`INSERT INTO mission_ledger(mission_id,seq,kind,handoff_id,event_id,body_digest,data,round_item_id,created_at)
 SELECT mission_id,seq,kind,handoff_id,event_id,body_digest,data,round_item_id,created_at FROM mission_ledger_old;
 DROP TABLE mission_ledger_old`); err != nil {
			return fmt.Errorf("bridge: rebuild mission ledger: %w", err)
		}
	}
	res, err := tx.Exec("UPDATE meta SET value=? WHERE key=? AND value=?", sqliteSchemaVersion, metaSchemaVersion, sqliteV14SchemaVersion)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.New("bridge: mission ledger migration lost version fence")
	}
	return tx.Commit()
}

type missionQuerier interface {
	QueryRow(string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

const missionEntryColumns = "seq,kind,event_id,body_digest,data,created_at"

func scanMissionEntry(row interface{ Scan(...any) error }) (mission.Entry, error) {
	var entry mission.Entry
	var data, createdAt string
	if err := row.Scan(&entry.Seq, &entry.Kind, &entry.EventID, &entry.Digest, &data, &createdAt); err != nil {
		return entry, err
	}
	if err := json.Unmarshal([]byte(data), &entry.Data); err != nil {
		return entry, fmt.Errorf("bridge: mission ledger entry %d: %w", entry.Seq, err)
	}
	var err error
	if entry.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt); err != nil {
		return entry, fmt.Errorf("bridge: mission ledger entry %d: %w", entry.Seq, err)
	}
	return entry, nil
}

// missionLedgerTail 读最近的 limit 条，按先后排；more 表示更早的还有。
func missionLedgerTail(ctx context.Context, q missionQuerier, missionID string, limit int) (entries []mission.Entry, more bool, err error) {
	rows, err := q.QueryContext(ctx, "SELECT "+missionEntryColumns+" FROM mission_ledger WHERE mission_id=? ORDER BY seq DESC LIMIT ?", missionID, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()
	entries = []mission.Entry{}
	for rows.Next() {
		entry, err := scanMissionEntry(rows)
		if err != nil {
			return nil, false, err
		}
		if len(entries) == limit {
			more = true
			break
		}
		entries = append([]mission.Entry{entry}, entries...)
	}
	return entries, more, rows.Err()
}

// missionHistory 读整本台账来折现状。抄下的旧版目标、背景、进展可能很长，折现状用不着，只读开头。
func missionHistory(ctx context.Context, q missionQuerier, missionID string) (mission.Ledger, error) {
	rows, err := q.QueryContext(ctx, `SELECT seq,kind,event_id,body_digest,
 CASE WHEN json_extract(data,'$.part') IS NULL THEN data ELSE json_set(data,'$.text',substr(json_extract(data,'$.text'),1,200)) END,created_at
 FROM mission_ledger WHERE mission_id=? ORDER BY seq`, missionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ledger mission.Ledger
	for rows.Next() {
		entry, err := scanMissionEntry(rows)
		if err != nil {
			return nil, err
		}
		ledger = append(ledger, entry)
	}
	return ledger, rows.Err()
}

// appendMissionEntryTx 追加一条并填上序号。带着见过的标识再来：内容一样就返回第一次那条，不一样就拒绝。
func appendMissionEntryTx(ctx context.Context, tx *sql.Tx, missionID string, entry *mission.Entry) (replayed bool, err error) {
	if entry.EventID != "" {
		old, err := scanMissionEntry(tx.QueryRowContext(ctx, "SELECT "+missionEntryColumns+" FROM mission_ledger WHERE mission_id=? AND handoff_id='' AND event_id=?", missionID, entry.EventID))
		if err == nil {
			if err := old.CheckReplay(entry.Digest); err != nil {
				return false, err
			}
			*entry = old
			return true, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
	}
	data, err := json.Marshal(entry.Data)
	if err != nil {
		return false, err
	}
	entry.CreatedAt = entry.CreatedAt.UTC()
	return false, tx.QueryRowContext(ctx, `INSERT INTO mission_ledger(mission_id,seq,kind,event_id,body_digest,data,created_at)
 SELECT ?,COALESCE(MAX(seq),0)+1,?,?,?,?,? FROM mission_ledger WHERE mission_id=? RETURNING seq`,
		missionID, entry.Kind, entry.EventID, entry.Digest, string(data), entry.CreatedAt.Format(time.RFC3339Nano), missionID).Scan(&entry.Seq)
}

// missionOwner 读一件事的归属：已确认的 Stand 取台账，现在的 Stand 取 cc 表。在写事项的事务里调用时，
// 改派和写不会交错。
func missionOwner(ctx context.Context, q missionQuerier, r *MissionRecord) (mission.Owner, error) {
	owner := mission.Owner{CCID: r.OriginCCID, OriginStand: r.OriginStandID}
	if owner.CCID == "" {
		return owner, nil
	}
	rule, _, err := getCCTx(q, owner.CCID)
	if err != nil {
		return owner, err
	}
	owner.Current = rule.StandID
	entry, err := scanMissionEntry(q.QueryRowContext(ctx, "SELECT "+missionEntryColumns+" FROM mission_ledger WHERE mission_id=? AND kind=? ORDER BY seq DESC LIMIT 1", r.ID, mission.KindStandConfirmed))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return owner, err
	}
	owner.LastConfirm = entry.StandID
	return owner, nil
}

func (s *Store) missionOwner(ctx context.Context, r *MissionRecord) (mission.Owner, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return mission.Owner{}, err
	}
	defer unlock()
	return missionOwner(ctx, db.db, r)
}

// missionWork 读一件事的归属和此刻的样子，两样取自同一刻的库。
func (s *Store) missionWork(ctx context.Context, r *MissionRecord) (mission.Owner, mission.Work, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return mission.Owner{}, mission.Work{}, err
	}
	defer unlock()
	owner, err := missionOwner(ctx, db.db, r)
	if err != nil {
		return owner, mission.Work{}, err
	}
	ledger, err := missionHistory(ctx, db.db, r.ID)
	if err != nil {
		return owner, mission.Work{}, err
	}
	facts := mission.Facts{Ended: r.ArchivedAt != nil, Follow: r.Follow, Active: owner.State() == mission.StateActive,
		Summarized: r.Brief != nil || r.Progress != ""}
	if r.Brief != nil {
		facts.SummarySeq = r.Brief.LedgerSeq
	}
	return owner, ledger.Work(facts, s.missionTime()), nil
}

func (s *Store) missionTime() time.Time {
	if s.missionClock != nil {
		return s.missionClock().UTC()
	}
	return time.Now().UTC()
}

func (s *Store) missionLedgerTail(ctx context.Context, missionID string, limit int) ([]mission.Entry, bool, error) {
	db, unlock, err := s.lockDB()
	if err != nil {
		return nil, false, err
	}
	defer unlock()
	return missionLedgerTail(ctx, db.db, missionID, limit)
}

// missionWriter 指明是谁在写：某个对话里的一轮，或者本人（itemID 为空）。
type missionWriter struct {
	subID, itemID string
	revision      int64
	owner         bool
}

// missionChange 是一次写：事项记录和台账在同一个事务里改。
type missionChange struct {
	ctx    context.Context
	tx     *sql.Tx
	now    time.Time
	writer missionWriter
	item   *InboxItem // 写的那一轮；本人为空
	record *MissionRecord
	owner  mission.Owner
	dirty  bool
}

// by 标出这条记录是谁、在哪一轮写的。
func (c *missionChange) by() mission.Data {
	if c.writer.owner {
		return mission.Data{By: mission.ByOwner}
	}
	return mission.Data{By: mission.ByStand, StandID: c.item.StandID, ByRound: c.item.ID}
}

// append 追加一条，返回记下的那条；是重放就返回第一次那条。
func (c *missionChange) append(entry mission.Entry) (mission.Entry, error) {
	entry.CreatedAt = c.now
	replayed, err := appendMissionEntryTx(c.ctx, c.tx, c.record.ID, &entry)
	c.dirty = c.dirty || err == nil && !replayed
	return entry, err
}

// mutateMission 是改一件已有事项的唯一写入口。来源 CC 之外的轮次、没有确认的 Stand 在这里拒绝；
// fn 什么都没改（重放）就不提交。
func (s *Store) mutateMission(ctx context.Context, w missionWriter, id string, fn func(*missionChange) error) (*MissionRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.missionTurnCurrentLocked(w.subID, w.itemID, w.revision) {
		return nil, errors.New("stale_turn")
	}
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	c := &missionChange{ctx: ctx, tx: tx, now: s.missionTime(), writer: w, item: s.state.Inbox[w.itemID]}
	if c.record, err = readMissionRecord(ctx, tx, id); err != nil {
		return nil, err
	}
	if c.owner, err = missionOwner(ctx, tx, c.record); err != nil {
		return nil, err
	}
	if !w.owner {
		if c.item == nil || c.record.OriginSubscriptionID != w.subID {
			return nil, errors.New("mission_origin_required")
		}
		if err := c.owner.CheckWrite(c.item.CCID, c.item.StandID); err != nil {
			return nil, err
		}
	}
	if err := fn(c); err != nil {
		return nil, err
	}
	if !c.dirty {
		return c.record, nil
	}
	c.record.UpdatedAt = c.now
	if err := writeMissionRecord(ctx, tx, c.record); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.state.MissionRecords[c.record.ID] = cloneMissionRecord(c.record)
	return c.record, nil
}

// request 认出带着同一个 request_id 再来的写。标识按轮次区分，本人的不分轮次。
func (c *missionChange) request(op string, req MissionRecordRequest) (eventID, digest string, replayed bool, err error) {
	if req.RequestID == "" {
		return "", "", false, nil
	}
	parts, texts := []string{op, req.Reason}, []*string{req.Goal, req.Context, req.Progress}
	if req.Brief != nil {
		texts = append(texts, req.Brief.Agreed, req.Brief.Blocked, req.Brief.Next)
	}
	for _, text := range texts {
		if text == nil {
			parts = append(parts, "-")
			continue
		}
		parts = append(parts, "+"+*text)
	}
	eventID, digest = strings.Join([]string{"request", c.writer.itemID, req.RequestID}, ":"), missionDigest(parts...)
	var old mission.Entry
	err = c.tx.QueryRowContext(c.ctx, "SELECT body_digest FROM mission_ledger WHERE mission_id=? AND handoff_id='' AND event_id=?", c.record.ID, eventID).Scan(&old.Digest)
	if errors.Is(err, sql.ErrNoRows) {
		return eventID, digest, false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return eventID, digest, true, old.CheckReplay(digest)
}

// copied 报告台账里抄过这一部分的某一版。
func (c *missionChange) copied(part string) (bool, error) {
	var found bool
	err := c.tx.QueryRowContext(c.ctx, "SELECT EXISTS(SELECT 1 FROM mission_ledger WHERE mission_id=? AND kind=? AND json_extract(data,'$.part')=?)",
		c.record.ID, mission.KindFollowup, part).Scan(&found)
	return found, err
}

// update 整段覆盖目标、背景、进展和摘要里由人写的部分。覆盖前后的内容都抄进台账。
func (c *missionChange) update(req MissionRecordRequest) error {
	if req.Goal != nil && strings.TrimSpace(*req.Goal) == "" {
		return errors.New("goal is required")
	}
	eventID, digest, replayed, err := c.request("update", req)
	if err != nil || replayed {
		return err
	}
	r, brief := c.record, mission.Brief{}
	if r.Brief != nil {
		brief = *r.Brief
	}
	targets := []*string{&r.Goal, &r.Context, &r.Progress}
	parts := []mission.Part{{Name: "goal", Next: req.Goal}, {Name: "context", Next: req.Context}, {Name: "progress", Next: req.Progress}}
	if b := req.Brief; b != nil {
		for _, text := range []*string{b.Agreed, b.Blocked, b.Next} {
			if err := mission.CheckBrief(text); err != nil {
				return err
			}
		}
		targets = append(targets, &brief.Agreed, &brief.Blocked, &brief.Next)
		parts = append(parts, mission.Part{Name: "agreed", Next: b.Agreed}, mission.Part{Name: "blocked", Next: b.Blocked}, mission.Part{Name: "next", Next: b.Next})
	}
	for i := range parts {
		parts[i].Text = *targets[i]
		if parts[i].Copied, err = c.copied(parts[i].Name); err != nil {
			return err
		}
	}
	for i, entry := range mission.Revise(parts, c.by()) {
		if i == 0 {
			entry.EventID, entry.Digest = eventID, digest
		}
		if _, err := c.append(entry); err != nil {
			return err
		}
	}
	for i, part := range parts {
		if part.Next != nil {
			*targets[i] = *part.Next
		}
	}
	if req.Goal == nil && req.Progress == nil && req.Brief == nil {
		return nil
	}
	// 写摘要的人核对过现状，文字没有变也算这一版写到了这里。
	by := c.by()
	brief.By, brief.ByRound, brief.StandID, brief.UpdatedAt = by.By, by.ByRound, by.StandID, c.now
	if brief.LedgerSeq, err = c.lastSeq(); err != nil {
		return err
	}
	r.Brief, c.dirty = &brief, true
	return nil
}

func (c *missionChange) lastSeq() (seq int64, err error) {
	err = c.tx.QueryRowContext(c.ctx, "SELECT COALESCE(MAX(seq),0) FROM mission_ledger WHERE mission_id=?", c.record.ID).Scan(&seq)
	return seq, err
}

func (c *missionChange) history() (mission.Ledger, error) {
	return missionHistory(c.ctx, c.tx, c.record.ID)
}

// setArchived 结束或重新打开一件事；已经是那个样子就什么都不记。结束时长期跟进一起收起，重新打开不恢复。
func (c *missionChange) setArchived(archived bool, req MissionRecordRequest) error {
	op, data := "reopen", c.by()
	data.State = mission.StateReopened
	if archived {
		op, data.State, data.Reason = "archive", mission.StateArchived, req.Reason
	}
	eventID, digest, replayed, err := c.request(op, req)
	if err != nil || replayed || archived == (c.record.ArchivedAt != nil) {
		return err
	}
	if archived {
		ledger, err := c.history()
		if err != nil {
			return err
		}
		if proposal := ledger.EndProposal(); proposal != nil {
			data.Ref = proposal.Seq
		}
	}
	if _, err := c.append(mission.Entry{Kind: mission.KindStateChanged, Data: data, EventID: eventID, Digest: digest}); err != nil {
		return err
	}
	c.record.ArchivedAt = nil
	if archived {
		at := c.now
		c.record.ArchivedAt, c.record.Follow = &at, nil
	}
	return nil
}

// confirmStand 记下本人确认由哪个 Stand 接着跟；已经确认过的不重复记。
func (c *missionChange) confirmStand(stand string) error {
	if err := c.owner.CheckConfirm(stand); err != nil {
		return err
	}
	if c.owner.State() == mission.StateActive {
		return nil
	}
	data := c.by()
	data.StandID = stand
	_, err := c.append(mission.Entry{Kind: mission.KindStandConfirmed, Data: data})
	return err
}

// cleanupMissionLedgerTx 随对话的处理记录清掉它名下事项的经过。事项本身是共享记录，照旧留下；台账只留不带正文的
// 两种：结束或重开、本人确认过的 Stand。末尾补一条 cleared 占住序号，读的人也看得出之前的经过被清过。
// 没有可删的就什么都不写，清理中断后重做不会多记。
func cleanupMissionLedgerTx(tx *sql.Tx, subID string, at time.Time) error {
	var exists int
	if err := tx.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='mission_ledger'").Scan(&exists); err != nil || exists == 0 {
		return err // 旧版备份里没有这张表
	}
	data, err := json.Marshal(mission.Data{By: mission.ByOwner})
	if err != nil {
		return err
	}
	const cleared = ` FROM mission_ledger WHERE kind NOT IN (?,?,?)
 AND mission_id IN (SELECT id FROM mission_records WHERE json_extract(data,'$.origin_subscription_id')=?)`
	kinds := []any{mission.KindStateChanged, mission.KindStandConfirmed, mission.KindCleared, subID}
	if _, err := tx.Exec(`INSERT INTO mission_ledger(mission_id,seq,kind,data,created_at)
 SELECT mission_id,MAX(seq)+1,?,?,? FROM mission_ledger WHERE mission_id IN (SELECT mission_id`+cleared+`) GROUP BY mission_id`,
		append([]any{mission.KindCleared, string(data), at.UTC().Format(time.RFC3339Nano)}, kinds...)...); err != nil {
		return err
	}
	_, err = tx.Exec("DELETE"+cleared, kinds...)
	return err
}
