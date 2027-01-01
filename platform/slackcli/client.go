// Package slackcli defaults to personal OAuth credentials. Developer workspaces
// are discovery hints and never authorize a message operation.
package slackcli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	"github.com/alibaba/cc-stand/internal/owner"
	"github.com/alibaba/cc-stand/internal/privatefile"
	p "github.com/alibaba/cc-stand/platform"
)

type object = map[string]any

var (
	botTokenPattern = regexp.MustCompile(`^(?:xoxe\.)?xoxb-[A-Za-z0-9_-]+$`)
	tokenPattern    = regexp.MustCompile(`^(?:xoxe\.)?xoxp-[A-Za-z0-9_-]+$`)
	credentialText  = regexp.MustCompile(`(?:xoxe\.)?xox[pbe]-[a-zA-Z0-9_-]+`)
	workspace       = regexp.MustCompile(`\bT[A-Z0-9]{6,}\b`)
	scopesHeader    = regexp.MustCompile(`(?im)^x-oauth-scopes:[ \t]*([^\r\n]+)`)
	retryHeader     = regexp.MustCompile(`(?im)^retry-after:\s*([0-9]+)`)
	statusHeader    = regexp.MustCompile(`(?im)^HTTP/\S+\s+(\d{3})`)
)

type Adapter struct {
	socket          socket
	files           map[string]string
	installationBot string
	p.ConversationDirectory
	path      string
	pinned    string
	auth      personal
	transport http.RoundTripper
	env       string
	// mu protects state. Network requests use a token snapshot and drop mu.
	// A new installation invalidates outstanding operations, including page loops.
	refreshMu            sync.Mutex
	generation           uint64
	verifiedUntil        time.Time
	verified             p.SelfInfo
	verifiedBin          string
	members              map[string]member
	selfLookup           time.Time
	mu                   sync.Mutex
	token, team, user    string
	diagnostic           owner.Said
	apiError             string // last error code of a rejected call
	authInvalid, unsaved bool
	names                map[string]string
	cache                []p.ActiveConversation
	expires              time.Time
	usersUntil           time.Time
	peerCursor           int
	retry                map[string]time.Time
	spent                map[string]int64
	errorCode            string
	threadLatest         map[string]string
	searchDirect         bool
}

func New(dir string) *Adapter { return NewWithTransport(dir, nil) }
func NewWithTransport(dir string, transport http.RoundTripper) *Adapter {
	if transport == nil {
		transport = defaultTransport()
	}
	a := &Adapter{transport: transport, path: filepath.Join(dir, "slack-user.secret"), env: os.Getenv("CC_STAND_SLACK_USER_TOKEN"), retry: map[string]time.Time{}}
	a.List = a.Conversations
	a.token = a.env
	if a.env == "" && dir != "" {
		// An in-place upgrade of the historical primary stores the same
		// verified grant format as the per-workspace files.
		var saved personal
		if readPrivate(a.path, &saved) && ValidTeam(saved.Team) && saved.User != "" {
			a.auth, a.token, a.pinned = saved, saved.Token, saved.Team
		} else if info, e := os.Lstat(a.path); e == nil && info.Mode().IsRegular() && privatefile.OwnerRW(a.path, info) && info.Size() < 4096 {
			if b, e := os.ReadFile(a.path); e == nil {
				a.token = strings.TrimSpace(string(b))
			}
		}
	}
	return a
}
func init() {
	p.DefaultRegistry.MustRegister(p.Definition{Type: "slack", DisplayName: "Slack", New: func(opts map[string]any) (p.Transport, error) { dir, _ := opts["dir"].(string); return New(dir), nil }})
}

// HistoryLimited lets the scheduler back off without interpreting display text.
func (a *Adapter) HistoryLimited() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return time.Now().Before(a.retry["conversations.history"]) || time.Now().Before(a.retry["conversations.replies"])
}
func (a *Adapter) Diagnostic() owner.Said { a.mu.Lock(); defer a.mu.Unlock(); return a.diagnostic }

// A transport failure says nothing about the validity of a saved grant.
func (a *Adapter) LoggedIn() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.validToken() && !a.authInvalid
}
func invalidLogin(code string) bool {
	switch code {
	case "invalid_auth", "invalid_grant", "invalid_token", "not_authed", "token_revoked", "token_expired", "account_inactive", "not_allowed_token_type", "invalid_refresh_token", "bad_refresh_token", "refresh_token_revoked":
		return true
	}
	return false
}

// Only surface known Slack enums. Even a lowercase string in an error
// response could be private data. Never include response_metadata.
func errorHint(code string) string {
	switch code {
	case "missing_scope", "channel_not_found", "not_in_channel", "invalid_arguments", "invalid_arg_name",
		"invalid_ts_oldest", "invalid_ts_latest", "invalid_ts", "invalid_cursor", "invalid_limit",
		"thread_not_found", "user_not_found", "users_not_found", "file_not_found", "no_permission",
		"message_not_found", "cant_delete_message", "already_reacted", "no_reaction", "is_archived",
		"msg_too_long", "restricted_action", "internal_error", "ratelimited", "rate_limited":
		return code
	}
	if invalidLogin(code) {
		return code
	}
	return ""
}

func pausedUntil(at time.Time) owner.Said {
	return owner.Say("slack.pause", "Slack asked us to slow down. Sync goes on after {time}.", "time", at.Add(time.Minute-1).Format("15:04"))
}

func queryMethod(method string) bool {
	switch method {
	case "conversations.history", "conversations.replies", "conversations.info", "conversations.members",
		"users.conversations", "users.info", "files.info", "search.messages":
		return true
	}
	return false
}

func (a *Adapter) Installed() bool         { _, e := cli.ResolveBinary("slack"); return e == nil }
func (a *Adapter) InvalidateProfileCache() { a.mu.Lock(); defer a.mu.Unlock(); a.expires = time.Time{} }
func (a *Adapter) validToken() bool {
	// Rotating tokens share their prefix with developer credentials. Only allow
	// them after an authenticated user exchange, never via legacy configuration.
	if a.auth.App.Bot {
		return a.pinned != "" && userRef.MatchString(a.auth.User) && botTokenPattern.MatchString(a.token)
	}
	return personalToken(a.token) || a.auth.User != "" && tokenPattern.MatchString(a.token)
}
func (a *Adapter) ActiveProfileSelectors(ctx context.Context) ([]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.validToken() {
		a.diagnostic = signIn
		if a.pinned != "" || os.Getenv("CC_STAND_SLACK_BIN") == "" {
			return nil, nil
		}
		generation := a.generation
		a.mu.Unlock()
		b, e := cli.Run(ctx, "slack", "", nil, 5*time.Second, "auth", "list", "--skip-update")
		a.mu.Lock()
		if generation != a.generation {
			return nil, cli.Reject()
		}
		if e == nil {
			if team := workspace.Find(b); team != nil {
				a.diagnostic = owner.Say("slack.sign_in_workspace", "Workspace {team} · {state}", "team", string(team), "state", signIn)
			}
		}
		return nil, nil
	}
	if _, e := a.identity(ctx, ""); e != nil {
		return nil, e
	}
	return []string{a.team}, nil
}
func (a *Adapter) Identity(ctx context.Context, profile string) (*p.SelfInfo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	who, err := a.identity(ctx, profile)
	if err != nil {
		return nil, err
	}
	if time.Now().After(a.selfLookup) {
		a.selfLookup = time.Now().Add(5 * time.Minute)
		lookup, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		generation := a.generation
		a.userName(lookup, a.user)
		if generation != a.generation || a.authInvalid {
			return nil, cli.Reject()
		}
	}
	if u, ok := a.members[a.user]; ok {
		who.Name = first(u.Profile.Display, u.Profile.Real, u.Name, who.Name)
		who.Avatar = u.avatar()
	}
	return who, nil
}
func (a *Adapter) identity(ctx context.Context, profile string) (*p.SelfInfo, error) {
	if !a.validToken() {
		if a.diagnostic.Text == "" {
			a.diagnostic = signIn
		}
		return nil, cli.Reject()
	}
	if !a.authInvalid && !a.refreshDue() && time.Now().Before(a.verifiedUntil) && a.verifiedBin == os.Getenv("CC_STAND_SLACK_BIN") {
		if profile != "" && profile != a.team {
			return nil, cli.Reject()
		}
		copy := a.verified
		return &copy, nil
	}
	var d struct {
		User, Team string
		ID         string `json:"user_id"`
		TID        string `json:"team_id"`
		Bot        string `json:"bot_id"`
	}
	if e := a.apiLocked(ctx, "auth.test", object{}, &d); e != nil {
		return nil, e
	}
	botID := d.Bot
	if a.auth.App.Bot {
		if d.Bot == "" || d.ID == "" || d.ID == a.auth.User {
			a.authInvalid = true
			return nil, cli.Reject()
		}
		d.ID, d.User, d.Bot = a.auth.User, a.auth.User, ""
	}
	if d.ID == "" || !ValidTeam(d.TID) || (a.pinned != "" && a.pinned != d.TID) || (a.auth.User != "" && a.auth.User != d.ID) || d.Bot != "" || profile != "" && profile != d.TID+"/"+d.ID {
		a.authInvalid = true
		a.diagnostic = otherAccount
		return nil, cli.Reject()
	}
	if a.team != d.TID+"/"+d.ID || a.user != d.ID {
		a.generation++
		a.expires = time.Time{}
		a.names = nil
		a.members = nil
		a.selfLookup = time.Time{}
		a.files = nil
		a.usersUntil = time.Time{}
		a.peerCursor = 0
	}
	a.team = d.TID + "/" + d.ID
	a.user = d.ID
	a.installationBot = botID
	a.authInvalid = false
	a.diagnostic = owner.Say("slack.as_you", "{workspace} · {user} · as you", "workspace", d.Team, "user", d.User)
	a.verified = p.SelfInfo{OpenID: d.ID, UserID: d.ID, Name: d.User, Workspace: first(d.Team, d.TID)}
	a.verifiedUntil = time.Now().Add(5 * time.Minute)
	a.verifiedBin = os.Getenv("CC_STAND_SLACK_BIN")
	copy := a.verified
	return &copy, nil
}

// An HTTP header such as NEL may contain valid JSON. Only decode the body.
func splitResponse(raw []byte) ([]byte, []byte) {
	var header []byte
	for {
		loc := statusHeader.FindIndex(raw)
		if loc == nil {
			return header, raw
		}
		raw = raw[loc[0]:]
		end := bytes.Index(raw, []byte("\r\n\r\n"))
		sep := 4
		if end < 0 {
			end = bytes.Index(raw, []byte("\n\n"))
			sep = 2
		}
		if end < 0 {
			return raw, nil
		}
		header, raw = raw[:end], raw[end+sep:]
		if !bytes.HasPrefix(raw, []byte("HTTP/")) {
			return header, raw
		}
	}
}
func (a *Adapter) api(ctx context.Context, method string, params object, out any) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.apiLocked(ctx, method, params, out)
}
func (a *Adapter) apiLocked(ctx context.Context, method string, params object, out any) error {
	return a.call(ctx, method, params, out, true)
}
func (a *Adapter) refreshDue() bool {
	return a.auth.Refresh != "" && a.auth.Expires > 0 && time.Now().Add(time.Minute).Unix() >= a.auth.Expires
}
func (a *Adapter) call(ctx context.Context, method string, params object, out any, allowRefresh bool) error {
	if a.unsaved && a.persistGrant() != nil {
		return cli.Reject()
	}
	if allowRefresh && a.refreshDue() {
		if err := a.refresh(ctx); err != nil {
			return err
		}
		allowRefresh = false
	}
	if !a.validToken() {
		return cli.Reject()
	}
	if time.Now().Before(a.retry[method]) {
		a.diagnostic = pausedUntil(a.retry[method])
		return cli.Reject()
	}
	generation, token, grant := a.generation, a.token, a.auth
	var result struct {
		OK    *bool
		Error string
		Retry int `json:"retry_after"`
	}
	var response apiResponse
	var e, decodeErr error
	if a.spent == nil {
		a.spent = map[string]int64{}
	}
	a.spent[method]++
	a.errorCode = ""
	a.unlocked(func() {
		response = a.request(ctx, method, params, token)
		if response.failure != nil {
			return
		}
		var data []byte
		data, e = cli.Decode(response.raw)
		if e == nil {
			e = json.Unmarshal(data, &result)
		}
		if e != nil || result.OK == nil || !*result.OK || out == nil {
			return
		}
		// Redact and decode large history pages outside the credential lock.
		if credentialText.Match(data) {
			data = credentialText.ReplaceAll(data, []byte("[redacted]"))
		}
		for _, v := range []string{grant.App.Secret, grant.Refresh} {
			if len(v) >= 8 && bytes.Contains(data, []byte(v)) {
				data = bytes.ReplaceAll(data, []byte(v), []byte("[redacted]"))
			}
		}
		decodeErr = json.Unmarshal(data, out)
	})
	if generation != a.generation {
		return cli.Unknown()
	}
	a.errorCode = result.Error
	if response.failure != nil {
		a.diagnostic = response.diagnostic
		return response.failure
	}
	status, delay, scopes, err := response.status, response.delay, response.scopes, response.err
	if status >= 500 || status == 408 {
		a.diagnostic = later.With(fmt.Sprintf("HTTP %d", status))
		return cli.Unknown()
	}
	if status == 429 || result.Error == "ratelimited" || result.Error == "rate_limited" {
		if delay <= 0 {
			delay = result.Retry
		}
		if delay <= 0 {
			delay = 60
		}
		a.retry[method] = time.Now().Add(time.Duration(delay) * time.Second)
		a.diagnostic = pausedUntil(a.retry[method]).With(errorHint(result.Error))
		return cli.Reject()
	}
	a.apiError = result.Error
	if invalidLogin(result.Error) {
		a.verifiedUntil = time.Time{}
		if token != a.token {
			if allowRefresh && result.Error == "token_expired" {
				return a.call(ctx, method, params, out, false)
			}
			return cli.Reject()
		}
	}
	if method == "chat.postMessage" && params["icon_url"] != nil && (status == 200 || status == 403) && e == nil && result.OK != nil && !*result.OK && result.Error == "missing_scope" {
		return errCustomizeScope
	}
	if status >= 300 && result.Error != "token_expired" {
		a.diagnostic = owner.Say("slack.http", "Slack answered with HTTP {status}. Check your access and your proxy.", "status", status)
		if invalidLogin(result.Error) {
			a.authInvalid = true
			a.diagnostic = signIn
		}
		a.diagnostic = a.diagnostic.With(errorHint(result.Error))
		return cli.Reject()
	}
	if e != nil || result.OK == nil {
		a.diagnostic = unreadable
		if err != nil {
			a.diagnostic = unreachable(err)
		}
		return cli.Unknown()
	}
	if !*result.OK {
		if allowRefresh && result.Error == "token_expired" && a.auth.Refresh != "" {
			if err := a.refresh(ctx); err != nil {
				return err
			}
			return a.call(ctx, method, params, out, false)
		}
		if invalidLogin(result.Error) {
			a.authInvalid = true
			a.diagnostic = signIn.With(errorHint(result.Error))
			return cli.Reject()
		}
		a.diagnostic = owner.Say("slack.refused", "Slack refused a request. Check the permissions in Connections.").With(method + " " + errorHint(result.Error))
		switch result.Error {
		case "missing_scope":
			a.diagnostic = noPermission.With(errorHint(result.Error))
		case "channel_not_found", "not_in_channel", "invalid_arguments", "invalid_arg_name", "invalid_ts_oldest", "invalid_ts_latest", "invalid_cursor", "thread_not_found", "message_not_found", "cant_delete_message", "already_reacted", "no_reaction", "is_archived", "msg_too_long", "restricted_action":
		default:
			return cli.Unknown()
		}
		return cli.Reject()
	}
	if err != nil || decodeErr != nil {
		a.diagnostic = unreadable
		if err != nil {
			a.diagnostic = unreachable(err)
		}
		return cli.Unknown()
	}
	if method == "auth.test" && scopes != "" {
		a.auth.Scope = scopes
	}
	return nil
}

// Callers hold mu on entry and regain it even if a callback panics.
func (a *Adapter) unlocked(fn func()) {
	a.mu.Unlock()
	defer a.mu.Lock()
	fn()
}

type apiResponse struct {
	raw           []byte
	status, delay int
	scopes        string
	diagnostic    owner.Said
	err, failure  error
}

// request uses only immutable transport configuration and request-local values.
func (a *Adapter) request(ctx context.Context, method string, params object, token string) (res apiResponse) {
	query := queryMethod(method)
	vals := url.Values{}
	for k, v := range params {
		if query && (v == nil || v == "") {
			continue
		}
		vals.Set(k, fmt.Sprint(v))
	}

	res.status = 200

	if os.Getenv("CC_STAND_SLACK_BIN") != "" && a.Installed() && !strings.HasPrefix(method, "files.") {
		args := []string{"api", method, "--skip-update", "--include"}
		if query {
			args = append(args, "--method", "GET")
			for k, v := range vals {
				args = append(args, k+"="+v[0])
			}
		} else {
			args = append(args, "--json", cli.JSON(params))
		}
		res.raw, res.err = cli.Run(ctx, "slack", "", []string{"SLACK_USER_TOKEN=" + token}, 30*time.Second, args...)
		header, body := splitResponse(res.raw)
		res.raw = body
		if m := scopesHeader.FindSubmatch(header); m != nil {
			res.scopes = string(m[1])
		}
		if m := statusHeader.FindSubmatch(header); m != nil {
			res.status, _ = strconv.Atoi(string(m[1]))
		}
		if m := retryHeader.FindSubmatch(header); m != nil {
			res.delay, _ = strconv.Atoi(string(m[1]))
		}
	} else {
		if os.Getenv("CC_STAND_SLACK_BIN") != "" && !a.Installed() {
			res.diagnostic = owner.Say("slack.cli_missing", "The Slack CLI named in CC_STAND_SLACK_BIN was not found. Check the path and restart.")
			res.failure = cli.Reject()
			return
		}
		link := "https://slack.com/api/" + method
		verb := "POST"
		var body io.Reader = bytes.NewBufferString(cli.JSON(params))
		if method == "files.getUploadURLExternal" {
			body = strings.NewReader(vals.Encode())
		}
		if query {
			verb = "GET"
			link += "?" + vals.Encode()
			body = nil
		}
		req, e := http.NewRequestWithContext(ctx, verb, link, body)
		if e != nil {
			res.failure = cli.Reject()
			return
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if method == "files.getUploadURLExternal" {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else if !query {
			req.Header.Set("Content-Type", "application/json; charset=utf-8")
		}
		client := http.Client{Transport: a.transport, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, e := client.Do(req)
		if e != nil {
			res.diagnostic = unreachable(e)
			res.failure = cli.Unknown()
			return
		}
		defer func() { _ = resp.Body.Close() }()
		res.status = resp.StatusCode
		res.scopes = resp.Header.Get("X-OAuth-Scopes")
		res.delay, _ = strconv.Atoi(resp.Header.Get("Retry-After"))
		res.raw, res.err = io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	}

	return
}
