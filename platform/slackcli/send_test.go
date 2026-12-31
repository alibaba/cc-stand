package slackcli

import (
	"io"
	"net/http"
	"testing"

	p "github.com/alibaba/cc-stand/platform"
)

// A message that Slack does not take comes back with a reason the owner can act on.
func TestRefusedMessageSaysWhy(t *testing.T) {
	t.Setenv("CC_STAND_SLACK_BIN", "")
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "xoxp-fixture")
	for code, want := range map[string]string{
		"msg_too_long":      "This message is too long for Slack.",
		"is_archived":       "Slack no longer lets you post in this conversation.",
		"restricted_action": "This Slack workspace or channel does not let you post here.",
		"token_revoked":     "Slack asks you to sign in again. Reconnect the workspace in Connections.",
		"ratelimited":       "The service asked us to slow down. Wait a minute, then try again.",
	} {
		api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/auth.test" {
				_, _ = io.WriteString(w, `{"ok":true,"user_id":"U1","team_id":"TA"}`)
				return
			}
			_, _ = io.WriteString(w, `{"ok":false,"error":"`+code+`"}`)
		})
		a := NewWithTransport(t.TempDir(), api)
		if _, err := a.ActiveProfileSelectors(t.Context()); err != nil {
			t.Fatal(err)
		}
		d, err := a.Deliver(t.Context(), p.Outbound{Source: p.Source{Profile: "TA/U1", ConversationID: "C1"}, Text: "hi", OperationID: "once"})
		if err == nil || d.State != p.DeliveryRejected || d.Detail != want {
			t.Errorf("%s: %q %v %v", code, d.Detail, d.State, err)
		}
	}
}
