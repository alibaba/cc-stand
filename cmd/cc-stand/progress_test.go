package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/bridge"
)

func TestProgressSessionFallbackDoesNotInventRunIdentity(t *testing.T) {
	resetContextFileEnv(t)
	t.Setenv("CC_STAND_EXEC_ITEM_ID", "")
	t.Setenv("CC_STAND_EXEC_SESSION_ID", "")
	var request bridge.ExternalExecuteProgressRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/internal/execute/progress" {
			t.Errorf("unexpected route: %s", r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&request)
		_, _ = w.Write([]byte(`{"status":"accepted","current_sequence":1}`))
	}))
	defer srv.Close()
	t.Setenv(serverAddrEnv, srv.URL)
	var out bytes.Buffer
	if err := runProgressCommand([]string{"--session-id", "business-session", "--kind", "milestone", "--summary", "synthetic fact"}, &out); err != nil {
		t.Fatal(err)
	}
	if request.ItemID != "" || request.ExecID != "" || request.SessionID != "business-session" || !strings.Contains(out.String(), "accepted") {
		t.Fatalf("request = %#v, response = %q", request, out.String())
	}
	t.Setenv("CC_STAND_EXEC_ITEM_ID", "partial-item")
	if err := runProgressCommand([]string{"--session-id", "business-session", "--kind", "milestone", "--summary", "synthetic fact"}, &out); err == nil {
		t.Fatal("partial binding fell back to the session")
	}
}
