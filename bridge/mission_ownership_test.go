package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/bridge/mission"
	"github.com/alibaba/cc-stand/bridge/tree"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// missionWorld 是一个群：origin 是接管 CC，side 是交给另一个 Stand 的叠加 CC。
type missionWorld struct {
	t            *testing.T
	server       *Server
	e            *Engine
	origin, side CCRule
	other        tree.Stand // 改派和接力的另一个去处
}

func newMissionWorld(t *testing.T) *missionWorld {
	t.Helper()
	s, store, ws := newCCEnsureServer(t, "", func(cfg *dingconfig.Config, _ tree.Workspace, _ *Store) {
		global := ccTestSubscription("admin", "全局助手", "group")
		global.AgentRole = dingconfig.AgentRoleGlobal
		cfg.Subscriptions = []dingconfig.SubscriptionConfig{ccTestSubscription("launch", "项目群", "group"), global}
	})
	s.engine.skipProactiveProcessingForTest = true
	w := &missionWorld{t: t, server: s, e: s.engine, origin: mustTakeoverCC(t, store, "launch")}
	review, err := ws.CreateStand("", "评审", "")
	if err != nil {
		t.Fatal(err)
	}
	if w.other, err = ws.CreateStand("", "接任", ""); err != nil {
		t.Fatal(err)
	}
	w.side = mustPutCCRule(t, store, CCRule{ID: "review", StandID: review.ID, Source: w.origin.Source, Folder: "项目"})
	s.engine.reloadCCs()
	return w
}

func missionMessage(id, userID, name, text string) platformapi.Message {
	return platformapi.Message{
		Platform: "dingtalkdws", ID: id, OpenMessageID: "open-" + id, ConversationID: "conversation-launch",
		Sender: name, SenderUserID: userID, SenderOpenID: "open-" + userID, Content: text,
		CreateTimeUnixMilli: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC).UnixMilli(),
	}
}

// round 建一轮，触发消息就是给的这几条，并把它摆成正在跑的样子。
func (w *missionWorld) round(rule CCRule, id string, messages ...platformapi.Message) missionTurnForTest {
	w.t.Helper()
	sub, _ := w.e.subscription(rule.Source.Ref)
	item := newRoundItem(sub, messages, nil)
	item.ID, item.CCID, item.StandID, item.CCStacked = id, rule.ID, rule.StandID, !rule.Takeover
	for _, m := range messages {
		item.TriggeredMessageIDs = append(item.TriggeredMessageIDs, m.ID)
	}
	if err := w.e.store.UpsertItem(item); err != nil {
		w.t.Fatal(err)
	}
	return w.running(id)
}

func (w *missionWorld) running(id string) missionTurnForTest {
	w.t.Helper()
	item := w.e.store.ItemSnapshot(id)
	key, capability := installContinuationTurn(w.t, w.e, item)
	return missionTurnForTest{w, item, key, capability}
}

// reassign 把来源 CC 交给另一个 Stand，等于控制台或全局 Agent 改派。
func (w *missionWorld) reassign(stand string) CCRule {
	w.t.Helper()
	rule := w.origin
	rule.StandID = stand
	rule = mustPutCCRule(w.t, w.e.store, rule)
	w.e.reloadCCs()
	return rule
}

func (w *missionWorld) confirm(id, stand string) (MissionRecordView, error) {
	return w.e.MissionOwnerCommand(context.Background(), "confirm-stand", id, MissionOwnerRequest{StandID: stand})
}

func (w *missionWorld) ledger(id string) []mission.Entry {
	w.t.Helper()
	entries, more, err := w.e.store.missionLedgerTail(context.Background(), id, 500)
	if err != nil || more {
		w.t.Fatalf("ledger: more=%v err=%v", more, err)
	}
	return entries
}

type missionTurnForTest struct {
	w               *missionWorld
	item            *InboxItem
	key, capability string
}

func (r missionTurnForTest) do(op string, req MissionRecordRequest) (any, error) {
	req.ProxySubscriptionID = r.key
	return r.w.e.MissionRecordCommand(context.Background(), op, req, r.capability, false)
}

func (r missionTurnForTest) start(goal, source string) MissionRecordView {
	r.w.t.Helper()
	value, err := r.do("start", MissionRecordRequest{Goal: &goal, SourceMessageID: source, RequestID: goal})
	if err != nil {
		r.w.t.Fatal(err)
	}
	return value.(MissionRecordView)
}

func (r missionTurnForTest) progress(id, text string) error {
	_, err := r.do("update", MissionRecordRequest{ID: id, Progress: &text})
	return err
}

// refused 确认这一轮改不了事项的任何一处，事项和台账都没有动。
func (r missionTurnForTest) refused(id, want string) {
	r.w.t.Helper()
	before, _ := json.Marshal(r.w.e.store.state.MissionRecords[id])
	entries := len(r.w.ledger(id))
	text := "越权"
	for _, op := range []string{"update", "archive", "reopen"} {
		req := MissionRecordRequest{ID: id}
		if op == "update" {
			req.Progress = &text
		}
		if _, err := r.do(op, req); err == nil || err.Error() != want {
			r.w.t.Fatalf("%s: %v, want %s", op, err, want)
		}
	}
	after, _ := json.Marshal(r.w.e.store.state.MissionRecords[id])
	if !bytes.Equal(before, after) || len(r.w.ledger(id)) != entries {
		r.w.t.Fatalf("a refused command changed the mission:\n%s\n%s", before, after)
	}
}

func (r missionTurnForTest) show(id string) MissionRecordDetail {
	r.w.t.Helper()
	value, err := r.do("show", MissionRecordRequest{ID: id})
	if err != nil {
		r.w.t.Fatal(err)
	}
	return value.(MissionRecordDetail)
}

// context 是这一轮开跑时 Agent 看到的那件事。
func (r missionTurnForTest) context(id string) (MissionRecordView, string) {
	r.w.t.Helper()
	sub, _ := r.w.e.subscriptionForItem(r.item)
	turn := r.w.e.missionTurnContextForSubscription(sub, r.item)
	for _, record := range turn.Records {
		if record.ID == id {
			return record, buildIncomingUserMessageWithMission(sub, r.item, turn)
		}
	}
	r.w.t.Fatalf("mission %s is missing from the turn context", id)
	return MissionRecordView{}, ""
}

func (r missionTurnForTest) listed(id string) MissionRecordView {
	r.w.t.Helper()
	value, err := r.do("list", MissionRecordRequest{})
	if err != nil {
		r.w.t.Fatal(err)
	}
	for _, record := range value.(MissionRecordViewPage).Records {
		if record.ID == id {
			return record
		}
	}
	r.w.t.Fatalf("mission %s is missing from the list", id)
	return MissionRecordView{}
}

func TestMissionTakesOwnershipFromItsRound(t *testing.T) {
	w := newMissionWorld(t)
	first := missionMessage("m1", "u-jia", "甲", "帮忙看下登录报错")
	second := missionMessage("m2", "u-yi", "乙", "顺便把导出也修了")
	turn := w.round(w.origin, "round-1", first, second)

	a, b := turn.start("登录报错", "m1"), turn.start("导出", "m2")
	for _, tc := range []struct {
		got  MissionRecordView
		want platformapi.Message
	}{{a, first}, {b, second}} {
		stored := w.e.store.state.MissionRecords[tc.got.ID]
		if stored.OriginCCID != w.origin.ID || stored.OriginStandID != w.origin.StandID {
			t.Fatalf("origin %q/%q", stored.OriginCCID, stored.OriginStandID)
		}
		r := stored.Requester
		if r == nil || r.UserID != tc.want.SenderUserID || r.SourceMessageID != tc.want.ID || r.Text != tc.want.Content || r.SentAt == "" ||
			r.Source == nil || r.Source.OpenMessageID != tc.want.OpenMessageID || r.Source.SenderOpenID != tc.want.SenderOpenID || r.Source.ConversationID != tc.want.ConversationID {
			t.Fatalf("requester %+v", r)
		}
	}
	// 定位字段和用户 ID 不给 Agent。
	if raw, _ := json.Marshal(a); strings.Contains(string(raw), "open-m1") || strings.Contains(string(raw), "u-jia") || !strings.Contains(string(raw), "甲") {
		t.Fatalf("start exposed internal fields: %s", raw)
	}
	// 合并了两条又没有指明的，发起人留空；不是本轮触发消息的，不建。
	if merged := turn.start("没指明", ""); merged.Requester != nil {
		t.Fatalf("guessed a requester: %+v", merged.Requester)
	}
	goal, count := "指到别处", len(w.e.store.state.MissionRecords)
	if _, err := turn.do("start", MissionRecordRequest{Goal: &goal, SourceMessageID: "elsewhere"}); err == nil || err.Error() != "message_not_in_round" {
		t.Fatalf("foreign source message: %v", err)
	}
	if len(w.e.store.state.MissionRecords) != count {
		t.Fatal("a refused start left a record")
	}
	// 一条消息两件事各建一条；别的 CC 命中同一条也可以建，返回里写明已有的。
	other := w.round(w.side, "round-side", first)
	if again := other.start("登录报错的回归", ""); again.Requester == nil || again.Requester.SourceMessageID != "m1" || len(again.SameSource) != 1 || again.SameSource[0].ID != a.ID {
		t.Fatalf("same source: %+v", again)
	}
	// 归属不能由 Agent 填。
	err := decodeMissionInternalJSON(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"goal":"x","origin_cc_id":"review"}`)), &MissionRecordRequest{})
	if err == nil {
		t.Fatal("an Agent could name the origin CC")
	}
}

func TestMissionWritesBelongToOriginCC(t *testing.T) {
	w := newMissionWorld(t)
	turn := w.round(w.origin, "round-1", missionMessage("m1", "u-jia", "甲", "看下登录报错"))
	record := turn.start("登录报错", "")
	if err := turn.progress(record.ID, "已定位到网关"); err != nil {
		t.Fatal(err)
	}
	if own, _ := turn.context(record.ID); own.ReadOnly || own.SummaryOnly || own.Note != "" || own.Progress != "已定位到网关" {
		t.Fatalf("origin CC context: %+v", own)
	}

	side := w.round(w.side, "round-side", missionMessage("m2", "u-yi", "乙", "登录那个怎么样了"))
	side.refused(record.ID, "mission_cc_required")
	inTurn, prompt := side.context(record.ID)
	for name, got := range map[string]MissionRecordView{"context": inTurn, "list": side.listed(record.ID)} {
		if !got.SummaryOnly || !got.ReadOnly || got.Note != missionNoteOtherCC || got.Goal != "登录报错" || got.Requester == nil || got.Requester.Name != "甲" || got.Progress != "" {
			t.Fatalf("%s: %+v", name, got)
		}
	}
	if strings.Contains(prompt, "已定位到网关") {
		t.Fatal("the summary carried the full background")
	}
	full := side.show(record.ID)
	if full.Record.SummaryOnly || !full.Record.ReadOnly || full.Record.Progress != "已定位到网关" || len(full.Ledger) != 1 || full.Ledger[0].Text != "已定位到网关" || full.Ledger[0].ByRound != "" {
		t.Fatalf("show must be complete for the same conversation: %+v", full)
	}

	// 两件事互不影响。
	mine := side.start("另一件事", "")
	if err := side.progress(mine.ID, "已回复"); err != nil {
		t.Fatal(err)
	}
	turn = w.running("round-1")
	turn.refused(mine.ID, "mission_cc_required")
	if err := turn.progress(record.ID, "已修复"); err != nil {
		t.Fatal(err)
	}
}

// 本人用 @Stand 点来源 CC，照它的普通轮次处理；点同一对话里别的 CC，只读。
func TestMissionConsoleTargetFollowsOrigin(t *testing.T) {
	w := newMissionWorld(t)
	record := w.round(w.origin, "round-1", missionMessage("m1", "u-jia", "甲", "看下登录报错")).start("登录报错", "")
	if _, err := w.e.store.MutateItem("round-1", func(i *InboxItem) { i.Status = StatusSent }); err != nil {
		t.Fatal(err)
	}
	target := func(rule CCRule) missionTurnForTest {
		item, err := w.e.targetedConsoleRound(context.Background(), "launch", consoleSubmission{
			Target: &consoleTarget{CCID: rule.ID, StandID: rule.StandID, Version: ccVersion(rule)}, Content: "登录那件事记一下：下周三前修完",
		})
		if err != nil {
			t.Fatal(err)
		}
		return w.running(item.ID)
	}
	origin := target(w.origin)
	if seen, _ := origin.context(record.ID); seen.ReadOnly || seen.SummaryOnly {
		t.Fatalf("pointed at the origin CC: %+v", seen)
	}
	if err := origin.progress(record.ID, "约定下周三前修完"); err != nil {
		t.Fatal(err)
	}
	side := target(w.side)
	if seen, _ := side.context(record.ID); !seen.ReadOnly || !seen.SummaryOnly || seen.Note != missionNoteOtherCC {
		t.Fatalf("pointed at another CC: %+v", seen)
	}
	side.refused(record.ID, "mission_cc_required")
	if got := side.show(record.ID).Record.Progress; got != "约定下周三前修完" {
		t.Fatalf("show: %q", got)
	}
}

func TestMissionStopsAfterReassignUntilOwnerConfirms(t *testing.T) {
	w := newMissionWorld(t)
	before := w.round(w.origin, "round-before", missionMessage("m1", "u-jia", "甲", "看下登录报错"))
	record := before.start("登录报错", "")
	if err := before.progress(record.ID, "已定位到网关"); err != nil {
		t.Fatal(err)
	}

	next := w.reassign(w.other.ID)
	before.refused(record.ID, "mission_stand_unconfirmed") // 改派前就在跑的那一轮
	after := w.round(next, "round-after", missionMessage("m2", "u-jia", "甲", "进展如何"))
	after.refused(record.ID, "mission_stand_unconfirmed")
	seen, prompt := after.context(record.ID)
	if !seen.SummaryOnly || !seen.ReadOnly || seen.Note != missionNoteUnconfirmed || seen.Assignment.State != mission.StateUnconfirmed || strings.Contains(prompt, "已定位到网关") {
		t.Fatalf("reassigned context: %+v", seen)
	}
	if full := after.show(record.ID); full.Record.Progress != "已定位到网关" || !full.Record.ReadOnly || full.Record.Note != missionNoteUnconfirmed {
		t.Fatalf("reassigned show: %+v", full.Record)
	}
	// 新 Stand 自己新建的事不受影响。
	if err := after.progress(after.start("新来的事", "").ID, "已记下"); err != nil {
		t.Fatal(err)
	}

	// 本人看到的是上一个 Stand，这时已经换了人。
	for _, stale := range []string{w.origin.StandID, w.side.StandID, ""} {
		if _, err := w.confirm(record.ID, stale); !errors.Is(err, mission.ErrStandChanged) {
			t.Fatalf("confirm %q: %v", stale, err)
		}
	}
	for range 2 { // 再点一次不多记
		view, err := w.confirm(record.ID, w.other.ID)
		if err != nil || view.Assignment.State != mission.StateActive || view.Assignment.ConfirmedStandID != w.other.ID {
			t.Fatalf("confirm: %+v %v", view.Assignment, err)
		}
	}
	entries := w.ledger(record.ID)
	if last := entries[len(entries)-1]; len(entries) != 2 || last.Kind != mission.KindStandConfirmed || last.StandID != w.other.ID || last.By != mission.ByOwner {
		t.Fatalf("ledger: %+v", entries)
	}
	if err := w.running("round-after").progress(record.ID, "接着跟"); err != nil {
		t.Fatal(err)
	}
	w.running("round-before").refused(record.ID, "mission_stand_unconfirmed")

	// 确认过新的之后再换回来，要重新确认；换回确认过的那个，不用。
	back := w.reassign(w.origin.StandID)
	w.round(back, "round-back", missionMessage("m3", "u-jia", "甲", "在吗")).refused(record.ID, "mission_stand_unconfirmed")
	w.reassign(w.other.ID)
	if err := w.running("round-after").progress(record.ID, "换回确认过的 Stand"); err != nil {
		t.Fatal(err)
	}
}

func TestMissionReassignBackNeedsNoConfirm(t *testing.T) {
	w := newMissionWorld(t)
	turn := w.round(w.origin, "round-1", missionMessage("m1", "u-jia", "甲", "看下登录报错"))
	record := turn.start("登录报错", "")
	w.reassign(w.other.ID)
	turn.refused(record.ID, "mission_stand_unconfirmed")
	w.reassign(w.origin.StandID)
	if err := turn.progress(record.ID, "原来的 Stand 接着跟"); err != nil {
		t.Fatal(err)
	}
	if entries := w.ledger(record.ID); len(entries) != 1 || entries[0].Kind != mission.KindFollowup {
		t.Fatalf("switching back must not leave a confirmation: %+v", entries)
	}
}

func TestMissionWithDeletedOriginCC(t *testing.T) {
	w := newMissionWorld(t)
	turn := w.round(w.side, "round-side", missionMessage("m1", "u-jia", "甲", "复核一下"))
	record := turn.start("复核", "")
	if err := w.e.store.DeleteCC(w.side.ID); err != nil {
		t.Fatal(err)
	}
	turn.refused(record.ID, "mission_cc_required")
	if _, err := w.confirm(record.ID, w.side.StandID); !errors.Is(err, mission.ErrStandChanged) {
		t.Fatalf("confirmed a deleted CC: %v", err)
	}
	// 本人照样能写、能结束。
	value, err := w.e.MissionRecordCommand(context.Background(), "archive", MissionRecordRequest{ID: record.ID, Reason: mission.ReasonCancelled}, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if view := value.(MissionRecordView); view.ArchivedAt == nil || view.Assignment.State != mission.StateCCMissing {
		t.Fatalf("owner archive: %+v", view)
	}
	entries := w.ledger(record.ID)
	if len(entries) != 1 || entries[0].State != mission.StateArchived || entries[0].Reason != mission.ReasonCancelled || entries[0].By != mission.ByOwner {
		t.Fatalf("ledger: %+v", entries)
	}
}

func (w *missionWorld) http(method, path string, body any, header map[string]string) *httptest.ResponseRecorder {
	w.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		w.t.Fatal(err)
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:8420"+path, bytes.NewReader(data))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	w.server.Handler().ServeHTTP(rec, req)
	return rec
}

// 全局 Agent 能改派，确认不了；去掉身份头也不行；只有本人能。
func TestOnlyOwnerConfirmsReassignedStand(t *testing.T) {
	w := newMissionWorld(t)
	w.server.ownerControlToken = strings.Repeat("o", 32)
	if policy, ok := checkpoint.PolicyOf(checkpoint.OpMissionStandConfirm); !ok || policy != checkpoint.OwnerOnly {
		t.Fatalf("confirming a Stand is registered as %v", policy)
	}
	record := w.round(w.origin, "round-1", missionMessage("m1", "u-jia", "甲", "看下登录报错")).start("登录报错", "")

	admin := mustTakeoverCC(t, w.e.store, "admin")
	global := w.round(admin, "round-admin", missionMessage("m9", "u-owner", "本人", "把项目群交给接任"))
	agent := map[string]string{ProxySubscriptionHeader: global.key, ProxyTurnCapabilityHeader: global.capability}
	owner := map[string]string{OwnerControlTokenHeader: w.server.ownerControlToken}

	next := w.origin
	next.StandID = w.other.ID
	if rec := w.http(http.MethodPut, "/api/cc/"+next.ID, next, agent); rec.Code != http.StatusOK {
		t.Fatalf("global Agent reassign: %d %s", rec.Code, rec.Body)
	}
	confirm := "/api/missions/" + record.ID + "/confirm-stand"
	body := map[string]string{"stand_id": w.other.ID}
	for name, header := range map[string]map[string]string{
		"global Agent": agent, "identity only": {ProxySubscriptionHeader: global.key}, "stripped headers": nil,
		"cross site": {"Origin": "https://example.invalid", "Sec-Fetch-Site": "cross-site"},
	} {
		if rec := w.http(http.MethodPost, confirm, body, header); rec.Code != http.StatusForbidden {
			t.Fatalf("%s confirmed: %d %s", name, rec.Code, rec.Body)
		}
	}
	internal := map[string]any{"proxy_subscription_id": global.key, "id": record.ID}
	if rec := w.http(http.MethodPost, "/api/internal/mission/confirm-stand", internal, agent); rec.Code < 400 {
		t.Fatalf("confirmed through the Turn API: %d", rec.Code)
	}
	if n := len(w.ledger(record.ID)); n != 0 {
		t.Fatalf("%d entries after refused confirmations", n)
	}
	if rec := w.http(http.MethodPost, confirm, map[string]string{"stand_id": w.origin.StandID}, owner); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "mission_stand_changed") {
		t.Fatalf("stale confirm: %d %s", rec.Code, rec.Body)
	}
	rec := w.http(http.MethodPost, confirm, body, owner)
	var view MissionRecordView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); rec.Code != http.StatusOK || err != nil || view.Assignment == nil || view.Assignment.State != mission.StateActive {
		t.Fatalf("owner confirm: %d %s", rec.Code, rec.Body)
	}
	if err := w.round(next, "round-after", missionMessage("m2", "u-jia", "甲", "进展")).progress(record.ID, "接着跟"); err != nil {
		t.Fatal(err)
	}
}

// 把事项用接力委托给同群的另一条 CC、委托给另一个 Stand：都拿得到完整背景、改不了，结果回来由来源 CC 记进去。
func TestMissionDelegatedByContinuation(t *testing.T) {
	for _, tc := range []struct {
		name string
		to   func(*missionWorld) ContinuationRequest
		code string
	}{
		{"同群的另一条 CC", func(w *missionWorld) ContinuationRequest { return ContinuationRequest{CCID: w.side.ID} }, "mission_cc_required"},
		{"另一个 Stand", func(w *missionWorld) ContinuationRequest { return ContinuationRequest{StandID: w.other.ID} }, "mission_origin_required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newMissionWorld(t)
			ctx := context.Background()
			origin := w.round(w.origin, "round-1", missionMessage("m1", "u-jia", "甲", "看下登录报错"))
			record := origin.start("登录报错", "")
			if err := origin.progress(record.ID, "已定位到网关"); err != nil {
				t.Fatal(err)
			}
			request := tc.to(w)
			request.ProxySubscriptionID, request.MissionID, request.Content = origin.key, record.ID, "复核网关配置"
			sent, err := w.e.SubmitContinuation(ctx, "send", request, origin.capability, false)
			if err != nil {
				t.Fatal(err)
			}
			w.e.reloadCCs()
			delegated := w.running(internalItem(t, w.e, sent.ID).ID)
			seen, prompt := delegated.context(record.ID)
			if seen.SummaryOnly || !seen.ReadOnly || seen.Progress != "已定位到网关" || seen.Note != missionNoteDelegated || !strings.Contains(prompt, "已定位到网关") || strings.Contains(prompt, missionNoteOtherCC) {
				t.Fatalf("delegated context: %+v", seen)
			}
			delegated.refused(record.ID, tc.code)
			// 受托的一方自己另建的事归它自己，照常能写。
			if err := delegated.progress(delegated.start("网关复核", "").ID, "在看"); err != nil {
				t.Fatal(err)
			}

			back, err := w.e.SubmitContinuation(ctx, "reply", ContinuationRequest{ProxySubscriptionID: delegated.key, InReplyTo: sent.ID, Content: "网关超时设成了 1 秒"}, delegated.capability, false)
			if err != nil {
				t.Fatal(err)
			}
			result := w.running(internalItem(t, w.e, back.ID).ID)
			if seen, _ := result.context(record.ID); seen.ReadOnly || result.item.CCID != w.origin.ID {
				t.Fatalf("the result round must belong to the origin CC: %+v", seen)
			}
			if err := result.progress(record.ID, "复核结论：网关超时设成了 1 秒"); err != nil {
				t.Fatal(err)
			}
			entries := w.ledger(record.ID)
			if last := entries[len(entries)-1]; last.Text != "复核结论：网关超时设成了 1 秒" || last.ByRound != result.item.ID {
				t.Fatalf("ledger: %+v", entries)
			}
		})
	}
}

// 叠加 CC 建的事，拿去问别的对话，回信由它自己的一轮接着办；它暂停了，才照旧由接管 CC 处理。
func TestMissionReplyReturnsToOriginCC(t *testing.T) {
	w := newMissionWorld(t)
	ctx := context.Background()
	w.e.pollMu.Lock()
	for i := range w.e.cfg.Subscriptions {
		w.e.cfg.Subscriptions[i].AllowCrossSubscriptionCoordination = boolPointer(true)
	}
	w.e.pollMu.Unlock()
	side := w.round(w.side, "round-side", missionMessage("m1", "u-jia", "甲", "问下那边兼容性测完没有"))
	record := side.start("核对兼容性", "")
	ask := func() string {
		sent, err := w.e.SendSubscriptionMessage(ctx, SubscriptionMessageRequest{ProxySubscriptionID: side.key, To: "admin", MissionID: record.ID, Content: "兼容性测完没有", RequestID: time.Now().String()}, side.capability, false)
		if err != nil {
			t.Fatal(err)
		}
		asked := w.running(internalItem(t, w.e, sent.ID).ID)
		back, err := w.e.SendSubscriptionMessage(ctx, SubscriptionMessageRequest{ProxySubscriptionID: asked.key, To: "launch", MissionID: record.ID, InReplyTo: sent.ID, Content: "测完了，没有问题"}, asked.capability, false)
		if err != nil {
			t.Fatal(err)
		}
		return internalItem(t, w.e, back.ID).ID
	}
	id := ask()
	if b, state, reason := w.e.beginCCRound("launch", id); state != ccRoundActive || b.rule.ID != w.side.ID {
		t.Fatalf("reply ran as %q: %v %s", b.rule.ID, state, reason)
	}
	reply := w.running(id)
	if seen, _ := reply.context(record.ID); seen.ReadOnly || seen.SummaryOnly || reply.key == "launch" {
		t.Fatalf("reply round on %q: %+v", reply.key, seen)
	}
	if err := reply.progress(record.ID, "那边测完了，没有问题"); err != nil {
		t.Fatal(err)
	}

	// 排着队 CC 才暂停：停下，记成失败给本人看，不能悄悄忽略。
	side = w.running("round-side")
	queued := ask()
	paused := w.side
	paused.State = CCStatePaused
	mustPutCCRule(t, w.e.store, paused)
	w.e.reloadCCs()
	_, state, reason := w.e.beginCCRound("launch", queued)
	if state != ccRoundBlocked {
		t.Fatalf("a paused CC ran the reply: %v", state)
	}
	w.e.blockCCRound(queued, reason)
	if item := w.e.store.ItemSnapshot(queued); item.Status != StatusFailed || item.Error == "" {
		t.Fatalf("the reply disappeared: %s %q", item.Status, item.Error)
	}
	side = w.running("round-side")
	if item := w.e.store.ItemSnapshot(ask()); item.CCID != "" || item.CCStacked {
		t.Fatalf("a paused CC took the reply: %+v", item)
	}
}

// 还在排队的叠加轮次，CC 换了 Stand 就由新的 Stand 处理，轮次上记的也是它：确认过的事写得进，新建的事归它。
func TestQueuedStackedRoundFollowsReassignedStand(t *testing.T) {
	w := newMissionWorld(t)
	record := w.round(w.side, "round-side", missionMessage("m1", "u-jia", "甲", "复核一下")).start("复核", "")
	w.round(w.side, "round-queued", missionMessage("m2", "u-jia", "甲", "复核得怎么样了"))
	rule := w.side
	rule.StandID = w.other.ID
	mustPutCCRule(t, w.e.store, rule)
	w.e.reloadCCs()
	if _, err := w.confirm(record.ID, w.other.ID); err != nil {
		t.Fatal(err)
	}
	if b, state, reason := w.e.beginCCRound("launch", "round-queued"); state != ccRoundActive || b.rule.StandID != w.other.ID {
		t.Fatalf("queued round: %v %s", state, reason)
	}
	turn := w.running("round-queued")
	if err := turn.progress(record.ID, "复核完了"); err != nil {
		t.Fatal(err)
	}
	if own := turn.start("复核里发现的另一件事", ""); own.Assignment.State != mission.StateActive || own.OriginStandID != w.other.ID {
		t.Fatalf("new mission: %+v", own.Assignment)
	}
}

// 别的对话里的参与者看得到写进记录的内容，看不到来源对话里的原话、归属和台账。
func TestMissionOutsideParticipantSeesNoConversationText(t *testing.T) {
	w := newMissionWorld(t)
	origin := w.round(w.origin, "round-1", missionMessage("m1", "u-jia", "甲", "只在群里说的原话"))
	record := origin.start("登录报错", "")
	for _, text := range []string{"第一版进展", "第二版进展"} {
		if err := origin.progress(record.ID, text); err != nil {
			t.Fatal(err)
		}
	}
	admin, _ := w.e.subscription("admin")
	if _, err := w.e.store.mutateMission(context.Background(), missionWriter{owner: true}, record.ID, func(c *missionChange) error {
		c.record.Participants = append(c.record.Participants, admin.ID)
		c.record.Endpoints[admin.ID] = missionEndpointRef(admin)
		c.dirty = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	outside := w.round(mustTakeoverCC(t, w.e.store, "admin"), "round-admin", missionMessage("m9", "u-owner", "本人", "看看"))
	seen, prompt := outside.context(record.ID)
	detail := outside.show(record.ID)
	if seen.Progress != "第二版进展" || detail.Record.Progress != "第二版进展" || len(detail.Ledger) != 0 {
		t.Fatalf("participant view: %+v %+v", seen, detail)
	}
	raw, _ := json.Marshal([]any{seen, detail})
	for _, private := range []string{"只在群里说的原话", "requester", "origin_cc_id", "assignment", "第一版进展"} {
		if strings.Contains(string(raw)+prompt, private) {
			t.Fatalf("another conversation can read %s", private)
		}
	}
	outside.refused(record.ID, "mission_origin_required")
}

// 没有来源 CC 的旧事项照旧：来源对话的轮次能写，没有归属也没有只读提示。
func TestMissionWithoutOriginCCKeepsWorking(t *testing.T) {
	w := newMissionWorld(t)
	side := w.round(w.side, "round-side", missionMessage("m1", "u-jia", "甲", "继续"))
	sub, _ := w.e.subscription("launch")
	old := &MissionRecord{ID: "mission_old", OriginSubscriptionID: sub.ID, Participants: []string{sub.ID}, Endpoints: map[string]string{sub.ID: missionEndpointRef(sub)}, Goal: "旧事项", Progress: "旧进展", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if _, err := w.e.store.createMissionRecord(context.Background(), old, 0); err != nil {
		t.Fatal(err)
	}
	if seen, _ := side.context(old.ID); seen.Assignment != nil || seen.ReadOnly || seen.SummaryOnly || seen.Note != "" || seen.Progress != "旧进展" {
		t.Fatalf("old mission context: %+v", seen)
	}
	if err := side.progress(old.ID, "新进展"); err != nil {
		t.Fatal(err)
	}
	entries := w.ledger(old.ID)
	if len(entries) != 2 || entries[0].Text != "旧进展" || !entries[0].Baseline || entries[1].Text != "新进展" {
		t.Fatalf("the overwritten progress is gone: %+v", entries)
	}
	if _, err := side.do("archive", MissionRecordRequest{ID: old.ID, Reason: mission.ReasonDone}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.confirm(old.ID, w.side.StandID); !errors.Is(err, mission.ErrStandChanged) {
		t.Fatalf("an old mission has nothing to confirm: %v", err)
	}
}

// 改派之后，旧草稿还能不能批准发出，看那一轮有没有固定目标：按触发范围、关键词起的照样可以，
// 点名和语义匹配起的（记着 CC 版本）不行。事项停不停住不改变这一点。
func TestDraftsAfterReassign(t *testing.T) {
	w := newMissionWorld(t)
	plain := w.round(w.origin, "round-plain", missionMessage("m1", "u-jia", "甲", "看下登录报错")).item
	pinned := w.round(w.origin, "round-pinned", missionMessage("m2", "u-jia", "甲", "再看一眼")).item
	pinned.CCVersion = ccVersion(w.origin)
	for _, item := range []*InboxItem{plain, pinned} {
		if err := w.e.checkCCActions(item, true, ActionTypeReply); err != nil {
			t.Fatalf("%s before reassign: %v", item.ID, err)
		}
	}
	w.reassign(w.other.ID)
	if err := w.e.checkCCActions(plain, true, ActionTypeReply); err != nil {
		t.Fatalf("a plain draft can no longer be approved: %v", err)
	}
	if err := w.e.checkCCActions(pinned, true, ActionTypeReply); err == nil {
		t.Fatal("a pinned draft moved to the new stand")
	}
}
