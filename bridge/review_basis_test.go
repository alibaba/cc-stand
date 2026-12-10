package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func TestReviewBasisJSONAndLegacyIdentity(t *testing.T) {
	base := `{"revision":1,"actions":[{"ref":"reply","type":"reply","content":"客户正文"%s}]}`
	var legacyHash string
	for _, field := range []string{"", `,"review_basis":null`, `,"review_basis":""`, `,"review_basis":" \n\t "`} {
		var req ActionPlanRequest
		if err := json.Unmarshal([]byte(fmt.Sprintf(base, field)), &req); err != nil {
			t.Fatal(err)
		}
		hash, err := CanonicalActionPlanHash(req)
		if err != nil {
			t.Fatal(err)
		}
		if legacyHash == "" {
			legacyHash = hash
		}
		if hash != legacyHash {
			t.Fatal("empty basis changed legacy hash")
		}
		plan, err := NormalizeActionPlan("item", nil, req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(plan)
		if strings.Contains(string(raw), "review_basis") {
			t.Fatal("empty field persisted")
		}
	}
	for _, raw := range []string{`123`, `true`, `[]`, `{}`, `"\ud800"`, `"\udc00"`, `"\ud800a"`, `"\ud800\u0041"`, "\"\xff\"", `"` + strings.Repeat("a", MaxReviewBasisChars+1) + `"`} {
		var req ActionPlanRequest
		if err := json.Unmarshal([]byte(fmt.Sprintf(base, `,"review_basis":`+raw)), &req); err == nil {
			t.Fatalf("accepted invalid basis %.60q", raw)
		}
	}
	for _, raw := range []string{`"合法中文🌏�"`, `"\ufffd"`, `"\ud83c\udf0f"`, `"\\ud800"`, `"` + strings.Repeat("a", MaxReviewBasisChars) + `"`} {
		var req ActionPlanRequest
		if err := json.Unmarshal([]byte(fmt.Sprintf(base, `,"review_basis":`+raw)), &req); err != nil {
			t.Fatalf("valid basis %.30q: %v", raw, err)
		}
	}
	req := ActionPlanRequest{Actions: []ActionRequest{{Ref: "a", Type: ActionTypeReact, Emoji: "赞", ReviewBasis: "internal"}}}
	if _, err := NormalizeActionPlan("item", nil, req); err == nil {
		t.Fatal("nonreply basis accepted")
	}
	req.Actions[0] = ActionRequest{Ref: "a", Type: ActionTypeReply, Content: "same", ReviewBasis: "  original \n"}
	plan, err := NormalizeActionPlan("item", nil, req)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Actions[0].ReviewBasis != "original" {
		t.Fatal("basis not normalized for persistence")
	}
	a := plan.Actions[0]
	b := a
	b.ReviewBasis = "changed"
	if actionPayloadHash(a) == actionPayloadHash(b) {
		t.Fatal("complete payload identity lost basis")
	}
	if externalActionPayloadHash(a) != externalActionPayloadHash(b) {
		t.Fatal("basis changed external identity")
	}
	clone := cloneActionPlan(plan)
	if clone.Actions[0].ActionID != a.ActionID || clone.Actions[0].ReviewBasis != a.ReviewBasis {
		t.Fatal("clone lost embedded action fields")
	}
}

func TestReviewBasisCharacterLimit(t *testing.T) {
	for _, tc := range []struct {
		name, unit string
	}{
		{"ascii", "a"},
		{"chinese", "中"},
		{"emoji", "🌏"},
		{"combining", "e\u0301"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := strings.Repeat(tc.unit, MaxReviewBasisChars/len([]rune(tc.unit)))
			for _, suffix := range []string{"", "a"} {
				input := " \n" + value + suffix + "\t "
				got, err := NormalizeReviewBasis(input)
				if suffix == "" {
					if err != nil || string(got) != value {
						t.Fatalf("1000 characters after trimming: got %d bytes, err %v", len(got), err)
					}
				} else if err == nil {
					t.Fatal("accepted 1001 characters")
				}
				raw, err := json.Marshal(input)
				if err != nil {
					t.Fatal(err)
				}
				var decoded ReviewBasis
				err = json.Unmarshal(raw, &decoded)
				if suffix == "" && (err != nil || string(decoded) != value) || suffix != "" && err == nil {
					t.Fatalf("JSON character limit mismatch: err %v", err)
				}
			}
		})
	}
}

func TestReviewBasisInternalAPIs(t *testing.T) {
	for _, endpoint := range []string{"reply", "act"} {
		for _, tc := range []struct {
			raw   string
			valid bool
		}{
			{`"INTERNAL：日志\\n合成来源"`, true},
			{`null`, true},
			{`"  "`, true},
			{`42`, false},
			{`"\ud800"`, false},
			{`"` + strings.Repeat("a", MaxReviewBasisChars+1) + `"`, false},
			{`"` + strings.Repeat("中", MaxReviewBasisChars) + `"`, true},
			{`"` + strings.Repeat("🌏", MaxReviewBasisChars+1) + `"`, false},
			{"\"\xff\"", false},
		} {
			raw := tc.raw
			t.Run(endpoint+"/"+fmt.Sprint(len(raw))+raw[:min(len(raw), 12)], func(t *testing.T) {
				engine, _, id := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
				server := mustNewServer(t, "", engine.cfg, engine)
				body := fmt.Sprintf(`{"item_id":%q,"content":"CUSTOMER","review_basis":%s}`, id, raw)
				if endpoint == "act" {
					body = fmt.Sprintf(`{"item_id":%q,"revision":1,"actions":[{"ref":"a","type":"reply","content":"CUSTOMER","review_basis":%s}]}`, id, raw)
				}
				rec := httptest.NewRecorder()
				server.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/internal/"+endpoint, strings.NewReader(body)))
				got := engine.store.ItemSnapshot(id)
				if !tc.valid {
					if rec.Code != 400 || got.ActionPlan != nil || len(got.ActionAttempts) != 0 {
						t.Fatalf("invalid request had effects: status=%d plan=%v", rec.Code, got.ActionPlan)
					}
					return
				}
				if rec.Code != 200 || got.ActionPlan == nil {
					t.Fatalf("response %d %s", rec.Code, rec.Body.String())
				}
				var expected string
				if err := json.Unmarshal([]byte(raw), &expected); err != nil {
					t.Fatal(err)
				}
				basis := ReviewBasis(strings.TrimSpace(expected))
				if got.ActionPlan.Actions[0].ReviewBasis != basis || got.ReplyDraft != "CUSTOMER" {
					t.Fatal("basis/body mixed")
				}
				// Read-only UI projection must work without an events feed.
				rec = httptest.NewRecorder()
				server.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/inbox/"+id+"?include_events=false", nil))
				if rec.Code != 200 {
					t.Fatalf("read API %d %s", rec.Code, rec.Body.String())
				}
				if basis != "" && !strings.Contains(rec.Body.String(), "review_basis") {
					t.Fatal("read projection dropped basis")
				}
			})
		}
	}
}

func TestReviewBasisPolicySendsOnlyCustomerContent(t *testing.T) {
	for _, policy := range []string{dingconfig.SendPolicyApproval, dingconfig.SendPolicyAuto, dingconfig.SendPolicyAlways} {
		for _, force := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/draft=%v", policy, force), func(t *testing.T) {
				engine, sub, id := newActionPlanEngineFixture(t, policy)
				textPath := filepath.Join(t.TempDir(), "text")
				argsPath := filepath.Join(t.TempDir(), "args")
				engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{"dws_bin": fakeDWSBinCapturingTextAndArgs(t, textPath, argsPath)})
				req := ActionPlanRequest{Revision: 1, ForceDraft: force, Actions: []ActionRequest{{Ref: "a", Type: ActionTypeReply, Content: "CUSTOMER", ReviewBasis: "INTERNAL_DO_NOT_SEND"}}}
				result, err := engine.SubmitActionPlan(context.Background(), id, req, ActionPlanAuthorization{})
				if err != nil {
					t.Fatal(err)
				}
				draft := policy == dingconfig.SendPolicyApproval || force && policy != dingconfig.SendPolicyAlways
				if draft {
					if result.Status != "draft_created" {
						t.Fatalf("result %v", result)
					}
					if _, err := os.Stat(textPath); !os.IsNotExist(err) {
						t.Fatal("sent before approval")
					}
					replay, err := engine.SubmitActionPlan(context.Background(), id, req, ActionPlanAuthorization{})
					if err != nil || replay.Status != "draft_created" {
						t.Fatalf("replay %v %v", replay, err)
					}
					req.Actions[0].ReviewBasis = "CHANGED_INTERNAL"
					rejected, err := engine.SubmitActionPlan(context.Background(), id, req, ActionPlanAuthorization{})
					if err != nil {
						t.Fatal(err)
					}
					if rejected.Status != "plan_rejected" {
						t.Fatalf("changed basis replaced committed draft: %v", rejected)
					}
					got := engine.store.ItemSnapshot(id)
					planID, err := engine.ReplacePendingActionPlanReply(context.Background(), id, got.ActionPlan.PlanID, got.ActionPlan.Actions[0].ActionID, "CUSTOMER_EDITED")
					if err != nil {
						t.Fatal(err)
					}
					if engine.store.ItemSnapshot(id).ActionPlan.Actions[0].ReviewBasis != "INTERNAL_DO_NOT_SEND" {
						t.Fatal("edit replaced basis")
					}
					if err := engine.ApproveExpected(context.Background(), id, planID); err != nil {
						t.Fatal(err)
					}
				} else if result.Status != "sent" {
					t.Fatalf("result %v", result)
				}
				data, err := os.ReadFile(textPath)
				if err != nil {
					t.Fatal(err)
				}
				want := "CUSTOMER"
				if draft {
					want = "CUSTOMER_EDITED"
				}
				if string(data) != want {
					t.Fatalf("outbound = %q", data)
				}
				args, _ := os.ReadFile(argsPath)
				if strings.Contains(string(args), "INTERNAL") {
					t.Fatal("basis leaked to transport")
				}
			})
		}
	}
}

func TestReviewBasisContinuationDoesNotResend(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after ReviewBasis
	}{
		{"unchanged", "INTERNAL FIRST", "INTERNAL FIRST"},
		{"add", "", "FINAL_INTERNAL_BASIS"},
		{"replace", "INTERNAL FIRST", "FINAL_INTERNAL_BASIS"},
		{"clear", "INTERNAL FIRST", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, _, id, calls := newContinuedTurnTestEngine(t)
			req := ActionPlanRequest{Revision: 1, ContinueTurn: true, Actions: []ActionRequest{{Ref: "a", Type: ActionTypeReply, Content: "CUSTOMER", ReviewBasis: tc.before}}}
			if result, err := engine.SubmitActionPlan(context.Background(), id, req, ActionPlanAuthorization{}); err != nil || result.Status != "sent" {
				t.Fatalf("continuation: %v %v", result, err)
			}
			before := engine.store.ItemSnapshot(id)
			req.ContinueTurn = false
			req.Actions[0].ReviewBasis = tc.after
			auth := ActionPlanAuthorization{ReplaceContinuedPlan: true}
			if result, err := engine.SubmitActionPlan(context.Background(), id, req, auth); err != nil || result.Status != "sent" {
				t.Fatalf("final: %v %v", result, err)
			}
			check := func() {
				t.Helper()
				item := engine.store.ItemSnapshot(id)
				if item.Status != StatusSent || item.ActionPlan == nil || item.ActionPlan.Actions[0].ReviewBasis != tc.before || len(item.ActionPlanHistory) != 0 {
					t.Fatal("same-body final replaced the sent reply or its basis")
				}
				oldPlan, _ := json.Marshal(before.ActionPlan)
				oldAttempts, _ := json.Marshal(before.ActionAttempts)
				currentPlan, _ := json.Marshal(item.ActionPlan)
				currentAttempts, _ := json.Marshal(item.ActionAttempts)
				if string(oldPlan) != string(currentPlan) || string(oldAttempts) != string(currentAttempts) {
					t.Fatal("original delivery identity or facts changed")
				}
				if item.SentAt == nil || before.ActionAttempts[0].SentAt == nil || !item.SentAt.Equal(*before.ActionAttempts[0].SentAt) {
					t.Fatal("original sent time changed")
				}
				if item.ReplyDraft != "CUSTOMER" || sentMessageCount(t, calls) != 1 {
					t.Fatal("body changed or reply resent")
				}
			}
			check()
			if result, err := engine.SubmitActionPlan(context.Background(), id, req, auth); err != nil || result.Status != "already_sent" {
				t.Fatalf("replay: %v %v", result, err)
			}
			check()
			dir := engine.store.dataDir
			if err := engine.store.Close(); err != nil {
				t.Fatal(err)
			}
			var err error
			engine.store, err = NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer engine.store.Close()
			if recovered := engine.RecoverStaleRounds(context.Background()); recovered != 0 {
				t.Fatalf("terminal final was reopened: %d", recovered)
			}
			check()
			if result, err := engine.SubmitActionPlan(context.Background(), id, req, auth); err != nil || result.Status != "already_sent" {
				t.Fatalf("restart replay: %v %v", result, err)
			}
			check()
			data, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "INTERNAL") {
				t.Fatal("basis leaked")
			}
		})
	}
}

func TestReviewBasisNewReplyUsesNewBasis(t *testing.T) {
	e, _, id, calls := newContinuedTurnTestEngine(t)
	req := ActionPlanRequest{Revision: 1, ContinueTurn: true, Actions: []ActionRequest{{Ref: "reply", Type: ActionTypeReply, Content: "PROGRESS", ReviewBasis: "FIRST_BASIS"}}}
	if _, err := e.SubmitActionPlan(context.Background(), id, req, ActionPlanAuthorization{}); err != nil {
		t.Fatal(err)
	}
	req.ContinueTurn = false
	req.Actions[0].Content = "FINAL_REPLY"
	req.Actions[0].ReviewBasis = "NEW_BASIS"
	if result, err := e.SubmitActionPlan(context.Background(), id, req, ActionPlanAuthorization{ReplaceContinuedPlan: true}); err != nil || result.Status != "sent" {
		t.Fatalf("new reply: %v %v", result, err)
	}
	item := e.store.ItemSnapshot(id)
	if item.ActionPlan.Actions[0].ReviewBasis != "NEW_BASIS" || len(item.ActionPlanHistory) != 1 || item.ActionPlanHistory[0].Plan.Actions[0].ReviewBasis != "FIRST_BASIS" || sentMessageCount(t, calls) != 2 {
		t.Fatal("new reply must have its own basis and preserve the earlier reply")
	}
}

func TestReviewBasisMessageBindingAfterFinalBasis(t *testing.T) {
	for _, change := range []bool{false, true} {
		t.Run(fmt.Sprint(change), func(t *testing.T) {
			e, sub, id, _ := reviewBasisFinishSameReply(t, change, false, time.Second)
			item := e.store.ItemSnapshot(id)
			e.bindOutboundMessage(sub, platformapi.Message{
				OpenMessageID: "bound-message", ConversationID: "synthetic-conversation", IsSelf: true,
				Content: formatOutboundContent(sub, item.Message, "CUSTOMER", nil, e.aiDisclosureFor(sub).text), CreateTimeUnixMilli: item.ActionAttempts[0].SentAt.UnixMilli(),
			})
			if e.store.ItemSnapshot(id).ActionAttempts[0].RemoteMessageID != "bound-message" {
				t.Fatal("original sent reply no longer binds its message ID")
			}
		})
	}
}

func TestReviewBasisStoreRestartAndHistory(t *testing.T) {
	engine, _, id := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
	req := ActionPlanRequest{Revision: 1, Actions: []ActionRequest{{Ref: "a", Type: ActionTypeReply, Content: "CUSTOMER_A", ReviewBasis: "INTERNAL_A"}, {Ref: "b", Type: ActionTypeReply, Content: "CUSTOMER_B", ReviewBasis: "INTERNAL_B"}}}
	if _, err := engine.SubmitActionPlan(context.Background(), id, req, ActionPlanAuthorization{}); err != nil {
		t.Fatal(err)
	}
	before := engine.store.ItemSnapshot(id)
	if _, err := engine.ReplacePendingActionPlanReply(context.Background(), id, before.ActionPlan.PlanID, before.ActionPlan.Actions[0].ActionID, "EDITED"); err != nil {
		t.Fatal(err)
	}
	item := engine.store.ItemSnapshot(id)
	// Save a terminal item old enough to force archive loading on restart.
	item.Status = StatusSent
	item.UpdatedAt = time.Now().Add(-48 * time.Hour)
	item.CreatedAt = item.UpdatedAt
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = NewStore(dir, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	got := store.ItemSnapshot(id)
	if got == nil || got.ActionPlan == nil {
		t.Fatal("restart lost plan")
	}
	if got.ActionPlan.Actions[0].ReviewBasis != "INTERNAL_A" || got.ActionPlan.Actions[1].ReviewBasis != "INTERNAL_B" || got.ActionPlanHistory[0].Plan.Actions[0].ReviewBasis != "INTERNAL_A" {
		t.Fatal("restart/history lost per-reply basis")
	}
}

func TestReviewBasisPromptContract(t *testing.T) {
	prompt := buildSystemMessage(dingconfig.SubscriptionConfig{ID: "synthetic", SendPolicy: dingconfig.SendPolicyApproval}, "/tmp/proxy", "")
	for _, want := range []string{"review_basis", "--review-basis", "不随回复发送", "1000 字符（Unicode 码点）", "stdin/content"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestReviewBasisActExample(t *testing.T) {
	prompt := buildSystemMessage(dingconfig.SubscriptionConfig{ID: "synthetic", SendPolicy: dingconfig.SendPolicyApproval}, "/tmp/proxy", "")
	var req ActionPlanRequest
	// Validate the example actually emitted in the prompt, without sharing a
	// production constant or pinning its explanatory wording.
	for i := range prompt {
		if prompt[i] != '{' {
			continue
		}
		var candidate ActionPlanRequest
		if err := json.NewDecoder(strings.NewReader(prompt[i:])).Decode(&candidate); err == nil && len(candidate.Actions) == 1 && candidate.Actions[0].ReviewBasis != "" {
			req = candidate
			break
		}
	}
	if len(req.Actions) != 1 || req.Actions[0].Type != ActionTypeReply || req.Actions[0].Content == "" || req.Actions[0].ReviewBasis == "" {
		t.Fatal("example must submit separate body and basis")
	}
	if _, err := NormalizeReviewBasis(string(req.Actions[0].ReviewBasis)); err != nil {
		t.Fatal(err)
	}
	// The JSON is stdin data, never an arbitrary string split into shell args.
	req.Actions[0].ReviewBasis = "已读日志：expected='prod west' actual=\"test\"。"
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, goos := range []string{"linux", "windows"} {
		t.Run(goos, func(t *testing.T) {
			example := actStdinExample(goos, "cc-stand", "", string(body))
			if goos == "windows" {
				if !strings.Contains(example, "$actArgs = @('act', '-stdin')") {
					t.Fatal("basis must not be split into shell arguments")
				}
				prefix := "  Set-Content -LiteralPath $actFile -Value '"
				suffix := "' -Encoding UTF8 -NoNewline"
				var recovered string
				for _, line := range strings.Split(example, "\n") {
					if strings.HasPrefix(line, prefix) && strings.HasSuffix(line, suffix) {
						recovered = strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(line, prefix), suffix), "''", "'")
					}
				}
				if recovered != string(body) {
					t.Fatal("PowerShell literal changed JSON stdin")
				}
			} else if !strings.Contains(example, "act -stdin\n"+string(body)+"\nEOF") {
				t.Fatal("POSIX JSON stdin changed")
			}
		})
	}
}

func TestReviewBasisSharedScenarios(t *testing.T) {
	data, err := os.ReadFile("testdata/proxy_scenarios/review_basis.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version   string
		Scenarios []struct {
			Name    string
			Message string
			Actions []ActionRequest
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Version != "review-basis-v1" || len(fixture.Scenarios) != 5 {
		t.Fatal("unexpected fixture version")
	}
	for _, scenario := range fixture.Scenarios {
		t.Run(scenario.Name, func(t *testing.T) {
			engine, _, id := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
			engine.updateItem(id, func(item *InboxItem) { item.Message.Content = scenario.Message; item.Messages = nil })
			result, err := engine.SubmitActionPlan(context.Background(), id, ActionPlanRequest{Revision: 1, Actions: scenario.Actions}, ActionPlanAuthorization{})
			if err != nil || result.Status != "draft_created" {
				t.Fatalf("result=%v err=%v", result, err)
			}
			got := engine.store.ItemSnapshot(id)
			if len(got.ActionPlan.Actions) != len(scenario.Actions) {
				t.Fatal("lost per-reply actions")
			}
			for i, a := range scenario.Actions {
				if got.ActionPlan.Actions[i].ReviewBasis != a.ReviewBasis || got.ActionPlan.Actions[i].Content != a.Content {
					t.Fatal("scenario basis/body mixed")
				}
			}
		})
	}
}

func TestReviewBasisStaleAndUnknownFieldsHaveNoEffects(t *testing.T) {
	for _, bodyTemplate := range []string{
		`{"item_id":%q,"revision":999,"actions":[{"ref":"a","type":"reply","content":"CUSTOMER","review_basis":"INTERNAL"}]}`,
		`{"item_id":%q,"revision":1,"actions":[{"ref":"a","type":"reply","content":"CUSTOMER","review_basis":"INTERNAL","unknown":1}]}`,
		`{"item_id":%q,"revision":1,"actions":[{"ref":"a","type":"react","emoji":"赞","review_basis":"INTERNAL"}]}`,
	} {
		engine, _, id := newActionPlanEngineFixture(t, dingconfig.SendPolicyApproval)
		server := mustNewServer(t, "", engine.cfg, engine)
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/internal/act", strings.NewReader(fmt.Sprintf(bodyTemplate, id))))
		got := engine.store.ItemSnapshot(id)
		if got.ActionPlan != nil || got.ReplyDraft != "" || len(got.ActionAttempts) != 0 {
			t.Fatal("rejected input changed item")
		}
		if rec.Code == 200 && !strings.Contains(rec.Body.String(), "plan_rejected") {
			t.Fatalf("not rejected %s", rec.Body.String())
		}
	}
}

func reviewBasisFinishSameReply(t *testing.T, changeBasis, confirmed bool, age time.Duration) (*Engine, dingconfig.SubscriptionConfig, string, *ActionPlan) {
	t.Helper()
	e, sub, id, calls := newContinuedTurnTestEngine(t)
	req := ActionPlanRequest{Revision: 1, ContinueTurn: true, Actions: []ActionRequest{{Ref: "a", Type: ActionTypeReply, Content: "CUSTOMER"}}}
	if result, err := e.SubmitActionPlan(context.Background(), id, req, ActionPlanAuthorization{}); err != nil || result.Status != "sent" {
		t.Fatalf("progress: %v %v", result, err)
	}
	e.updateItem(id, func(item *InboxItem) {
		at := time.Now().Add(-age)
		item.ActionAttempts[0].SentAt = &at
		item.ActionAttempts[0].RemoteTaskID = "synthetic-delivery-task"
		item.ActionAttempts[0].RemoteConversationID = "synthetic-conversation"
		if confirmed {
			item.ActionAttempts[0].RemoteMessageID = "synthetic-message"
		}
	})
	original := cloneActionPlan(e.store.ItemSnapshot(id).ActionPlan)
	req.ContinueTurn = false
	if changeBasis {
		req.Actions[0].ReviewBasis = "FINAL_BASIS"
	}
	if result, err := e.SubmitActionPlan(context.Background(), id, req, ActionPlanAuthorization{ReplaceContinuedPlan: true}); err != nil || result.Status != "sent" {
		t.Fatalf("final: %v %v", result, err)
	}
	if sentMessageCount(t, calls) != 1 {
		t.Fatal("unexpected duplicate send")
	}
	return e, sub, id, original
}
func TestReviewBasisReceiptAfterFinalBasis(t *testing.T) {
	for _, change := range []bool{false, true} {
		t.Run(fmt.Sprint(change), func(t *testing.T) {
			e, sub, id, _ := reviewBasisFinishSameReply(t, change, false, time.Second)
			queries := 0
			e.deliveryReceiptQuerierForTest = func(context.Context, string, string) (platformapi.Delivery, error) {
				queries++
				return platformapi.Delivery{State: platformapi.DeliveryConfirmed, MessageID: "confirmed-message"}, nil
			}
			e.reconcileItemUnconfirmedDeliveries(context.Background(), time.Now(), sub, e.store.ItemSnapshot(id))
			if queries != 1 {
				t.Errorf("receipt queries=%d, want 1 for the existing unconfirmed send", queries)
			}
		})
	}
}
func TestReviewBasisRecallAfterFinalBasis(t *testing.T) {
	for _, change := range []bool{false, true} {
		t.Run(fmt.Sprint(change), func(t *testing.T) {
			e, sub, id, original := reviewBasisFinishSameReply(t, change, true, time.Second)
			if got := len(e.RecallableActions(sub.ID)); got != 1 {
				t.Errorf("recallable actions=%d, want 1", got)
			}
			req := ActionPlanRequest{Revision: 1, Actions: []ActionRequest{{Ref: "recall", Type: ActionTypeRecall, RecallTarget: &RecallTargetRequest{ItemID: id, PlanID: original.PlanID, ActionID: original.Actions[0].ActionID}}}}
			plan, err := NormalizeActionPlan("synthetic-recall", nil, req)
			if err != nil {
				t.Fatal(err)
			}
			if problems := e.prepareRecallActions(sub, plan); len(problems) > 0 {
				t.Errorf("original send no longer recallable: %v", problems)
			}
		})
	}
}
func TestReviewBasisUnknownDeliveryAfterFinalBasis(t *testing.T) {
	for _, change := range []bool{false, true} {
		t.Run(fmt.Sprint(change), func(t *testing.T) {
			e, sub, id, _ := reviewBasisFinishSameReply(t, change, false, deliveryConfirmationWindow+time.Minute)
			e.deliveryReceiptQuerierForTest = func(context.Context, string, string) (platformapi.Delivery, error) {
				return platformapi.Delivery{}, nil
			}
			e.reconcileItemUnconfirmedDeliveries(context.Background(), time.Now(), sub, e.store.ItemSnapshot(id))
			if got := e.store.ItemSnapshot(id); got.Status != StatusFailed {
				t.Errorf("expired unconfirmed send remains %s; want failed for reconciliation", got.Status)
			}
		})
	}
}
