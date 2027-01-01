package slackcli

import (
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type localTransport struct {
	server *url.URL
	t      *testing.T
}

func (l localTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || !signedCDN(r.URL.String()) && !strings.HasSuffix(r.URL.Hostname(), ".slack.com") && r.URL.Hostname() != "slack.com" {
		l.t.Error("unexpected off-domain request")
		return nil, io.ErrUnexpectedEOF
	}
	req := r.Clone(r.Context())
	req.URL.Host = l.server.Host
	req.URL.Scheme = l.server.Scheme
	return http.DefaultTransport.RoundTrip(req)
}
func localAPI(t *testing.T, h http.HandlerFunc) http.RoundTripper {
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	u, _ := url.Parse(s.URL)
	return localTransport{u, t}
}

func TestExpiredGrantAndNonce(t *testing.T) {
	t.Setenv("CC_STAND_SLACK_BIN", "")
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "")
	var calls atomic.Int32
	transport := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/users.info" {
			_, _ = io.WriteString(w, `{"ok":true,"user":{"id":"U1"}}`)
			return
		}
		switch calls.Add(1) {
		case 1:
			if r.URL.Path != "/api/auth.test" {
				t.Error("unexpected method")
			}
			_, _ = io.WriteString(w, `{"ok":false,"error":"token_expired"}`)
		case 2:
			if r.URL.Path != "/api/oauth.v2.access" || r.FormValue("grant_type") != "refresh_token" {
				t.Error("unexpected refresh")
			}
			_, _ = io.WriteString(w, `{"ok":true,"access_token":"xoxe.xoxp-fresh","refresh_token":"new","expires_in":3600}`)
		case 3:
			if r.Header.Get("Authorization") != "Bearer xoxe.xoxp-fresh" {
				t.Error("renewal not applied")
			}
			_, _ = io.WriteString(w, `{"ok":true,"team_id":"T_A","user_id":"UOWNER"}`)
		default:
			t.Error("unexpected exchange")
		}
	})
	a := NewWithTransport(t.TempDir(), transport).Workspace("T_A")
	a.auth = personal{grant: grant{Token: "xoxp-old", Refresh: "old", User: "UOWNER"}}
	a.token = a.auth.Token
	if _, e := a.Identity(t.Context(), "T_A/UOWNER"); e != nil || calls.Load() != 3 {
		t.Fatal("renewal failed")
	}
	o := NewOAuth(a)
	o.pending["old"] = pending{team: "T_A", expires: time.Now().Add(-time.Second)}
	if _, e := o.Finish(t.Context(), "old", "code", ""); e == nil || len(o.pending) != 0 {
		t.Fatal("expired state accepted")
	}
}

func TestConfigurationAndManualApps(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "")
	var creates, updates atomic.Int32
	transport := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth.test":
			if r.Header.Get("Authorization") != "Bearer supplied" {
				t.Error("missing configuration credential")
			}
			_, _ = io.WriteString(w, `{"ok":true,"team_id":"T_A"}`)
		case "/api/apps.manifest.validate":
			_, _ = io.WriteString(w, `{"ok":true}`)
		case "/api/apps.manifest.create":
			creates.Add(1)
			_, _ = io.WriteString(w, `{"ok":true,"app_id":"A1","credentials":{"client_id":"12.34","client_secret":"test-only"}}`)
		case "/api/apps.manifest.update":
			updates.Add(1)
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), "127.0.0.1:8001") || !strings.Contains(string(body), `"app_id":"A1"`) {
				t.Error("stale redirect")
			}
			_, _ = io.WriteString(w, `{"ok":true}`)
		default:
			t.Error("unexpected method")
		}
	})
	setup := NewOAuth(NewWithTransport(dir, transport))
	ctx := t.Context()
	const redirect = "http://127.0.0.1:8000/callback"
	options := Options{Team: "T_A", Config: "supplied", Direct: true, Upload: true}
	first, _, err := setup.Start(ctx, options, redirect)
	if err != nil {
		t.Fatal(err)
	}
	parsed, _ := url.Parse(first)
	scopes := parsed.Query().Get("user_scope")
	if !strings.Contains(scopes, "files:write") || !strings.Contains(scopes, "im:write") || parsed.Query().Has("scope") {
		t.Fatal("wrong optional scopes")
	}
	if _, _, e := setup.Start(ctx, options, "http://127.0.0.1:8001/callback"); e != nil || creates.Load() != 1 || updates.Load() != 1 {
		t.Fatal("app not reused after port change")
	}
	if _, e := setup.Finish(ctx, parsed.Query().Get("state"), "code", redirect); e == nil {
		t.Fatal("old consent still active")
	}
	options.Team = "T_B"
	if _, _, e := setup.Start(ctx, options, redirect); e == nil || creates.Load() != 1 {
		t.Fatal("wrong team created")
	}
	link, _, e := setup.Start(ctx, Options{Team: "T_B", Client: "45.67", Secret: "manual-only"}, redirect)
	if e != nil || !strings.Contains(link, "45.67") || strings.Contains(link, "manual-only") || creates.Load() != 1 {
		t.Fatal("manual setup")
	}
}

func TestPKCEAndScopeHeaders(t *testing.T) {
	t.Setenv("CC_STAND_SLACK_BIN", "")
	t.Setenv("CC_STAND_SLACK_USER_TOKEN", "")
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	var challenge atomic.Value
	api := localAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/oauth.v2.access":
			verifier := r.FormValue("code_verifier")
			sum := sha256.Sum256([]byte(verifier))
			if len(verifier) != 43 || r.Form.Has("client_secret") || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge.Load() {
				t.Error("PKCE proof did not match authorization")
			}
			_, _ = io.WriteString(w, `{"ok":true,"app_id":"A1","authed_user":{"id":"UOWNER","access_token":"xoxp-local"},"team":{"id":"T_A"}}`)
		case "/api/auth.test":
			w.Header().Set("X-OAuth-Scopes", "im:read, im:write, files:write")
			_, _ = io.WriteString(w, `{"ok":true,"team_id":"T_A","user_id":"UOWNER"}`)
		default:
			t.Error("unexpected method")
		}
	})
	a := NewWithTransport(dir, api)
	setup := NewOAuth(a)
	const callback = "http://127.0.0.1:18741/callback"
	opt := Options{Team: "T_A", Client: "12.34", Secret: "test-only"}
	var prior string
	for range 2 {
		raw, _, err := setup.Start(t.Context(), opt, callback)
		link, e := url.Parse(raw)
		if err != nil || e != nil {
			t.Fatal("start failed")
		}
		q := link.Query()
		if q.Get("code_challenge_method") != "S256" || q.Has("code_verifier") || len(q.Get("code_challenge")) != 43 || q.Get("code_challenge") == prior {
			t.Fatal("missing or reused PKCE challenge")
		}
		prior = q.Get("code_challenge")
		challenge.Store(prior)
		g, err := setup.Finish(t.Context(), q.Get("state"), "fixture", callback)
		if err != nil || len(g.Scopes()) != 3 {
			t.Fatal("exchange or scope projection failed")
		}
	}
	for _, viaCLI := range []bool{false, true} {
		if viaCLI {
			bin, _ := filepath.Abs("testdata/slack.py")
			t.Setenv("CC_STAND_FIXTURE", dir)
			t.Setenv("CC_STAND_SLACK_BIN", bin)
			if os.WriteFile(filepath.Join(dir, "headers"), nil, 0600) != nil {
				t.Fatal("fixture")
			}
		}
		g, err := a.VerifyToken(t.Context(), "xoxp-alpine", "T_A")
		if err != nil || strings.Join(g.Scopes(), ",") != "im:read,im:write,files:write" {
			t.Fatal("scope header lost")
		}
	}
}
func TestUnsafeDeveloperFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	path := filepath.Join(dir, ".slack", "credentials.json")
	if os.Mkdir(filepath.Dir(path), 0700) != nil || os.WriteFile(path, []byte(`{"T_A":{"token":"fixture"}}`), 0600) != nil {
		t.Fatal("fixture")
	}
	for _, perm := range []os.FileMode{0600, 0644, 0660, 0602} {
		if os.Chmod(path, perm) != nil || (len(Teams()) > 0) != (perm&0022 == 0) {
			t.Fatal("unsafe developer discovery")
		}
	}
}
