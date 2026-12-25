package bridge

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/alibaba/cc-stand/bridge/eventinbox"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// Only the real-time collector builds this type. In particular, neither a
// history page nor a memory import can mark a message Seen or submit events.
type liveMessagePage struct {
	archive     []platformapi.Message
	inputs      []profileIngestMessage
	sync        int64
	defaultLast bool
	// rejudgeMentions：这个对话有语义匹配的 CC。已经在轮次里的消息补上 @ 验证时，仍要交给它们再判断一次。
	rejudgeMentions bool
}

type liveReceipt struct {
	added, handled int
	events         []liveEvent
}

type liveEvent struct {
	id  int64
	msg platformapi.Message
	// rejudge：消息早已收过，这次只补 @ 验证，不再当成新消息通知界面。
	rejudge bool
}

func archiveEventScope(id int64) string { return "binding:" + strconv.FormatInt(id, 10) }

func liveEventFor(sub string, p messageProgress, input profileIngestMessage, allowCommand bool) (eventinbox.Event, error) {
	m := input.message
	ev := eventinbox.Event{
		Source: eventSourceIM, Scope: sub, Kind: eventKindMessage,
		SourceKey: messageEventKey(archiveEventScope(p.binding), m, input.verifiedMention),
		Actor:     firstNonEmpty(m.SenderOpenID, m.SenderUserID, m.Sender),
	}
	if m.IsSelf && allowCommand {
		if command, ok := parseCCStandDingTalkCommand(m.Content); ok {
			ev.Kind = eventKindProactive
			ev.Actor = "owner"
			ev.SourceKey = "owner-command\x00" + archiveEventScope(p.binding) + "\x00" + m.ID
			data, err := encodeEventPayload(proactiveEventPayload{SubscriptionID: sub, StreamID: p.id, BindingID: p.binding, Content: withCCStandDingTalkCommandSource(command), OwnerCommand: &OwnerCommand{MessageID: m.ID, Content: command}})
			ev.Payload = data
			return ev, err
		}
	}
	data, err := encodeEventPayload(messageEventPayload{SubscriptionID: sub, StreamID: p.id, BindingID: p.binding, Message: m, VerifiedMention: input.verifiedMention})
	ev.Payload = data
	return ev, err
}

// Durable receipts outlive both Seen's bounded window and the event inbox's
// replay/diagnostics window. Receiving a verified mention is independent of
// the base message. Receiving the mention first consumes the base too.
func admitLiveTx(ctx context.Context, tx *sql.Tx, binding int64, item profileIngestMessage) (bool, error) {
	const insert = `INSERT INTO im_receipts(binding_id,message_id,reason) VALUES(?,?,?) ON CONFLICT DO NOTHING`
	reason := "base"
	if item.verifiedMention {
		if _, err := tx.ExecContext(ctx, insert, binding, item.message.ID, reason); err != nil {
			return false, err
		}
		reason = "mention"
	}
	r, err := tx.ExecContext(ctx, insert, binding, item.message.ID, reason)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n != 0, err
}

// commitLivePage publishes in-memory cursors only after the archive, Seen,
// receipt, pending event and per-subscription poll position have all committed.
// Cross-conversation checkpoints and continuous scan proofs remain with their
// respective collectors. No model, worker, network or callback under this lock.
func (s *Store) commitLivePage(ctx context.Context, sub string, page liveMessagePage, inbox *eventinbox.Inbox, dispatch bool) (liveReceipt, error) {
	var out liveReceipt
	if err := s.mu.LockContext(ctx); err != nil {
		return out, err
	}
	defer s.mu.Unlock()
	ids := make([]string, 0, len(page.inputs))
	for _, item := range page.inputs {
		ids = append(ids, item.message.ID)
	}
	accounted, err := s.db.inboxMessageIDsPresent(sub, ids)
	if err != nil {
		return out, err
	}
	tx, err := s.beginPersistTxLocked()
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback() }()
	progress, added, err := s.appendArchiveTx(ctx, tx, sub, page.archive, page.sync, "", nil)
	if err != nil {
		return out, err
	}
	out.added = added
	seen := slices.Clone(s.state.Cursors[sub])
	verified := slices.Clone(s.state.VerifiedMentions[sub])
	poll := s.state.PollCursors[sub]
	for _, item := range page.inputs {
		m := item.message
		if m.ID == "" || !cleanupMessageAllowed(s.messageCutoffLocked(sub), m) {
			continue
		}
		wasSeen := slices.Contains(seen, m.ID)
		wasVerified := slices.Contains(verified, m.ID)
		if !wasSeen {
			seen = append(seen, m.ID)
		}
		if item.verifiedMention && !wasVerified {
			verified = append(verified, m.ID)
		}
		cursor := pollCursorForMessage(m)
		if cursor.TimestampUnixMilli > 0 && cursor.TimestampUnixMilli >= poll.TimestampUnixMilli {
			poll = cursor
		}
		admitted, err := admitLiveTx(ctx, tx, progress.binding, item)
		if err != nil {
			return liveReceipt{}, err
		}
		rejudge := accounted[m.ID] && page.rejudgeMentions && item.verifiedMention
		if rejudge && m.IsSelf {
			_, command := parseCCStandDingTalkCommand(m.Content)
			rejudge = !command // 本人的命令已经开过轮次，不参与匹配
		}
		if !admitted || accounted[m.ID] && !rejudge || wasSeen && (!item.verifiedMention || wasVerified) || item.echoLeg != outboundEchoLegNone {
			continue
		}
		if !rejudge {
			out.handled++
		}
		if !dispatch {
			continue
		}
		ev, err := liveEventFor(sub, progress, item, !page.defaultLast)
		if err != nil {
			return liveReceipt{}, err
		}
		stored, created, err := inbox.PutTx(ctx, tx, ev, eventinbox.PutOnce)
		if err != nil {
			return liveReceipt{}, fmt.Errorf("store IM event: %w", err)
		}
		if created {
			out.events = append(out.events, liveEvent{id: stored.ID, msg: m, rejudge: rejudge})
		}
	}
	if len(seen) > 1000 {
		seen = seen[len(seen)-1000:]
	}
	if len(verified) > 1000 {
		verified = verified[len(verified)-1000:]
	}
	if !slices.Equal(seen, s.state.Cursors[sub]) {
		if err := s.db.persistCursors(tx, sub, seen); err != nil {
			return liveReceipt{}, err
		}
	}
	mentions := s.state.VerifiedMentions
	if !slices.Equal(verified, s.state.VerifiedMentions[sub]) {
		mentions = maps.Clone(mentions)
		if mentions == nil {
			mentions = map[string][]string{}
		}
		mentions[sub] = verified
		if err := s.db.persistKVContext(ctx, tx, "verified_mentions", mentions); err != nil {
			return liveReceipt{}, err
		}
	}
	polls := s.state.PollCursors
	if poll != polls[sub] {
		polls = maps.Clone(polls)
		if polls == nil {
			polls = map[string]PollCursor{}
		}
		polls[sub] = poll
		if err := s.db.persistKVContext(ctx, tx, "poll_cursors", polls); err != nil {
			return liveReceipt{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return liveReceipt{}, err
	}
	if err := tx.Commit(); err != nil {
		return liveReceipt{}, err
	}
	if len(seen) > 0 {
		s.state.Cursors[sub] = seen
	}
	s.state.VerifiedMentions = mentions
	s.state.PollCursors = polls
	return out, nil
}

// ingestLivePage uses the existing Talk lease. After commit the dispatcher
// revalidates the route from the live config, including on crash recovery.
func (e *Engine) ingestLivePage(ctx context.Context, sub dingconfig.SubscriptionConfig, page liveMessagePage) (int, error) {
	messages := make([]platformapi.Message, 0, len(page.inputs))
	for _, item := range page.inputs {
		if item.echoLeg == outboundEchoLegNone {
			messages = append(messages, item.message)
		} else {
			e.logSuppressedEcho(sub.ID, item.message, item.echoLeg, "profile_ingest")
		}
	}
	var receipt liveReceipt
	page.rejudgeMentions = e.hasSemanticCC(sub.ID)
	dispatcher := e.eventDispatcher()
	added, _, err := e.withMessageLease(ctx, sub, page.archive, messages, func(owned bool) (int, error) {
		live, ok := subscriptionByID(e.cfg.Subscriptions, sub.ID)
		if ok && archiveSource(live) != archiveSource(sub) {
			return 0, errHistoryRouteChanged
		}
		enabled := !owned && ok && live.IsEnabled() && live.Source == sub.Source && live.Platform == sub.Platform && !e.talkOwnsSource(sub)
		if owned {
			page.archive = nil
		} // body and Talk references precede shared progress
		var cause error
		receipt, cause = e.store.commitLivePage(ctx, sub.ID, page, dispatcher.Inbox(), enabled)
		return receipt.added, cause
	})
	if err != nil {
		return 0, fmt.Errorf("persist profile messages for subscription %q: %w", sub.ID, err)
	}
	if added > 0 {
		e.emit("messages_synced", map[string]any{"subscription_id": sub.ID, "count": added})
	}
	var deliveryErr error
	for _, event := range receipt.events {
		if _, err := dispatcher.DispatchStored(ctx, event.id); err != nil {
			deliveryErr = errors.Join(deliveryErr, err)
			continue
		}
		if !event.rejudge {
			e.emit("message_received", map[string]any{"subscription_id": sub.ID, "message": event.msg})
		}
	}
	return receipt.handled, deliveryErr
}
