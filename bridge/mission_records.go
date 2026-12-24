package bridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
)

// MissionInternalMaxBodyBytes bounds JSON received through the CLI and HTTP APIs.
const MissionInternalMaxBodyBytes int64 = 256 << 10

// MissionRecord is shared working memory, not an executable workflow.
// Routing snapshots and idempotency metadata are never projected to an Agent.
type MissionRecord struct {
	ID                    string            `json:"id"`
	OriginSubscriptionID  string            `json:"origin_subscription_id"`
	Participants          []string          `json:"participants"`
	Goal                  string            `json:"goal"`
	Context               string            `json:"context,omitempty"`
	Progress              string            `json:"progress,omitempty"`
	SourceMessageIDs      []string          `json:"source_message_ids,omitempty"`
	CreatedAt             time.Time         `json:"created_at"`
	UpdatedAt             time.Time         `json:"updated_at"`
	ArchivedAt            *time.Time        `json:"archived_at,omitempty"`
	OriginItemID          string            `json:"origin_item_id,omitempty"`
	RequestHash           string            `json:"request_hash,omitempty"`
	Endpoints             map[string]string `json:"endpoints,omitempty"`
	OriginGlobalAuthority bool              `json:"origin_global_authority,omitempty"`
	OriginCCID            string            `json:"origin_cc_id,omitempty"`
	OriginStandID         string            `json:"origin_stand_id,omitempty"`
	Requester             *MissionRequester `json:"requester,omitempty"`
	Follow                *MissionFollow    `json:"follow,omitempty"`
	Members               []MissionPerson   `json:"members,omitempty"`
	Brief                 *MissionWorkBrief `json:"brief,omitempty"`
	Watch                 *MissionWatch     `json:"watch,omitempty"`    // 前台值守；为空表示关着
	Reserved              []string          `json:"reserved,omitempty"` // 本人保留的动作，不随值守开关变

	// 只在 start 的返回里有：同一条消息已经建过的其他事项，不落库。
	SameMessageMissions []MissionRef `json:"same_message_missions,omitempty"`
}

// SubscriptionMessage is immutable internal correspondence. Its ID is distinct
// from the worker's private inbox item ID. Only the envelope is shared, never
// the target's chat history, Agent events, drafts or working directory.
type SubscriptionMessage struct {
	// Status is a read projection of Inbox, never a second delivery state.
	Status                InboxStatus `json:"status,omitempty"`
	ID                    string      `json:"id"`
	From                  string      `json:"from"`
	FromStandID           string      `json:"from_stand_id,omitempty"`
	ToStandID             string      `json:"to_stand_id,omitempty"`
	To                    string      `json:"to"`
	Content               string      `json:"content"`
	MissionID             string      `json:"mission_id,omitempty"`
	InReplyTo             string      `json:"in_reply_to,omitempty"`
	CreatedAt             time.Time   `json:"created_at"`
	SourceEndpoint        string      `json:"source_endpoint,omitempty"`
	TargetEndpoint        string      `json:"target_endpoint,omitempty"`
	RequestHash           string      `json:"request_hash,omitempty"`
	SenderGlobalAuthority bool        `json:"sender_global_authority,omitempty"`
}

type MissionRecordRequest struct {
	ProxySubscriptionID string  `json:"proxy_subscription_id,omitempty"`
	ID                  string  `json:"id,omitempty"`
	Goal                *string `json:"goal,omitempty"`
	Context             *string `json:"context,omitempty"`
	Progress            *string `json:"progress,omitempty"`
	RequestID           string  `json:"request_id,omitempty"`
	Scope               string  `json:"scope,omitempty"`
	IncludeArchived     bool    `json:"include_archived,omitempty"`
	Offset              int     `json:"offset,omitempty"`
	Limit               int     `json:"limit,omitempty"`

	SourceMessageID string               `json:"source_message_id,omitempty"`
	CCID            string               `json:"cc_id,omitempty"` // 只有本人能指定
	Brief           *MissionBriefRequest `json:"brief,omitempty"`
	Reason          string               `json:"reason,omitempty"`
	Text            string               `json:"text,omitempty"`
	MessageID       string               `json:"message_id,omitempty"`
	WaitFor         *MissionWaitFor      `json:"wait_for,omitempty"`
	Drop            int64                `json:"drop,omitempty"`
	Question        int64                `json:"question,omitempty"`
	Unsure          bool                 `json:"unsure,omitempty"`
	SelfAnswer      bool                 `json:"self_answer,omitempty"`
	Instruction     int64                `json:"instruction,omitempty"` // 等待条件出自哪份说明
	MessageIDs      []string             `json:"message_ids,omitempty"` // 说明依据的消息

	// 以下只供本人。
	On           *bool          `json:"on,omitempty"`
	ReminderDays int            `json:"reminder_days,omitempty"`
	Change       string         `json:"change,omitempty"`
	Person       *MissionPerson `json:"person,omitempty"`
	Seq          int64          `json:"seq,omitempty"`
	DailyLimit   int            `json:"daily_limit,omitempty"`
	StreakLimit  int            `json:"streak_limit,omitempty"`
	Reserved     []string       `json:"reserved,omitempty"`
	Reviewed     []int64        `json:"reviewed,omitempty"` // 开值守时在确认框里看过的说明
}

type MissionBriefRequest struct {
	Agreed  *string `json:"agreed,omitempty"`
	Blocked *string `json:"blocked,omitempty"`
	Next    *string `json:"next,omitempty"`
}

type SubscriptionMessageRequest struct {
	ProxySubscriptionID string `json:"proxy_subscription_id,omitempty"`
	To                  string `json:"to"`
	Content             string `json:"content"`
	MissionID           string `json:"mission_id,omitempty"`
	InReplyTo           string `json:"in_reply_to,omitempty"`
	RequestID           string `json:"request_id,omitempty"`
}

type MissionRecordPage struct {
	Records    []MissionRecord `json:"records"`
	NextOffset *int            `json:"next_offset,omitempty"`
}

type MissionRecordDetail struct {
	Record     MissionRecord         `json:"record"`
	Messages   []SubscriptionMessage `json:"messages"`
	NextOffset *int                  `json:"next_offset,omitempty"`
	Continuity *MissionView          `json:"continuity,omitempty"`
}

func publicMissionRecord(r MissionRecord) MissionRecord {
	r.OriginItemID, r.RequestHash, r.Endpoints = "", "", nil
	r.OriginGlobalAuthority = false
	if r.Requester != nil {
		requester := *r.Requester
		requester.Source = platformapi.Message{ID: requester.Source.ID, Sender: requester.Source.Sender, Content: requester.Source.Content, CreateTime: requester.Source.CreateTime, CreateTimeUnixMilli: requester.Source.CreateTimeUnixMilli}
		r.Requester = &requester
	}
	return r
}

func publicSubscriptionMessage(m SubscriptionMessage) SubscriptionMessage {
	m.SourceEndpoint, m.TargetEndpoint, m.RequestHash = "", "", ""
	m.SenderGlobalAuthority = false
	return m
}

func missionPageBounds(offset, limit int) (int, int) {
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = 25
	}
	return offset, min(limit, 100)
}

func createMissionRecordSchema(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS mission_records (id TEXT PRIMARY KEY, data TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS mission_records_origin ON mission_records(json_extract(data, '$.origin_subscription_id'));
CREATE INDEX IF NOT EXISTS internal_message_id ON inbox(json_extract(data, '$.subscription_message.id'));
CREATE INDEX IF NOT EXISTS internal_message_mission ON inbox(json_extract(data, '$.subscription_message.mission_id'));`)
	if err != nil {
		return err
	}
	return createMissionLedgerSchema(tx)
}

func (b *sqliteBackend) migrateSQLiteV4ToV5() error {
	tx, err := b.beginTx()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := createMissionRecordSchema(tx); err != nil {
		return err
	}
	result, err := tx.Exec("UPDATE meta SET value='5' WHERE key=? AND value='4'", metaSchemaVersion)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("mission record migration lost schema version fence")
	}
	return tx.Commit()
}

func readMissionRecord(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id string) (*MissionRecord, error) {
	var data []byte
	if err := q.QueryRowContext(ctx, "SELECT data FROM mission_records WHERE id=?", id).Scan(&data); err != nil {
		return nil, err
	}
	var r MissionRecord
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

func scanMissionRecord(row interface{ Scan(...any) error }) (MissionRecord, error) {
	var data []byte
	var r MissionRecord
	if err := row.Scan(&data); err != nil {
		return r, err
	}
	return r, json.Unmarshal(data, &r)
}

func writeMissionRecord(ctx context.Context, tx *sql.Tx, record *MissionRecord) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO mission_records(id,data) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data", record.ID, data)
	return err
}

func (s *Store) MissionRecord(ctx context.Context, id string) (*MissionRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, ErrStoreClosed
	}
	return readMissionRecord(ctx, s.db.db, id)
}

func (s *Store) MissionRecords(ctx context.Context, subID, scope string, archived bool, offset, limit int) (MissionRecordPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	page := MissionRecordPage{Records: []MissionRecord{}}
	if s.db == nil {
		return page, ErrStoreClosed
	}
	offset, limit = missionPageBounds(offset, limit)
	query := "SELECT data FROM mission_records WHERE 1=1"
	args := []any{}
	if !archived {
		query += " AND json_extract(data,'$.archived_at') IS NULL"
	}
	if subID != "" {
		if scope == "originated" {
			query += " AND json_extract(data,'$.origin_subscription_id')=?"
		} else {
			query += " AND EXISTS(SELECT 1 FROM json_each(mission_records.data,'$.participants') WHERE value=?)"
		}
		args = append(args, subID)
		if scope == "received" {
			query += " AND json_extract(data,'$.origin_subscription_id')<>?"
			args = append(args, subID)
		}
	}
	query += " ORDER BY json_extract(data,'$.updated_at') DESC,id LIMIT ? OFFSET ?"
	args = append(args, limit+1, offset)
	rows, err := s.db.db.QueryContext(ctx, query, args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return page, err
		}
		var r MissionRecord
		if err := json.Unmarshal(data, &r); err != nil {
			return page, err
		}
		page.Records = append(page.Records, r)
	}
	if len(page.Records) > limit {
		page.Records = page.Records[:limit]
		next := offset + limit
		page.NextOffset = &next
	}
	return page, rows.Err()
}

func (s *Store) missionTurnCurrentLocked(subID, itemID string, revision int64) bool {
	if itemID == "" {
		return true
	} // Authorized owner control; checked by the Engine.
	i := s.state.Inbox[itemID]
	return i != nil && i.SubscriptionID == subID && i.CurrentRevision() == revision && !i.UserInterrupted && !isTerminalStatus(i.Status) && (i.ActionPlan == nil || replaceableContinuedActionPlan(i))
}

func (s *Store) createMissionRecord(ctx context.Context, record *MissionRecord, revision int64) (*MissionRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.missionTurnCurrentLocked(record.OriginSubscriptionID, record.OriginItemID, revision) {
		return nil, errors.New("stale_turn")
	}
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	old, err := readMissionRecord(ctx, tx, record.ID)
	if err == nil {
		if old.RequestHash != record.RequestHash {
			return nil, errors.New("request_id_conflict")
		}
		return old, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err := writeMissionRecord(ctx, tx, record); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.state.MissionRecords[record.ID] = cloneMissionRecord(record)
	return record, nil
}

func (s *Store) persistSubscriptionMessage(ctx context.Context, item *InboxItem, sourceItemID string, revision int64, finalPlanHash string) (*InboxItem, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := item.SubscriptionMessage
	if item.Continuation == nil && !s.missionTurnCurrentLocked(m.From, sourceItemID, revision) && !s.finalPlanReportCurrentLocked(m, sourceItemID, revision, finalPlanHash) {
		return nil, false, errors.New("stale_turn")
	}
	old, err := s.rehydrateItemLocked(item.ID)
	if err != nil {
		return nil, false, err
	}
	if old != nil {
		if old.SubscriptionMessage == nil || old.SubscriptionMessage.RequestHash != m.RequestHash {
			return nil, false, errors.New("request_id_conflict")
		}
		return cloneInboxItem(old), false, nil
	}
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	// 普通消息在这里核验发起轮次。接力已在事件入箱时核验，此处只从待交付事件认领。
	if item.Continuation != nil {
		if err := verifyContinuationDeliveryTx(tx, item); err != nil {
			return nil, false, err
		}
	}
	var updatedRecord *MissionRecord
	if m.MissionID != "" && (item.Continuation == nil || item.Continuation.Hops <= maxContinuationHops) {
		r, err := readMissionRecord(ctx, tx, m.MissionID)
		if err != nil {
			return nil, false, err
		}
		if !containsMissionString(r.Participants, m.From) || r.Endpoints[m.From] != m.SourceEndpoint {
			return nil, false, errors.New("mission_access_denied")
		}
		if r.Endpoints[m.To] != "" && r.Endpoints[m.To] != m.TargetEndpoint {
			return nil, false, errors.New("participant_endpoint_changed")
		}
		r.Participants = mergeMissionRefs(r.Participants, []string{m.To})
		r.Endpoints[m.To] = m.TargetEndpoint
		r.UpdatedAt = time.Now().UTC()
		updatedRecord = r
		if err := writeMissionRecord(ctx, tx, r); err != nil {
			return nil, false, err
		}
	}
	size, err := s.db.persistInboxItem(tx, item.ID, item)
	if err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	if updatedRecord != nil {
		s.state.MissionRecords[updatedRecord.ID] = cloneMissionRecord(updatedRecord)
	}
	s.state.Inbox[item.ID] = cloneInboxItem(item)
	s.noteResidentItemLocked(item.ID, s.state.Inbox[item.ID], size)
	return cloneInboxItem(item), true, nil
}

// A final external plan is immutable, but its still-running author can return
// the observed receipt. This cannot reopen external actions or start new work.
func (s *Store) finalPlanReportCurrentLocked(m *SubscriptionMessage, itemID string, revision int64, planHash string) bool {
	i := s.state.Inbox[itemID]
	if planHash == "" || i == nil || i.SubscriptionID != m.From || i.CurrentRevision() != revision ||
		i.UserInterrupted || (i.Status != StatusSent && i.Status != StatusDraft && i.Status != StatusFailed && i.Status != StatusProcessing) || i.ActionPlan == nil || i.ActionPlan.PlanHash != planHash ||
		i.ActionPlan.Revision != revision || i.SubscriptionMessage == nil {
		return false
	}
	original := i.SubscriptionMessage
	return m.InReplyTo == original.ID && m.To == original.From && m.From == original.To && m.MissionID == original.MissionID
}

func (s *Store) subscriptionMessages(ctx context.Context, missionID, messageID string, offset, limit int) ([]SubscriptionMessage, *int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, nil, ErrStoreClosed
	}
	offset, limit = missionPageBounds(offset, limit)
	field, value := "mission_id", missionID
	if messageID != "" {
		field, value = "id", messageID
	}
	query := fmt.Sprintf("SELECT json_extract(data,'$.subscription_message'),json_extract(data,'$.status') FROM inbox WHERE json_extract(data,'$.subscription_message.%s')=? ORDER BY json_extract(data,'$.subscription_message.created_at'),id LIMIT ? OFFSET ?", field)
	rows, err := s.db.db.QueryContext(ctx, query, value, limit+1, offset)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	messages := []SubscriptionMessage{}
	for rows.Next() {
		var data []byte
		var status InboxStatus
		if err := rows.Scan(&data, &status); err != nil {
			return nil, nil, err
		}
		var m SubscriptionMessage
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, nil, err
		}
		m.Status = status
		messages = append(messages, m)
	}
	var next *int
	if len(messages) > limit {
		messages = messages[:limit]
		v := offset + limit
		next = &v
	}
	return messages, next, rows.Err()
}

func cloneMissionRecord(record *MissionRecord) *MissionRecord {
	if record == nil {
		return nil
	}
	c := *record
	c.Participants = append([]string(nil), record.Participants...)
	c.SourceMessageIDs = append([]string(nil), record.SourceMessageIDs...)
	c.Endpoints = make(map[string]string, len(record.Endpoints))
	for k, v := range record.Endpoints {
		c.Endpoints[k] = v
	}
	if record.ArchivedAt != nil {
		at := *record.ArchivedAt
		c.ArchivedAt = &at
	}
	if record.Requester != nil {
		requester := *record.Requester
		c.Requester = &requester
	}
	if record.Follow != nil {
		follow := *record.Follow
		c.Follow = &follow
	}
	if record.Brief != nil {
		brief := *record.Brief
		c.Brief = &brief
	}
	if record.Watch != nil {
		watch := *record.Watch
		c.Watch = &watch
	}
	c.Reserved = append([]string(nil), record.Reserved...)
	c.Members = append([]MissionPerson(nil), record.Members...)
	return &c
}

// Subscription renames change identity keys only; endpoint pins never change.
func migrateMissionRecordSubscription(state *State, oldID, newID string) (bool, error) {
	changed := false
	for _, r := range state.MissionRecords {
		if !containsMissionString(r.Participants, oldID) {
			continue
		}
		if existing := r.Endpoints[newID]; existing != "" && existing != r.Endpoints[oldID] {
			return false, errSubscriptionMigrationTargetConflict
		}
		if r.OriginSubscriptionID == oldID {
			r.OriginSubscriptionID = newID
		}
		for i, id := range r.Participants {
			if id == oldID {
				r.Participants[i] = newID
			}
		}
		r.Participants = mergeMissionRefs(nil, r.Participants)
		r.Endpoints[newID] = r.Endpoints[oldID]
		delete(r.Endpoints, oldID)
		changed = true
	}
	for _, item := range state.Inbox {
		if m := item.SubscriptionMessage; m != nil {
			if m.From == oldID {
				m.From = newID
				changed = true
			}
			if m.To == oldID {
				m.To = newID
				changed = true
			}
		}
	}
	return changed, nil
}

func mergeMissionRefs(existing, incoming []string) []string {
	seen := make(map[string]struct{}, len(existing)+len(incoming))
	merged := make([]string, 0, len(existing)+len(incoming))
	for _, refs := range [][]string{existing, incoming} {
		for _, ref := range refs {
			if ref == "" {
				continue
			}
			if _, ok := seen[ref]; ok {
				continue
			}
			seen[ref] = struct{}{}
			merged = append(merged, ref)
		}
	}
	return merged
}

func containsMissionString(values []string, target string) bool {
	target = strings.TrimSpace(target)
	for _, value := range values {
		if strings.TrimSpace(value) == target {
			return true
		}
	}
	return false
}
