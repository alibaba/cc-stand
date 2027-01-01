package slackcli

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestManifestRejectsWithoutLeakingOrRepeating(t *testing.T) {
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "")
	for _, tt := range []struct{ response, want string }{
		{`{"ok":false,"error":"restricted_action"}`, "restricted_action"},
		{`{"ok":false,"error":"team_access_not_granted"}`, "team_access_not_granted"},
		{`{"ok":false,"error":"token_expired"}`, "token_expired"},
		{`{"ok":false,"error":"not_authed"}`, "not_authed"},
		{`{"ok":false,"error":"invalid_manifest","errors":[{"pointer":"/oauth_config/scopes/user/private-canary","message":"private-canary"}]}`, "invalid_manifest"},
		{`{"ok":false,"error":"private-canary"}`, "unrecognized_error"},
		{`{"ok":true,"app_id":"A1","credentials":{"client_secret":"private-canary"}}`, "incomplete_credentials"},
		{"private-canary", "invalid_response"},
	} {
		t.Run(tt.want, func(t *testing.T) {
			var calls atomic.Int32
			var validated atomic.Value
			api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				switch calls.Add(1) {
				case 1:
					_, _ = io.WriteString(w, `{"ok":true,"team_id":"T_A"}`)
				case 2:
					if r.URL.Path != "/api/apps.manifest.validate" {
						t.Error("missing validation")
					}
					validated.Store(string(raw))
					_, _ = io.WriteString(w, `{"ok":true}`)
				case 3:
					if r.URL.Path != "/api/apps.manifest.create" || validated.Load() != string(raw) {
						t.Error("unvalidated payload")
					}
					_, _ = io.WriteString(w, tt.response)
				default:
					t.Error("unexpected retry")
				}
			})
			o := NewOAuth(NewWithTransport(t.TempDir(), api))
			link, _, err := o.Start(t.Context(), Options{Team: "T_A", Config: "private-canary", Upload: true, Direct: true}, "http://127.0.0.1:18741/callback")
			var failure *ManifestError
			if tt.want == "token_expired" && errors.As(err, &failure) && failure.Said.ID != "slack.app.session" {
				t.Error("the dialog offers to make the app in the browser on slack.app. only", failure.Said.ID)
			}
			if calls.Load() != 3 || link != "" || !errors.As(err, &failure) || failure.Stage != "creation" || failure.Code != tt.want || !strings.HasPrefix(failure.Said.ID, "slack.") || !strings.Contains(failure.Said.Detail, tt.want) || strings.Contains(failure.Said.Text+failure.Said.Detail, "private-canary") {
				t.Fatal("unsafe or missing creation diagnostic")
			}
		})
	}
}
func TestManifestNetworkFailure(t *testing.T) {
	e := manifestNetworkError("creation", context.DeadlineExceeded)
	if e.Code != "timeout" || !strings.Contains(e.Error(), "before you try again") {
		t.Fatal("ambiguous creation result")
	}
	if strings.Contains(manifestNetworkError("validation", errors.New("private-canary")).Error(), "private-canary") {
		t.Fatal("reflected transport error")
	}
}
