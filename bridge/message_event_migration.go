package bridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/alibaba/cc-stand/bridge/eventinbox"
)

// v11 has three kinds of processing evidence. The round_message_ids index
// continues to be queried at admission time. Freeze the two expiring kinds
// (Seen/verified windows and the event inbox) before normal pruning starts.
// Do not treat a row in the message archive as evidence of processing.
func (s *Store) importIMReceipts(tx *sql.Tx) error {
	streams := map[string]messageProgress{}
	streamFor := func(sub string) (messageProgress, error) {
		if p := streams[sub]; p.binding != 0 {
			return p, nil
		}
		p, err := ensureProgress(context.Background(), tx, s.archiveRefLocked(sub))
		if err == nil {
			streams[sub] = p
		}
		return p, err
	}
	stmt, err := tx.Prepare("INSERT OR IGNORE INTO im_receipts(binding_id,message_id,reason) VALUES (?,?,?)")
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	remember := func(stream messageProgress, id string, verified bool) error {
		if id == "" {
			return nil
		}
		if _, err := stmt.Exec(stream.binding, id, "base"); err != nil {
			return err
		}
		if verified {
			_, err := stmt.Exec(stream.binding, id, "mention")
			return err
		}
		return nil
	}
	for index, windows := range []map[string][]string{s.state.Cursors, s.state.VerifiedMentions} {
		for sid, ids := range windows {
			if len(ids) == 0 || sid == "" {
				continue
			}
			stream, err := streamFor(sid)
			if err != nil {
				return err
			}
			for _, id := range ids {
				if err := remember(stream, id, index == 1); err != nil {
					return err
				}
			}
		}
	}
	return eventinbox.MigrateSourceTx(tx, eventSourceIM, "", func(ev *eventinbox.Event) error {
		if ev.Scope == "" {
			return nil
		}
		prefix := ev.Scope + "\x00"
		switch ev.Kind {
		case eventKindMessage:
		case eventKindProactive:
			prefix = "owner-command\x00" + prefix
		default:
			return nil
		}
		key, ok := strings.CutPrefix(ev.SourceKey, prefix)
		if !ok {
			return nil
		} // events without stable IDs
		id, verified := strings.CutSuffix(key, "\x00mention")
		stream, err := streamFor(ev.Scope)
		if err != nil {
			return err
		}
		if err = remember(stream, id, verified); err != nil || ev.Status.Finished() {
			return err
		}
		return bindIMEvent(ev, ev.Scope, stream, key)
	})
}

func bindIMEvent(ev *eventinbox.Event, sub string, stream messageProgress, key string) error {
	var body map[string]json.RawMessage
	if json.Unmarshal(ev.Payload, &body) != nil || body == nil {
		return errors.New("invalid unfinished IM event payload")
	}
	var sid string
	if json.Unmarshal(body["subscription_id"], &sid) != nil || sid != ev.Scope {
		return errors.New("unfinished IM event binding mismatch")
	}
	body["subscription_id"], _ = json.Marshal(sub)
	if stream.binding != 0 {
		body["stream_id"], _ = json.Marshal(stream.id)
		body["binding_id"], _ = json.Marshal(stream.binding)
		if key != "" {
			ev.SourceKey = archiveEventScope(stream.binding) + "\x00" + key
			if ev.Kind == eventKindProactive {
				ev.SourceKey = "owner-command\x00" + ev.SourceKey
			}
		}
	}
	ev.Scope = sub
	var err error
	ev.Payload, err = json.Marshal(body)
	return err
}

// A pure rename leaves durable stream IDs unchanged. A proven duplicate
// merge must also move keys to the keeper stream. Any key collision aborts
// the entire merge instead of dropping an unfinished delivery.
func moveIMEventsTx(tx *sql.Tx, oldID, newID string, fromStream, toStream messageProgress) error {
	return eventinbox.MigrateSourceTx(tx, eventSourceIM, oldID, func(ev *eventinbox.Event) error {
		if ev.Kind != eventKindMessage && ev.Kind != eventKindProactive {
			return nil
		}
		key := ""
		if fromStream.binding != 0 {
			var payload struct {
				StreamID int64 `json:"stream_id"`
			}
			if err := json.Unmarshal(ev.Payload, &payload); err != nil {
				return err
			}
			if payload.StreamID != 0 && payload.StreamID != fromStream.id {
				return nil
			}
			prefix := archiveEventScope(fromStream.binding)
			if payload.StreamID == 0 {
				prefix = oldID
			}
			if ev.Kind == eventKindProactive {
				prefix = "owner-command\x00" + prefix
			}
			key, _ = strings.CutPrefix(ev.SourceKey, prefix+"\x00")
		}
		return bindIMEvent(ev, newID, toStream, key)
	})
}
