package bridge

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMissionAPIErrorPreservesPublicFailures(t *testing.T) {
	for _, tc := range []struct {
		err     error
		status  int
		message string
	}{
		{fmt.Errorf("read: %w", sql.ErrNoRows), http.StatusNotFound, "mission not found"},
		{errors.New("reply_message_not_found"), http.StatusNotFound, "reply_message_not_found"},
		{errors.New("mission_access_denied"), http.StatusForbidden, "mission_access_denied"},
		{errors.New("mission_origin_required"), http.StatusForbidden, "mission_origin_required"},
		{errors.New("cross_subscription_messages_disabled"), http.StatusForbidden, "cross_subscription_messages_disabled"},
		{errors.New("turn_context_forbidden"), http.StatusForbidden, "turn_context_forbidden"},
		{errors.New("stale_turn"), http.StatusConflict, "stale_turn"},
		{errors.New("request_id_conflict"), http.StatusConflict, "request_id_conflict"},
		{errors.New("goal is required"), http.StatusBadRequest, "goal is required"},
		{errors.New("invalid mission scope"), http.StatusBadRequest, "invalid mission scope"},
		{errors.New("mission content is too large"), http.StatusBadRequest, "mission content is too large"},
		{errors.New("permission denied at /private/fixture/state.db"), http.StatusInternalServerError, "mission_command_failed"},
		{errors.New("database failure includes mission_access_denied and private context"), http.StatusInternalServerError, "mission_command_failed"},
	} {
		t.Run(tc.message+"/"+fmt.Sprint(tc.status), func(t *testing.T) {
			var got httpError
			if !errors.As(missionAPIError(tc.err), &got) || got.status != tc.status || got.msg != tc.message {
				t.Fatalf("API error = %#v, want %d %q", got, tc.status, tc.message)
			}
		})
	}
}

func TestMissionAPIPersistenceErrorsStayPrivate(t *testing.T) {
	e, a, b, _, origin := newMissionFlowTestEngine(t)
	cap := installMissionTestTurn(t, e, a.ID, origin)
	server := &Server{engine: e, config: e.cfg, clients: map[chan sseMessage]bool{}}
	e.store.SetFaultPersist(func() error {
		return errors.New("permission denied writing mission_records at /private/fixture/state.db")
	})
	defer e.store.SetFaultPersist(nil)
	for _, tc := range []struct {
		path string
		body any
	}{
		{"/api/internal/mission/start", MissionRecordRequest{ProxySubscriptionID: a.ID, Goal: stringPointer("shared goal")}},
		{"/api/internal/subscription-message", SubscriptionMessageRequest{ProxySubscriptionID: a.ID, To: b.ID, Content: "shared message"}},
	} {
		t.Run(tc.path, func(t *testing.T) {
			body, err := json.Marshal(tc.body)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader(body))
			req.Header.Set(ProxyTurnCapabilityHeader, cap)
			req.Header.Set(ProxySubscriptionHeader, a.ID)
			rr := httptest.NewRecorder()
			server.Handler().ServeHTTP(rr, req)
			if rr.Code != http.StatusInternalServerError || !strings.Contains(rr.Body.String(), "mission_command_failed") {
				t.Fatalf("unexpected error response: %d %s", rr.Code, rr.Body.String())
			}
			for _, private := range []string{"permission denied", "mission_records", "/private/fixture"} {
				if strings.Contains(rr.Body.String(), private) {
					t.Fatalf("response leaked %q", private)
				}
			}
		})
	}
	if len(e.store.state.MissionRecords) != 0 || len(e.store.ListInbox()) != 1 {
		t.Fatal("failed persistence published partial state")
	}
}
