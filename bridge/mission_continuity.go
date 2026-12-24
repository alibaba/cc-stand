package bridge

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// MissionCommandResult 是只写台账的命令的返回。重复提交同样的内容返回第一次那条，状态是它的现状。
type MissionCommandResult struct {
	MissionID string `json:"mission_id"`
	Seq       int64  `json:"seq,omitempty"`
	Status    string `json:"status"`
	Reason    string `json:"reason,omitempty"`
	HandoffID string `json:"handoff_id,omitempty"`
	Code      string `json:"code,omitempty"` // 接手码明文，只在本人操作的返回里出现一次
}

type MissionRef struct {
	ID   string `json:"id"`
	Goal string `json:"goal"`
}

// missionOwnerOperations 只给本人。带轮次身份的请求在检查点和这里各拒绝一次。
var missionOwnerOperations = map[string]checkpoint.Operation{
	"follow":    checkpoint.OpMissionFollow,
	"members":   checkpoint.OpMissionMembers,
	"requester": checkpoint.OpMissionRequester,
	"settle":    checkpoint.OpMissionSettle,
	"satisfy":   checkpoint.OpMissionConditionSatisfy,
	"retract":   checkpoint.OpMissionAnswerRetract,
	"instruct":  checkpoint.OpMissionInstruct,
	"rehandoff": checkpoint.OpMissionHandoff,
	"code":      checkpoint.OpMissionHandoff,
	"release":   checkpoint.OpMissionHandoff,
	"watch":     checkpoint.OpMissionWatch,
}

var missionWriteOperations = []string{"start", "update", "archive", "reopen", "note", "expect", "answer", "submit"}

func missionOperationWrites(op string) bool {
	_, owner := missionOwnerOperations[op]
	return owner || slices.Contains(missionWriteOperations, op)
}

// missionChange 是一次命令对一件事的改动；item 为空表示本人。
type missionChange struct {
	*missionTx
	item   *InboxItem
	owner  bool
	source *platformapi.Message // 本人指明发起人时从归档里取出的那条消息
}

func (e *Engine) changeMission(ctx context.Context, op string, req MissionRecordRequest, turn missionActor, owner bool) (any, error) {
	if _, ownerOnly := missionOwnerOperations[op]; ownerOnly && !owner {
		return nil, errors.New("owner_required")
	}
	for _, v := range []*string{req.Goal, req.Context, req.Progress} {
		if v != nil && len(*v) > 64000 {
			return nil, errors.New("mission content is too large")
		}
	}
	r, err := e.store.MissionRecord(ctx, req.ID)
	if err != nil {
		return nil, err
	}
	if !e.missionRecordAccess(r, req.ProxySubscriptionID, owner) {
		return nil, errors.New("mission_access_denied")
	}
	change := missionChange{owner: owner}
	if !owner {
		change.item = e.store.ItemSnapshot(turn.ItemID)
		if err := missionWriteAccess(r, change.item, op, req.ProxySubscriptionID); err != nil {
			return nil, err
		}
	}
	if op == "requester" && req.SourceMessageID != "" {
		message, ok := e.store.StoredMessages(r.OriginSubscriptionID, []string{req.SourceMessageID})[req.SourceMessageID]
		if !ok {
			return nil, errors.New("source_message_not_found")
		}
		change.source = &message
	}
	var result *MissionCommandResult
	updated, err := e.mutateMissionLocked(ctx, missionTurn{req.ProxySubscriptionID, turn.ItemID, turn.Revision}, req.ID, func(m *missionTx) error {
		change.missionTx = m
		var err error
		result, err = change.apply(op, req)
		return err
	})
	if err != nil {
		return nil, err
	}
	if result != nil {
		result.MissionID = updated.ID
		return *result, nil
	}
	return publicMissionRecord(*updated), nil
}

// missionWriteAccess：一件事只由它的来源 CC 办。没有来源 CC 的旧事项照旧只看来源对话。
func missionWriteAccess(r *MissionRecord, item *InboxItem, op, subID string) error {
	if r.OriginSubscriptionID != subID {
		return errors.New("mission_origin_required")
	}
	if r.OriginCCID != "" && (item == nil || item.CCID != r.OriginCCID) {
		return errors.New("mission_cc_required")
	}
	if scope := item.missionScope(); scope != nil {
		if op == "reopen" {
			return errMissionListenRefused
		}
		if !slices.Contains(scope, r.ID) {
			return errors.New("mission_not_in_round")
		}
	}
	return nil
}

func (c *missionChange) apply(op string, req MissionRecordRequest) (*MissionCommandResult, error) {
	switch op {
	case "update":
		return nil, c.update(req)
	case "archive":
		return c.archive(req)
	case "reopen":
		return nil, c.reopen()
	}
	if c.record.ArchivedAt != nil {
		return nil, errors.New("mission_archived")
	}
	switch op {
	case "note":
		return c.note(req)
	case "expect":
		if req.Drop != 0 {
			return c.drop(req.Drop)
		}
		return c.expect(req)
	case "answer":
		return c.answer(req)
	case "follow":
		return c.follow(req)
	case "members":
		return c.members(req)
	case "requester":
		return c.requester(req)
	case "settle":
		return c.settle(req)
	case "satisfy":
		return c.satisfy(req)
	case "retract":
		return c.retract(req)
	case "submit":
		return c.submit(req)
	case "instruct":
		return c.instruct(req)
	case "rehandoff":
		return c.rehandoff()
	case "code":
		return c.newCode()
	case "release":
		return c.release(req)
	case "watch":
		return c.watch(req)
	default:
		return nil, errors.New("unknown mission operation")
	}
}

func (c *missionChange) by() string {
	if c.owner {
		return missionByOwner
	}
	return missionByStand
}

func (c *missionChange) round() string {
	if c.item == nil {
		return ""
	}
	return c.item.ID
}

// data 标出这条记录是谁写的、出自哪一轮、那一轮是不是多听引出的。
func (c *missionChange) data() MissionLedgerData {
	return MissionLedgerData{By: c.by(), ByRound: c.round(), Listening: c.item != nil && c.item.Listen != nil}
}

// eventID 把重放认成同一件事：同一轮、同一件事、同样的内容。本人的操作可以重复做，不去重。
func (c *missionChange) eventID(kind string, parts ...string) string {
	if c.owner {
		return ""
	}
	return strings.Join([]string{kind, c.record.ID, c.round(), missionDigest(parts...)}, ":")
}

// trigger 取本轮的一条触发消息；上下文里别的消息和历史消息都不算。
func (c *missionChange) trigger(messageID string) (platformapi.Message, error) {
	for _, m := range missionTriggerMessages(c.item) {
		if m.ID == messageID {
			return m, nil
		}
	}
	return platformapi.Message{}, errors.New("message_not_in_round")
}

func missionTriggerMessages(item *InboxItem) []platformapi.Message {
	if item == nil {
		return nil
	}
	var triggers []platformapi.Message
	for _, m := range item.AllMessages() {
		if m.ID != "" && slices.Contains(item.TriggeredMessageIDs, m.ID) {
			triggers = append(triggers, m)
		}
	}
	return triggers
}

// update 每个部分整段覆盖；改了哪一部分，就把那一版抄进台账。摘要记下写到台账第几条为止。
func (c *missionChange) update(req MissionRecordRequest) error {
	r := c.record
	if req.Goal != nil && strings.TrimSpace(*req.Goal) == "" {
		return errors.New("goal is required")
	}
	brief := MissionWorkBrief{}
	if r.Brief != nil {
		brief = *r.Brief
	}
	type part struct {
		name string
		text *string
		next *string
	}
	parts := []part{{"goal", &r.Goal, req.Goal}, {"context", &r.Context, req.Context}, {"progress", &r.Progress, req.Progress}}
	summarized := req.Goal != nil || req.Progress != nil
	if req.Brief != nil {
		written := []part{{"agreed", &brief.Agreed, req.Brief.Agreed}, {"blocked", &brief.Blocked, req.Brief.Blocked}, {"next", &brief.Next, req.Brief.Next}}
		for _, p := range written {
			if p.next == nil {
				continue
			}
			if utf8.RuneCountInString(*p.next) > missionSummaryMaxRunes {
				return errors.New("mission brief is too long")
			}
			summarized = true
		}
		parts = append(parts, written...)
	}
	for _, p := range parts {
		if p.next == nil || *p.next == *p.text {
			continue
		}
		*p.text = *p.next
		data := c.data()
		data.Part, data.Text = p.name, *p.next
		if _, err := c.append(missionKindFollowup, "", data); err != nil {
			return err
		}
	}
	c.touch()
	if !summarized {
		return nil
	}
	brief.By, brief.RoundItemID, brief.UpdatedAt = c.by(), c.round(), r.UpdatedAt
	if last := c.ledger.last(); last != nil {
		brief.LedgerSeq = last.Seq
	}
	r.Brief = &brief
	return nil
}

func (c *missionChange) note(req MissionRecordRequest) (*MissionCommandResult, error) {
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return nil, errors.New("mission text is required")
	}
	if utf8.RuneCountInString(text) > missionNoteMaxRunes {
		return nil, errors.New("mission note is too long")
	}
	data := c.data()
	data.Text = text
	if req.MessageID != "" {
		message, err := c.trigger(req.MessageID)
		if err != nil {
			return nil, err
		}
		data.Message = missionQuote(message)
	}
	entry, err := c.append(missionKindFollowup, c.eventID("note", text, req.MessageID), data)
	if err != nil {
		return nil, err
	}
	return &MissionCommandResult{Seq: entry.Seq, Status: "recorded"}, nil
}

// expect 建一条等待条件。它不外发、不起轮次，也不会过期。
func (c *missionChange) expect(req MissionRecordRequest) (*MissionCommandResult, error) {
	text := truncatePromptRunes(strings.TrimSpace(req.Text), missionExpectMaxRunes)
	if text == "" {
		return nil, errors.New("mission text is required")
	}
	if req.WaitFor == nil {
		return nil, errors.New("invalid wait_for")
	}
	wait := MissionWaitFor{Who: req.WaitFor.Who}
	switch wait.Who {
	case missionWaitRequester:
		if c.record.Requester == nil {
			return nil, errors.New("requester_missing")
		}
		wait.MissionPerson = c.record.Requester.MissionPerson
	case missionWaitMember:
		member := c.record.member(strings.TrimSpace(req.WaitFor.UserID))
		if member == nil {
			return nil, errors.New("member_not_found")
		}
		wait.MissionPerson = *member
	case missionWaitOwner, missionWaitExternal:
	default:
		return nil, errors.New("invalid wait_for")
	}
	eventID := c.eventID("expect", wait.Who, wait.UserID, strconv.FormatInt(req.Instruction, 10), text)
	if old := c.ledger.event(eventID); old != nil {
		return &MissionCommandResult{Seq: old.Seq, Status: c.conditionStatus(old.Seq)}, nil
	}
	if !c.owner {
		open := 0
		for _, condition := range c.ledger.openConditions() {
			if condition.question.By == missionByStand {
				open++
			}
		}
		if open >= missionMaxStandExpectations {
			return nil, errors.New("throttled")
		}
	}
	data := c.data()
	data.Text, data.Expects, data.WaitFor = text, missionExpectsCondition, &wait
	if req.Instruction != 0 {
		if basis := c.ledger.entry(req.Instruction); basis == nil || basis.Kind != missionKindInstruction {
			return nil, errors.New("instruction_not_found")
		}
		data.Ref = req.Instruction
	}
	for _, m := range missionTriggerMessages(c.item) {
		data.TriggerIDs = append(data.TriggerIDs, m.ID)
	}
	entry, err := c.append(missionKindQuestion, eventID, data)
	if err != nil {
		return nil, err
	}
	return &MissionCommandResult{Seq: entry.Seq, Status: "waiting"}, nil
}

func (c *missionChange) conditionStatus(seq int64) string {
	condition := c.ledger.condition(seq)
	switch {
	case condition == nil || condition.dropped:
		return "dismissed"
	case condition.answer != nil:
		return "answered"
	default:
		return "waiting"
	}
}

// drop 撤掉一条等待条件：Stand 只能撤自己建的，本人都能撤。
func (c *missionChange) drop(seq int64) (*MissionCommandResult, error) {
	condition := c.ledger.condition(seq)
	if condition == nil {
		return nil, errors.New("question_not_found")
	}
	if !c.owner && condition.question.By != missionByStand {
		return nil, errors.New("condition_not_own")
	}
	if condition.answer != nil {
		return nil, errors.New("already_answered")
	}
	if !condition.dropped {
		data := c.data()
		data.Ref = seq
		if _, err := c.append(missionKindDismissed, "", data); err != nil {
			return nil, err
		}
	}
	return &MissionCommandResult{Seq: seq, Status: "dismissed"}, nil
}

// answer 是 Stand 指认本轮的一条群消息回答了执行体的提问，或者让某个等待条件成立。发起人说的直接
// 生效，别人说的只能交给本人。执行体的提问还可以由它按已有的信息自己答；等待条件不行。
func (c *missionChange) answer(req MissionRecordRequest) (*MissionCommandResult, error) {
	if c.owner {
		return nil, errors.New("use satisfy")
	}
	condition := c.ledger.condition(req.Question)
	if condition == nil {
		return nil, errors.New("question_not_found")
	}
	seq, isCondition := condition.question.Seq, condition.question.Expects == missionExpectsCondition
	if req.SelfAnswer {
		if isCondition {
			return nil, errors.New("condition_self_answer")
		}
		return c.selfAnswer(condition, req)
	}
	// 同一条消息对同一个条件只算一次：重复提交返回第一次的结果，被本人撤回或否决过的也一样。
	eventID := strings.Join([]string{missionKindAnswer, c.record.ID, strconv.FormatInt(seq, 10), req.MessageID}, ":")
	if old := c.ledger.event(eventID); old != nil {
		return answerReplay(condition, old), nil
	}
	message, err := c.trigger(req.MessageID)
	if err != nil {
		return nil, err
	}
	if !condition.open() {
		return nil, errors.New("already_answered")
	}
	// 条件要先于满足它的那句话存在。
	if isCondition && (condition.question.ByRound == c.round() || slices.Contains(condition.question.TriggerIDs, message.ID)) {
		return nil, errors.New("condition_same_round")
	}
	speaker := strings.TrimSpace(message.SenderUserID)
	who := condition.question.WaitFor.Who
	if !req.Unsure && (!c.record.requesterIs(speaker) || isCondition && (who == missionWaitOwner || who == missionWaitExternal)) {
		return nil, errors.New("answer_needs_unsure")
	}
	data := c.data()
	data.Ref, data.Message = seq, missionQuote(message)
	if req.Unsure {
		data.Reason = "unsure"
	} else if data.Reason, err = c.answerNeedsOwner(speaker, []platformapi.Message{message}); err != nil {
		return nil, err
	}
	return c.answered(data, eventID)
}

// selfAnswer 是 Stand 自己答执行体的提问，要写出答的是什么。
func (c *missionChange) selfAnswer(condition *missionCondition, req MissionRecordRequest) (*MissionCommandResult, error) {
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return nil, errors.New("mission text is required")
	}
	if utf8.RuneCountInString(text) > missionNoteMaxRunes {
		return nil, errors.New("mission note is too long")
	}
	seq := condition.question.Seq
	eventID := c.eventID("self_answer", strconv.FormatInt(seq, 10), text)
	if old := c.ledger.event(eventID); old != nil {
		return answerReplay(condition, old), nil
	}
	if !condition.open() {
		return nil, errors.New("already_answered")
	}
	data := c.data()
	data.Ref, data.Text = seq, text
	if req.Unsure {
		data.Reason = "unsure"
	} else {
		var err error
		if data.Reason, err = c.answerNeedsOwner("", missionTriggerMessages(c.item)); err != nil {
			return nil, err
		}
	}
	return c.answered(data, eventID)
}

// answerNeedsOwner：本人看过才算的几种情况。speaker 为空表示 Stand 自己答的。
func (c *missionChange) answerNeedsOwner(speaker string, messages []platformapi.Message) (string, error) {
	grant, refused, err := c.grant()
	if err != nil {
		return "", err
	}
	if refused == "" && grant.AnswerBinding == answerBindingConfirm {
		return "confirm_all", nil
	}
	if refused == "" && grant.ConfirmAgentSent && agentOrUnlabelled(messages) {
		return "agent_sent", nil
	}
	if speaker == "" {
		return "", nil
	}
	waiting, err := c.missionsWaitingOn(speaker)
	if err != nil || waiting <= 1 {
		return "", err
	}
	return "several_missions_waiting", nil
}

// answered 落一条回答：不用本人看的，值守开着时还要过一次预算；没过就转给本人。
func (c *missionChange) answered(data MissionLedgerData, eventID string) (*MissionCommandResult, error) {
	kind, status := missionKindAnswer, "answered"
	data.Expects = c.ledger.entry(data.Ref).Expects
	if data.Reason == "" {
		var err error
		if data.Reason, err = c.exchange(&data); err != nil {
			return nil, err
		}
	}
	if data.Reason != "" {
		kind, status, data.Purpose = missionKindPending, "pending", missionPurposeAnswer
	}
	entry, err := c.append(kind, eventID, data)
	if err != nil {
		return nil, err
	}
	return &MissionCommandResult{Seq: entry.Seq, Status: status, Reason: data.Reason}, nil
}

func answerReplay(condition *missionCondition, old *MissionLedgerEntry) *MissionCommandResult {
	result := &MissionCommandResult{Seq: old.Seq, Reason: old.Reason}
	switch {
	case condition.answer != nil && (condition.answer.Seq == old.Seq || condition.answer.Adopted == old.Seq):
		result.Status = "answered"
	case old.Kind == missionKindAnswer:
		result.Status = "retracted"
	case slices.ContainsFunc(condition.candidates, func(p *MissionLedgerEntry) bool { return p.Seq == old.Seq }):
		result.Status = "pending"
	default:
		result.Status = "dismissed"
	}
	return result
}

// archive 结束一件事。这三种情况下 Stand 的结束只记成提议，由本人定：开着长期跟进；值守没有关着；
// 引出这一轮的话是 Agent 代发、或者没有标明，而 CC 要求这种话先经本人。
func (c *missionChange) archive(req MissionRecordRequest) (*MissionCommandResult, error) {
	if req.Reason != "" && req.Reason != "done" && req.Reason != "cancelled" {
		return nil, errors.New("invalid archive reason")
	}
	if c.record.ArchivedAt != nil {
		return nil, nil
	}
	direct := c.owner || c.record.Follow == nil && c.record.Watch == nil
	if direct && !c.owner && c.record.OriginCCID != "" {
		grant, refused, err := c.grant()
		if err != nil {
			return nil, err
		}
		direct = refused != "" || !grant.ConfirmAgentSent || !agentOrUnlabelled(missionTriggerMessages(c.item))
	}
	if direct {
		return nil, c.end(req.Reason, 0)
	}
	proposal := c.ledger.endProposal()
	if proposal == nil {
		data := c.data()
		data.Purpose, data.Reason = missionPurposeArchive, req.Reason
		if triggers := missionTriggerMessages(c.item); len(triggers) != 0 {
			data.Message = missionQuote(triggers[len(triggers)-1])
		}
		var err error
		if proposal, err = c.append(missionKindPending, c.eventID("propose_end"), data); err != nil {
			return nil, err
		}
	}
	return &MissionCommandResult{Seq: proposal.Seq, Status: "accepted", Reason: "end_proposed"}, nil
}

func (c *missionChange) end(reason string, proposal int64) error {
	c.touch()
	at := c.record.UpdatedAt
	c.record.ArchivedAt, c.record.Follow = &at, nil
	data := c.data()
	data.State, data.Reason, data.Ref = missionStateArchived, reason, proposal
	if _, err := c.append(missionKindStateChanged, "", data); err != nil {
		return err
	}
	ended := handoffDone
	if reason == handoffCancelled {
		ended = handoffCancelled
	}
	if h := openHandoff(c.handoffs); h != nil {
		return c.closeHandoff(h, ended, c.by())
	}
	return c.watchHandoffClosed(ended)
}

// reopen 不恢复长期跟进，要本人再开。
func (c *missionChange) reopen() error {
	if c.record.ArchivedAt == nil {
		return nil
	}
	c.touch()
	c.record.ArchivedAt = nil
	data := c.data()
	data.State = missionStateReopened
	_, err := c.append(missionKindStateChanged, "", data)
	return err
}

func (c *missionChange) follow(req MissionRecordRequest) (*MissionCommandResult, error) {
	if req.On == nil {
		return nil, errors.New("on is required")
	}
	if c.record.OriginCCID == "" {
		return nil, errors.New("mission_cc_required")
	}
	days := req.ReminderDays
	if days == 0 {
		days = missionDefaultReminderDays
	}
	if days < 1 || days > 365 {
		return nil, errors.New("invalid reminder days")
	}
	data, current := c.data(), c.record.Follow
	switch {
	case *req.On && (current == nil || current.ReminderDays != days):
		next := MissionFollow{Since: c.now.UTC(), ReminderDays: days}
		if current != nil {
			next.Since = current.Since
		}
		c.record.Follow = &next
		data.State, data.Follow = "on", &next
	case !*req.On && current != nil:
		c.record.Follow = nil
		data.State = "off"
	default:
		return &MissionCommandResult{Status: "unchanged"}, nil
	}
	c.touch()
	entry, err := c.append(missionKindFollowChanged, "", data)
	if err != nil {
		return nil, err
	}
	return &MissionCommandResult{Seq: entry.Seq, Status: data.State}, nil
}

func (c *missionChange) members(req MissionRecordRequest) (*MissionCommandResult, error) {
	if req.Person == nil || strings.TrimSpace(req.Person.UserID) == "" {
		return nil, errors.New("user_id_required")
	}
	person := MissionPerson{UserID: strings.TrimSpace(req.Person.UserID), Name: strings.TrimSpace(req.Person.Name)}
	existing := c.record.member(person.UserID)
	status := "added"
	switch {
	case req.Change == "add" && existing == nil:
		if len(c.record.Members) >= missionMaxMembers {
			return nil, errors.New("too_many_members")
		}
		c.record.Members = append(c.record.Members, person)
	case req.Change == "remove" && existing != nil:
		person, status = *existing, "removed"
		c.record.Members = slices.DeleteFunc(c.record.Members, func(p MissionPerson) bool { return p.UserID == person.UserID })
	case req.Change == "add" || req.Change == "remove":
		return &MissionCommandResult{Status: "unchanged"}, nil
	default:
		return nil, errors.New("invalid change")
	}
	return c.peopleChanged(status, person)
}

// requester 指明或换掉发起人。已经生效的回答不变；之后原来那个人的话按他当时的身份算。
func (c *missionChange) requester(req MissionRecordRequest) (*MissionCommandResult, error) {
	var next *MissionRequester
	switch {
	case c.source != nil:
		next = missionRequester(*c.source)
	case req.Person != nil:
		next = &MissionRequester{}
		if c.record.Requester != nil {
			*next = *c.record.Requester
		}
		next.MissionPerson = MissionPerson{UserID: strings.TrimSpace(req.Person.UserID), Name: strings.TrimSpace(req.Person.Name)}
	}
	if next == nil || next.UserID == "" {
		return nil, errors.New("user_id_required")
	}
	c.record.Requester = next
	return c.peopleChanged("requester", next.MissionPerson)
}

func (c *missionChange) peopleChanged(change string, person MissionPerson) (*MissionCommandResult, error) {
	c.touch()
	data := c.data()
	data.Change, data.Person = change, &person
	entry, err := c.append(missionKindMembersChanged, "", data)
	if err != nil {
		return nil, err
	}
	return &MissionCommandResult{Seq: entry.Seq, Status: change}, nil
}

// settle 是本人对一条待确认的裁决：采纳或否决一句候选回答、一份待确认的说明，同意或否决一条结束提议；
// 对一份结果只能「不用汇报」。
func (c *missionChange) settle(req MissionRecordRequest) (*MissionCommandResult, error) {
	adopt := req.Change == "adopt"
	if !adopt && req.Change != "dismiss" {
		return nil, errors.New("invalid change")
	}
	pending := c.ledger.entry(req.Seq)
	if pending == nil || pending.Kind != missionKindPending && (pending.Kind != missionKindResult || adopt) {
		return nil, errors.New("pending_not_found")
	}
	data := c.data()
	if pending.Kind == missionKindResult || pending.Purpose == missionPurposeInstruction {
		if c.ledger.settled(pending.Seq) {
			return nil, errors.New("pending_settled")
		}
		if adopt {
			return c.adoptInstruction(pending, req.Text)
		}
	} else if pending.Purpose == missionPurposeArchive {
		if open := c.ledger.endProposal(); open == nil || open.Seq != pending.Seq {
			return nil, errors.New("pending_settled")
		}
		if adopt {
			if err := c.end(pending.Reason, pending.Seq); err != nil {
				return nil, err
			}
			return &MissionCommandResult{Seq: c.ledger.last().Seq, Status: missionStateArchived}, nil
		}
	} else {
		condition := c.ledger.condition(pending.Ref)
		if condition == nil || !slices.ContainsFunc(condition.candidates, func(p *MissionLedgerEntry) bool { return p.Seq == req.Seq }) {
			return nil, errors.New("pending_settled")
		}
		if adopt {
			if !condition.open() {
				return nil, errors.New("already_answered")
			}
			data.Ref, data.Adopted, data.Message, data.Text = pending.Ref, pending.Seq, pending.Message, pending.Text
			data.Expects = condition.question.Expects
			entry, err := c.append(missionKindAnswer, "", data)
			if err != nil {
				return nil, err
			}
			return &MissionCommandResult{Seq: entry.Seq, Status: "answered"}, nil
		}
	}
	data.Ref = pending.Seq
	entry, err := c.append(missionKindDismissed, "", data)
	if err != nil {
		return nil, err
	}
	return &MissionCommandResult{Seq: entry.Seq, Status: "dismissed"}, nil
}

// satisfy 是本人直接点「已满足」，不用指明哪条消息；用在执行体的提问上就是本人作答，要写答的是什么。
func (c *missionChange) satisfy(req MissionRecordRequest) (*MissionCommandResult, error) {
	condition := c.ledger.condition(req.Question)
	if condition == nil {
		return nil, errors.New("question_not_found")
	}
	if !condition.open() {
		return nil, errors.New("already_answered")
	}
	data := c.data()
	data.Ref, data.Expects = req.Question, condition.question.Expects
	data.Text = truncatePromptRunes(strings.TrimSpace(req.Text), missionNoteMaxRunes)
	if data.Text == "" && condition.question.Expects == missionExpectsAnswer {
		return nil, errors.New("mission text is required")
	}
	entry, err := c.append(missionKindAnswer, "", data)
	if err != nil {
		return nil, err
	}
	return &MissionCommandResult{Seq: entry.Seq, Status: "answered"}, nil
}

// retract 撤回一条已经生效的回答，条件回到没满足。
func (c *missionChange) retract(req MissionRecordRequest) (*MissionCommandResult, error) {
	condition := c.ledger.condition(req.Question)
	if condition == nil {
		return nil, errors.New("question_not_found")
	}
	if condition.answer == nil {
		return nil, errors.New("not_answered")
	}
	data := c.data()
	data.Ref, data.Adopted = req.Question, condition.answer.Seq
	entry, err := c.append(missionKindAnswerRetracted, "", data)
	if err != nil {
		return nil, err
	}
	return &MissionCommandResult{Seq: entry.Seq, Status: "retracted"}, nil
}

// fillMissionOrigin 填来源 CC 和发起人。Stand 建的一律取自当前轮次，它自己填不了；本人建的可以指明。
// 调用方持有配置读锁。
func (e *Engine) fillMissionOrigin(r *MissionRecord, source dingconfig.SubscriptionConfig, req MissionRecordRequest, item *InboxItem, owner bool) error {
	if owner {
		if req.CCID != "" {
			b, ok := e.ccBinding(req.CCID)
			if !ok || b.rule.Source.Kind != CCSourceConversation || b.rule.Source.Ref != source.ID {
				return errors.New("cc_not_found")
			}
			r.OriginCCID, r.OriginStandID = b.rule.ID, b.rule.StandID
		}
		if req.SourceMessageID != "" {
			message, ok := e.store.StoredMessages(source.ID, []string{req.SourceMessageID})[req.SourceMessageID]
			if !ok {
				return errors.New("source_message_not_found")
			}
			r.Requester = missionRequester(message)
			r.SourceMessageIDs = appendUniqueStrings(r.SourceMessageIDs, message.ID)
		}
		return nil
	}
	if req.CCID != "" {
		return errors.New("owner_required")
	}
	if item == nil {
		return nil
	}
	r.OriginCCID, r.OriginStandID = item.CCID, item.StandID
	triggers := missionTriggerMessages(item)
	if req.SourceMessageID == "" {
		if len(triggers) == 1 {
			r.Requester = missionRequester(triggers[0])
		}
		return nil // 有几条又没指明：先空着，由本人指明，在那之前谁都不听
	}
	for _, m := range triggers {
		if m.ID == req.SourceMessageID {
			r.Requester = missionRequester(m)
			return nil
		}
	}
	return errors.New("message_not_in_round")
}

// missionsFromMessage 列出这个对话里由同一条消息建出来的其他事项，不论在哪条 CC 名下。
func (s *Store) missionsFromMessage(ctx context.Context, subID, messageID, exceptID string) ([]MissionRef, error) {
	if messageID == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, ErrStoreClosed
	}
	rows, err := s.db.db.QueryContext(ctx, `SELECT id,json_extract(data,'$.goal') FROM mission_records
 WHERE json_extract(data,'$.origin_subscription_id')=? AND json_extract(data,'$.requester.source_message_id')=? AND id<>? ORDER BY json_extract(data,'$.created_at'),id`, subID, messageID, exceptID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var refs []MissionRef
	for rows.Next() {
		var ref MissionRef
		if err := rows.Scan(&ref.ID, &ref.Goal); err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	return refs, rows.Err()
}

// conversationMissions 取这个对话名下没结束的事项，和 endedSince 之后才结束的，连同各自的台账。
func (s *Store) conversationMissions(ctx context.Context, subID string, endedSince time.Time) ([]missionWithLedger, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, ErrStoreClosed
	}
	records, err := readConversationMissions(ctx, s.db.db, subID)
	if err != nil {
		return nil, err
	}
	ended, err := readEndedMissions(ctx, s.db.db, subID, endedSince)
	if err != nil {
		return nil, err
	}
	var out []missionWithLedger
	for _, r := range append(records, ended...) {
		m, err := withLedger(ctx, s.db.db, r)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

type missionWithLedger struct {
	record   MissionRecord
	ledger   missionLedger
	handoffs []*MissionHandoff
}

func withLedger(ctx context.Context, q missionQuerier, r MissionRecord) (missionWithLedger, error) {
	m := missionWithLedger{record: r}
	var err error
	if m.ledger, err = readMissionLedger(ctx, q, r.ID); err != nil {
		return m, err
	}
	m.handoffs, err = readMissionHandoffs(ctx, q, r.ID)
	return m, err
}

func readEndedMissions(ctx context.Context, q missionQuerier, subID string, since time.Time) ([]MissionRecord, error) {
	return scanMissionRecords(q.QueryContext(ctx, `SELECT data FROM mission_records WHERE json_extract(data,'$.origin_subscription_id')=?
 AND json_extract(data,'$.archived_at')>=? ORDER BY json_extract(data,'$.archived_at') DESC,id LIMIT 5`, subID, since.UTC().Format(time.RFC3339Nano)))
}

func scanMissionRecords(rows *sql.Rows, err error) ([]MissionRecord, error) {
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var records []MissionRecord
	for rows.Next() {
		r, err := scanMissionRecord(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, r)
	}
	return records, rows.Err()
}
