package bridge

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
)

func TestBackendAPIContractActionFieldsMatchWireType(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "specs", "backend-api-contract.md"))
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "type Action = {\n"
	start := strings.Index(string(data), prefix)
	if start < 0 {
		t.Fatal("backend contract is missing the Action type")
	}
	block := string(data)[start+len(prefix):]
	end := strings.Index(block, "\n}")
	if end < 0 {
		t.Fatal("backend contract Action type is not closed")
	}
	fieldPattern := regexp.MustCompile(`(?m)^  ([a-z][a-z0-9_]*)\??:`)
	var documented []string
	for _, match := range fieldPattern.FindAllStringSubmatch(block[:end], -1) {
		documented = append(documented, match[1])
	}
	sort.Strings(documented)

	actual := jsonFieldNames(reflect.TypeOf(Action{}))
	if !reflect.DeepEqual(documented, actual) {
		t.Fatalf("documented Action fields drifted from bridge.Action:\ndocumented=%v\nactual=%v", documented, actual)
	}
}

func TestBackendAPIContractDocumentsActionPlanRecoveryRoutes(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "specs", "backend-api-contract.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		"POST `/api/inbox/{id}/action-plan/reply`",
		"POST `/api/inbox/{id}/action-plan/retry`",
		"POST `/api/inbox/{id}/action-plan/reconcile`",
		"GET `/api/inbox/blocked`",
		"POST `/api/inbox/batch-retry`",
		"POST `/api/inbox/batch-dismiss`",
		"`executed` 是必填布尔值",
		`recall_status?: "recalling" | "recalled" | "failed" | "unknown"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("backend contract missing %q", want)
		}
	}
}

func TestActionPlanReplyEditAPIVersionsPendingPlan(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	item := engine.store.ItemSnapshot(itemID)
	result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions: []ActionRequest{{
			Ref: "reply", Type: ActionTypeReply, Content: "原回复", ReviewBasis: "原始依据",
		}},
	}, ActionPlanAuthorization{})
	if err != nil {
		t.Fatal(err)
	}
	plan := engine.store.ItemSnapshot(itemID).ActionPlan
	if result.Status != "draft_created" {
		t.Fatalf("SubmitActionPlan() = %#v", result)
	}
	actionID := plan.Actions[0].ActionID
	handler := mustNewServer(t, "", engine.cfg, engine).Handler()
	body := fmt.Sprintf(`{"plan_id":%q,"action_id":%q,"content":"修改后的回复"}`, plan.PlanID, actionID)
	req := httptest.NewRequest(http.MethodPost, "/api/inbox/"+itemID+"/action-plan/reply", strings.NewReader(body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d response=%s", rec.Code, rec.Body.String())
	}
	got := engine.store.ItemSnapshot(itemID)
	if got.ActionPlan.PlanID == plan.PlanID || got.ActionPlan.Actions[0].Content != "修改后的回复" || got.ActionPlan.Actions[0].ReviewBasis != "原始依据" {
		t.Fatalf("edited plan = %#v", got.ActionPlan)
	}
}

func TestActionPlanReplyEditAPIRejectsIncompleteOrUnknownFields(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	handler := mustNewServer(t, "", engine.cfg, engine).Handler()
	for _, body := range []string{
		`{"plan_id":"plan","action_id":"action"}`,
		`{"plan_id":"plan","action_id":"action","content":"reply","extra":true}`,
		`{"plan_id":"plan","action_id":"action","content":"reply"} {}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/inbox/"+itemID+"/action-plan/reply", strings.NewReader(body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body %s: status=%d response=%s", body, rec.Code, rec.Body.String())
		}
	}
}

func TestActionPlanReconcileAPIRequiresExecutedBoolean(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
	handler := mustNewServer(t, "", engine.cfg, engine).Handler()
	for _, body := range []string{`{}`, `{"executed":null}`} {
		req := httptest.NewRequest(http.MethodPost, "/api/inbox/"+itemID+"/action-plan/reconcile", strings.NewReader(body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "executed is required") {
			t.Fatalf("body %s: status=%d response=%s", body, rec.Code, rec.Body.String())
		}
	}
}

func jsonFieldNames(typ reflect.Type) []string {
	fields := make(map[string]struct{})
	var collect func(reflect.Type)
	collect = func(current reflect.Type) {
		for index := 0; index < current.NumField(); index++ {
			field := current.Field(index)
			if field.Anonymous && field.Tag.Get("json") == "" {
				collect(field.Type)
				continue
			}
			name := strings.Split(field.Tag.Get("json"), ",")[0]
			if name != "" && name != "-" {
				fields[name] = struct{}{}
			}
		}
	}
	collect(typ)
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
