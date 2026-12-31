package gmail

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	"github.com/alibaba/cc-stand/internal/owner"
	p "github.com/alibaba/cc-stand/platform"
)

var (
	validKey  = regexp.MustCompile(`^[a-f0-9]{12}$`)
	clientID  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,200}\.apps\.googleusercontent\.com$`)
	appSecret = regexp.MustCompile(`^[a-zA-Z]{16}$`)
)

const (
	scopeSend = "https://www.googleapis.com/auth/gmail.send"
	scopeRead = "https://www.googleapis.com/auth/gmail.readonly"
	scopes    = "openid email profile " + scopeSend + " " + scopeRead
)

// credential is all that signs in to a mailbox. It lives in a 0600 file and in
// this package, and is never put into a message, a log or an error.
type credential struct {
	Email    string   `json:"email"`
	Name     string   `json:"name,omitempty"`
	Aliases  []string `json:"aliases,omitempty"`
	Client   string   `json:"client_id,omitempty"`
	Secret   string   `json:"client_secret,omitempty"`
	Refresh  string   `json:"refresh_token,omitempty"`
	Password string   `json:"app_password,omitempty"`
}

func (c credential) valid() bool {
	return validAddress(c.Email) && (c.Password != "" || c.Refresh != "" && c.Client != "")
}

func delivered(address string) string {
	local, domain, _ := strings.Cut(strings.ToLower(address), "@")
	local, _, _ = strings.Cut(local, "+")
	if domain == "googlemail.com" {
		domain = "gmail.com"
	}
	if domain == "gmail.com" {
		local = strings.ReplaceAll(local, ".", "")
	}
	return local + "@" + domain
}

func (c credential) owns(address string) bool {
	return address != "" && (delivered(address) == delivered(c.Email) ||
		slices.ContainsFunc(c.Aliases, func(alias string) bool { return delivered(alias) == delivered(address) }))
}

// AccountKey names the files and the source of a further mailbox.
func AccountKey(email string) string {
	sum := sha256.Sum256([]byte(delivered(email)))
	return hex.EncodeToString(sum[:6])
}

func writePrivate(path string, data any) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".gmail-*.secret")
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
	if e != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 1<<20 {
		return false
	}
	b, e := os.ReadFile(path)
	return e == nil && json.Unmarshal(b, v) == nil
}

// Client is the owner's own Google OAuth client.
type Client struct {
	ID     string `json:"client_id"`
	Secret string `json:"client_secret"`
}

func (a *Adapter) clientPath() string {
	return filepath.Join(filepath.Dir(a.path), "gmail-client.secret")
}

// OAuthClient returns the client to sign in with. The environment comes first.
func (a *Adapter) OAuthClient() (c Client, fromEnv bool) {
	if a.envID != "" {
		return Client{a.envID, a.envSecret}, true
	}
	readPrivate(a.clientPath(), &c)
	return c, false
}

func (a *Adapter) SaveClient(c Client) error {
	c.ID, c.Secret = strings.TrimSpace(c.ID), strings.TrimSpace(c.Secret)
	if !clientID.MatchString(c.ID) {
		return owner.Say("gmail.client_id", "That is not the client ID of a Google OAuth client. Copy it from Google Cloud. It ends in .apps.googleusercontent.com.")
	}
	if c.Secret == "" || len(c.Secret) > 200 || !ascii(c.Secret) || strings.Contains(c.Secret, " ") {
		return owner.Say("gmail.client_secret", "The client secret is missing or not complete. Copy it from Google Cloud.")
	}
	if writePrivate(a.clientPath(), c) != nil {
		return NotStored
	}
	return nil
}

// NotStored is also what cc-stand reports when it cannot keep an account.
var NotStored = owner.Say("gmail.not_stored", "This account could not be stored. Check disk space and permissions, then try again.")

func random() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// SignIn is one attempt to sign in with Google. It is used once.
type SignIn struct {
	State, URL string
	client     Client
	verifier   string
	redirect   string
}

func (a *Adapter) StartSignIn(redirect, hint string) (SignIn, error) {
	c, _ := a.OAuthClient()
	if !clientID.MatchString(c.ID) {
		return SignIn{}, owner.Say("gmail.client_missing", "Enter the client ID and secret of your Google OAuth client.")
	}
	s := SignIn{State: random(), client: c, verifier: random(), redirect: redirect}
	sum := sha256.Sum256([]byte(s.verifier))
	// Offline access with a fresh consent is what makes Google hand out a
	// refresh token every time, also to an account that agreed before.
	q := url.Values{"client_id": {c.ID}, "redirect_uri": {redirect}, "response_type": {"code"}, "scope": {scopes}, "state": {s.State},
		"access_type": {"offline"}, "prompt": {"consent"}, "code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}}
	if hint != "" {
		q.Set("login_hint", hint)
	}
	s.URL = a.at.Auth + "?" + q.Encode()
	return s, nil
}

type tokenReply struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	ID      string `json:"id_token"`
	Scope   string `json:"scope"`
	TTL     int64  `json:"expires_in"`
}

// Authorization is a proved sign-in that is not stored yet. It is never serialized.
type Authorization struct {
	Email string
	grant credential
}

func (a *Adapter) FinishSignIn(ctx context.Context, s SignIn, code string) (Authorization, error) {
	if code == "" || len(code) > 4096 {
		return Authorization{}, p.SignInExpired.With("no code")
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {s.redirect}, "client_id": {s.client.ID}, "code_verifier": {s.verifier}}
	if s.client.Secret != "" {
		form.Set("client_secret", s.client.Secret)
	}
	var res tokenReply
	if err := tokenRequest(ctx, a.at, form, &res); err != nil {
		if s, _ := owner.Find(err); s.ID == signedOut.ID {
			return Authorization{}, p.SignInExpired.With(s.Detail)
		}
		return Authorization{}, err
	}
	granted := strings.Fields(res.Scope)
	if !slices.Contains(granted, scopeSend) || !slices.Contains(granted, scopeRead) {
		return Authorization{}, notGranted
	}
	if res.Refresh == "" || res.Access == "" {
		return Authorization{}, noAccess
	}
	// The token came straight from Google over TLS, so its claims need no
	// signature check here. The mailbox itself still has to answer.
	var claims struct{ Name string }
	if parts := strings.Split(res.ID, "."); len(parts) == 3 {
		if body, err := base64.RawURLEncoding.DecodeString(parts[1]); err == nil {
			_ = json.Unmarshal(body, &claims)
		}
	}
	grant := credential{Client: s.client.ID, Secret: s.client.Secret, Refresh: res.Refresh, Name: cut(line(claims.Name), 200)}
	b := &apiBox{at: a.at, grant: grant, access: res.Access, until: time.Now().Add(time.Minute), own: func(string) bool { return false }, save: func(credential) {}}
	var profile struct{ EmailAddress string }
	if err := b.get(ctx, "profile", nil, &profile); err != nil {
		return Authorization{}, err
	}
	grant.Email = strings.ToLower(profile.EmailAddress)
	var aliases struct {
		SendAs []struct {
			Email   string `json:"sendAsEmail"`
			Name    string `json:"displayName"`
			Primary bool   `json:"isPrimary"`
		} `json:"sendAs"`
	}
	if b.get(ctx, "settings/sendAs", nil, &aliases) == nil {
		for _, s := range aliases.SendAs {
			if address := strings.ToLower(s.Email); s.Primary {
				grant.Name = firstOf(cut(line(s.Name), 200), grant.Name)
			} else if validAddress(address) && len(grant.Aliases) < 50 {
				grant.Aliases = append(grant.Aliases, address)
			}
		}
	}
	if !grant.valid() {
		return Authorization{}, owner.Say("gmail.no_address", "Gmail returned no address for this account. Try again.")
	}
	return Authorization{grant.Email, grant}, nil
}

// VerifyPassword signs in over IMAP and SMTP with an app password.
func (a *Adapter) VerifyPassword(ctx context.Context, email, password string) (Authorization, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	// Google shows it in four groups. The blanks are no part of it.
	password = strings.Join(strings.Fields(password), "")
	if !validAddress(email) || !ascii(email) {
		return Authorization{}, owner.Say("gmail.address", "Enter the Gmail address.")
	}
	if !appSecret.MatchString(password) {
		return Authorization{}, owner.Say("gmail.password_form", "An app password has 16 letters. Your Google password does not work here.")
	}
	grant := credential{Email: email, Password: password}
	if err := (&imapBox{at: a.at, grant: grant, own: grant.owns}).check(ctx); err != nil {
		return Authorization{}, err
	}
	return Authorization{email, grant}, nil
}

// Install stores a proved sign-in. fresh forgets how far the mailbox was read.
func (a *Adapter) Install(g Authorization, fresh bool) error {
	a.pollMu.Lock()
	defer a.pollMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if !g.grant.valid() || a.grant.Email != "" && a.grant.Email != g.grant.Email {
		return cli.Reject()
	}
	if a.grant.Email != "" {
		g.grant.Name = firstOf(g.grant.Name, a.grant.Name)
		for _, alias := range a.grant.Aliases {
			if !g.grant.owns(alias) {
				g.grant.Aliases = append(g.grant.Aliases, alias)
			}
		}
	}
	if writePrivate(a.path, g.grant) != nil {
		return cli.Reject()
	}
	if fresh {
		a.state = state{}
		_ = os.Remove(a.statePath())
	}
	a.use(g.grant)
	return nil
}

// Forget removes the sign-in and keeps how far the mailbox was read, so that a
// later one goes on from there.
func (a *Adapter) Forget() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := os.Remove(a.path); e != nil && !errors.Is(e, os.ErrNotExist) {
		return cli.Reject()
	}
	a.use(credential{})
	a.box = nil
	a.diagnostic = signedOut
	return nil
}
