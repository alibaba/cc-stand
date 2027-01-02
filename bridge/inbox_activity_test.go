package bridge

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/alibaba/cc-stand/dingconfig"
)

func TestInboxActivityExcerptBoundary(t *testing.T) {
	exact := strings.Repeat("字", 120)
	if activityExcerpt(" "+exact+" ") != exact || activityExcerpt(exact+"尾") != strings.Repeat("字", 119)+"…" {
		t.Fatal("only excerpts longer than the limit should be truncated")
	}
}

func TestInboxActivityExcerptsAndVisibility(t *testing.T) {
	engine, _, id := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
	handler := mustNewServer(t, "", engine.cfg, engine).Handler()
	original := strings.Repeat("汉字∑", 150) + "private-tail"
	seedBlockedItem(t, engine, id, StatusFailed, []seededAttempt{{status: ActionDeliveryUnknown}}, time.Now())
	engine.updateItem(id, func(i *InboxItem) {
		i.Message.Content = original
		i.ReplyDraft = original
		i.Events = []EventRecord{{Content: "never-in-an-activity-response"}}
		i.StandID = "operator"
		i.CCID = "rule"
		i.TriggeredMessageIDs = []string{"trigger1", "trigger2"}
	})
	item := engine.store.ItemSnapshot(id)
	for _, other := range []string{"stand-chat", "memory-init-secret", "inactive", "orphan-talk", "history"} {
		clone := newRoundItem(engine.cfg.Subscriptions[0], item.Messages, nil)
		clone.ID = other
		clone.Status = StatusIgnored
		clone.CreatedAt = time.Now().Add(-7 * 24 * time.Hour)
		clone.UpdatedAt = clone.CreatedAt
		switch other {
		case "stand-chat":
			clone.ChatSession = "stand-only"
		case "inactive":
			clone.SubscriptionID = "not-configured"
		case "orphan-talk":
			clone.TalkID = "orphan"
		}
		if err := engine.store.UpsertItem(clone); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := engine.store.EvictTerminalInbox(time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, ok := engine.store.inboxSummaries["history"]; !ok {
		t.Fatal("fixture did not evict history")
	}
	list := func(suffix string) []inboxActivity {
		t.Helper()
		rec := doBatchRequest(t, handler, http.MethodGet, "/api/inbox?view=activity"+suffix, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
		for _, unexpected := range []string{"private-tail", "never-in-an-activity-response", `"events"`, `"action_plan"`, `"action_attempts"`} {
			if strings.Contains(rec.Body.String(), unexpected) {
				t.Fatalf("exposed %q", unexpected)
			}
		}
		var rows []inboxActivity
		if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	got := list("")
	if len(got) != 2 || got[0].ID != id || got[1].ID != "history" {
		t.Fatalf("unexpected active/archived mix: %#v", got)
	}
	r := got[0]
	if r.DeliveryState != "uncertain" || r.CanDismiss || r.PlanID != item.ActionPlan.PlanID || r.StandID != "operator" || len(r.TriggeredMessageIDs) != 2 {
		t.Fatalf("bad projection: %#v", r)
	}
	if utf8.RuneCountInString(r.Preview) != 120 || r.Preview != r.Message.Content {
		t.Fatal("preview is not a bounded unicode excerpt")
	}
	if len(list("&subscription_id=other")) != 0 || len(list("&include_system=1")) != 3 || list("&sort=asc")[0].ID != "history" {
		t.Fatal("filter/sort mismatch")
	}
	if _, ok := engine.store.inboxSummaries["history"]; !ok {
		t.Fatal("list rehydrated history")
	}
	full := doBatchRequest(t, handler, http.MethodGet, "/api/inbox/"+id, "")
	if full.Code != http.StatusOK || !strings.Contains(full.Body.String(), "private-tail") || !strings.Contains(full.Body.String(), "never-in-an-activity-response") {
		t.Fatal("lost complete detail")
	}
}

func TestBatchDismissProtectsUnsettledDeliveryAndStandChat(t *testing.T) {
	engine, _, id := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
	for _, tc := range []struct {
		name    string
		attempt ActionAttempt
		chat    string
	}{
		{"sending", ActionAttempt{Status: ActionDeliverySending}, ""},
		{"unknown", ActionAttempt{Status: ActionDeliveryUnknown}, ""},
		{"uncertain", ActionAttempt{Status: ActionDeliveryFailed, DeliveryUncertain: true}, ""},
		{"recalling", ActionAttempt{Status: ActionDeliverySent, RecallStatus: ActionDeliveryRecalling}, ""},
		{"stand-chat", ActionAttempt{Status: ActionDeliveryFailed}, "independent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine.updateItem(id, func(i *InboxItem) {
				i.Status = StatusFailed
				i.ChatSession = tc.chat
				i.ActionAttempts = []ActionAttempt{tc.attempt}
			})
			if res := engine.DismissInboxItems(t.Context(), []string{id, id}); len(res) != 1 || res[0].OK || res[0].Reason == "" {
				t.Fatalf("unsafe batch result: %#v", res)
			}
			if got := engine.DismissAllContext(t.Context(), ""); got != 0 {
				t.Fatalf("dismiss-all cleared %d", got)
			}
			if tc.chat == "" && engine.IgnoreContext(t.Context(), id) == nil {
				t.Fatal("single ignore allowed an unsettled attempt")
			}
			if engine.store.ItemSnapshot(id).Status != StatusFailed {
				t.Fatal("protected item changed")
			}
		})
	}
}
