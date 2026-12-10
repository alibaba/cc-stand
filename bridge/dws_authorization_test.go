package bridge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

const managedProfilesJSON = `{"success":true,"primaryProfile":"corp-a:user-a","currentProfile":"corp-a:user-a","profiles":[{"profile":"corp-a:user-a","corpId":"corp-a","corpName":"示例组织","userId":"user-a","userName":"测试账号","status":"active","isPrimary":true,"isCurrent":true,"clientId":"must-not-leak"},{"profile":"corp-old:user-old","corpId":"corp-old","corpName":"旧组织","userId":"user-old","userName":"旧账号","status":"expired"}]}`

func managedProfileScript(extra string) string {
	return fmt.Sprintf(`
case "$*" in
  "auth status --format json") echo '{"authenticated":true}' ;;
  "version --format json") echo '{"version":"1.0.57"}' ;;
  "profile list --format json") echo '%s' ;;
  *"contact user get-self"*) echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Tester","userId":"u1","openId":"o1"}}]}' ;;
  *"contact user search"*) echo '{"result":[]}' ;;
  %s
  *) echo "unexpected args: $*" >&2; exit 1 ;;
esac
`, managedProfilesJSON, extra)
}

func TestDWSStatusDoesNotProbeOrWriteAuthorization(t *testing.T) {
	server, calls := newDWSFixTestServer(t, managedProfileScript(""))
	rec := performDWSAuthorizationRequest(t, server, http.MethodGet, "/api/dws/status", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var status DWSStatusResponse
	if err := json.NewDecoder(rec.Body).Decode(&status); err != nil {
		t.Fatal(err)
	}
	if status.Authorization.State != "available" || status.Authorization.BehaviorAuthorization != "unknown" || status.Authorization.Message != dwsAuthorizationNotCheckedMessage {
		t.Fatalf("authorization summary = %#v", status.Authorization)
	}
	callsText := readCalls(t, calls)
	if strings.Contains(callsText, "pat chmod") || strings.Contains(callsText, "auth logout") {
		t.Fatalf("status performed an authorization mutation or probe: %s", callsText)
	}
}

func TestDWSAuthorizationGETReturnsProfileManagementOnly(t *testing.T) {
	server, calls := newDWSFixTestServer(t, managedProfileScript(""))
	rec := performDWSAuthorizationRequest(t, server, http.MethodGet, "/api/dws/authorization", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var details DWSAuthorizationDetails
	if err := json.NewDecoder(rec.Body).Decode(&details); err != nil {
		t.Fatal(err)
	}
	if details.PlanID != "" || details.Summary.State != "available" || len(details.Profiles) != 2 {
		t.Fatalf("details = %#v", details)
	}
	profile := details.Profiles[0]
	if profile.Profile != "corp-a:user-a" || profile.Organization != "示例组织" || profile.Account != "测试账号" || !profile.Active || !profile.Primary || !profile.Current || !profile.ExactProfile || !profile.Deletable {
		t.Fatalf("profile = %#v", profile)
	}
	for _, values := range [][]string{profile.SelectedScopes, profile.SkippedScopes, profile.PendingScopes} {
		if values == nil || len(values) != 0 {
			t.Fatalf("profile collections must be stable empty arrays: %#v", profile)
		}
	}
	if profile.Items == nil || strings.Contains(rec.Body.String(), "must-not-leak") {
		t.Fatalf("profile response is unstable or leaked sensitive fields: %s", rec.Body.String())
	}
	if strings.Contains(readCalls(t, calls), "pat chmod") {
		t.Fatalf("GET probed PAT authorization: %s", readCalls(t, calls))
	}
}

func TestDWSAuthorizationRequiresConfirmationBeforeRecommendedGrant(t *testing.T) {
	server, calls := newDWSFixTestServer(t, managedProfileScript(`"pat chmod --recommend --grant-type permanent --yes --format json --profile corp-a:user-a") echo '{"success":true}' ;;`))
	rec := performDWSAuthorizationRequest(t, server, http.MethodPost, "/api/dws/authorization", map[string]any{
		"profile": "corp-a:user-a", "grant_type": "permanent", "confirmed": false,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	if callsText := readCallsIfExists(t, calls); strings.Contains(callsText, " --yes") {
		t.Fatalf("unconfirmed request wrote to DWS: %s", callsText)
	}
}

func TestDWSAuthorizationGrantsServerRecommendationWithoutDetection(t *testing.T) {
	server, calls := newDWSFixTestServer(t, managedProfileScript(`"pat chmod --recommend --grant-type permanent --yes --format json --profile corp-a:user-a") echo '{"success":true}' ;;`))
	rec := performDWSAuthorizationRequest(t, server, http.MethodPost, "/api/dws/authorization", map[string]any{
		"profile": "corp-a:user-a", "grant_type": "permanent", "confirmed": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var response DWSAuthorizationGrantResponse
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if response.Status != "completed" || len(response.Results) != 1 || response.Results[0].Profile != "corp-a:user-a" || response.Results[0].Scopes == nil {
		t.Fatalf("response = %#v", response)
	}
	callsText := readCalls(t, calls)
	want := "pat chmod --recommend --grant-type permanent --yes --format json --profile corp-a:user-a"
	if strings.Count(callsText, want) != 1 || strings.Contains(callsText, "--dry-run") {
		t.Fatalf("authorization calls = %s", callsText)
	}
}

func TestDWSAuthorizationRejectsStaleProfileBeforeWrite(t *testing.T) {
	server, calls := newDWSFixTestServer(t, managedProfileScript(""))
	rec := performDWSAuthorizationRequest(t, server, http.MethodPost, "/api/dws/authorization", map[string]any{
		"profile": "corp-missing:user-x", "grant_type": "permanent", "confirmed": true,
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(readCalls(t, calls), "pat chmod") {
		t.Fatalf("stale profile wrote to DWS: %s", readCalls(t, calls))
	}
}

func TestDWSProfileDeleteRequiresConfirmationAndExactProfile(t *testing.T) {
	server, calls := newDWSFixTestServer(t, managedProfileScript(`"auth logout --yes --format json --profile corp-a:user-a") echo '{"success":true}' ;;`))
	for _, body := range []map[string]any{
		{"profile": "corp-a:user-a", "confirmed": false},
		{"profile": "corp-a", "confirmed": true},
	} {
		rec := performDWSAuthorizationRequest(t, server, http.MethodPost, "/api/dws/profiles/delete", body)
		if rec.Code != http.StatusBadRequest && rec.Code != http.StatusConflict {
			t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
		}
	}
	if strings.Contains(readCalls(t, calls), "auth logout") {
		t.Fatalf("unsafe delete wrote to DWS: %s", readCalls(t, calls))
	}
}

func TestDWSProfileDeleteUsesExactSelectorAndRefreshes(t *testing.T) {
	dir := t.TempDir()
	removed := dir + "/removed"
	extra := fmt.Sprintf(`
  "auth logout --yes --format json --profile corp-a:user-a") touch %q; echo '{"success":true}' ;;
`, removed)
	body := fmt.Sprintf(`
case "$*" in
  "auth status --format json") echo '{"authenticated":true}' ;;
  "version --format json") echo '{"version":"1.0.57"}' ;;
  "profile list --format json")
    if [ -f %q ]; then echo '{"success":true,"primaryProfile":"","currentProfile":"","profiles":[]}' ; else echo '%s'; fi ;;
  *"contact user get-self"*) echo '{"result":[{"orgEmployeeModel":{"orgUserName":"Tester","userId":"u1","openId":"o1"}}]}' ;;
  %s
  *) echo "unexpected args: $*" >&2; exit 1 ;;
esac
`, removed, managedProfilesJSON, extra)
	server, calls := newDWSFixTestServer(t, body)
	rec := performDWSAuthorizationRequest(t, server, http.MethodPost, "/api/dws/profiles/delete", map[string]any{
		"profile": "corp-a:user-a", "confirmed": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var response DWSProfileDeleteResponse
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if response.Status != "deleted" || response.Details.Profiles == nil || len(response.Details.Profiles) != 0 {
		t.Fatalf("response = %#v", response)
	}
	callsText := readCalls(t, calls)
	if strings.Count(callsText, "auth logout --yes --format json --profile corp-a:user-a") != 1 || strings.Contains(callsText, "\nauth logout\n") {
		t.Fatalf("delete calls = %s", callsText)
	}
}

func TestDWSProfileDeleteRejectsReferencedSubscription(t *testing.T) {
	cfg := dingconfig.DefaultConfig()
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{Platform: "dingtalkdws", Source: dingconfig.SourceConfig{Profile: "corp-a"}}}
	profile := dingtalkdws.ManagedProfile{Selector: "corp-a:user-a", CorpID: "corp-a"}
	if got := dwsProfileReferenceCount(cfg, profile); got != 1 {
		t.Fatalf("reference count = %d, want 1", got)
	}
	profile.Primary = true
	cfg.Subscriptions = append(cfg.Subscriptions, dingconfig.SubscriptionConfig{Platform: "dingtalkdws"})
	if got := dwsProfileReferenceCount(cfg, profile); got != 2 {
		t.Fatalf("primary reference count = %d, want 2", got)
	}
}

func performDWSAuthorizationRequest(t *testing.T, server *Server, method, requestPath string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var requestBody *bytes.Reader
	if body == nil {
		requestBody = bytes.NewReader(nil)
	} else {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		requestBody = bytes.NewReader(encoded)
	}
	req := httptest.NewRequest(method, requestPath, requestBody)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	return rec
}

func readCallsIfExists(t *testing.T, fileName string) string {
	t.Helper()
	data, err := os.ReadFile(fileName)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestDWSAuthorizationFakeDoesNotTouchRealDWS(t *testing.T) {
	if value := os.Getenv("CC_STAND_DWS_AUTH_REAL_TEST"); value != "" {
		t.Fatalf("unexpected real authorization test flag %q", value)
	}
}
