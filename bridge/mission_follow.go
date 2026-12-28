package bridge

import (
	"context"
	"errors"
	"strings"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/bridge/mission"
)

// 长期跟进：跟进记录、等待条件、结束提议，和只给本人的开关与名单。规则在 bridge/mission，
// 见 docs/cross-subscription-mission-design.md。这里没有一处起轮次、外发或者改 CC。

const missionWaitMaxRunes = 300 // 等什么，一句话

// MissionCommandResult 是只写台账的命令的返回。同一轮里重复提交同样的内容，返回第一次那条。
type MissionCommandResult struct {
	MissionID string `json:"mission_id"`
	Seq       int64  `json:"seq"`
	Status    string `json:"status"` // recorded、waiting、dropped；accepted 见 Reason
	Reason    string `json:"reason,omitempty"`
}

// apply 做 Stand 和本人都有的几种写。返回 nil 的结果表示照旧返回整件事。
func (c *missionChange) apply(op string, req MissionRecordRequest) (*MissionCommandResult, error) {
	switch op {
	case "update":
		return nil, c.update(req)
	case "reopen":
		return nil, c.setArchived(false, req)
	case "archive":
		// 开着长期跟进的事只由本人结束：对方认可的往往是一个阶段。
		if !c.writer.owner && c.record.Follow != nil {
			return c.proposeEnd(req.Reason)
		}
		return nil, c.setArchived(true, req)
	}
	if c.record.ArchivedAt != nil {
		return nil, errors.New("mission_archived")
	}
	switch op {
	case "note":
		return c.note(req)
	case "expect":
		return c.expect(req)
	case "drop":
		return c.drop(req.Seq)
	}
	return nil, errors.New("unknown mission operation")
}

// once 给一条记录标上重放标识：同一轮里对同一件事写同样的内容只记一次。本人的操作可以重复做，不标。
func (c *missionChange) once(entry mission.Entry, parts ...string) mission.Entry {
	if !c.writer.owner {
		entry.EventID = strings.Join([]string{string(entry.Kind), c.writer.itemID, missionDigest(parts...)}, ":")
	}
	return entry
}

// note 追加一条跟进记录，写过的不改。指明了依据的消息就把原话一起抄下，只收本轮的触发消息。
func (c *missionChange) note(req MissionRecordRequest) (*MissionCommandResult, error) {
	data := c.by()
	data.Text = strings.TrimSpace(req.Text)
	if err := mission.CheckNote(data.Text, c.writer.owner); err != nil {
		return nil, err
	}
	if req.MessageID != "" {
		source, err := missionTrigger(c.item, req.MessageID)
		if err != nil {
			return nil, err
		}
		data.Message = source.quote()
	}
	entry, err := c.append(c.once(mission.Entry{Kind: mission.KindFollowup, Data: data}, data.Text, req.MessageID))
	return &MissionCommandResult{Seq: entry.Seq, Status: "recorded"}, err
}

// expect 记下在等谁的什么。它不外发、不起轮次，也不会自己过期。
func (c *missionChange) expect(req MissionRecordRequest) (*MissionCommandResult, error) {
	data := c.by()
	data.Expects, data.Text = mission.ExpectsCondition, truncatePromptRunes(strings.TrimSpace(req.Text), missionWaitMaxRunes)
	if data.Text == "" {
		return nil, mission.ErrTextRequired
	}
	if req.WaitFor == nil {
		return nil, mission.ErrInvalidWaitFor
	}
	wait, err := req.WaitFor.Resolve(c.record.Requester != nil, c.record.Members)
	if err != nil {
		return nil, err
	}
	data.WaitFor = &wait
	ledger, err := c.history()
	if err != nil {
		return nil, err
	}
	entry := c.once(mission.Entry{Kind: mission.KindQuestion, Data: data}, wait.Who, wait.UserID, data.Text)
	if old := ledger.Event(entry.EventID); old != nil {
		status := "dropped"
		if ledger.Waiting(old.Seq) {
			status = "waiting"
		}
		return &MissionCommandResult{Seq: old.Seq, Status: status}, nil
	}
	if err := ledger.CheckExpect(data.By); err != nil {
		return nil, err
	}
	entry, err = c.append(entry)
	return &MissionCommandResult{Seq: entry.Seq, Status: "waiting"}, err
}

// drop 撤掉一条等待条件；已经撤过的不多记。
func (c *missionChange) drop(seq int64) (*MissionCommandResult, error) {
	ledger, err := c.history()
	if err != nil {
		return nil, err
	}
	data := c.by()
	if err := ledger.CheckDrop(seq, data.By); err != nil {
		return nil, err
	}
	if ledger.Waiting(seq) {
		data.Ref = seq
		if _, err := c.append(mission.Entry{Kind: mission.KindDismissed, Data: data}); err != nil {
			return nil, err
		}
	}
	return &MissionCommandResult{Seq: seq, Status: "dropped"}, nil
}

// proposeEnd 把 Stand 的结束记成提议。已有一条没处理的就不另记；本人刚说过不结束，同一轮再提也不另记。
func (c *missionChange) proposeEnd(reason string) (*MissionCommandResult, error) {
	ledger, err := c.history()
	if err != nil {
		return nil, err
	}
	result := &MissionCommandResult{Status: "accepted", Reason: "end_proposed"}
	if open := ledger.EndProposal(); open != nil {
		result.Seq = open.Seq
		return result, nil
	}
	data := c.by()
	data.Purpose, data.Reason = mission.PurposeEnd, reason
	entry, err := c.append(c.once(mission.Entry{Kind: mission.KindPending, Data: data}, data.Purpose))
	result.Seq = entry.Seq
	return result, err
}

// MissionOwnerRequest 是只给本人的几种操作的参数，Agent 的接口不收。
type MissionOwnerRequest struct {
	StandID string `json:"stand_id,omitempty"` // confirm-stand：本人看到的那个 Stand

	On           *bool `json:"on,omitempty"`            // follow
	ReminderDays int   `json:"reminder_days,omitempty"` // follow：不填取默认值

	Change          string `json:"change,omitempty"` // members：add 或 remove
	UserID          string `json:"user_id,omitempty"`
	Name            string `json:"name,omitempty"`
	SourceMessageID string `json:"source_message_id,omitempty"` // requester：来源对话里的一条消息，取它的发送人

	Seq int64 `json:"seq,omitempty"` // decline-end：本人看到的那条提议
}

// missionOwnerOperations 只走控制台这一侧的接口，各在检查点登记一个操作名。
var missionOwnerOperations = map[string]checkpoint.Operation{
	"confirm-stand": checkpoint.OpMissionStandConfirm,
	"follow":        checkpoint.OpMissionFollow,
	"members":       checkpoint.OpMissionPeople,
	"requester":     checkpoint.OpMissionPeople,
	"decline-end":   checkpoint.OpMissionEndDecline,
}

// MissionOwnerCommand 做只给本人的操作。调用方先在检查点按 missionOwnerOperations 判定过。
func (e *Engine) MissionOwnerCommand(ctx context.Context, op, id string, req MissionOwnerRequest) (MissionRecordView, error) {
	var source *MissionRequester
	if op == "requester" && req.SourceMessageID != "" {
		record, err := e.store.MissionRecord(ctx, id)
		if err != nil {
			return MissionRecordView{}, err
		}
		message, ok := e.store.StoredMessages(record.OriginSubscriptionID, []string{req.SourceMessageID})[req.SourceMessageID]
		if !ok {
			return MissionRecordView{}, errors.New("source_message_not_found")
		}
		source = newMissionRequester(message)
	}
	record, err := e.store.mutateMission(ctx, missionWriter{owner: true}, id, func(c *missionChange) error {
		if op == "confirm-stand" {
			return c.confirmStand(strings.TrimSpace(req.StandID))
		}
		if c.record.ArchivedAt != nil {
			return errors.New("mission_archived")
		}
		switch op {
		case "follow":
			return c.setFollow(req)
		case "members":
			return c.setMember(req)
		case "requester":
			return c.setRequester(source, req)
		case "decline-end":
			return c.declineEnd(req.Seq)
		}
		return errors.New("unknown mission operation")
	})
	if err != nil {
		return MissionRecordView{}, err
	}
	return e.missionView(ctx, missionReader{owner: true}, *record, true)
}

// setFollow 开、关长期跟进或改提醒天数。没有来源 CC 的事没有谁能一直听，开不了。
func (c *missionChange) setFollow(req MissionOwnerRequest) error {
	if req.On == nil {
		return errors.New("on is required")
	}
	if state := c.owner.State(); *req.On && (state == mission.StateNone || state == mission.StateCCMissing) {
		return mission.ErrCCRequired
	}
	next, changed, err := mission.NextFollow(c.record.Follow, *req.On, req.ReminderDays, c.now)
	if err != nil || !changed {
		return err
	}
	c.record.Follow = next
	data := c.by()
	data.State = mission.StateOff
	if next != nil {
		data.State, data.ReminderDays = mission.StateOn, next.ReminderDays
	}
	_, err = c.append(mission.Entry{Kind: mission.KindFollowChanged, Data: data})
	return err
}

func (c *missionChange) setMember(req MissionOwnerRequest) error {
	person, err := mission.Person{UserID: req.UserID, Name: req.Name}.Clean()
	if err != nil {
		return err
	}
	switch req.Change {
	case "add":
		next, changed, err := mission.AddMember(c.record.Members, person)
		if err != nil || !changed {
			return err
		}
		c.record.Members = next
		return c.membersChanged(mission.StateAdded, person, nil)
	case "remove":
		next, removed := mission.RemoveMember(c.record.Members, person.UserID)
		if removed == nil {
			return nil
		}
		c.record.Members = next
		return c.membersChanged(mission.StateRemoved, *removed, nil)
	}
	return errors.New("invalid change")
}

// setRequester 指明或更换发起人，只改此后谁的话算发起人说的。原来那位和当时的来源消息抄进台账。
// 只指明人、没有指明消息的，不沿用原来那位的来源消息：以后 @ 和引用会对错人。
func (c *missionChange) setRequester(source *MissionRequester, req MissionOwnerRequest) error {
	if source == nil {
		source = &MissionRequester{UserID: req.UserID, Name: req.Name}
	}
	person, err := mission.Person{UserID: source.UserID, Name: source.Name}.Clean()
	if err != nil {
		return err
	}
	source.UserID, source.Name = person.UserID, person.Name
	var replaced *mission.Quote
	if old := c.record.Requester; old != nil {
		if old.UserID == source.UserID && (source.SourceMessageID == "" || source.SourceMessageID == old.SourceMessageID) {
			return nil
		}
		replaced = old.quote()
	}
	c.record.Requester = source
	return c.membersChanged(mission.StateRequester, person, replaced)
}

func (c *missionChange) membersChanged(state string, person mission.Person, replaced *mission.Quote) error {
	data := c.by()
	data.State, data.Person, data.Message = state, &person, replaced
	_, err := c.append(mission.Entry{Kind: mission.KindMembersChanged, Data: data})
	return err
}

// declineEnd 不采纳一条结束提议；它已经处理过，或者不是现在这条，就请本人重看。采纳就是本人直接结束。
func (c *missionChange) declineEnd(seq int64) error {
	ledger, err := c.history()
	if err != nil {
		return err
	}
	if open := ledger.EndProposal(); open == nil || open.Seq != seq {
		return mission.ErrProposalSettled
	}
	data := c.by()
	data.Ref = seq
	_, err = c.append(mission.Entry{Kind: mission.KindDismissed, Data: data})
	return err
}
