package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge/dispatch"
	"github.com/alibaba/cc-stand/bridge/eventinbox"
)

func TestUIFormPreviewAndConcurrentSubmission(t *testing.T) {
	f := newStandChatFixture(t, false)
	f.engine.skipProactiveProcessingForTest = true
	form := strings.Replace(testUICreate, `"components":[`, `"components":[{"id":"preview","component":"Button","action":{"event":{"name":"preview"}}},`, 1)
	created := submitUI(t, f.server, "emit", UIEmitRequest{StandID: f.stand.ID, Summary: "选择日期",
		SubmitActions: []string{"choose"}, Message: json.RawMessage(form)}, ownerOrigin, 200)
	preview := UIActionRequest{InstanceID: created.InstanceID, OperationID: "preview", Version: 1,
		Message:   json.RawMessage(`{"version":"1.0","action":{"surfaceId":"plan","name":"preview","sourceComponentId":"preview"}}`),
		DataModel: json.RawMessage(`{"title":"预览内容"}`)}
	accepted := submitUI(t, f.server, "action", preview, ownerOrigin, 200)
	if accepted.Version != created.Version {
		t.Fatal("预览改变了题面版本，无法继续填写")
	}
	view, err := f.engine.uiView(created.InstanceID, "owner")
	if err != nil || view.Version != created.Version || view.Submission != nil || strings.Contains(string(view.Messages[0]), "预览内容") {
		t.Fatal("预览提前结束表单或污染了公共视图")
	}
	action := UIActionRequest{InstanceID: created.InstanceID, OperationID: "finish", Version: accepted.Version,
		Message: json.RawMessage(testUIChoose), DataModel: json.RawMessage(`{"title":"周三"}`)}
	raw, err := json.Marshal(action)
	if err != nil {
		t.Fatal(err)
	}
	handler := f.server.Handler()
	responses := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() {
			responses <- standAPIRequest(handler, "POST", "/api/ui/action", string(raw), ownerOrigin)
		}()
	}
	first, second := <-responses, <-responses
	requireStandAPIStatus(t, first, 200)
	requireStandAPIStatus(t, second, 200)
	if first.Body.String() != second.Body.String() || len(f.store.ListInbox()) != 2 {
		t.Fatal("重复点击没有复用同一回执或重复派发了事件")
	}
	preview.Version, preview.OperationID = accepted.Version, "again"
	submitUI(t, f.server, "action", preview, ownerOrigin, 409)
}

func TestUIFormDeclaration(t *testing.T) {
	f := newStandChatFixture(t, false)
	req := UIEmitRequest{StandID: f.stand.ID, Summary: "预约", Message: json.RawMessage(testUICreate)}
	for _, actions := range [][]string{{""}, {"choose", "choose"}, {"choose", "missing"}} {
		req.SubmitActions = actions
		submitUI(t, f.server, "emit", req, ownerOrigin, 400)
	}
	req.SubmitActions = []string{"choose"}
	req.Message = json.RawMessage(strings.Replace(testUICreate, `"sendDataModel":true`, `"sendDataModel":false`, 1))
	submitUI(t, f.server, "emit", req, ownerOrigin, 400)
	req.Message = json.RawMessage(testUICreate)
	created := submitUI(t, f.server, "emit", req, ownerOrigin, 200)
	req.Message = json.RawMessage(`{"version":"1.0","updateDataModel":{"surfaceId":"plan","value":{}}}`)
	submitUI(t, f.server, "emit", req, ownerOrigin, 400)
	action := UIActionRequest{InstanceID: created.InstanceID, Version: 1, OperationID: "click", Message: json.RawMessage(testUIChoose)}
	submitUI(t, f.server, "action", action, ownerOrigin, 400)
	action.DataModel = json.RawMessage(`{"answer":"本人"}`)
	action.Message = json.RawMessage(strings.Replace(testUIChoose, "root", "label", 1))
	submitUI(t, f.server, "action", action, ownerOrigin, 400)
}

func checkUISubmission(t *testing.T, view UISurface, answer string, version int) {
	t.Helper()
	sub := view.Submission
	if sub == nil || sub.Version != version || sub.Summary != "选择日期" || sub.Action != "choose" || sub.SubmittedAt.IsZero() ||
		len(sub.Messages) != 1 || !strings.Contains(string(sub.Messages[0]), `"title":"`+answer+`"`) ||
		strings.Contains(string(view.Messages[0]), answer) {
		t.Fatalf("答卷不完整或污染了公共视图 %+v", sub)
	}
}

func TestUIFormReceiptSurvivesUpdatesAndRestart(t *testing.T) {
	f := newStandChatFixture(t, false)
	f.engine.skipProactiveProcessingForTest = true
	// 两个按钮共用 choose，只有来源组件能区分所选日期。
	const form = `{"version":"1.0","createSurface":{"surfaceId":"plan","catalogId":"cc-stand","sendDataModel":true,
		"components":[
			{"id":"root","component":"Column","children":["note","friday","saturday"]},
			{"id":"note","component":"TextField","label":"备注","value":{"@path":"/title"}},
			{"id":"friday","component":"Button","child":"fri","action":{"event":{"name":"choose"}}},
			{"id":"fri","component":"Text","text":"周五"},
			{"id":"saturday","component":"Button","child":"sat","action":{"event":{"name":"choose"}}},
			{"id":"sat","component":"Text","text":"周六"}
		],"dataModel":{"title":""}}}`
	created := submitUI(t, f.server, "emit", UIEmitRequest{StandID: f.stand.ID, Summary: "选择日期",
		SubmitActions: []string{"choose"}, Message: json.RawMessage(form)}, ownerOrigin, 200)
	id := created.InstanceID
	call := UIEmitRequest{InstanceID: id, Version: 1, Message: json.RawMessage(`{"version":"1.0","callRendererFunction":{"functionCallId":"a","callFunction":{"@call":"viewportWidth"}}}`)}
	submitUI(t, f.server, "emit", call, ownerOrigin, 200)
	req := UIActionRequest{InstanceID: id, Version: 1, OperationID: "submit",
		Message:   json.RawMessage(`{"version":"1.0","action":{"surfaceId":"plan","name":"choose","sourceComponentId":"friday"}}`),
		DataModel: json.RawMessage(`{"title":"下午"}`)}
	submitUI(t, f.server, "action", req, ownerOrigin, 409)
	req.Version = 2
	receipt := submitUI(t, f.server, "action", req, ownerOrigin, 200)
	if receipt.Version != 2 || !receipt.Accepted || receipt.EventID == 0 {
		t.Fatalf("未按表单版本受理 %+v", receipt)
	}
	submitUI(t, f.server, "action", UIActionRequest{InstanceID: id, OperationID: "function", Version: 2,
		Message: json.RawMessage(`{"version":"1.0","rendererFunctionResponse":{"functionCallId":"a","value":320}}`)}, ownerOrigin, 409)
	update := UIEmitRequest{InstanceID: id, Version: 2, Summary: "报名已结束",
		Message: json.RawMessage(`{"version":"1.0","updateComponents":{"surfaceId":"plan","components":[
			{"id":"root","component":"Text","text":"已结束"},
			{"id":"friday","component":"Text","text":"不可选"},
			{"id":"fri","component":"Text","text":"已过期"}
		]}}`)}
	submitUI(t, f.server, "emit", update, ownerOrigin, 200)
	if deleted, _, err := f.store.EventInbox().Prune(time.Now().Add(time.Hour), time.Time{}); err != nil || deleted != 1 {
		t.Fatalf("未清理已派发事件 %d %v", deleted, err)
	}
	f.restart(t, false)
	if retry := submitUI(t, f.server, "action", req, ownerOrigin, 200); retry != receipt || len(f.store.ListInbox()) != 1 {
		t.Fatalf("重放未返回原回执 %+v", retry)
	}
	rec := standAPIRequest(f.server.Handler(), "GET", "/api/ui/surfaces?instance_id="+id, "", ownerOrigin)
	requireStandAPIStatus(t, rec, 200)
	list := decodeStandAPIResponse[struct{ Surfaces []UISurface }](t, rec)
	if len(list.Surfaces) != 1 || list.Surfaces[0].Version != 3 || list.Surfaces[0].Summary != "报名已结束" ||
		!slices.Equal(list.Surfaces[0].SubmitActions, []string{"choose"}) {
		t.Fatal("找不到最新公共展示")
	}
	checkUISubmission(t, list.Surfaces[0], "下午", 2)
	answer := list.Surfaces[0].Submission
	if !strings.Contains(rec.Body.String(), `"source_component_id":"friday"`) || !strings.Contains(string(answer.Messages[0]), `"text":"周五"`) {
		t.Fatal("未保留所选的第一个按钮及提交时的原始文案")
	}
	req.OperationID = "again"
	submitUI(t, f.server, "action", req, ownerOrigin, 409)
	submitUI(t, f.server, "emit", UIEmitRequest{InstanceID: id, Version: 3, Message: json.RawMessage(`{"version":"1.0","deleteSurface":{"surfaceId":"plan"}}`)}, ownerOrigin, 200)
	var count int
	if err := f.store.db.db.QueryRow("SELECT count(*) FROM console_ui_submissions").Scan(&count); err != nil || count != 0 {
		t.Fatalf("删除界面后还保留答卷 %d %v", count, err)
	}
}

func TestUIFormCommitConflictRollsBackEvent(t *testing.T) {
	f := newStandChatFixture(t, false)
	publish := UIEmitRequest{StandID: f.stand.ID, Summary: "排期", SubmitActions: []string{"choose"}, Message: json.RawMessage(testUICreate)}
	first := submitUI(t, f.server, "emit", publish, ownerOrigin, 200)
	old, err := f.engine.uiInstance(first.InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	submitUI(t, f.server, "emit", UIEmitRequest{InstanceID: old.InstanceID, Version: 1, Message: json.RawMessage(`{"version":"1.0","updateDataModel":{"value":{}}}`)}, ownerOrigin, 200)
	action := &uiAction{participant: "owner", submission: &UISubmission{Version: 1}, event: eventinbox.Event{Source: "ui", Kind: "interaction", Scope: old.SubscriptionID, Actor: "owner"}}
	if _, err = f.store.commitUI(old, "owner", "submit", 1, nil, action); err != uiConflict() {
		t.Fatalf("旧版提交 %v", err)
	}
	if pending, err := f.store.EventInbox().Unfinished(); err != nil || len(pending) != 0 {
		t.Fatalf("旧版提交遗留事件 %v %v", pending, err)
	}
	if u, err := f.engine.uiView(old.InstanceID, "owner"); err != nil || u.Submission != nil {
		t.Fatal("旧版提交遗留答卷")
	}
}

func TestUIFormAcceptedWhenDispatchFails(t *testing.T) {
	f := newStandChatFixture(t, false)
	f.engine.eventDispatcher().Handle("ui", "interaction", func(context.Context, eventinbox.Event) (dispatch.Outcome, error) {
		return dispatch.Outcome{}, errors.New("delivery unavailable")
	})
	first := submitUI(t, f.server, "emit", UIEmitRequest{StandID: f.stand.ID, Summary: "选择日期", SubmitActions: []string{"choose"}, Message: json.RawMessage(testUICreate)}, ownerOrigin, 200)
	req := UIActionRequest{InstanceID: first.InstanceID, Version: 1, OperationID: "pick", Message: json.RawMessage(testUIChoose), DataModel: json.RawMessage(`{"title":"周三"}`)}
	got := submitUI(t, f.server, "action", req, ownerOrigin, 200)
	if !got.Accepted || got.ItemID != "" {
		t.Fatalf("受理回执错误 %+v", got)
	}
	ev, ok, err := f.store.EventInbox().Get(got.EventID)
	if err != nil || !ok || ev.Status != eventinbox.StatusFailed {
		t.Fatalf("派发失败未记入收件箱 %v", err)
	}
	view, err := f.engine.uiView(first.InstanceID, "owner")
	if err != nil {
		t.Fatal(err)
	}
	checkUISubmission(t, *view, "周三", 1)
	if retry := submitUI(t, f.server, "action", req, ownerOrigin, 200); retry != got {
		t.Fatal("重试未复用答卷")
	}
}
