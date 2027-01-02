package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

func recordCommand(t *testing.T, e *Engine, sub, cap, op string, req MissionRecordRequest) any {
	t.Helper()
	req.ProxySubscriptionID = sub
	value, err := e.MissionRecordCommand(context.Background(), op, req, cap, false)
	if err != nil {
		t.Fatal(op, err)
	}
	return value
}
func startRecord(t *testing.T, e *Engine, sub, cap string) MissionRecord {
	t.Helper()
	return recordCommand(t, e, sub, cap, "start", MissionRecordRequest{Goal: stringPointer("核对发布条件"), Context: stringPointer("仅共享的背景"), RequestID: "launch"}).(MissionRecordView).MissionRecord
}
func sendRecordMessage(t *testing.T, e *Engine, sub, cap, to, mission, body string) SubscriptionMessage {
	t.Helper()
	m, err := e.SendSubscriptionMessage(context.Background(), SubscriptionMessageRequest{ProxySubscriptionID: sub, To: to, MissionID: mission, Content: body}, cap, false)
	if err != nil {
		t.Fatal(err)
	}
	return m
}
func internalItem(t *testing.T, e *Engine, message string) *InboxItem {
	t.Helper()
	for _, item := range e.store.ListInbox() {
		if item.SubscriptionMessage != nil && item.SubscriptionMessage.ID == message {
			return item
		}
	}
	t.Fatal("missing internal message", message)
	return nil
}

func TestMissionRecordMultipleParticipantsAndSharedBoundary(t *testing.T) {
	e, a, b, c, origin := newMissionFlowTestEngine(t)
	capA := installMissionTestTurn(t, e, a.ID, origin)
	r := startRecord(t, e, a.ID, capA)
	if len(e.store.ListInbox()) != 1 {
		t.Fatal("creating a record started work")
	}
	ab := sendRecordMessage(t, e, a.ID, capA, b.ID, r.ID, "请 B 确认，并可向 D 核实")
	sendRecordMessage(t, e, a.ID, capA, c.ID, r.ID, "请 C 确认")
	capB := installMissionTestTurn(t, e, b.ID, internalItem(t, e, ab.ID).ID)
	d := c
	d.ID = "mission-d"
	d.Source.Target = "d-user"
	d.Name = "D"
	e.cfg.Subscriptions = append(e.cfg.Subscriptions, d)
	sendRecordMessage(t, e, b.ID, capB, d.ID, r.ID, "请 D 核实")
	for _, id := range []string{a.ID, b.ID, c.ID, d.ID} {
		page, err := e.store.MissionRecords(context.Background(), id, "participating", false, 0, 10)
		if err != nil || len(page.Records) != 1 || page.Records[0].ID != r.ID {
			t.Fatalf("participant %s: %#v %v", id, page, err)
		}
	}
	detail := recordCommand(t, e, b.ID, capB, "show", MissionRecordRequest{ID: r.ID}).(MissionRecordDetail)
	if len(detail.Record.Participants) != 4 || len(detail.Messages) != 3 {
		t.Fatalf("shared record/history: %#v", detail)
	}
	raw, _ := json.Marshal(detail)
	for _, private := range []string{origin, "source_endpoint", "target_endpoint", "endpoints", "request_hash", "origin_item_id", "两个看板口径不一致"} {
		if strings.Contains(string(raw), private) {
			t.Fatalf("shared view leaked %s", private)
		}
	}
	if _, err := e.MissionRecordCommand(context.Background(), "update", MissionRecordRequest{ProxySubscriptionID: b.ID, ID: r.ID, Progress: stringPointer("越权覆盖")}, capB, false); err == nil {
		t.Fatal("participant overwrote origin summary")
	}
	if _, err := e.MissionRecordCommand(context.Background(), "show", MissionRecordRequest{ProxySubscriptionID: c.ID, ID: r.ID}, capB, false); err == nil {
		t.Fatal("forged source accepted")
	}
	// Sharing a record never publishes the recipient's unrelated private chat.
	e.store.AppendMessages(b.ID, []platformapi.Message{{ID: "unrelated", Content: "PRIVATE-B-CHAT"}})
	detail = recordCommand(t, e, b.ID, capB, "show", MissionRecordRequest{ID: r.ID}).(MissionRecordDetail)
	raw, _ = json.Marshal(detail)
	if strings.Contains(string(raw), "PRIVATE-B-CHAT") {
		t.Fatal("unrelated chat leaked")
	}
	if len(e.store.state.MissionRecords) != 1 {
		t.Fatal("record copied per recipient")
	}
}

func TestSubscriptionMessageAtomicParticipantsAndIdempotency(t *testing.T) {
	e, a, b, _, origin := newMissionFlowTestEngine(t)
	cap := installMissionTestTurn(t, e, a.ID, origin)
	r := startRecord(t, e, a.ID, cap)
	req := SubscriptionMessageRequest{ProxySubscriptionID: a.ID, To: b.ID, MissionID: r.ID, Content: "一次请求", RequestID: "same"}
	// Abort the inbox write after the transaction has updated the record.
	if _, err := e.store.db.db.Exec("CREATE TRIGGER reject_internal BEFORE INSERT ON inbox WHEN json_extract(NEW.data,'$.subscription_message') IS NOT NULL BEGIN SELECT RAISE(ABORT,'test rollback'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SendSubscriptionMessage(context.Background(), req, cap, false); err == nil {
		t.Fatal("expected inbox write failure")
	}
	record, err := e.store.MissionRecord(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(record.Participants) != 1 || len(e.store.ListInbox()) != 1 || len(e.store.state.MissionRecords[r.ID].Participants) != 1 {
		t.Fatal("partial participant commit")
	}
	if _, err := e.store.db.db.Exec("DROP TRIGGER reject_internal"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	ids := make(chan string, 12)
	errs := make(chan error, 12)
	for n := 0; n < 12; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, err := e.SendSubscriptionMessage(context.Background(), req, cap, false)
			ids <- m.ID
			errs <- err
		}()
	}
	wg.Wait()
	close(ids)
	close(errs)
	first := ""
	for id := range ids {
		if first == "" {
			first = id
		}
		if id != first {
			t.Fatal("duplicate message")
		}
	}
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(e.store.ListInbox()) != 2 {
		t.Fatal("repeat request created multiple rounds")
	}
	req.Content = "不同正文"
	if _, err := e.SendSubscriptionMessage(context.Background(), req, cap, false); err == nil || err.Error() != "request_id_conflict" {
		t.Fatalf("conflict=%v", err)
	}
	// Full-state saves, startup recovery and disk lookups preserve the envelope.
	if err := e.store.Save(); err != nil {
		t.Fatal(err)
	}
	dir := e.store.dataDir
	if err := e.store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if len(reopened.state.MissionRecords[r.ID].Participants) != 2 {
		t.Fatal("full save lost participants")
	}
	recovered := NewEngine(e.cfg, reopened)
	recovered.skipProactiveProcessingForTest = true
	recovered.RecoverStaleRounds(context.Background())
	m := internalItem(t, recovered, first)
	if m.Status != StatusQueued {
		t.Fatalf("recovery status %s", m.Status)
	}
	if len(reopened.ListInbox()) != 2 {
		t.Fatal("recovery duplicated message")
	}
}

func TestMissionRecordAccessPermissionsAndReplyBinding(t *testing.T) {
	e, a, b, c, origin := newMissionFlowTestEngine(t)
	cap := installMissionTestTurn(t, e, a.ID, origin)
	r := startRecord(t, e, a.ID, cap)
	off := false
	e.cfg.Subscriptions[0].AllowCrossSubscriptionCoordination = &off
	req := SubscriptionMessageRequest{ProxySubscriptionID: a.ID, To: b.ID, MissionID: r.ID, Content: "不能发送"}
	if _, err := e.SendSubscriptionMessage(context.Background(), req, cap, false); err == nil {
		t.Fatal("disabled initiator accepted")
	}
	on := true
	e.cfg.Subscriptions[0].AllowCrossSubscriptionCoordination = &on
	ab := sendRecordMessage(t, e, a.ID, cap, b.ID, r.ID, "待确认")
	capB := installMissionTestTurn(t, e, b.ID, internalItem(t, e, ab.ID).ID)
	reply := SubscriptionMessageRequest{ProxySubscriptionID: b.ID, To: c.ID, MissionID: r.ID, Content: "反馈", InReplyTo: ab.ID}
	if _, err := e.SendSubscriptionMessage(context.Background(), reply, capB, false); err == nil {
		t.Fatal("reply addressed to unrelated subscription")
	}
	reply.To = a.ID
	if _, err := e.SendSubscriptionMessage(context.Background(), reply, capB, false); err != nil {
		t.Fatal(err)
	}
	orphan := newRoundItem(c, []platformapi.Message{{ID: "c-origin", Content: "unrelated"}}, nil)
	if err := e.store.UpsertItem(orphan); err != nil {
		t.Fatal(err)
	}
	capC := installMissionTestTurn(t, e, c.ID, orphan.ID)
	if _, err := e.SendSubscriptionMessage(context.Background(), SubscriptionMessageRequest{ProxySubscriptionID: c.ID, To: a.ID, MissionID: r.ID, Content: "冒用事项"}, capC, false); err == nil {
		t.Fatal("nonparticipant acquired access")
	}
	if _, err := e.MissionRecordCommand(context.Background(), "show", MissionRecordRequest{ProxySubscriptionID: c.ID, ID: r.ID}, capC, false); err == nil {
		t.Fatal("nonparticipant read record")
	}
	// Changing the endpoint under the same ID must not inherit old access.
	e.cfg.Subscriptions[1].Source.Profile = "different-corp"
	if _, err := e.MissionRecordCommand(context.Background(), "show", MissionRecordRequest{ProxySubscriptionID: b.ID, ID: r.ID}, capB, false); err == nil {
		t.Fatal("replacement route inherited access")
	}
	e.pollMu.RLock()
	err := e.subscriptionMessagePolicy(internalItem(t, e, ab.ID))
	e.pollMu.RUnlock()
	if err == nil {
		t.Fatal("queued message followed changed endpoint")
	}
}

func TestMissionRecordArchiveIgnoreInterruptAndPrompt(t *testing.T) {
	e, a, b, _, origin := newMissionFlowTestEngine(t)
	cap := installMissionTestTurn(t, e, a.ID, origin)
	r := startRecord(t, e, a.ID, cap)
	m := sendRecordMessage(t, e, a.ID, cap, b.ID, r.ID, "请核实")
	item := internalItem(t, e, m.ID)
	recordCommand(t, e, a.ID, cap, "update", MissionRecordRequest{ID: r.ID, Progress: stringPointer("等待 B；尚未发送外部消息")})
	recordCommand(t, e, a.ID, cap, "archive", MissionRecordRequest{ID: r.ID})
	if e.store.ItemSnapshot(item.ID).Status != StatusQueued {
		t.Fatal("archive changed message execution")
	}
	active := recordCommand(t, e, a.ID, cap, "list", MissionRecordRequest{}).(MissionRecordViewPage)
	if len(active.Records) != 0 {
		t.Fatal("archive remained in default context")
	}
	mc := e.missionTurnContext(b.ID, item)
	if len(mc.Records) != 1 || mc.Records[0].ID != r.ID {
		t.Fatal("current message lost archived context")
	}
	prompt := buildIncomingUserMessageWithMission(b, item, mc)
	input, err := parseProxyTurnInput(prompt)
	if err != nil {
		t.Fatal(err)
	}
	if input.InternalMessage == nil || input.InternalMessage.From != a.ID || len(input.ConversationMessages.Messages) != 0 {
		t.Fatal("internal message impersonated chat")
	}
	if err := e.InterruptItem(item.ID); err != nil {
		t.Fatal(err)
	}
	if !e.store.ItemSnapshot(item.ID).UserInterrupted {
		t.Fatal("interrupt not durable")
	}
	if err := e.IgnoreContext(context.Background(), item.ID); err != nil {
		t.Fatal(err)
	}
	if e.store.ItemSnapshot(item.ID).Status != StatusIgnored {
		t.Fatal("Mission message cannot be ignored")
	}
	record, err := e.store.MissionRecord(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if record.Progress != "等待 B；尚未发送外部消息" {
		t.Fatal("message state rewrote business summary")
	}
}

func TestMissionRecordStaleTurnAndMigrationRollback(t *testing.T) {
	e, a, b, _, origin := newMissionFlowTestEngine(t)
	cap := installMissionTestTurn(t, e, a.ID, origin)
	r := startRecord(t, e, a.ID, cap)
	sendRecordMessage(t, e, a.ID, cap, b.ID, r.ID, "持久化")
	if _, err := e.store.MutateItem(origin, func(i *InboxItem) { i.Revision++ }); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SendSubscriptionMessage(context.Background(), SubscriptionMessageRequest{ProxySubscriptionID: a.ID, To: b.ID, Content: "过期"}, cap, false); err == nil {
		t.Fatal("stale Turn wrote message")
	}
	before := e.store.subscriptionMigrationSnapshot()
	e.store.SetFaultPersist(func() error { return errors.New("persist failed") })
	if _, err := e.store.MigrateSubscriptionID(b.ID, "renamed"); err == nil {
		t.Fatal("migration failure missing")
	}
	e.store.SetFaultPersist(nil)
	current, _ := e.store.MissionRecord(context.Background(), r.ID)
	if !containsMissionString(current.Participants, b.ID) {
		t.Fatal("failed migration changed record")
	}
	if _, err := e.store.MigrateSubscriptionID(b.ID, "renamed"); err != nil {
		t.Fatal(err)
	}
	current, _ = e.store.MissionRecord(context.Background(), r.ID)
	if !containsMissionString(current.Participants, "renamed") {
		t.Fatal("migration skipped record")
	}
	if err := e.store.restoreSubscriptionMigrationSnapshot(before); err != nil {
		t.Fatal(err)
	}
	current, _ = e.store.MissionRecord(context.Background(), r.ID)
	if !containsMissionString(current.Participants, b.ID) {
		t.Fatal("rollback omitted records")
	}
}

func TestOnlyMissionRecordsPersistAcrossReopen(t *testing.T) {
	e, a, b, _, origin := newMissionFlowTestEngine(t)
	capA := installMissionTestTurn(t, e, a.ID, origin)
	record := startRecord(t, e, a.ID, capA)
	m := sendRecordMessage(t, e, a.ID, capA, b.ID, record.ID, "核对发布")
	var obsolete int
	if err := e.store.db.db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name IN ('missions','mission_link_index')").Scan(&obsolete); err != nil || obsolete != 0 {
		t.Fatalf("unexpected workflow storage: %d %v", obsolete, err)
	}
	if err := e.store.Save(); err != nil {
		t.Fatal(err)
	}
	dir := e.store.dataDir
	if err := e.store.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.MissionRecord(context.Background(), record.ID)
	if err != nil || len(got.Participants) != 2 || got.Goal != record.Goal {
		t.Fatalf("current record lost: %v", err)
	}
	items, _, err := s.subscriptionMessages(context.Background(), record.ID, "", 0, 2)
	if err != nil || len(items) != 1 || items[0].ID != m.ID {
		t.Fatalf("current message lost: %v", err)
	}
}

func TestMissionPromptBoundedAndCurrentRecordFirst(t *testing.T) {
	e, a, b, _, origin := newMissionFlowTestEngine(t)
	cap := installMissionTestTurn(t, e, a.ID, origin)
	r := startRecord(t, e, a.ID, cap)
	m := sendRecordMessage(t, e, a.ID, cap, b.ID, r.ID, "当前事项")
	for n := 0; n < 12; n++ {
		recordCommand(t, e, a.ID, cap, "start", MissionRecordRequest{Goal: stringPointer(strings.Repeat("长", 2000)), RequestID: fmt.Sprint(n)})
	}
	mc := e.missionTurnContext(a.ID, internalItem(t, e, m.ID))
	if !mc.Truncated || len(mc.Records) > 9 || mc.Records[0].ID != r.ID {
		t.Fatal("unbounded or missing current context")
	}
	for _, r := range mc.Records {
		if len([]rune(r.Goal)) > 1250 {
			t.Fatal("unbounded goal")
		}
	}
}

func TestSubscriptionMessageApprovalAndUnknownAreNotReplayed(t *testing.T) {
	e, a, b, _, origin := newMissionFlowTestEngine(t)
	cap := installMissionTestTurn(t, e, a.ID, origin)
	e.cfg.Subscriptions[1].SetAllowExtendedSend(false)
	m := sendRecordMessage(t, e, a.ID, cap, b.ID, "", "请询问联系人")
	item := internalItem(t, e, m.ID)
	request := ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{{Ref: "reply", Type: ActionTypeReply, Content: "请确认发布条件"}}}
	result, err := e.SubmitActionPlan(context.Background(), item.ID, request, ActionPlanAuthorization{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "plan_rejected" {
		t.Fatalf("proactive permission bypass: %#v", result)
	}
	e.cfg.Subscriptions[1].AllowExtendedSend = true
	e.cfg.Subscriptions[1].SendPolicy = dingconfig.SendPolicyApproval
	result, err = e.SubmitActionPlan(context.Background(), item.ID, request, ActionPlanAuthorization{})
	if err != nil || result.Status != "draft_created" {
		t.Fatalf("approval=%#v %v", result, err)
	}
	draft := e.store.ItemSnapshot(item.ID)
	if len(draft.ActionAttempts) != 1 || draft.ActionAttempts[0].Status != ActionDeliveryPending {
		t.Fatal("draft triggered a write")
	}
	e.cfg.Subscriptions[0].AllowCrossSubscriptionCoordination = stringBoolPointer(false)
	if _, _, blocked, err := e.claimActionForDelivery(item.ID, draft.ActionAttempts[0].ActionID); err != nil || !blocked {
		t.Fatal("revocation did not block pending action", err)
	}
	e.cfg.Subscriptions[0].AllowCrossSubscriptionCoordination = stringBoolPointer(true)
	if _, err := e.store.MutateItem(item.ID, func(i *InboxItem) { i.Status = StatusProcessing; i.ActionAttempts[0].Status = ActionDeliverySending }); err != nil {
		t.Fatal(err)
	}
	e.RecoverStaleRounds(context.Background())
	unknown := e.store.ItemSnapshot(item.ID)
	if unknown.ActionAttempts[0].Status != ActionDeliveryUnknown {
		t.Fatal("restart lost sending uncertainty")
	}
	if err := e.ExecuteActionPlan(context.Background(), item.ID); err == nil {
		t.Fatal("unknown action was replayed")
	}
}

func TestSubscriptionMessageHTTPRequiresTurnIdentity(t *testing.T) {
	e, a, b, _, origin := newMissionFlowTestEngine(t)
	cap := installMissionTestTurn(t, e, a.ID, origin)
	server := &Server{engine: e, config: e.cfg, clients: map[chan sseMessage]bool{}}
	for _, tc := range []struct {
		header string
		want   int
	}{{"", 403}, {b.ID, 403}, {a.ID, 200}} {
		body, _ := json.Marshal(MissionRecordRequest{ProxySubscriptionID: a.ID, Goal: stringPointer("HTTP shared record")})
		req := httptest.NewRequest("POST", "/api/internal/mission/start", bytes.NewReader(body))
		req.Header.Set(ProxyTurnCapabilityHeader, cap)
		req.Header.Set(ProxySubscriptionHeader, tc.header)
		rr := httptest.NewRecorder()
		server.Handler().ServeHTTP(rr, req)
		if rr.Code != tc.want {
			t.Fatalf("source=%s status=%d want=%d body=%s", tc.header, rr.Code, tc.want, rr.Body.String())
		}
	}
	if len(e.store.state.MissionRecords) != 1 || len(e.store.ListInbox()) != 1 {
		t.Fatal("unauthorized request wrote state or start sent messages")
	}
}

func stringBoolPointer(v bool) *bool { return &v }
