package bridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const legacyMissionRetirementReason = "旧版 Mission 已停止；未发送动作已收起，历史和不确定发送结果保留。需要继续时请发起新的内部消息。"

// Runs under the exclusive data-directory lock before Engine recovery. The
// marker, session rotation and old-message retirement commit together. Running
// again leaves all timestamps and delivery facts unchanged.
func (b *sqliteBackend) retireLegacyMissions() error {
	tx, err := b.beginTx()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC()
	rows, err := tx.Query("SELECT data FROM missions")
	if err != nil {
		return err
	}
	var legacy []*MissionAggregate
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			rows.Close()
			return err
		}
		var a MissionAggregate
		if err := json.Unmarshal(data, &a); err != nil {
			rows.Close()
			return err
		}
		if a.RetiredAt == nil {
			legacy = append(legacy, &a)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, a := range legacy {
		a.RetiredAt = &now
		// Keep the old aggregate exactly as business history; nothing consumes
		// its status, steps or Work anymore.
		if err := b.persistMission(tx, a.Mission.ID, a); err != nil {
			return err
		}
		r := &MissionRecord{ID: a.Mission.ID, OriginSubscriptionID: a.Mission.OriginSubscriptionID,
			Participants: []string{a.Mission.OriginSubscriptionID}, Endpoints: map[string]string{a.Mission.OriginSubscriptionID: a.Mission.OriginEndpointRef},
			Goal: a.Mission.Brief.Goal, Context: a.Mission.Brief.RelevantContext, Progress: legacyMissionRetirementReason,
			SourceMessageIDs: a.Mission.OriginMessageIDs, CreatedAt: a.Mission.CreatedAt, UpdatedAt: now, ArchivedAt: &now}
		if _, err := readMissionRecord(context.Background(), tx, r.ID); err == nil {
			continue
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := writeMissionRecord(context.Background(), tx, r); err != nil {
			return err
		}
	}
	rows, err = tx.Query("SELECT data FROM inbox WHERE json_extract(data,'$.legacy_mission_retired') IS NOT 1 AND (json_extract(data,'$.mission_link') IS NOT NULL OR id IN (SELECT json_extract(data,'$.mission.origin_item_id') FROM missions))")
	if err != nil {
		return err
	}
	var items []*InboxItem
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			rows.Close()
			return err
		}
		var item InboxItem
		if err := json.Unmarshal(data, &item); err != nil {
			rows.Close()
			return err
		}
		items = append(items, &item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, item := range items {
		retireLegacyMissionItem(item, now)
		if _, err := b.persistInboxItem(tx, item.ID, item); err != nil {
			return err
		}
	}
	// Prompt fingerprints normally rotate sessions lazily. Clear every old
	// Proxy provider session once as well, including dormant subscriptions.
	var rotated int
	if err := tx.QueryRow("SELECT count(*) FROM meta WHERE key='mission_record_protocol'").Scan(&rotated); err != nil {
		return err
	}
	if rotated == 0 {
		for _, key := range []string{"sessions", "session_agents", "prompt_hashes", "session_config_hashes"} {
			var raw string
			if err := tx.QueryRow("SELECT value FROM kv WHERE key=?", key).Scan(&raw); errors.Is(err, sql.ErrNoRows) {
				continue
			} else if err != nil {
				return err
			}
			values := map[string]string{}
			if err := json.Unmarshal([]byte(raw), &values); err != nil {
				return err
			}
			for k := range values {
				if strings.HasSuffix(k, ":proxy") {
					delete(values, k)
				}
			}
			if err := b.persistKV(tx, key, values); err != nil {
				return err
			}
		}
		if _, err := tx.Exec("INSERT INTO meta(key,value) VALUES('mission_record_protocol','1')"); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("retire legacy missions: %w", err)
	}
	return nil
}

func retireLegacyMissionItem(item *InboxItem, now time.Time) {
	item.LegacyMissionRetired = true
	wasTerminal := isTerminalStatus(item.Status)
	uncertain := false
	for n := range item.ActionAttempts {
		a := &item.ActionAttempts[n]
		if a.Status == ActionDeliverySending {
			a.Status = ActionDeliveryUnknown
			a.DeliveryUncertain = true
		}
		if a.RecallStatus == ActionDeliveryRecalling {
			a.RecallStatus = ActionDeliveryUnknown
		}
		if a.Status == ActionDeliveryUnknown || a.DeliveryUncertain || a.RecallStatus == ActionDeliveryUnknown {
			uncertain = true
		}
		if a.Todo != nil {
			for _, step := range []*TodoActionSubstep{&a.Todo.Create, &a.Todo.BackgroundComment, &a.Todo.Reminder} {
				switch step.Status {
				case ActionSubstepSending:
					step.Status = ActionSubstepUnknown
					a.DeliveryUncertain = true
					uncertain = true
				case ActionSubstepUnknown:
					a.DeliveryUncertain = true
					uncertain = true
				case ActionSubstepPending, ActionSubstepFailed:
					step.Status = ActionSubstepSkipped
				}
			}
		}
		switch a.Status {
		case ActionDeliveryPending, ActionDeliveryFailed, ActionDeliveryPartialFailed:
			a.Status = ActionDeliverySkipped
		}
	}
	// Terminal Inbox facts remain terminal, but an interrupted write is still
	// converted to unknown so even historical attempts cannot be replayed.
	if wasTerminal {
		return
	}
	item.UserInterrupted = true
	item.AsyncExec = false
	item.ActiveExecIDs = nil
	item.MissionHoldKind = ""
	item.UpdatedAt = now
	item.Revision = item.CurrentRevision() + 1
	item.Error = legacyMissionRetirementReason
	item.Status = StatusIgnored
	if uncertain {
		item.Status = StatusDraft
	}
}
