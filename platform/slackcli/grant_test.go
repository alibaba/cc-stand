package slackcli

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestManualClientGrantAndRenewal(t *testing.T) {
	for _, mode := range []string{"public", "confidential"} {
		t.Run(mode, func(t *testing.T) {
			pkce := mode == "public"
			t.Setenv("CC_STAND_SLACK_BIN", "")
			t.Setenv("CC_STAND_SLACK_USER_TOKEN", "")
			const redirect = "http://127.0.0.1:18741/callback"
			api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/users.info" {
					_, _ = io.WriteString(w, `{"ok":true,"user":{"id":"U1"}}`)
					return
				}
				switch r.URL.Path {
				case "/api/oauth.v2.access":
					if r.Method != "POST" || r.ParseForm() != nil || r.Form.Get("client_id") != "1.2" || pkce && r.Form.Has("client_secret") || !pkce && r.Form.Get("client_secret") != "fixture" {
						t.Error("unexpected client authentication")
					}
					switch r.Form.Get("grant_type") {
					case "authorization_code":
						if r.Form.Has("code_verifier") != pkce || r.Form.Get("redirect_uri") != redirect || r.Form.Get("code") != "code" {
							t.Error("incorrect authorization proof")
						}
						_, _ = io.WriteString(w, `{"ok":true,"app_id":"A1","team":{"id":"T_A"},"authed_user":{"id":"U1","access_token":"xoxp-before","refresh_token":"old","expires_in":5,"token_type":"USER"}}`)
					case "refresh_token":
						if r.Form.Has("code_verifier") || r.Form.Get("refresh_token") != "old" || r.Form.Has("code") {
							t.Error("incorrect renewal")
						}
						_, _ = io.WriteString(w, `{"ok":true,"app_id":"A1","team":{"id":"T_A"},"access_token":"xoxe.xoxp-after","refresh_token":"new","expires_in":43200,"token_type":"Bearer"}`)
					default:
						t.Error("missing grant type")
					}
				case "/api/auth.test":
					_, _ = io.WriteString(w, `{"ok":true,"team_id":"T_A","user_id":"U1"}`)
				default:
					t.Error("unexpected Slack API")
				}
			})
			base := NewWithTransport(t.TempDir(), api)
			setup := NewOAuth(base)
			options := Options{PKCE: &pkce, Team: "T_A", Client: "1.2"}
			if !pkce {
				if _, _, err := setup.Start(t.Context(), options, redirect); err == nil {
					t.Fatal("confidential client requires a secret")
				}
				options.Secret = "fixture"
			}
			b, _ := json.Marshal(options.Manifest(redirect))
			if strings.Contains(string(b), "fixture") || strings.Contains(string(b), `"pkce_enabled":true`) != pkce {
				t.Fatal("invalid manifest")
			}
			raw, _, err := setup.Start(t.Context(), options, redirect)
			link, _ := url.Parse(raw)
			if err != nil || link.Query().Has("code_challenge") != pkce || link.Query().Has("code_challenge_method") != pkce || strings.Contains(raw, "fixture") {
				t.Fatal("invalid authorization URL")
			}
			g, err := setup.Finish(t.Context(), link.Query().Get("state"), "code", redirect)
			a := base.Workspace("T_A")
			if err != nil || a.Install(g) != nil {
				t.Fatal("unexpected exchange failure")
			}
			if _, err = a.Identity(t.Context(), "T_A/U1"); err != nil {
				t.Fatal("renewal failed")
			}
			reloaded := base.Workspace("T_A")
			if reloaded.auth.Refresh != "new" || reloaded.auth.User != "U1" || reloaded.auth.App.PKCE != pkce || reloaded.refreshDue() {
				t.Fatal("renewal not persisted")
			}
		})
	}
	for _, g := range []grant{{Type: "bot", Token: "xoxp-local"}, {Type: "Bearer", Token: "xoxb-local"}, {Type: "bearer", Token: "xoxe.xoxb-local"}, {Type: "user", Token: "unbound"}} {
		if new(personal).update(g) == nil {
			t.Fatal("accepted non-user grant")
		}
	}
}

func TestSafeOAuthFailure(t *testing.T) {
	for _, code := range []string{"bad_redirect_uri", "invalid_code", "invalid_client_id", "private-canary"} {
		api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(object{"ok": false, "error": code, "message": "private-canary"})
		})
		setup := NewOAuth(NewWithTransport(t.TempDir(), api))
		raw, _, err := setup.Start(t.Context(), Options{Team: "T_A", Client: "1.2"}, "callback")
		if err != nil {
			t.Fatal("public app required secret")
		}
		link, _ := url.Parse(raw)
		_, err = setup.Finish(t.Context(), link.Query().Get("state"), "code", "callback")
		var failure *OAuthError
		if !errors.As(err, &failure) || strings.Contains(err.Error(), "private-canary") || code != "private-canary" && failure.Code != code {
			t.Fatal("unsafe OAuth failure")
		}
	}
}
