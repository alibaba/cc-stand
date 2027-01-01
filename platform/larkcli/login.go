package larkcli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	"github.com/alibaba/cc-stand/internal/owner"
	p "github.com/alibaba/cc-stand/platform"
)

// Batch login omits send_as_user even for the IM domain. Request only the
// capabilities used by this connector, and keep OA separately opt-in.
const SendScope = "im:message.send_as_user"
const ResourceScope = "im:resource"
const DeliveryScopes = SendScope + " " + ResourceScope
const readScopes = "im:chat:read im:message:readonly im:message.group_msg:get_as_user im:message.p2p_msg:get_as_user"
const coreScopes = "offline_access im:chat:read im:chat.members:read im:message:readonly im:message.group_msg:get_as_user im:message.p2p_msg:get_as_user " + DeliveryScopes + " contact:user.base:readonly"
const extraScopes = "im:message.reactions:read im:message.reactions:write_only contact:contact.base:readonly contact:user:search"

func LoginScopes(extras, oa bool) string {
	scopes := coreScopes
	if extras {
		scopes += " " + extraScopes
	}
	if oa {
		scopes += " " + strings.ReplaceAll(approvalScopes, ",", " ")
	}
	return scopes
}

type Device struct {
	URL      string `json:"verification_url"`
	Complete string `json:"verification_uri_complete"`
	UserCode string `json:"user_code"`
	Expires  int    `json:"expires_in"`
	code     string
}

func verificationURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || strings.ContainsAny(raw, "\\ \t\r\n") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return strings.HasSuffix(host, ".feishu.cn") || strings.HasSuffix(host, ".larksuite.com")
}

// Never forward raw streams, hints, or arbitrary URLs to the client. CLI
// messages can contain request bodies, tokens, proxy addresses and local paths.
type LoginError struct {
	Subtype, ConsoleURL string
	Said                owner.Said
}

func (e *LoginError) Error() string { return e.Said.Text }
func (e *LoginError) Unwrap() error { return e.Said }

var (
	Silent      = owner.Say("lark.silent", "The Lark helper on this Mac did not answer. Quit and reopen the app. If this stays, install the app again.")
	ProfileGone = owner.Say("lark.profile_gone", "The sign-in for this organization is gone from this Mac. Set it up again. Your chats stay.")
	Unconfirmed = owner.Say("lark.not_confirmed", "Lark did not confirm the sign-in. Check your access to the app, then try again.")
	noLink      = owner.Say("lark.no_link", "Lark did not start the sign-in. Check the app in the Lark developer console, then try again.")
	notAllowed  = owner.Say("lark.permissions", "The Lark app may not read your messages yet. An admin adds the missing permission in the Lark developer console and publishes the app. Then sign in again.")
)

var subtypePattern = regexp.MustCompile("^[a-z_]{1,48}$")
var consoleScopes = regexp.MustCompile("^[A-Za-z0-9:._,-]+$")

func loginError(stderr, stdout []byte, fallback owner.Said) error {
	e := &LoginError{Said: fallback}
	for _, stream := range [][]byte{stderr, stdout} {
		var doc struct{ Error json.RawMessage }
		raw, _ := cli.Decode(stream)
		if json.Unmarshal(raw, &doc) != nil || len(doc.Error) == 0 {
			continue
		}
		var problem struct {
			Subtype, Message string
			Console          string   `json:"console_url"`
			Missing          []string `json:"missing_scopes"`
		}
		if json.Unmarshal(doc.Error, &problem) != nil {
			_ = json.Unmarshal(doc.Error, &problem.Message)
		}
		if subtypePattern.MatchString(problem.Subtype) {
			e.Subtype = problem.Subtype
		}
		if verificationURL(problem.Console) {
			u, _ := url.Parse(problem.Console)
			if u.Hostname() == "open.feishu.cn" || u.Hostname() == "open.larksuite.com" {
				query := u.Query()
				for key, values := range query {
					switch key {
					case "clientID", "scopes", "app_id":
						continue
					case "q":
						if len(values) == 1 && consoleScopes.MatchString(values[0]) {
							continue
						}
					case "token_type":
						if len(values) == 1 && (values[0] == "user" || values[0] == "tenant") {
							continue
						}
					}
					query.Del(key)
				}
				u.RawQuery = query.Encode()
				u.Fragment = ""
				e.ConsoleURL = u.String()
			}
		}
		msg := strings.ToLower(problem.Message)
		switch {
		case e.Subtype == "not_configured" || strings.Contains(msg, "profile") && strings.Contains(msg, "not found"):
			e.Subtype = "not_configured"
			e.Said = ProfileGone
		case e.Subtype == "invalid_client" || strings.Contains(msg, "app secret"):
			e.Said = owner.Say("lark.app_refused", "Lark did not accept this app. Check the App ID, the App Secret and the region, Feishu or Lark.")
		case strings.Contains(e.Subtype, "scope") || strings.Contains(msg, "scope"):
			var missing []string
			for _, scope := range strings.Fields(LoginScopes(true, true)) {
				if slices.Contains(problem.Missing, scope) || strings.Contains(msg, scope) {
					missing = append(missing, scope)
				}
			}
			e.Said = notAllowed.With(strings.Join(missing, " "))
		case e.Subtype == "transport" || strings.Contains(msg, "timeout") || strings.Contains(msg, "dial tcp"):
			e.Said = owner.Say("lark.unreachable", "Lark did not answer. Check your network, proxy or VPN, then try again.")
		case strings.Contains(msg, "expired") || strings.Contains(e.Subtype, "expired"):
			e.Said = p.SignInExpired
		case strings.Contains(msg, "denied") || strings.Contains(msg, "declined"):
			e.Said = p.SignInDenied
		case strings.Contains(msg, "device") || strings.Contains(msg, "web") || e.Subtype == "unauthorized_client":
			e.Said = owner.Say("lark.device", "This Lark app does not allow the sign-in yet. Turn on web and device authorization for it in the Lark developer console.")
		case strings.Contains(msg, "profile name"):
			e.Said = owner.Say("lark.profile_name", "This profile name cannot be used. Choose another one of up to 64 characters, without spaces.")
		}
		break
	}
	return e
}

func (a *Adapter) loginCommand(ctx context.Context, args ...string) ([]byte, []byte, error) {
	if strings.TrimSpace(a.profile) == "" {
		return nil, nil, cli.Reject()
	}
	cmd, err := cli.Command(ctx, firstNonEmpty(a.binPath, "lark-cli"), "", a.environment(), append([]string{"auth", "login", "--profile", a.profile}, args...)...)
	if err != nil {
		return nil, nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	return out, stderr.Bytes(), err
}

// Only these read permissions have known substitutes, in order of preference.
// User sends require separate consent to im:message.send_as_user even when
// im:message is granted. Group and direct message access also stay explicit.
func matchingScope(granted []string, required string) string {
	if slices.Contains(granted, required) {
		return required
	}
	var alternatives []string
	switch required {
	case SendScope:
		if slices.Contains(granted, "im:message:send_as_user") {
			return SendScope
		}
	case "im:message:readonly":
		alternatives = []string{"im:message"}
	case "im:chat:read":
		alternatives = []string{"im:chat:readonly", "im:chat"}
	case "contact:user.base:readonly":
		alternatives = []string{"contact:contact:readonly", "contact:contact"}
	}
	for _, scope := range alternatives {
		if slices.Contains(granted, scope) {
			return scope
		}
	}
	return ""
}

func hasScope(granted []string, required string) bool {
	return matchingScope(granted, required) != ""
}

// Probe only on explicit sign-in. App permissions guide the request but
// never establish a user's login or replace VerifyLogin's token check.
func (a *Adapter) appScopes(ctx context.Context) ([]string, bool) {
	var app struct {
		TokenType          string
		UserScopes, Scopes []string
	}
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	err := a.call(probe, a.profile, "", &app, "auth", "scopes", "--json")
	cancel()
	var enabled []string
	if err == nil && (app.TokenType == "" || app.TokenType == "user") {
		enabled = app.UserScopes
	}
	userCatalog := enabled != nil
	if !userCatalog && err == nil && app.TokenType == "" {
		// Older app metadata omits token types.
		enabled = app.Scopes
	}
	return enabled, userCatalog
}

// Device login replaces the whole grant. Keep existing permissions, including
// those used by other tools sharing this profile, without adding new domains.
func withGrant(scopes, granted []string) []string {
	for _, scope := range granted {
		if scope == "im:message:send_as_user" {
			scope = SendScope
		}
		if !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	return scopes
}

func (a *Adapter) loginScopes(ctx context.Context, requested string) string {
	if strings.TrimSpace(a.profile) == "" {
		return requested
	}
	enabled, userCatalog := a.appScopes(ctx)
	var status loginStatus
	var granted []string
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if a.call(probe, a.profile, "", &status, "auth", "status", "--json") == nil && status.Identities.User.Available && status.Identities.User.Status != "expired" {
		granted = strings.Fields(status.Identities.User.Scope)
	}
	if len(enabled) == 0 {
		enabled = granted
		userCatalog = false // A previous grant cannot establish the app permission ceiling.
	}
	var scopes []string
	for _, scope := range withGrant(strings.Fields(requested), granted) {
		// An app can allow message reads without enabling user sends.
		// Omit the unavailable permission from OAuth only. VerifyLogin
		// still reports it against the original request for the UI.
		if scope == SendScope && userCatalog && hasScope(enabled, "im:message") && !hasScope(enabled, scope) {
			continue
		}
		selected := firstNonEmpty(matchingScope(enabled, scope), scope)
		if !slices.Contains(scopes, selected) {
			scopes = append(scopes, selected)
		}
	}
	return strings.Join(scopes, " ")
}

func (a *Adapter) StartLogin(ctx context.Context, scopes string) (Device, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return a.startDevice(ctx, a.loginScopes(ctx, scopes))
}

// StartSendLogin requests both user delivery permissions. Feishu can enable
// im:resource during consent even when it isn't in the app catalog yet.
func (a *Adapter) StartSendLogin(ctx context.Context, appID string) (Device, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	enabled, _ := a.appScopes(ctx)
	if enabled != nil && !hasScope(enabled, SendScope) {
		return Device{}, &LoginError{Subtype: "app_scope_not_applied", Said: owner.Say("lark.enable_send", "First turn on the user permission {scope} for the app in the Lark developer console and publish the app. Then authorize again.", "scope", SendScope)}
	}
	var status loginStatus
	if a.call(ctx, a.profile, "", &status, "auth", "status", "--json") != nil || status.AppID != appID || !status.Identities.User.Available || status.Identities.User.Status == "expired" {
		return Device{}, owner.Say("lark.check_profile", "Check this Lark profile and sign in again in Connections.")
	}
	scopes := withGrant(strings.Fields(DeliveryScopes), strings.Fields(status.Identities.User.Scope))
	return a.startDevice(ctx, strings.Join(scopes, " "))
}

func (a *Adapter) startDevice(ctx context.Context, scopes string) (Device, error) {
	stdout, stderr, _ := a.loginCommand(ctx, "--scope", scopes, "--no-wait", "--json")
	var d Device
	var payload struct {
		*Device
		Code string `json:"device_code"`
	}
	payload.Device = &d
	raw, _ := cli.Decode(stdout)
	if json.Unmarshal(raw, &payload) != nil || payload.Code == "" || d.Expires <= 0 || d.Expires > 86400 {
		return Device{}, loginError(stderr, stdout, noLink)
	}
	d.URL = firstNonEmpty(d.Complete, d.URL)
	if !verificationURL(d.URL) {
		return Device{}, noLink.With("invalid authorization link")
	}
	d.code = payload.Code
	return d, nil
}

type loginStatus struct {
	AppID, OpenID string
	Identities    struct {
		User struct {
			Available                                          bool
			Scope, OpenID, UserName, Status, Avatar, AvatarURL string
			Photo                                              string `json:"avatar_url"`
		}
	}
}

func missingReadScopes(scopes []string) []string {
	var missing []string
	for _, scope := range strings.Fields(readScopes) {
		if !hasScope(scopes, scope) {
			missing = append(missing, scope)
		}
	}
	return missing
}

// auth scopes lists app permissions. Only auth status describes the stored
// user grant. A successful login may return ExitAuth with missing_scope.
func (a *Adapter) VerifyLogin(ctx context.Context, requested, appID, userID string) ([]string, error) {
	var status loginStatus
	err := a.call(ctx, a.profile, "", &status, "auth", "status", "--json")
	user := status.Identities.User
	if err != nil || !user.Available || user.Status == "expired" || appID != "" && status.AppID != appID || userID != "" && user.OpenID != userID {
		return nil, owner.Say("lark.not_verified", "Lark could not confirm your account for this app. Sign in again.")
	}
	granted := strings.Fields(user.Scope)
	if missing := missingReadScopes(granted); len(missing) > 0 {
		return nil, &LoginError{Subtype: "missing_scope", Said: notAllowed.With(strings.Join(missing, ", "))}
	}
	var missing []string
	for _, scope := range strings.Fields(requested) {
		if !hasScope(granted, scope) {
			missing = append(missing, scope)
		}
	}
	return missing, nil
}

func (a *Adapter) FinishLogin(ctx context.Context, d Device, requested, appID string) ([]string, error) {
	if d.code == "" {
		return nil, cli.Reject()
	}
	stdout, stderr, err := a.loginCommand(ctx, "--device-code", d.code, "--json")
	var result struct {
		Event   string
		UserID  string `json:"user_open_id"`
		Warning struct{ Type string }
	}
	raw, _ := cli.Decode(stdout)
	if json.Unmarshal(raw, &result) != nil || result.Event != "authorization_complete" || err != nil && result.Warning.Type != "missing_scope" {
		return nil, loginError(stderr, stdout, Unconfirmed)
	}
	return a.VerifyLogin(ctx, requested, appID, result.UserID)
}
