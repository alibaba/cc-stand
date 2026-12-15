package bridge

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

type batchInboxResponse struct {
	Retried   int                 `json:"retried"`
	Dismissed int                 `json:"dismissed"`
	Results   []BatchActionResult `json:"results"`
}

type seededAttempt struct {
	status    ActionDeliveryStatus
	uncertain bool
	err       string
}

// seedBlockedItem 用 NormalizeActionPlan 构造一条合法计划，并把 attempt
// 置为指定投递状态。
func seedBlockedItem(t *testing.T, engine *Engine, itemID string, status InboxStatus, attempts []seededAttempt, createdAt time.Time) {
	t.Helper()
	item := engine.store.ItemSnapshot(itemID)
	if item == nil {
		t.Fatalf("seed item %q not found", itemID)
	}
	plan, err := NormalizeActionPlan(itemID, item, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions:  []ActionRequest{{Ref: "reply", Type: ActionTypeReply, AnchorMessageID: item.Message.ID, Content: "批量恢复测试"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	engine.updateItem(itemID, func(i *InboxItem) {
		i.Status = status
		i.Error = ""
		i.ActionPlan = plan
		list := make([]ActionAttempt, 0, len(attempts))
		for _, attempt := range attempts {
			list = append(list, ActionAttempt{
				PlanID:            plan.PlanID,
				ActionID:          plan.Actions[0].ActionID,
				Type:              ActionTypeReply,
				Status:            attempt.status,
				DeliveryUncertain: attempt.uncertain,
				Error:             attempt.err,
			})
		}
		i.ActionAttempts = list
		i.CreatedAt = createdAt
	})
}

func doBatchRequest(t *testing.T, handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func batchResultByID(results []BatchActionResult) map[string]BatchActionResult {
	byID := map[string]BatchActionResult{}
	for _, result := range results {
		byID[result.ID] = result
	}
	return byID
}

func TestBatchRetryRejectsUncertainAndRetriesDefiniteFailure(t *testing.T) {
	engine, sub, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	callsPath := filepath.Join(t.TempDir(), "dws-calls.log")
	engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
		"dws_bin": fakeDWSBinRecordingCalls(t, callsPath),
	})
	handler := mustNewServer(t, "", engine.cfg, engine).Handler()

	unknownID := itemID
	sendingID := "round-sending"
	uncertainID := "round-uncertain"
	failedID := "round-failed"
	now := time.Now()
	for _, seed := range []struct {
		id       string
		attempts []seededAttempt
	}{
		{unknownID, []seededAttempt{{status: ActionDeliveryUnknown}}},
		{sendingID, []seededAttempt{{status: ActionDeliverySending}}},
		{uncertainID, []seededAttempt{{status: ActionDeliverySent, uncertain: true}}},
		{failedID, []seededAttempt{{status: ActionDeliveryFailed}}},
	} {
		if seed.id != itemID {
			clone := newRoundItem(engine.cfg.Subscriptions[0], engine.store.ItemSnapshot(itemID).Messages, nil)
			clone.ID = seed.id
			if err := engine.store.UpsertItem(clone); err != nil {
				t.Fatal(err)
			}
		}
		seedBlockedItem(t, engine, seed.id, StatusFailed, seed.attempts, now.Add(-time.Hour))
	}

	body := fmt.Sprintf(`{"ids":[%q,%q,%q,%q]}`, unknownID, sendingID, uncertainID, failedID)
	rec := doBatchRequest(t, handler, http.MethodPost, "/api/inbox/batch-retry", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp batchInboxResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Retried != 1 {
		t.Fatalf("retried=%d results=%#v", resp.Retried, resp.Results)
	}
	byID := batchResultByID(resp.Results)
	if !byID[failedID].OK {
		t.Fatalf("definite failed item was not retried: %#v", byID[failedID])
	}
	for _, rejected := range []string{unknownID, sendingID, uncertainID} {
		result := byID[rejected]
		if result.OK {
			t.Fatalf("uncertain item %q was retried: %#v", rejected, result)
		}
		if result.Reason == "" {
			t.Fatalf("rejected item %q has no reason", rejected)
		}
	}
	// fail-closed：unknown/sending/uncertain 条目的 attempt 必须原样保留。
	for _, kept := range []struct {
		id   string
		want ActionDeliveryStatus
	}{
		{unknownID, ActionDeliveryUnknown},
		{sendingID, ActionDeliverySending},
	} {
		got := engine.store.ItemSnapshot(kept.id)
		if got.Status != StatusFailed || got.ActionAttempts[0].Status != kept.want {
			t.Fatalf("item %q was mutated: %#v", kept.id, got)
		}
	}
	if got := engine.store.ItemSnapshot(uncertainID); !got.ActionAttempts[0].DeliveryUncertain || got.Status != StatusFailed {
		t.Fatalf("uncertain item was mutated: %#v", got)
	}
	// 确定失败的条目进入重放，attempt 不再是 failed 终态。
	if got := engine.store.ItemSnapshot(failedID); got.ActionAttempts[0].Status == ActionDeliveryFailed {
		t.Fatalf("failed item attempt was not reset: %#v", got)
	}
}

func TestBatchRetryRejectsInvalidRequests(t *testing.T) {
	engine, _, _ := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	handler := mustNewServer(t, "", engine.cfg, engine).Handler()

	if rec := doBatchRequest(t, handler, http.MethodPost, "/api/inbox/batch-retry", `{"ids":[]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty ids: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doBatchRequest(t, handler, http.MethodPost, "/api/inbox/batch-retry", `{"ids":["a"],"extra":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doBatchRequest(t, handler, http.MethodGet, "/api/inbox/batch-retry", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: status=%d", rec.Code)
	}
	ids := make([]string, 0, maxBatchInboxIDs+1)
	for i := 0; i <= maxBatchInboxIDs; i++ {
		ids = append(ids, fmt.Sprintf("round-%d", i))
	}
	quoted := make([]string, len(ids))
	for i, id := range ids {
		quoted[i] = fmt.Sprintf("%q", id)
	}
	if rec := doBatchRequest(t, handler, http.MethodPost, "/api/inbox/batch-retry", `{"ids":[`+strings.Join(quoted, ",")+`]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized batch: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestBatchDismissAcceptsDraftAndFailedOnly(t *testing.T) {
	engine, _, draftID := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
	handler := mustNewServer(t, "", engine.cfg, engine).Handler()

	failedID := "round-failed"
	processingID := "round-processing"
	sentID := "round-sent"
	for _, seed := range []struct {
		id     string
		status InboxStatus
	}{
		{failedID, StatusFailed},
		{processingID, StatusProcessing},
		{sentID, StatusSent},
	} {
		clone := newRoundItem(engine.cfg.Subscriptions[0], engine.store.ItemSnapshot(draftID).Messages, nil)
		clone.ID = seed.id
		if err := engine.store.UpsertItem(clone); err != nil {
			t.Fatal(err)
		}
		engine.updateItem(seed.id, func(i *InboxItem) { i.Status = seed.status })
	}
	engine.updateItem(draftID, func(i *InboxItem) { i.Status = StatusDraft })

	body := fmt.Sprintf(`{"ids":[%q,%q,%q,%q,%q]}`, draftID, failedID, processingID, sentID, "round-missing")
	rec := doBatchRequest(t, handler, http.MethodPost, "/api/inbox/batch-dismiss", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp batchInboxResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Dismissed != 2 {
		t.Fatalf("dismissed=%d results=%#v", resp.Dismissed, resp.Results)
	}
	byID := batchResultByID(resp.Results)
	for _, ok := range []string{draftID, failedID} {
		if !byID[ok].OK {
			t.Fatalf("item %q should be dismissed: %#v", ok, byID[ok])
		}
		if got := engine.store.ItemSnapshot(ok); got.Status != StatusIgnored {
			t.Fatalf("item %q status = %q", ok, got.Status)
		}
	}
	for _, rejected := range []string{processingID, sentID, "round-missing"} {
		result := byID[rejected]
		if result.OK || result.Reason == "" {
			t.Fatalf("item %q should be rejected with reason: %#v", rejected, result)
		}
	}
	if got := engine.store.ItemSnapshot(processingID); got.Status != StatusProcessing {
		t.Fatalf("processing item mutated: %#v", got)
	}
}

func TestBlockedInboxAggregatesAcrossSubscriptions(t *testing.T) {
	engine, _, failedID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	handler := mustNewServer(t, "", engine.cfg, engine).Handler()
	now := time.Now()

	unknownID := "round-unknown"
	sendingID := "round-sending"
	draftID := "round-draft"
	sentID := "round-sent"
	for _, seed := range []struct {
		id        string
		status    InboxStatus
		attempts  []seededAttempt
		createdAt time.Time
	}{
		{failedID, StatusFailed, []seededAttempt{{status: ActionDeliveryFailed}}, now.Add(-3 * time.Hour)},
		{unknownID, StatusProcessing, []seededAttempt{{status: ActionDeliveryUnknown}}, now.Add(-2 * time.Hour)},
		{sendingID, StatusProcessing, []seededAttempt{{status: ActionDeliverySending}}, now.Add(-time.Hour)},
		{draftID, StatusDraft, []seededAttempt{{status: ActionDeliveryPending}}, now.Add(-4 * time.Hour)},
		{sentID, StatusSent, []seededAttempt{{status: ActionDeliverySent}}, now.Add(-5 * time.Hour)},
	} {
		if seed.id != failedID {
			clone := newRoundItem(engine.cfg.Subscriptions[0], engine.store.ItemSnapshot(failedID).Messages, nil)
			clone.ID = seed.id
			if err := engine.store.UpsertItem(clone); err != nil {
				t.Fatal(err)
			}
		}
		seedBlockedItem(t, engine, seed.id, seed.status, seed.attempts, seed.createdAt)
	}

	rec := doBatchRequest(t, handler, http.MethodGet, "/api/inbox/blocked", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var entries []BlockedInboxEntry
	if err := json.Unmarshal(rec.Body.Bytes(), &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("entries=%#v", entries)
	}
	// 按账龄从长到短：failed(3h) > unknown(2h) > sending(1h)。
	wantOrder := []struct {
		id      string
		state   string
		suggest string
	}{
		{failedID, "failed", "retry"},
		{unknownID, "uncertain", "reconcile"},
		{sendingID, "sending", "restart"},
	}
	for i, want := range wantOrder {
		got := entries[i]
		if got.ID != want.id || got.DeliveryState != want.state || got.SuggestedAction != want.suggest {
			t.Fatalf("entry[%d]=%#v want id=%q state=%q suggest=%q", i, got, want.id, want.state, want.suggest)
		}
		if got.SubscriptionID != "sub_internal" || got.Subscription == "" {
			t.Fatalf("entry[%d] missing subscription info: %#v", i, got)
		}
	}
	if entries[0].AgeSeconds < int64((2*time.Hour + 59*time.Minute).Seconds()) {
		t.Fatalf("age not computed: %#v", entries[0])
	}

	if rec := doBatchRequest(t, handler, http.MethodPost, "/api/inbox/blocked", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST blocked: status=%d", rec.Code)
	}
}

func TestBlockedInboxShowsAttemptErrorAndUncertainPrecedence(t *testing.T) {
	engine, _, itemID := newActionPlanEngineFixture(t, dingconfig.SendPolicyAuto)
	handler := mustNewServer(t, "", engine.cfg, engine).Handler()

	engine.updateItem(itemID, func(i *InboxItem) {
		i.Status = StatusFailed
		i.Error = ""
		i.ActionPlan = &ActionPlan{ItemID: itemID, Revision: i.CurrentRevision(), PlanID: "plan-x"}
		i.ActionAttempts = []ActionAttempt{
			{ActionID: "a-1", Type: ActionTypeReply, Status: ActionDeliverySending},
			{ActionID: "a-2", Type: ActionTypeReply, Status: ActionDeliveryUnknown, Error: "dws timeout"},
		}
		i.CreatedAt = time.Now().Add(-time.Minute)
	})

	rec := doBatchRequest(t, handler, http.MethodGet, "/api/inbox/blocked", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	var entries []BlockedInboxEntry
	if err := json.Unmarshal(rec.Body.Bytes(), &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries=%#v", entries)
	}
	got := entries[0]
	// unknown 优先于 sending：必须建议 reconcile 而不是 restart。
	if got.DeliveryState != "uncertain" || got.SuggestedAction != "reconcile" {
		t.Fatalf("precedence wrong: %#v", got)
	}
	if got.Error != "dws timeout" {
		t.Fatalf("error summary = %q", got.Error)
	}
}
