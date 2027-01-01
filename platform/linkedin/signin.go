package linkedin

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/alibaba/cc-stand/internal/owner"
	p "github.com/alibaba/cc-stand/platform"
)

const (
	signInLife   = 30 * time.Minute
	clockSkew    = time.Minute
	statePurpose = "linkedin-connect."
)

// Grant is a signed-in LinkedIn account the connector confirmed.
type Grant struct {
	Flow, Account string
	Self          Person
}

type flow struct {
	account string // Set when an existing account signs in again.
	expires time.Time
	checked time.Time
	used    bool
}

// SignIn runs the hosted sign-in. The returned address carries a state only
// this daemon can sign, and each one is accepted once.
type SignIn struct {
	base  *Adapter
	mu    sync.Mutex
	flows map[string]*flow
}

func NewSignIn(base *Adapter) *SignIn { return &SignIn{base: base, flows: map[string]*flow{}} }

type ticket struct {
	ID string `json:"id"`
	At int64  `json:"at"`
}

func (s *shared) sign(body string) string {
	mac := hmac.New(sha256.New, []byte(s.serviceKey()))
	_, _ = mac.Write([]byte(statePurpose + body))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *shared) signState(t ticket) string {
	raw, _ := json.Marshal(t)
	body := base64.RawURLEncoding.EncodeToString(raw)
	return body + "." + s.sign(body)
}

func (s *shared) readState(value string) (ticket, bool) {
	body, mac, _ := strings.Cut(value, ".")
	var t ticket
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if s.serviceKey() == "" || err != nil || !hmac.Equal([]byte(mac), []byte(s.sign(body))) || json.Unmarshal(raw, &t) != nil {
		return ticket{}, false
	}
	age := s.now().Sub(time.UnixMilli(t.At))
	return t, age >= -clockSkew && age < signInLife
}

// Start opens a hosted page for a new account, or for one whose session ended.
func (s *SignIn) Start(ctx context.Context, again *Adapter, redirect string) (id, link string, err error) {
	if !s.base.KeyConfigured() {
		return "", "", refuse(noKey)
	}
	accountID := ""
	if again != nil {
		if accountID, _ = again.snapshot(); accountID != "" {
			found, err := s.base.api.account(ctx, accountID)
			if err != nil {
				return "", "", err
			}
			if found == nil {
				accountID = "" // The connector lost it: add it anew.
			}
		}
	}
	var nonce [24]byte
	_, _ = rand.Read(nonce[:])
	id = base64.RawURLEncoding.EncodeToString(nonce[:])
	now := s.base.now()
	state := s.base.signState(ticket{ID: id, At: now.UnixMilli()})
	expires := now.Add(signInLife)
	link, err = s.base.api.authLink(ctx, redirect, state, accountID, s.base.domain, expires)
	if status(err) == 400 && strings.HasPrefix(redirect, "http://127.0.0.1:") {
		// Some services take a loopback address only by name.
		link, err = s.base.api.authLink(ctx, strings.Replace(redirect, "127.0.0.1", "localhost", 1), state, accountID, s.base.domain, expires)
	}
	if err != nil {
		return "", "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, f := range s.flows {
		if !now.Before(f.expires) {
			delete(s.flows, key)
		}
	}
	s.flows[id] = &flow{account: accountID, expires: expires}
	return id, link, nil
}

func (s *SignIn) Cancel(id string) { s.mu.Lock(); defer s.mu.Unlock(); delete(s.flows, id) }

// Waiting reports a flow whose page has not come back yet.
func (s *SignIn) Waiting(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.flows[id]
	return f != nil && !f.used && s.base.now().Before(f.expires)
}

// claim takes the flow a return belongs to. A failed sign-in comes back
// without its state, so that one is accepted only when no second flow waits.
func (s *SignIn) claim(q url.Values) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.base.now()
	if q.Has("state") {
		t, ok := s.base.readState(q.Get("state"))
		if f := s.flows[t.ID]; ok && len(q["state"]) == 1 && f != nil && !f.used && now.Before(f.expires) {
			f.used = true
			return t.ID, true
		}
		return "", false
	}
	only := ""
	for id, f := range s.flows {
		if f.used || !now.Before(f.expires) {
			continue
		}
		if only != "" {
			return "", false
		}
		only = id
	}
	if only != "" && q.Has("error_type") {
		s.flows[only].used = true
		return only, true
	}
	return "", false
}

// Finish reads the address the hosted page returned to. It trusts nothing in
// it but the signed state and an account the connector itself confirms.
func (s *SignIn) Finish(ctx context.Context, q url.Values) (Grant, error) {
	id, ok := s.claim(q)
	if !ok {
		return Grant{}, refuse(p.SignInExpired)
	}
	grant := Grant{Flow: id, Account: q.Get("account_id")}
	if kind := q.Get("error_type"); kind != "" {
		switch kind {
		case "api/already_exists":
			// The connector keeps one account per member and names it.
			grant.Account = q.Get("error_detail")
		case "canceled", "cancelled":
			return grant, refuse(owner.Say("linkedin.cancelled", "The LinkedIn sign-in was cancelled. Start it again."))
		default:
			return grant, refuse(owner.Say("linkedin.not_completed", "LinkedIn did not complete the sign-in. Start it again."))
		}
	}
	return s.confirm(ctx, grant)
}

var noAccount = owner.Say("linkedin.no_account", "The sign-in returned no LinkedIn account. Start it again.")

func (s *SignIn) confirm(ctx context.Context, grant Grant) (Grant, error) {
	if !accountPattern.MatchString(grant.Account) {
		return grant, refuse(noAccount)
	}
	found, err := s.base.api.account(ctx, grant.Account)
	if err != nil {
		return grant, err
	}
	if found == nil || !strings.EqualFold(string(found.Provider), "linkedin") {
		return grant, refuse(noAccount.With("not held by the connector"))
	}
	if strings.EqualFold(string(found.Status), "disconnected") {
		return grant, refuse(Ended)
	}
	if me, err := s.base.api.profile(ctx, grant.Account, "me"); err == nil && me != nil {
		grant.Self = me.person()
	}
	grant.Self.ID = first(grant.Self.ID, string(found.UserID))
	grant.Self.Name = first(grant.Self.Name, string(found.Name))
	if !memberPattern.MatchString(grant.Self.ID) {
		return grant, refuse(owner.Say("linkedin.no_name", "LinkedIn did not say whose account this is. Try again in a minute."))
	}
	return grant, nil
}

// Recheck settles a repeated sign-in whose page never came back, by asking for
// the account's state. A new account has no ID to ask for.
func (s *SignIn) Recheck(ctx context.Context, id string) (Grant, bool) {
	s.mu.Lock()
	f := s.flows[id]
	now := s.base.now()
	if f == nil || f.used || f.account == "" || now.Sub(f.checked) < 15*time.Second {
		s.mu.Unlock()
		return Grant{}, false
	}
	f.checked = now
	accountID := f.account
	s.mu.Unlock()
	found, err := s.base.api.account(ctx, accountID)
	if err != nil || found == nil || strings.EqualFold(string(found.Status), "disconnected") {
		return Grant{}, false
	}
	s.mu.Lock()
	taken := f.used
	f.used = true
	s.mu.Unlock()
	if taken {
		return Grant{}, false
	}
	grant, err := s.confirm(ctx, Grant{Flow: id, Account: accountID})
	return grant, err == nil
}

// Install stores a confirmed account. Signing in again as the same member
// keeps what was read before, even under a new connector ID.
func (a *Adapter) Install(g Grant) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.st.Self.ID != "" && a.st.Self.ID != g.Self.ID {
		return refuse(owner.Say("linkedin.slot", "Another LinkedIn account is signed in here. Add this one as a new account."))
	}
	next := a.st
	next.Account, next.Self, next.Status = g.Account, g.Self, ""
	if next.ConnectedAt == 0 {
		next.ConnectedAt = a.now().UnixMilli()
	}
	next.NextList, next.Quiet = 0, 0
	if writePrivate(a.path, next) != nil {
		return refuse(owner.Say("linkedin.not_stored", "This LinkedIn account could not be stored. Check disk space and permissions, then try again."))
	}
	a.st, a.problem, a.unsaved = next, owner.Said{}, false
	return nil
}

// Remove ends the LinkedIn session at the connector and forgets it here.
func (a *Adapter) Remove(ctx context.Context) error {
	id, _ := a.snapshot()
	if id != "" {
		if err := a.api.remove(ctx, id); err != nil {
			return err
		}
	}
	if a.Forget() != nil {
		// The session is gone all the same.
		a.update(func(s *state) { s.Status = "gone" })
	}
	return nil
}

// Forget drops the account here only. Another program may use it at the
// connector, which keeps it.
func (a *Adapter) Forget() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	next := state{Self: Person{ID: a.st.Self.ID, Name: a.st.Self.Name}, Day: a.st.Day, Used: a.st.Used}
	if err := writePrivate(a.path, next); err != nil {
		return err
	}
	a.st, a.list, a.unsaved = next, nil, false
	return nil
}
