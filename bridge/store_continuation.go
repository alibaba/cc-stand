package bridge

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/alibaba/cc-stand/bridge/eventinbox"
)

// 调用前已锁定配置和调用者的 Turn。Store 串行化当前轮次版本、两端 CC、
// 事项访问和事件写入。不把短期 Turn 凭证持久化到事件里。
func (s *Store) acceptContinuation(ctx context.Context, ev eventinbox.Event, p continuationPayload, actor missionActor, now time.Time) (eventinbox.Event, bool, error) {
	if err := s.mu.LockContext(ctx); err != nil {
		return eventinbox.Event{}, false, err
	}
	defer s.mu.Unlock()
	if s.db == nil {
		return eventinbox.Event{}, false, ErrStoreClosed
	}
	if !s.missionTurnCurrentLocked(p.Continuation.From.Scope, actor.ItemID, actor.Revision) {
		return eventinbox.Event{}, false, errors.New("stale_turn")
	}
	if actor.ItemID != "" {
		source := s.state.Inbox[actor.ItemID]
		if source.CCID != p.Continuation.From.CCID || source.StandID != p.Continuation.From.StandID {
			return eventinbox.Event{}, false, errContinuationChanged
		}
	}
	// 一个已完成的轮次可能比已结算的事件保留得久。不能因事件清理而二次开轮。
	old, err := s.rehydrateItemLocked(continuationRoundID(ev.SourceKey))
	if err != nil {
		return eventinbox.Event{}, false, err
	}
	if old != nil {
		if old.Continuation == nil || old.SubscriptionMessage == nil || old.SubscriptionMessage.RequestHash != ev.RequestHash {
			return eventinbox.Event{}, false, eventinbox.ErrConflict
		}
		ev.ID, ev.Outcome, ev.Status = old.EventID, old.ID, eventinbox.StatusDone
		ev.NotBeforeMS = old.Continuation.NotBeforeMS
		return ev, false, nil
	}
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return eventinbox.Event{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := verifyContinuationEndpointsTx(tx, p.Continuation); err != nil {
		return eventinbox.Event{}, false, err
	}
	if p.Message.MissionID != "" {
		record, err := readMissionRecord(ctx, tx, p.Message.MissionID)
		if err != nil {
			return eventinbox.Event{}, false, err
		}
		if !containsMissionString(record.Participants, p.Message.From) || record.Endpoints[p.Message.From] != p.Message.SourceEndpoint {
			return eventinbox.Event{}, false, errors.New("mission_access_denied")
		}
		if ref := record.Endpoints[p.Message.To]; ref != "" && ref != p.Message.TargetEndpoint {
			return eventinbox.Event{}, false, errors.New("participant_endpoint_changed")
		}
	}
	stored, created, err := s.EventInbox().PutTx(ctx, tx, ev, eventinbox.PutOnce)
	if err != nil {
		return eventinbox.Event{}, false, err
	}
	if created && ev.NotBeforeMS > 0 && ev.NotBeforeMS <= now.UnixMilli() {
		return eventinbox.Event{}, false, errContinuationInvalid
	}
	if err := tx.Commit(); err != nil {
		return eventinbox.Event{}, false, err
	}
	return stored, created, nil
}

// id 唯一且不复用，延迟行只用 PutOnce 提交。复核来源版本后，
// 用状态条件和定时领取竞争，不能取消已开始交付的事件。
func (s *Store) cancelContinuationWait(id int64, c continuationControl) error {
	db, unlock, err := s.lockDB()
	if err != nil {
		return err
	}
	defer unlock()
	if !s.missionTurnCurrentLocked(c.from.Scope, c.actor.ItemID, c.actor.Revision) {
		return errors.New("stale_turn")
	}
	tx, err := db.beginTx()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if c.actor.ItemID != "" {
		rule, ok, err := getCCTx(tx, c.from.CCID)
		if err != nil {
			return err
		}
		if !ok || !c.from.matches(rule) {
			return errContinuationChanged
		}
	}
	ok, err := eventinbox.CancelScheduledTx(tx, id, time.Now())
	if err != nil {
		return err
	}
	if !ok {
		return errContinuationClosed
	}
	return tx.Commit()
}

func (s *Store) checkContinuationActionLocked(item *InboxItem) error {
	if item.Continuation == nil {
		return nil
	}
	if item.continuationInternalOnly() || item.Continuation.Hops > maxContinuationHops {
		return errContinuationInternal
	}
	if s.db == nil {
		return ErrStoreClosed
	}
	return verifyContinuationBindings(s.db.db, *item.Continuation)
}

func verifyContinuationBindings(q queryRower, link Continuation) error {
	for _, address := range []continuationAddress{link.From, link.To} {
		rule, ok, err := getCCTx(q, address.CCID)
		if err != nil {
			return err
		}
		if !ok || !address.matches(rule) {
			return errContinuationChanged
		}
	}
	return nil
}

func verifyContinuationEndpointsTx(tx *sql.Tx, link Continuation) error {
	if err := verifyContinuationBindings(tx, link); err != nil {
		return err
	}
	if link.ReturnID != "" {
		// 已经回传的委托不能再通过迟到的定时器唤醒接收方。
		var returned bool
		key := continuationResultID(link.ReturnID)
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM inbox WHERE id=?) OR EXISTS(
 SELECT 1 FROM events WHERE source=? AND source_key=? AND status IN ('pending','done'))`,
			continuationRoundID(key), eventSourceStand, key).Scan(&returned); err != nil {
			return err
		}
		if returned {
			return errContinuationClosed
		}
	}
	return nil
}

func verifyContinuationDeliveryTx(tx *sql.Tx, item *InboxItem) error {
	link := item.Continuation
	var pending bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE id=? AND source=? AND source_key=? AND kind=?
 AND scope=? AND status='pending' AND request_hash=?)`, item.EventID, eventSourceStand, link.ID, link.Kind,
		item.SubscriptionID, item.SubscriptionMessage.RequestHash).Scan(&pending); err != nil {
		return err
	}
	if !pending {
		return errContinuationClosed
	}
	return verifyContinuationEndpointsTx(tx, *link)
}
