package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/mission"
	platformapi "github.com/alibaba/cc-stand/platform"
)

const (
	missionSourceMaxRunes  = 2000 // 抄进事项的来源消息
	missionTitleMaxRunes   = 200  // 摘要里的标题
	missionLedgerShown     = 50   // mission show 带的最近几条经过
	missionLedgerTextRunes = 2000 // 其中每条正文的长度
	missionRecentTextRunes = 300  // 清单和轮次上下文里每条跟进记录的长度
)

// MissionRequester 是任务的发起人和来源消息。建事项时抄下：消息历史会被本人清理，事项可能活得更久。
type MissionRequester struct {
	UserID          string                     `json:"user_id,omitempty"`
	Name            string                     `json:"name,omitempty"`
	SourceMessageID string                     `json:"source_message_id,omitempty"`
	SentAt          string                     `json:"sent_at,omitempty"`
	AgentSent       platformapi.AgentSentState `json:"agent_sent,omitempty"`
	Text            string                     `json:"text,omitempty"`
	// Source 是以后 @ 和引用这条消息要用的定位字段，和行动方案冻结的 MessageTargets 是同一组；不对外。
	Source *platformapi.Message `json:"source,omitempty"`
}

func newMissionRequester(m platformapi.Message) *MissionRequester {
	sentAt := m.CreateTime
	if m.CreateTimeUnixMilli > 0 {
		sentAt = time.UnixMilli(m.CreateTimeUnixMilli).Format(time.RFC3339)
	}
	return &MissionRequester{
		UserID: strings.TrimSpace(m.SenderUserID), Name: m.Sender, SourceMessageID: m.ID, SentAt: sentAt,
		AgentSent: m.AgentSent, Text: truncatePromptRunes(m.Content, missionSourceMaxRunes),
		Source: &platformapi.Message{
			ID: m.ID, Platform: m.Platform, Profile: m.Profile, OpenMessageID: m.OpenMessageID,
			ConversationID: m.ConversationID, Sender: m.Sender, SenderUserID: m.SenderUserID,
			SenderOpenID: m.SenderOpenID, IsSelf: m.IsSelf,
		},
	}
}

// quote 是抄进台账的那一份，不带定位字段。
func (r *MissionRequester) quote() *mission.Quote {
	return &mission.Quote{
		MessageID: r.SourceMessageID, UserID: r.UserID, Name: r.Name, SentAt: r.SentAt,
		AgentSent: string(r.AgentSent), Self: r.Source != nil && r.Source.IsSelf, Text: r.Text,
	}
}

// missionTriggers 是这一轮的触发消息；上下文里别的消息和历史消息都不算。
func missionTriggers(item *InboxItem) []platformapi.Message {
	var triggers []platformapi.Message
	if item != nil {
		for _, m := range item.AllMessages() {
			if m.ID != "" && slices.Contains(item.TriggeredMessageIDs, m.ID) {
				triggers = append(triggers, m)
			}
		}
	}
	return triggers
}

func missionTrigger(item *InboxItem, messageID string) (*MissionRequester, error) {
	for _, m := range missionTriggers(item) {
		if m.ID == messageID {
			return newMissionRequester(m), nil
		}
	}
	return nil, errors.New("message_not_in_round")
}

// fillMissionOrigin 从建事项的那一轮取归属和发起人，Agent 不能自己填。指明的来源消息必须是本轮的触发消息；
// 没有指明时，只有一条触发消息才取它，合并了多条的留空，不替 Agent 猜。
func fillMissionOrigin(r *MissionRecord, item *InboxItem, sourceMessageID string) (err error) {
	if item != nil {
		r.OriginCCID, r.OriginStandID = item.CCID, item.StandID
	}
	if sourceMessageID != "" {
		r.Requester, err = missionTrigger(item, sourceMessageID)
		return err
	}
	if triggers := missionTriggers(item); len(triggers) == 1 {
		r.Requester = newMissionRequester(triggers[0])
	}
	return nil
}

// MissionRecordView 是事项给读者看的样子：记录本身，加上按归属和读者现算的几项，都不落库。
type MissionRecordView struct {
	MissionRecord
	// Assignment 是来源 CC 此刻的归属；没有来源 CC 的旧事项没有这一项。
	Assignment *MissionAssignment `json:"assignment,omitempty"`
	// Work 是这件事此刻的样子：状态、在等什么、停住的原因、对方最近的原话。
	Work *mission.Work `json:"work,omitempty"`
	// SummaryOnly 表示只给了标题、状态和发起人，全文用 mission show 查。
	SummaryOnly bool   `json:"summary_only,omitempty"`
	ReadOnly    bool   `json:"read_only,omitempty"`
	Note        string `json:"note,omitempty"`
	// SameSource 只在 start 的返回里有：同一条消息在本对话里已经建过的其他事项。
	SameSource []MissionRef `json:"same_source_missions,omitempty"`
}

type MissionAssignment struct {
	State            mission.State `json:"state"`
	StandID          string        `json:"stand_id,omitempty"` // 来源 CC 现在交给的 Stand，确认时原样带回
	ConfirmedStandID string        `json:"confirmed_stand_id,omitempty"`
}

type MissionRef struct {
	ID   string `json:"id"`
	Goal string `json:"goal"`
}

type MissionRecordViewPage struct {
	Records    []MissionRecordView `json:"records"`
	NextOffset *int                `json:"next_offset,omitempty"`
}

const (
	missionNoteDelegated   = "这件事委托给你办，背景都在这里。这条记录由来源 CC 维护，你改不了；结果用接力回传，由它记进来。"
	missionNoteOtherCC     = "这件事由本对话里的另一条 CC 负责，你只能读。需要全文时用 mission show。"
	missionNoteUnconfirmed = "已改派，等本人确认由你接着跟。确认之前只能读，不要替它答复或承诺；需要全文时用 mission show。"
)

// missionReader 指明是谁在看：本人，或者某个对话里的一轮。
type missionReader struct {
	owner bool
	subID string
	item  *InboxItem
}

// delegated 表示这一轮是被接力委托来办这件事的。
func (reader missionReader) delegated(r MissionRecord) bool {
	return reader.item != nil && reader.item.Continuation != nil && reader.item.Continuation.MissionID == r.ID
}

// outside 表示读者只是别的对话里的参与者。它看得到明确写进记录的内容和内部往来；来源对话里的原话和
// 台账不给，加了归属也不多共享。
func (reader missionReader) outside(r MissionRecord) bool {
	return !reader.owner && reader.subID != r.OriginSubscriptionID && !reader.delegated(r)
}

// view 按读者决定给多少。同一对话里别的 CC 和还没确认的 Stand 只给摘要，full 时给全；被接力委托来办
// 这件事的那一轮总是给全。没有来源 CC 的旧事项照原来的给。最近的跟进记录只放在不带台账的那一份里。
func (reader missionReader) view(r MissionRecord, owner mission.Owner, work mission.Work, full bool) MissionRecordView {
	v := MissionRecordView{MissionRecord: publicMissionRecord(r)}
	if state := owner.State(); state != mission.StateNone {
		v.Assignment = &MissionAssignment{State: state, StandID: owner.Current, ConfirmedStandID: owner.ConfirmedStand()}
	}
	if reader.owner {
		work.Recent = nil
		v.Work = &work
		return v
	}
	if reader.outside(r) {
		v.OriginCCID, v.OriginStandID, v.Requester, v.Assignment = "", "", nil, nil
		v.Follow, v.Members, v.Brief = nil, nil, nil
		return v
	}
	// 用户 ID、轮次 ID 和平台的 Agent 代发标识不给 Agent。
	if v.Requester != nil {
		v.Requester.UserID, v.Requester.AgentSent = "", ""
	}
	for i := range v.Members {
		v.Members[i].UserID = ""
	}
	if v.Brief != nil {
		v.Brief.ByRound = ""
	}
	work = work.ForAgent()
	if full {
		work.Recent = nil
	}
	for i := range work.Recent {
		work.Recent[i].Text = truncatePromptRunes(work.Recent[i].Text, missionRecentTextRunes)
	}
	v.Work = &work
	if owner.CCID == "" {
		return v
	}
	var cc, stand string
	if reader.item != nil {
		cc, stand = reader.item.CCID, reader.item.StandID
	}
	delegated, err := reader.delegated(r), owner.CheckWrite(cc, stand)
	switch {
	case err == nil:
		return v
	case errors.Is(err, mission.ErrStandUnconfirmed):
		v.Note = missionNoteUnconfirmed
	case delegated:
		v.Note = missionNoteDelegated
	default:
		v.Note = missionNoteOtherCC
	}
	v.ReadOnly = true
	if !full && !delegated {
		v.SummaryOnly = true
		v.Goal = truncatePromptRunes(v.Goal, missionTitleMaxRunes)
		v.Context, v.Progress, v.SourceMessageIDs, v.Participants = "", "", nil, nil
		v.Follow, v.Members, v.Brief, v.Work = nil, nil, nil, &mission.Work{Status: work.Status}
	}
	return v
}

func (e *Engine) missionView(ctx context.Context, reader missionReader, r MissionRecord, full bool) (MissionRecordView, error) {
	owner, work, err := e.store.missionWork(ctx, &r)
	if err != nil {
		return MissionRecordView{}, err
	}
	return reader.view(r, owner, work, full), nil
}

// missionLedgerView 取最近的经过给读者看。
func (e *Engine) missionLedgerView(ctx context.Context, reader missionReader, r MissionRecord) ([]mission.Entry, bool, error) {
	if reader.outside(r) {
		return []mission.Entry{}, false, nil
	}
	entries, more, err := e.store.missionLedgerTail(ctx, r.ID, missionLedgerShown)
	for i := range entries {
		entries[i].Text = truncatePromptRunes(entries[i].Text, missionLedgerTextRunes)
		if !reader.owner {
			entries[i] = entries[i].ForAgent()
		}
	}
	return entries, more, err
}

// missionsFromMessage 列出同一条来源消息在这个对话里建过的其他事项。
func (s *Store) missionsFromMessage(ctx context.Context, r *MissionRecord) ([]MissionRef, error) {
	if r.Requester == nil || r.Requester.SourceMessageID == "" {
		return nil, nil
	}
	db, unlock, err := s.lockDB()
	if err != nil {
		return nil, err
	}
	defer unlock()
	rows, err := db.db.QueryContext(ctx, `SELECT data FROM mission_records WHERE json_extract(data,'$.origin_subscription_id')=?
 AND json_extract(data,'$.requester.source_message_id')=? AND id<>? ORDER BY json_extract(data,'$.created_at'),id`,
		r.OriginSubscriptionID, r.Requester.SourceMessageID, r.ID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var refs []MissionRef
	for rows.Next() {
		var data []byte
		var other MissionRecord
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &other); err != nil {
			return nil, err
		}
		refs = append(refs, MissionRef{ID: other.ID, Goal: truncatePromptRunes(other.Goal, missionTitleMaxRunes)})
	}
	return refs, rows.Err()
}

// clean 过一遍带进轮次输入的文字：它们都来自这一轮之外。
func (v *MissionRecordView) clean(clean func(string) string) {
	v.Goal, v.Context, v.Progress = clean(v.Goal), clean(v.Context), clean(v.Progress)
	if v.Requester != nil {
		requester := *v.Requester
		requester.Name, requester.Text = clean(requester.Name), clean(requester.Text)
		v.Requester = &requester
	}
	v.Members = slices.Clone(v.Members)
	for i := range v.Members {
		v.Members[i].Name = clean(v.Members[i].Name)
	}
	if v.Brief != nil {
		brief := *v.Brief
		brief.Agreed, brief.Blocked, brief.Next = clean(brief.Agreed), clean(brief.Blocked), clean(brief.Next)
		v.Brief = &brief
	}
	if v.Work == nil {
		return
	}
	work := *v.Work
	work.Waiting = slices.Clone(work.Waiting)
	for i := range work.Waiting {
		work.Waiting[i].Name, work.Waiting[i].Text = clean(work.Waiting[i].Name), clean(work.Waiting[i].Text)
	}
	if work.Feedback != nil {
		feedback := *work.Feedback
		feedback.Message.Name, feedback.Message.Text = clean(feedback.Message.Name), clean(feedback.Message.Text)
		work.Feedback = &feedback
	}
	work.Recent = slices.Clone(work.Recent)
	for i := range work.Recent {
		work.Recent[i].Text = clean(work.Recent[i].Text)
	}
	v.Work = &work
}
