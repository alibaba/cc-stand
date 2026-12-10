package bridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

type UsageRecord struct {
	AgentName      string                   `json:"agent_name"`
	AgentType      string                   `json:"agent_type"`
	Source         string                   `json:"source"`
	SessionID      string                   `json:"session_id"`
	TurnID         string                   `json:"turn_id"`
	ItemID         string                   `json:"item_id"`
	SubscriptionID string                   `json:"subscription_id"`
	Subscription   string                   `json:"subscription"`
	Role           string                   `json:"role"`
	ExecutionID    string                   `json:"execution_id,omitempty"`
	Model          string                   `json:"model"`
	Status         string                   `json:"status"`
	At             time.Time                `json:"at"`
	UpdatedAt      time.Time                `json:"updated_at"`
	Partial        bool                     `json:"partial"`
	Tokens         agentruntime.TokenCounts `json:"tokens"`
}
type storedUsage struct {
	UsageRecord
	Baseline agentruntime.TokenCounts `json:"baseline"`
	Latest   agentruntime.TokenCounts `json:"latest"`
	Started  bool                     `json:"started"`
	Observed bool                     `json:"observed"`
}

func createUsageSchemaTx(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS token_usage (
 source TEXT NOT NULL, session_id TEXT NOT NULL, turn_id TEXT NOT NULL,
 item_id TEXT NOT NULL, subscription_id TEXT NOT NULL, at INTEGER NOT NULL, data TEXT NOT NULL,
 PRIMARY KEY(source,session_id,turn_id));
 CREATE INDEX IF NOT EXISTS idx_token_usage_time ON token_usage(at);
 CREATE INDEX IF NOT EXISTS idx_token_usage_subscription_time ON token_usage(subscription_id,at);
 CREATE INDEX IF NOT EXISTS idx_token_usage_item ON token_usage(item_id);`)
	return err
}
func (b *sqliteBackend) migrateSQLiteV6ToV7() error {
	tx, err := b.beginTx()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = createUsageSchemaTx(tx); err != nil {
		return err
	}
	result, err := tx.Exec("UPDATE meta SET value='7' WHERE key=? AND value='6'", metaSchemaVersion)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("bridge: usage migration lost schema version fence")
	}
	return tx.Commit()
}
func tokenFields(c *agentruntime.TokenCounts) []**int64 {
	return []**int64{&c.Input, &c.Output, &c.CacheRead, &c.CacheWrite, &c.Reasoning}
}
func int64Copy(n int64) *int64 { return &n }

// RecordTokenUsage stores the baseline and absolute per-turn counts atomically.
// The caller supplies attribution; no provider metadata can choose a subscription.
func (s *Store) RecordTokenUsage(ctx context.Context, itemID, subID, subName, role string, u *agentruntime.TokenUsageSnapshot, now time.Time, executionID ...string) (*UsageRecord, error) {
	return s.recordTokenUsage(ctx, itemID, subID, subName, role, "", u, now, executionID...)
}

func (s *Store) recordTokenUsage(ctx context.Context, itemID, subID, subName, role, agentName string, u *agentruntime.TokenUsageSnapshot, now time.Time, executionID ...string) (*UsageRecord, error) {
	return s.writeTokenUsage(ctx, itemID, subID, subName, role, agentName, u, now, false, executionID...)
}

var errUsageBusy = errors.New("usage writer deferred")

func (s *Store) writeTokenUsage(ctx context.Context, itemID, subID, subName, role, agentName string, u *agentruntime.TokenUsageSnapshot, now time.Time, background bool, executionID ...string) (*UsageRecord, error) {
	if u == nil {
		return nil, nil
	}
	if u.Source != "codex_app_server" || u.SessionID == "" || u.TurnID == "" || itemID == "" || len(u.SessionID) > 256 || len(u.TurnID) > 256 || len(u.Model) > 256 {
		return nil, fmt.Errorf("bridge: invalid token usage identity")
	}
	switch u.Status {
	case "running", "completed", "failed", "interrupted":
	default:
		return nil, fmt.Errorf("bridge: invalid token usage status")
	}
	if (u.Total == nil) != (u.Last == nil) {
		return nil, fmt.Errorf("bridge: incomplete usage snapshot")
	}
	if background {
		if !s.mu.TryLock() {
			return nil, errUsageBusy
		}
	} else if err := s.mu.LockContext(ctx); err != nil {
		return nil, err
	}
	defer s.mu.Unlock()
	if s.faultPersist != nil {
		if err := s.faultPersist(); err != nil {
			return nil, err
		}
	}
	if s.db == nil {
		return nil, ErrStoreClosed
	}
	tx, err := s.db.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var raw string
	err = tx.QueryRowContext(ctx, "SELECT data FROM token_usage WHERE source=? AND session_id=? AND turn_id=?", u.Source, u.SessionID, u.TurnID).Scan(&raw)
	var record storedUsage
	execID := ""
	if len(executionID) > 0 {
		execID = executionID[0]
	}
	if errors.Is(err, sql.ErrNoRows) {
		record.UsageRecord = UsageRecord{AgentName: agentName, AgentType: "codex", Source: u.Source, SessionID: u.SessionID, TurnID: u.TurnID, ItemID: itemID, SubscriptionID: subID, Subscription: subName, Role: role, Model: u.Model, At: now, Status: "running"}
		record.Started = u.Total == nil && u.Status == "running"
		record.ExecutionID = execID
	} else if err != nil {
		return nil, err
	} else if err = json.Unmarshal([]byte(raw), &record); err != nil {
		return nil, err
	}
	if record.ItemID != itemID || record.SubscriptionID != subID || record.Role != role || record.ExecutionID != execID {
		return nil, fmt.Errorf("bridge: token usage attribution conflict")
	}
	previousUpdated := record.UpdatedAt
	if err = updateUsageRecord(&record, u, now); err != nil {
		return nil, err
	}
	// Identical provider observations need no new durable transaction.
	record.UpdatedAt = previousUpdated
	unchanged, _ := json.Marshal(record)
	if raw != "" && string(unchanged) == raw {
		return &record.UsageRecord, nil
	}
	record.UpdatedAt = now
	if background {
		record.UpdatedAt = time.Now()
	}
	data, err := json.Marshal(record)
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO token_usage(source,session_id,turn_id,item_id,subscription_id,at,data) VALUES(?,?,?,?,?,?,?)
 ON CONFLICT(source,session_id,turn_id) DO UPDATE SET data=excluded.data`, record.Source, record.SessionID, record.TurnID, itemID, subID, record.At.UnixMilli(), string(data))
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return &record.UsageRecord, nil
}

// Incomplete turns retain known consumption. This never replays provider work.
func (s *Store) finishTokenUsage(source, sessionID, turnID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return ErrStoreClosed
	}
	_, err := s.db.db.Exec(`UPDATE token_usage SET data=json_set(data,'$.status','interrupted','$.partial',json('true'))
 WHERE source=? AND session_id=? AND turn_id=? AND json_extract(data,'$.status')='running'`, source, sessionID, turnID)
	return err
}
func (b *sqliteBackend) recoverTokenUsage() error {
	_, err := b.db.Exec(`UPDATE token_usage SET data=json_set(data,'$.status','interrupted','$.partial',json('true')) WHERE json_extract(data,'$.status')='running'`)
	return err
}

func (s *Store) finishExecutionTokenUsage(itemID, executionID string) error {
	if executionID == "" {
		return nil
	}
	return s.finishExecutionUsage(context.Background(), itemID, executionID, false)
}
func (s *Store) finishExecutionUsage(ctx context.Context, itemID, executionID string, background bool) error {
	if background {
		if !s.mu.TryLock() {
			return errUsageBusy
		}
	} else if err := s.mu.LockContext(ctx); err != nil {
		return err
	}
	defer s.mu.Unlock()
	if s.db == nil {
		return ErrStoreClosed
	}
	_, err := s.db.db.ExecContext(ctx, `UPDATE token_usage SET data=json_set(data,'$.status','interrupted','$.partial',json('true'))
 WHERE item_id=? AND json_extract(data,'$.execution_id')=? AND json_extract(data,'$.status')='running'`, itemID, executionID)
	return err
}

func updateUsageRecord(record *storedUsage, u *agentruntime.TokenUsageSnapshot, now time.Time) error {
	record.Partial = record.Partial || u.Partial
	if u.Baseline != nil {
		record.Started = true
	}
	if u.Total != nil {
		totals, lasts, bases, latest, counts := tokenFields(u.Total), tokenFields(u.Last), tokenFields(&record.Baseline), tokenFields(&record.Latest), tokenFields(&record.Tokens)
		regression := false
		for i := range totals {
			if *totals[i] != nil && **totals[i] < 0 || *lasts[i] != nil && **lasts[i] < 0 {
				return fmt.Errorf("bridge: negative token counter")
			}
			if *totals[i] != nil && *lasts[i] != nil && **lasts[i] > **totals[i] {
				return fmt.Errorf("bridge: token last exceeds total")
			}
			if *totals[i] != nil && *latest[i] != nil && **totals[i] < **latest[i] {
				regression = true
			}
		}
		if regression {
			record.Partial = true
		} else {
			for i := range totals {
				if *totals[i] == nil || *lasts[i] == nil {
					if *counts[i] != nil {
						record.Partial = true
					}
					continue
				}
				if *bases[i] == nil {
					*bases[i] = int64Copy(**totals[i] - **lasts[i])
					if u.Baseline != nil && *tokenFields(u.Baseline)[i] != nil {
						base := **tokenFields(u.Baseline)[i]
						if base < 0 || base > **totals[i] {
							return fmt.Errorf("bridge: invalid token baseline")
						}
						*bases[i] = int64Copy(base)
					} else if record.Observed || u.Baseline != nil {
						record.Partial = true
					}
				}
				*latest[i] = int64Copy(**totals[i])
				*counts[i] = int64Copy(**totals[i] - **bases[i])
			}
		}
		record.Observed = true
		if !record.Started {
			record.Partial = true
		}
		for _, pair := range [][2]*int64{{record.Tokens.CacheRead, record.Tokens.Input}, {record.Tokens.Reasoning, record.Tokens.Output}} {
			if pair[0] != nil && pair[1] != nil && *pair[0] > *pair[1] {
				return fmt.Errorf("bridge: token subset exceeds parent counter")
			}
		}
	}
	if record.Status == "running" || u.Status != "running" {
		record.Status = u.Status
	}
	if record.Status == "failed" || record.Status == "interrupted" {
		record.Partial = true
	}
	if record.Status != "running" && (record.Tokens.Input == nil || record.Tokens.Output == nil) {
		record.Partial = true
	}
	record.UpdatedAt = now
	if record.Model == "" {
		record.Model = u.Model
	} else if u.Model != "" && record.Model != u.Model {
		record.Model = "mixed"
	}
	return nil
}
