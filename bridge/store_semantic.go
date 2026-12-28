package bridge

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// seq is the per-channel ordering fence. No plaintext messages or model secrets
// are duplicated here. A routed round can consume multiple independent rows.
func createRoutesTx(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS cc_routes(
 seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, sub_id TEXT NOT NULL,
 msg_id TEXT NOT NULL, cc_id TEXT NOT NULL, created INTEGER NOT NULL,
 stage TEXT NOT NULL, round_id TEXT NOT NULL DEFAULT '', data TEXT NOT NULL,
 UNIQUE(sub_id,msg_id,cc_id));
 CREATE INDEX IF NOT EXISTS cc_routes_pending ON cc_routes(stage,sub_id,seq);
 CREATE INDEX IF NOT EXISTS cc_routes_history ON cc_routes(cc_id,seq);`)
	return err
}

// Refuse an incompatible development queue before the first schema change.
func (b *sqliteBackend) checkPrototypeRoutes() error {
	var err error
	tx := b.db
	// The development prototype had an incompatible, message-scoped queue.
	var exists int
	if err = tx.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='cc_pending'").Scan(&exists); err != nil {
		return err
	}
	if exists > 0 {
		var pending int
		if err = tx.QueryRow("SELECT count(*) FROM cc_pending WHERE delivered=0 OR NOT EXISTS (SELECT 1 FROM round_message_ids WHERE subscription_id=sub_id AND message_id=msg_id)").Scan(&pending); err != nil {
			return err
		}
		if pending != 0 {
			return errors.New("旧版语义匹配仍有待处理输入，请用升级前备份在原版本排空后再升级")
		}
	}
	return nil
}

func (b *sqliteBackend) migrateSQLiteV13ToV14() error {
	tx, err := b.beginTx()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = createRoutesTx(tx); err != nil {
		return err
	}
	res, err := tx.Exec("UPDATE meta SET value=? WHERE key=? AND value=?", sqliteV14SchemaVersion, metaSchemaVersion, sqliteV13SchemaVersion)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.New("bridge: route migration lost version fence")
	}
	return tx.Commit()
}

// RouteIDs only belongs to the original automatic input round. A rerecorded
// item must not claim the input again on the execution progress/result path.
func confirmRoutesTx(tx *sql.Tx, item *InboxItem) error {
	for i, id := range item.RouteIDs {
		stage := "opened"
		if i > 0 && item.Revision > 1 {
			stage = "resumed"
		}
		res, err := tx.Exec("UPDATE cc_routes SET stage=?,round_id=? WHERE id=? AND sub_id=? AND cc_id=? AND stage IN ('ready','aggregating') AND round_id=''", stage, item.ID, id, item.SubscriptionID, item.CCID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			var prior string
			err := tx.QueryRow("SELECT round_id FROM cc_routes WHERE id=?", id).Scan(&prior)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			} // diagnostic retention may have elapsed
			if err != nil {
				return err
			}
			if prior != item.ID {
				return errors.New("route already transferred or cancelled")
			}
		}
	}
	return nil
}

type routeRows interface {
	Query(string, ...any) (*sql.Rows, error)
}

func readRoutes(db routeRows, where string, args ...any) ([]routeRecord, error) {
	rows, err := db.Query("SELECT id,stage,round_id,data FROM cc_routes WHERE "+where, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var result []routeRecord
	for rows.Next() {
		var rec routeRecord
		var data string
		if err = rows.Scan(&rec.ID, &rec.Stage, &rec.RoundID, &data); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(data), &rec); err != nil {
			return nil, err
		}
		result = append(result, rec)
	}
	return result, rows.Err()
}
func (s *Store) routes(where string, args ...any) ([]routeRecord, error) {
	b, unlock, err := s.lockDB()
	if err != nil {
		return nil, err
	}
	defer unlock()
	return readRoutes(b.db, where, args...)
}

func insertRoute(tx *sql.Tx, r routeRecord) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO cc_routes(id,sub_id,msg_id,cc_id,created,stage,data) VALUES(?,?,?,?,?,?,?)", r.ID, r.SubID, r.MessageID, r.Rule.ID, r.Created, r.Stage, string(data))
	return err
}

func (s *Store) registerRoutes(input []routeRecord, upgradeOnly bool) ([]routeRecord, error) {
	if len(input) == 0 {
		return nil, nil
	}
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
	var queued int
	if err = tx.QueryRow("SELECT count(DISTINCT json_extract(data,'$.Group')) FROM cc_routes WHERE stage IN ('evaluating','retry_wait')").Scan(&queued); err != nil {
		return nil, err
	}
	// The first committed batch freezes the candidates for this message,
	// including on later attachment updates or changes to the CC list.
	var registered bool
	if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM cc_routes WHERE sub_id=? AND msg_id=?)", input[0].SubID, input[0].MessageID).Scan(&registered); err != nil {
		return nil, err
	}
	var todo []routeRecord
	for _, r := range input {
		prior, err := readRoutes(tx, "sub_id=? AND msg_id=? AND cc_id=?", r.SubID, r.MessageID, r.Rule.ID)
		if err != nil {
			return nil, err
		}
		if len(prior) > 0 {
			old := prior[0]
			// A late authoritative mention can upgrade an undecided or missed trigger.
			if !r.Verified || old.Hit || old.Verified || old.RoundID != "" || old.Rule != r.Rule || old.Source != r.Source {
				continue
			}
			if !r.Hit {
				// Only the verified mention fact may change. Never re-sample
				// history or turn a skipped/failed decision into an automatic retry.
				if r.Skip || old.Skip || old.Error != "" || old.Hash != r.Hash || old.Profile != r.Profile ||
					old.Created < time.Now().Add(-eventReplayWindow).UnixMilli() {
					continue
				}
				switch old.Stage {
				case "evaluating", "retry_wait", "ready", "closed":
				default:
					continue
				}
				r.Material, r.Active, r.QuoteID = old.Material, old.Active, old.QuoteID
				if queued >= 1024 {
					r.fail("queue_full")
				}
			}
			// Keep the original position in this lane. A fresh attempt ID
			// fences off any model response already in flight.
			r.Created = old.Created
			r.Attempt = old.Attempt + 1
			data, err := json.Marshal(r)
			if err != nil {
				return nil, err
			}
			if _, err = tx.Exec("UPDATE cc_routes SET id=?,stage=?,data=? WHERE id=?", r.ID, r.Stage, string(data), old.ID); err != nil {
				return nil, err
			}
			if r.Stage == "evaluating" {
				todo = append(todo, r)
			}
			continue
		}
		if registered || upgradeOnly {
			continue
		}
		if !r.Main {
			var alreadyOpened bool
			if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM inbox WHERE id=?)", stackedRoundID(r.Rule.ID, r.SubID, r.MessageID)).Scan(&alreadyOpened); err != nil {
				return nil, err
			}
			if alreadyOpened {
				continue
			}
		}
		if queued >= 1024 && r.Stage == "evaluating" {
			r.fail("queue_full")
		}
		if err = insertRoute(tx, r); err != nil {
			return nil, err
		}
		if r.Stage == "evaluating" {
			todo = append(todo, r)
		}
	}
	return todo, tx.Commit()
}

// updateRoutes is a CAS on the attempt token and prior stage. A late callback
// can never overwrite a replacement attempt or a committed round.
func (s *Store) updateRoutes(batch []routeRecord, from string) error {
	return s.changeRoutes(batch, from, nil)
}

// A late verified mention can replace one candidate while the batch waits for
// a slot. Reserve only the remaining rows without spending the replaced call.
func (s *Store) reserveRouteCalls(batch []routeRecord, from string) (map[string]bool, error) {
	reserved := make(map[string]bool, len(batch))
	if err := s.changeRoutes(batch, from, reserved); err != nil {
		return nil, err
	}
	return reserved, nil
}

func (s *Store) changeRoutes(batch []routeRecord, from string, reserved map[string]bool) error {
	b, unlock, err := s.lockDB()
	if err != nil {
		return err
	}
	defer unlock()
	tx, err := b.beginTx()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, r := range batch {
		if reserved != nil {
			res, err := tx.Exec("UPDATE cc_routes SET data=json_set(data,'$.Calls',?) WHERE id=? AND stage=? AND round_id='' AND json_extract(data,'$.Calls')=?", r.Calls+1, r.ID, from, r.Calls)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			reserved[r.ID] = n == 1
			continue
		}
		data, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if _, err = tx.Exec("UPDATE cc_routes SET stage=?,data=? WHERE id=? AND stage=? AND round_id='' AND json_extract(data,'$.Calls')=?", r.Stage, string(data), r.ID, from, r.Calls); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) replaceFailedRoute(old string, r routeRecord) error {
	b, unlock, err := s.lockDB()
	if err != nil {
		return err
	}
	defer unlock()
	tx, err := b.beginTx()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`DELETE FROM cc_routes WHERE id=? AND stage='failed' AND round_id=''
 AND NOT EXISTS (SELECT 1 FROM round_message_ids WHERE subscription_id=? AND message_id=? AND ?)`, old, r.SubID, r.MessageID, r.Main)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("route superseded")
	}
	if err = insertRoute(tx, r); err != nil {
		return err
	}
	return tx.Commit()
}

// Only update still-unconsumed results from this request. Concurrent opening
// or replacement has precedence over a late error from the dispatcher.
func (s *Store) noteDeliveryFailure(subID, id string) error {
	b, unlock, err := s.lockDB()
	if err != nil {
		return err
	}
	defer unlock()
	_, err = b.db.Exec(`UPDATE cc_routes SET data=json_set(data,'$.DeliveryFailed',json('true'))
 WHERE sub_id=? AND stage='ready' AND round_id='' AND json_extract(data,'$.Group')=(
 SELECT json_extract(data,'$.Group') FROM cc_routes WHERE id=? AND sub_id=?)`, subID, id, subID)
	return err
}

func (s *Store) pruneRoutes(now time.Time) error {
	db, unlock, err := s.lockDB()
	if err != nil {
		return err
	}
	defer unlock()
	_, err = db.db.Exec("DELETE FROM cc_routes WHERE created<?", now.Add(-eventRetention).UnixMilli())
	return err
}

func (s *Store) cancelRoute(id string) {
	b, unlock, err := s.lockDB()
	if err != nil {
		return
	}
	defer unlock()
	if _, err = b.db.Exec("UPDATE cc_routes SET stage='failed',data=json_set(data,'$.Error','stale') WHERE id=? AND stage IN ('ready','aggregating')", id); err != nil {
		slog.Warn("cc: could not cancel obsolete route")
	}
}
