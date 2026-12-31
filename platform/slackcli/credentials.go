package slackcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	"github.com/alibaba/cc-stand/internal/owner"
	"github.com/alibaba/cc-stand/internal/privatefile"
	p "github.com/alibaba/cc-stand/platform"
)

var teamPattern = regexp.MustCompile(`^T[A-Z0-9_]{1,63}$`)

func ValidTeam(id string) bool { return teamPattern.MatchString(id) }
func personalToken(token string) bool {
	return strings.HasPrefix(token, "xoxp-") && tokenPattern.MatchString(token) && len(token) < 4096
}

type app struct {
	Bot      bool   `json:"bot,omitempty"`
	PKCE     bool   `json:"pkce_enabled"`
	ID       string `json:"app_id"`
	Client   string `json:"client_id"`
	Secret   string `json:"client_secret"`
	Redirect string `json:"redirect_uri"`
	Scopes   string `json:"scopes"`
	Events   string `json:"events,omitempty"`
	Managed  bool   `json:"managed"`
}
type grant struct {
	Token   string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	TTL     int64  `json:"expires_in"`
	User    string `json:"id"`
	Type    string `json:"token_type"`
	Scope   string `json:"scope"`
}
type exchange struct {
	grant
	Team      struct{ ID string }
	UserGrant grant  `json:"authed_user"`
	AppID     string `json:"app_id"`
}
type personal struct {
	Team string `json:"team_id,omitempty"`
	grant
	App     app   `json:"app"`
	Expires int64 `json:"expires_at"`
}

func (c *personal) update(g grant) error {
	valid := tokenPattern.MatchString(g.Token) && (g.Type == "" || strings.EqualFold(g.Type, "user") || strings.EqualFold(g.Type, "bearer"))
	if c.App.Bot {
		valid = botTokenPattern.MatchString(g.Token) && strings.EqualFold(g.Type, "bot") && userRef.MatchString(first(g.User, c.User))
	}
	if !valid || len(g.Token) > 4096 || (g.User != "" && c.User != "" && c.User != g.User) || (g.TTL > 0 && g.Refresh == "") {
		return cli.Reject()
	}
	g.User = first(g.User, c.User)
	g.Scope = first(g.Scope, c.Scope)
	c.grant = g
	c.Expires = 0
	if g.TTL > 0 {
		c.Expires = time.Now().Unix() + g.TTL
	}
	return nil
}

func writePrivate(path string, data any) error {
	f, err := privatefile.CreateTemp(filepath.Dir(path))
	if err != nil {
		return cli.Reject()
	}
	defer func() { _ = os.Remove(f.Name()) }()
	err = json.NewEncoder(f).Encode(data)
	if err == nil {
		err = f.Sync()
	}
	if f.Close() != nil || err != nil || os.Rename(f.Name(), path) != nil {
		return cli.Reject()
	}
	return nil
}
func readPrivate(path string, v any) bool {
	info, e := os.Lstat(path)
	if e != nil || !info.Mode().IsRegular() || !privatefile.OwnerRW(path, info) || info.Size() > 64<<10 {
		return false
	}
	b, e := os.ReadFile(path)
	return e == nil && json.Unmarshal(b, v) == nil
}

// Workspace never inherits a default CLI workspace, environment token or legacy file.
func (a *Adapter) Workspace(team string) *Adapter {
	if !ValidTeam(team) {
		return nil
	}
	b := &Adapter{pinned: team, transport: a.transport, path: filepath.Join(filepath.Dir(a.path), "slack-"+team+".secret"), retry: map[string]time.Time{}}
	b.List = b.Conversations
	var auth personal
	if readPrivate(b.path, &auth) && (auth.Team == "" || auth.Team == team) {
		b.auth = auth
		b.token = auth.Token
	}
	return b
}
func (a *Adapter) EnvironmentManaged() bool { return a.env != "" }
func (a *Adapter) HasToken() bool           { a.mu.Lock(); defer a.mu.Unlock(); return a.token != "" }
func (a *Adapter) Forget() error {
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.env != "" {
		return cli.Reject()
	}
	if e := os.Remove(a.path); e != nil && !errors.Is(e, os.ErrNotExist) {
		return cli.Reject()
	}
	if path := a.socketPath(); path != "" {
		if e := os.Remove(path); e != nil && !errors.Is(e, os.ErrNotExist) {
			return cli.Reject()
		}
		a.setAppToken("")
	}
	a.generation++
	a.installationBot = ""
	a.verifiedUntil = time.Time{}
	a.selfLookup = time.Time{}
	a.members = nil
	a.token = ""
	a.team = ""
	a.user = ""
	a.files = nil
	a.auth = personal{}
	a.unsaved = false
	a.diagnostic = signIn
	return nil
}

// Authorization contains an already verified user grant. Never serialize the grant.
type Authorization struct {
	Team string
	Self p.SelfInfo
	auth personal
}

func (a *Adapter) Scopes() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return Authorization{auth: a.auth}.Scopes()
}

var validScope = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,100}$`)

func (g Authorization) Scopes() []string {
	if g.auth.Scope == "" {
		return []string{}
	}
	var result = []string{}
	for _, scope := range strings.Split(g.auth.Scope, ",") {
		scope = strings.TrimSpace(scope)
		if validScope.MatchString(scope) && !credentialText.MatchString(scope) && scope != g.auth.App.Secret && scope != g.auth.Refresh {
			result = append(result, scope)
		}
	}
	return result
}
func (a *Adapter) VerifyToken(ctx context.Context, token, team string) (Authorization, error) {
	if !personalToken(token) {
		return Authorization{}, cli.Reject()
	}
	return a.verify(ctx, personal{grant: grant{Token: token}}, team)
}
func (a *Adapter) verify(ctx context.Context, c personal, team string) (Authorization, error) {
	trial := &Adapter{pinned: team, auth: personal{grant: grant{User: c.User}, App: c.App}, token: c.Token, transport: a.transport, retry: map[string]time.Time{}}
	trial.mu.Lock()
	defer trial.mu.Unlock()
	self, e := trial.identity(ctx, "")
	if e != nil || c.User != "" && c.User != trial.user {
		return Authorization{}, cli.Reject()
	}
	c.User = trial.user
	c.Scope = first(trial.auth.Scope, c.Scope)
	tid, _, _ := strings.Cut(trial.team, "/")
	c.Team = tid
	return Authorization{tid, *self, c}, nil
}
func (a *Adapter) Install(g Authorization) error {
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.env != "" || g.auth.Team != g.Team || g.auth.User == "" ||
		(a.pinned != "" && a.pinned != g.Team) ||
		(a.team != "" && a.team != g.Team+"/"+g.auth.User) ||
		(a.auth.User != "" && a.auth.User != g.auth.User) {
		return cli.Reject()
	}
	if writePrivate(a.path, g.auth) != nil {
		return cli.Reject()
	}
	a.generation++
	a.installationBot = ""
	a.verifiedUntil = time.Time{}
	a.selfLookup = time.Time{}
	a.members = nil
	a.pinned = g.Team
	a.token = g.auth.Token
	a.auth = g.auth
	a.unsaved = false
	a.team = g.Team + "/" + g.auth.User
	a.user = g.auth.User
	a.files = nil
	a.names = nil
	a.cache = nil
	a.peerCursor = 0
	a.usersUntil = time.Time{}
	a.expires = time.Time{}
	a.diagnostic = owner.Said{}
	a.authInvalid = false
	return nil
}

// Slack's error descriptions and transport errors can contain credentials.
// Expose only known codes and local text, even on the browser completion page.
type OAuthError struct {
	Code string
	Said owner.Said
}

func (e *OAuthError) Error() string { return e.Said.Text }
func (e *OAuthError) Unwrap() error { return e.Said }

func authRejection(code string, status int) *OAuthError {
	why := authFailed
	switch code {
	case "invalid_code_verifier", "bad_code_verifier", "invalid_request", "invalid_arguments", "invalid_client_id", "invalid_client", "bad_client_secret", "invalid_client_secret", "invalid_scope", "invalid_team_for_non_distributed_app", "unsupported_grant_type", "missing_scope", "not_allowed_token_type":
	case "invalid_code", "bad_state", "code_already_used", "invalid_grant":
		why = p.SignInExpired
	case "access_denied":
		why = p.SignInDenied
	case "bad_redirect_uri", "invalid_redirect_uri", "redirect_uri_mismatch":
		why = owner.Say("slack.redirect", "Slack does not know the address of this app. Add the redirect URL shown under Advanced to your Slack app.")
	case "token_expired", "invalid_auth", "not_authed", "token_revoked", "account_inactive", "invalid_refresh_token", "refresh_token_revoked", "invalid_token", "bad_refresh_token":
		why = owner.Say("slack.reauthorize", "Slack ended this sign-in. Authorize the account again.")
	case "rate_limited", "ratelimited":
		why = p.SlowDown
	case "service_unavailable", "request_timeout", "internal_error":
		why = later
	default:
		code = "invalid_response"
		if status != http.StatusOK {
			code = fmt.Sprintf("HTTP %d", status)
		}
		if status == http.StatusTooManyRequests {
			why = p.SlowDown
		} else if status >= 500 {
			why = later
		}
	}
	return &OAuthError{code, why.With(code)}
}

// OAuth and manifest methods never pass secrets to a subprocess, URL or error.
func (a *Adapter) post(ctx context.Context, method, token string, form url.Values, out any) error {
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, "https://slack.com/api/"+method, strings.NewReader(form.Encode()))
	if e != nil {
		return cli.Reject()
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := http.Client{Transport: a.transport, Timeout: 25 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, e := client.Do(req)
	if e != nil {
		return &OAuthError{networkCode(e), unreachable(e)}
	}
	defer func() { _ = resp.Body.Close() }()
	b, e := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if e != nil {
		return &OAuthError{networkCode(e), unreachable(e)}
	}
	var status struct {
		OK    bool
		Error string
	}
	if json.Unmarshal(b, &status) != nil || resp.StatusCode != 200 || !status.OK || out != nil && json.Unmarshal(b, out) != nil {
		if resp.StatusCode >= 500 || resp.StatusCode == 429 {
			status.Error = ""
		}
		return authRejection(status.Error, resp.StatusCode)
	}
	return nil
}

// Public PKCE apps must never authenticate the client with a secret, including
// upgrades where the stored app still has the secret returned by Slack.
func (a app) oauthForm(kind string) url.Values {
	form := url.Values{"grant_type": {kind}, "client_id": {a.Client}}
	if !a.PKCE && a.Secret != "" {
		form.Set("client_secret", a.Secret)
	}
	return form
}

func (a *Adapter) refresh(ctx context.Context) error {
	token, generation := a.token, a.generation
	a.mu.Unlock()
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	a.mu.Lock()
	if generation != a.generation {
		return cli.Reject()
	}
	if token != a.token {
		if a.unsaved {
			return a.persistGrant()
		}
		return nil
	}
	c := a.auth
	var res exchange
	form := c.App.oauthForm("refresh_token")
	form.Set("refresh_token", c.Refresh)
	a.mu.Unlock()
	err := a.post(ctx, "oauth.v2.access", "", form, &res)
	a.mu.Lock()
	a.verifiedUntil = time.Time{}
	if err != nil {
		why, _ := owner.Find(err)
		a.diagnostic = owner.Say("slack.renew_failed", "The Slack sign-in could not be renewed. {why}", "why", why).With(why.Detail)
		var failure *OAuthError
		if errors.As(err, &failure) && invalidLogin(failure.Code) {
			a.authInvalid = true
		}
		return cli.Reject()
	}
	if res.Team.ID != "" && res.Team.ID != a.pinned || res.AppID != "" && c.App.ID != "" && res.AppID != c.App.ID {
		a.diagnostic = otherAccount.With("renewal")
		a.authInvalid = true
		return cli.Reject()
	}
	g := res.grant
	if !c.App.Bot && res.UserGrant.Token != "" {
		g = res.UserGrant
	}
	if g.Refresh == "" || c.update(g) != nil {
		a.diagnostic = signIn.With("renewal")
		return cli.Reject()
	}
	a.auth = c
	a.token = c.Token
	a.authInvalid = false
	// Rotation consumes the old refresh token. Retain the new grant in memory
	// if the disk is temporarily unavailable and retry persistence on next use.
	a.unsaved = true
	return a.persistGrant()
}

func (a *Adapter) persistGrant() error {
	if writePrivate(a.path, a.auth) != nil {
		a.diagnostic = NotStored
		return cli.Reject()
	}
	a.unsaved = false
	return nil
}
