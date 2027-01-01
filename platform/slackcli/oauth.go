package slackcli

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	"github.com/alibaba/cc-stand/internal/owner"
)

type Options struct {
	Bot      bool   `json:"bot"`
	PKCE     *bool  `json:"pkce"`
	Team     string `json:"teamId"`
	Config   string `json:"configToken"`
	Client   string `json:"clientId"`
	Secret   string `json:"clientSecret"`
	Recreate bool   `json:"recreate"`
	Upload   bool   `json:"upload"`
	Direct   bool   `json:"direct"`
}

func (o Options) scopes() []string {
	s := []string{"channels:read", "groups:read", "im:read", "mpim:read", "channels:history", "groups:history", "im:history", "mpim:history", "users:read", "search:read", "reactions:read", "chat:write", "reactions:write", "files:read"}
	if o.Bot {
		// search:read is a user scope. Bot grants are a separate opt-in.
		s = append(slices.DeleteFunc(s, func(scope string) bool { return scope == "search:read" }), "chat:write.customize")
	}
	if o.Direct {
		s = append(s, "im:write")
	}
	if o.Upload {
		s = append(s, "files:write")
	}
	return s
}
func (o Options) public() bool { return o.PKCE == nil || *o.PKCE }
func (o Options) Manifest(redirect string) object {
	scopes := object{"user": o.scopes()}
	manifest := object{"display_information": object{"name": "CC-Stand", "description": "Read and reply to your Slack messages on this device."}, "oauth_config": object{"pkce_enabled": o.public(), "redirect_urls": []string{redirect}, "scopes": scopes}}
	if o.Bot {
		delete(scopes, "user")
		scopes["bot"] = o.scopes()
		manifest["features"] = object{"bot_user": object{"display_name": "CC-Stand"}}
	}
	if !o.Bot {
		manifest["settings"] = object{"event_subscriptions": object{"user_events": UserEvents}, "socket_mode_enabled": true, "org_deploy_enabled": false}
	}
	return manifest
}

type pending struct {
	verifier string
	team     string
	app      app
	expires  time.Time
}
type OAuth struct {
	base    *Adapter
	setup   sync.Mutex
	mu      sync.Mutex
	pending map[string]pending
}

func NewOAuth(base *Adapter) *OAuth { return &OAuth{base: base, pending: map[string]pending{}} }

var clientPattern = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,128}$`)

func (o *OAuth) appPath(team string) string {
	return filepath.Join(filepath.Dir(o.base.path), "slack-app-"+team+".secret")
}

func (o *OAuth) configure(ctx context.Context, opt Options, redirect string) (app, error) {
	scopes, events := strings.Join(opt.scopes(), ","), strings.Join(UserEvents, ",")
	if opt.Client != "" || opt.Secret != "" || !opt.public() {
		if strings.Contains(opt.Client, "xox") || !clientPattern.MatchString(opt.Client) || opt.Config != "" || opt.Recreate {
			return app{}, owner.Say("slack.client_id", "That is not a Client ID. Copy it from Basic Information on the Slack app page. It looks like 1234.5678.")
		}
		if opt.public() {
			opt.Secret = ""
		} else if opt.Secret == "" {
			return app{}, owner.Say("slack.client_secret", "The Client Secret is missing. Copy it from Basic Information on the Slack app page.")
		}
		return app{Bot: opt.Bot, PKCE: opt.public(), Client: opt.Client, Secret: opt.Secret, Redirect: redirect, Scopes: scopes}, nil
	}
	o.setup.Lock()
	defer o.setup.Unlock()
	path := o.appPath(opt.Team)
	var a app
	if !opt.Recreate {
		if _, err := os.Lstat(path); err == nil && !readPrivate(path, &a) {
			return app{}, owner.Say("slack.saved_app_unreadable", "The saved Slack app could not be read. Check the permissions of its file, or enter the app again.")
		}
		if a.Client != "" && (a.PKCE || !a.Managed && a.Secret != "") && a.Redirect == redirect && a.Scopes == scopes {
			// An app from before event subscriptions still signs in. Add them
			// when this device may change the app.
			if a.Events == events || !a.Managed || opt.Config == "" && developers()[opt.Team].Token == "" {
				return a, nil
			}
		}
		if a.Client != "" && !a.Managed {
			return app{}, owner.Say("slack.app.credentials", "Your Slack app needs the current settings. Update it with the manifest, then enter its credentials again.")
		}
	}
	token := opt.Config
	var d developer
	rotated := false
	if token == "" {
		d = developers()[opt.Team]
		if d.Token == "" {
			return app{}, owner.Say("slack.app.none", "This Mac has no Slack app for this workspace yet. Create the app in the browser.")
		}
		token = d.Token
		if d.due() {
			var err error
			token, err = o.base.rotateDeveloper(ctx, d)
			if err != nil {
				return app{}, err
			}
			rotated = true
		}
	} else {
		var identity struct {
			Team string `json:"team_id"`
		}
		if err := o.base.post(ctx, "auth.test", token, url.Values{}, &identity); err != nil {
			return app{}, err
		}
		if identity.Team != opt.Team {
			return app{}, owner.Say("slack.config_token", "This token belongs to another workspace. Check the token and the workspace ID.")
		}
	}
	body := object{"manifest": opt.Manifest(redirect)}
	method := "create"
	if a.ID != "" {
		body["app_id"] = a.ID
		method = "update"
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return app{}, badManifest
	}
	_, err = o.base.manifestRequest(ctx, "validate", token, payload)
	var failure *ManifestError
	if !rotated && d.Refresh != "" && errors.As(err, &failure) && failure.Code == "token_expired" {
		token, err = o.base.rotateDeveloper(ctx, d)
		if err == nil {
			_, err = o.base.manifestRequest(ctx, "validate", token, payload)
		}
	}
	if err != nil {
		return app{}, err
	}
	result, err := o.base.manifestRequest(ctx, method, token, payload)
	if err != nil {
		return app{}, err
	}
	if method == "create" {
		if result.ID == "" || !clientPattern.MatchString(result.Credentials.Client) || result.Credentials.Secret == "" {
			return app{}, manifestError("creation", "incomplete_credentials", "", owner.Say("slack.incomplete_app", "Slack made the app, but did not return its credentials. Open it on the Slack website and enter them under Advanced."))
		}
		a = app{ID: result.ID, Client: result.Credentials.Client, Secret: result.Credentials.Secret, Managed: true}
	}
	a.PKCE = true
	a.Redirect = redirect
	a.Scopes = scopes
	a.Bot = opt.Bot
	a.Events = events
	if writePrivate(path, a) != nil {
		return app{}, owner.Say("slack.made_not_stored", "The Slack app was made, but could not be stored on this Mac. Check disk space, then look at your apps in Slack before you try again.")
	}
	return a, nil
}

func (opt Options) Target() string {
	if opt.Team == "" && opt.Config == "" && opt.Client == "" {
		if teams := Teams(); len(teams) == 1 {
			opt.Team = teams[0].ID
		}
	}
	return opt.Team
}

func (o *OAuth) Start(ctx context.Context, opt Options, redirect string) (string, string, error) {
	opt.Team = opt.Target()
	if !ValidTeam(opt.Team) {
		return "", "", TeamMissing
	}
	a, err := o.configure(ctx, opt, redirect)
	if err != nil {
		return "", "", err
	}
	var nonce [32]byte
	rand.Read(nonce[:])
	state := base64.RawURLEncoding.EncodeToString(nonce[:])
	query := url.Values{"client_id": {a.Client}, "team": {opt.Team}, "user_scope": {a.Scopes}, "redirect_uri": {redirect}, "state": {state}}
	if a.Bot {
		query.Del("user_scope")
		query.Set("scope", a.Scopes)
	}
	var verifier string
	if a.PKCE {
		var proof [32]byte
		rand.Read(proof[:])
		verifier = base64.RawURLEncoding.EncodeToString(proof[:])
		digest := sha256.Sum256([]byte(verifier))
		query.Set("code_challenge_method", "S256")
		query.Set("code_challenge", base64.RawURLEncoding.EncodeToString(digest[:]))
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	for k, v := range o.pending {
		if v.team == opt.Team || !time.Now().Before(v.expires) {
			delete(o.pending, k)
		}
	}
	o.pending[state] = pending{team: opt.Team, app: a, verifier: verifier, expires: time.Now().Add(10 * time.Minute)}
	return "https://slack.com/oauth/v2/authorize?" + query.Encode(), opt.Team, nil
}
func (o *OAuth) Finish(ctx context.Context, state, code, redirect string) (Authorization, error) {
	o.mu.Lock()
	flow, ok := o.pending[state]
	delete(o.pending, state)
	o.mu.Unlock()
	a := flow.app
	if !ok || a.PKCE && flow.verifier == "" || !time.Now().Before(flow.expires) || code == "" || len(code) > 4096 || a.Redirect != redirect {
		return Authorization{}, cli.Reject()
	}
	form := a.oauthForm("authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirect)
	if a.PKCE {
		form.Set("code_verifier", flow.verifier)
	}
	var res exchange
	if err := o.base.post(ctx, "oauth.v2.access", "", form, &res); err != nil {
		return Authorization{}, err
	}
	if res.Team.ID != flow.team {
		return Authorization{}, &OAuthError{"workspace_mismatch", owner.Say("slack.wrong_workspace", "You allowed a different workspace. Try again and pick the right workspace at the top right of the Slack page.").With(flow.team)}
	}
	if res.UserGrant.User == "" || a.ID != "" && res.AppID != "" && res.AppID != a.ID {
		return Authorization{}, &OAuthError{"app_or_user_mismatch", otherAccount}
	}
	a.ID = first(a.ID, res.AppID)
	c := personal{App: a}
	gnt := res.UserGrant
	if a.Bot {
		// Bind the installation to Slack's authorizing human, never the bot user.
		gnt = res.grant
		gnt.User = res.UserGrant.User
	}
	if c.update(gnt) != nil {
		return Authorization{}, &OAuthError{"invalid_user_grant", authFailed.With("invalid_user_grant")}
	}
	g, e := o.base.verify(ctx, c, flow.team)
	if e == nil && !a.Managed {
		o.setup.Lock()
		defer o.setup.Unlock()
		e = writePrivate(o.appPath(flow.team), a)
	}
	return g, e
}
