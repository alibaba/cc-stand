package slackcli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/alibaba/cc-stand/internal/owner"
	p "github.com/alibaba/cc-stand/platform"
	"github.com/coder/websocket"
)

// UserEvents are delivered on behalf of the owner. Their scopes are already
// among those the app requests for reading. Slack has no event for the read
// marker outside the retired RTM API.
var UserEvents = []string{"message.channels", "message.groups", "message.im", "message.mpim", "reaction_added", "reaction_removed"}

var appTokenPattern = regexp.MustCompile(`^xapp-[0-9]+-(A[A-Z0-9]+)-[A-Za-z0-9-]+$`)

type socketFile struct {
	Token string `json:"app_token"`
}

// socket holds the app-level token and the state of its connection. The token
// can only open event connections. It cannot read or send anything.
type socket struct {
	mu        sync.Mutex
	token     string
	loaded    bool
	reconnect context.CancelFunc
	change    chan struct{}
}

// SocketError carries a fixed text. Slack's own text may contain credentials.
type SocketError struct {
	Code string
	Said owner.Said
}

func (e *SocketError) Error() string { return e.Said.Text }
func (e *SocketError) Unwrap() error { return e.Said }

// Only the owner can clear any other failure.
func (e *SocketError) transient() bool { return e.Code == "network" || e.Code == "unavailable" }

func (a *Adapter) teamID() string {
	team, _, _ := strings.Cut(first(a.pinned, a.team), "/")
	return team
}

// socketPath is called with mu held.
func (a *Adapter) socketPath() string {
	team := a.teamID()
	if team == "" || a.path == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(a.path), "slack-socket-"+team+".secret")
}

func (a *Adapter) appToken() string {
	a.mu.Lock()
	path := a.socketPath()
	a.mu.Unlock()
	a.socket.mu.Lock()
	defer a.socket.mu.Unlock()
	if !a.socket.loaded && path != "" {
		var saved socketFile
		if readPrivate(path, &saved) && appTokenPattern.MatchString(saved.Token) {
			a.socket.token = saved.Token
		}
		a.socket.loaded = true
	}
	return a.socket.token
}

// Realtime tells whether an app-level token is stored for this workspace.
func (a *Adapter) Realtime() bool { return a.appToken() != "" }

func (a *Adapter) socketChanged() <-chan struct{} {
	a.socket.mu.Lock()
	defer a.socket.mu.Unlock()
	if a.socket.change == nil {
		a.socket.change = make(chan struct{})
	}
	return a.socket.change
}

func (a *Adapter) setAppToken(token string) {
	a.socket.mu.Lock()
	defer a.socket.mu.Unlock()
	a.socket.token, a.socket.loaded = token, true
	if a.socket.change != nil {
		close(a.socket.change)
	}
	a.socket.change = make(chan struct{})
	if a.socket.reconnect != nil {
		a.socket.reconnect()
	}
}

// SaveAppToken checks a token with Slack before storing it like the other
// Slack credentials. An empty token removes the stored one.
func (a *Adapter) SaveAppToken(ctx context.Context, token string) error {
	a.mu.Lock()
	path, app := a.socketPath(), a.auth.App.ID
	a.mu.Unlock()
	if path == "" {
		return &SocketError{"no_workspace", owner.Say("slack.connect_first", "Connect this workspace first.")}
	}
	if token == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return &SocketError{"storage", owner.Say("slack.token_not_removed", "The token could not be removed from this Mac. Check disk space and permissions, then try again.")}
		}
		a.setAppToken("")
		return nil
	}
	match := appTokenPattern.FindStringSubmatch(token)
	if match == nil || len(token) > 1024 {
		return &SocketError{"invalid_token", owner.Say("slack.socket_token", "That is not an app-level token. It starts with xapp-. You create it on the Slack app page.")}
	}
	if app != "" && match[1] != app {
		return &SocketError{"wrong_app", otherApp}
	}
	if _, err := a.openSocket(ctx, token); err != nil {
		return err
	}
	if writePrivate(path, socketFile{token}) != nil {
		return &SocketError{"storage", owner.Say("slack.token_not_stored", "The token could not be stored on this Mac. Check disk space and permissions, then try again.")}
	}
	a.setAppToken(token)
	return nil
}

func (a *Adapter) openSocket(ctx context.Context, token string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://slack.com/api/apps.connections.open", nil)
	if err != nil {
		return "", &SocketError{"request", unreachable(err)}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := http.Client{Transport: a.transport, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return "", &SocketError{"network", unreachable(err)}
	}
	defer func() { _ = resp.Body.Close() }()
	var d struct {
		OK         bool
		Error, URL string
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&d)
	if !d.OK {
		switch d.Error {
		case "invalid_auth", "not_authed", "token_revoked", "account_inactive", "token_expired":
			return "", &SocketError{"token_refused", owner.Say("slack.socket_token_refused", "Slack refused this app-level token. Create a new one.")}
		case "missing_scope", "not_allowed_token_type":
			return "", &SocketError{"missing_scope", owner.Say("slack.socket_token_scope", "This token is missing a permission. Create one with the scope connections:write.")}
		case "access_denied", "socket_mode_not_enabled", "forbidden":
			return "", &SocketError{"socket_mode_off", noSocketMode}
		}
		return "", &SocketError{"unavailable", owner.Say("slack.events_down", "Slack could not open an event connection. The app keeps trying.")}
	}
	u, err := url.Parse(d.URL)
	if err != nil || u.Scheme != "wss" || u.Host != "slack.com" && !strings.HasSuffix(u.Host, ".slack.com") {
		return "", &SocketError{"unsafe_url", unreadable.With("unexpected address")}
	}
	return d.URL, nil
}

// Reconnect replaces a connection that may have died during sleep.
func (a *Adapter) Reconnect() {
	a.socket.mu.Lock()
	defer a.socket.mu.Unlock()
	if a.socket.reconnect != nil {
		a.socket.reconnect()
	}
}

type envelope struct {
	Type, Reason string
	ID           string `json:"envelope_id"`
	Payload      json.RawMessage
	Info         struct {
		App string `json:"app_id"`
	} `json:"connection_info"`
}

type callback struct {
	Team           string `json:"team_id"`
	EventID        string `json:"event_id"`
	Authorizations []struct {
		Team string `json:"team_id"`
		User string `json:"user_id"`
	}
	Event json.RawMessage
}

// Listen keeps an event connection open while a token is stored. Slack
// replaces each connection regularly. The next one opens before the old one
// ends, and event IDs remove what both deliver. state(true, nil) means that
// events flow from now on, state(false, …) that there may be a gap.
func (a *Adapter) Listen(ctx context.Context, state func(live bool, err error), handle func([]p.Event)) {
	seen := newRecent(4000)
	wait := time.Second
	for ctx.Err() == nil {
		changed := a.socketChanged()
		token := a.appToken()
		if token == "" {
			state(false, nil)
			select {
			case <-ctx.Done():
			case <-changed:
			}
			continue
		}
		run, cancel := context.WithCancel(ctx)
		a.socket.mu.Lock()
		a.socket.reconnect = cancel
		a.socket.mu.Unlock()
		started := time.Now()
		err := a.stream(run, token, seen, state, handle)
		asked := run.Err() != nil
		cancel()
		if ctx.Err() != nil {
			return
		}
		state(false, err)
		if asked || time.Since(started) > time.Minute {
			wait = time.Second
		}
		if asked {
			continue
		}
		var failure *SocketError
		if errors.As(err, &failure) && !failure.transient() {
			wait = 10 * time.Minute
		}
		select {
		case <-ctx.Done():
		case <-changed:
			wait = time.Second
		case <-time.After(wait):
			wait = min(2*wait, time.Minute)
		}
	}
}

func (a *Adapter) dial(ctx context.Context, token string) (*websocket.Conn, error) {
	link, err := a.openSocket(ctx, token)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	// The same transport as every other Slack request, so its proxy applies.
	conn, _, err := websocket.Dial(ctx, link, &websocket.DialOptions{HTTPClient: &http.Client{Transport: a.transport}})
	if err != nil {
		return nil, &SocketError{"network", unreachable(err)}
	}
	conn.SetReadLimit(4 << 20)
	return conn, nil
}

// stream serves one connection and, when Slack asks for it, its successors.
func (a *Adapter) stream(ctx context.Context, token string, seen *recent, state func(bool, error), handle func([]p.Event)) error {
	ctx, cancel := context.WithCancel(ctx)
	conn, err := a.dial(ctx, token)
	if err != nil {
		cancel()
		return err
	}
	type result struct {
		conn    *websocket.Conn
		refresh bool
		err     error
	}
	results := make(chan result)
	report := func(r result) {
		select {
		case results <- r:
		case <-ctx.Done():
		}
	}
	var readers sync.WaitGroup
	defer readers.Wait()
	defer cancel()
	serve := func(conn *websocket.Conn) {
		readers.Add(1)
		go func() {
			defer readers.Done()
			defer func() { _ = conn.CloseNow() }()
			err := a.receive(ctx, conn, seen, state, handle, func() { report(result{conn: conn, refresh: true}) })
			report(result{conn: conn, err: err})
		}()
	}
	serve(conn)
	current := conn
	for {
		select {
		case <-ctx.Done():
			return nil
		case r := <-results:
			if r.conn != current {
				continue // A predecessor has ended.
			}
			if !r.refresh {
				return r.err
			}
			if current, err = a.dial(ctx, token); err != nil {
				return err
			}
			serve(current)
		}
	}
}

func (a *Adapter) receive(ctx context.Context, conn *websocket.Conn, seen *recent, state func(bool, error), handle func([]p.Event), refresh func()) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		// A connection that died silently, as during sleep, is found within a minute.
		tick := time.NewTicker(30 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			ping, done := context.WithTimeout(ctx, 10*time.Second)
			err := conn.Ping(ping)
			done()
			if err != nil {
				cancel()
				return
			}
		}
	}()
	lost := &SocketError{"network", owner.Say("slack.events_lost", "The event connection to Slack broke off. The app connects again on its own.")}
	asked := false
	for {
		_, raw, err := conn.Read(ctx)
		if err != nil {
			return lost
		}
		var env envelope
		if json.Unmarshal(raw, &env) != nil {
			continue
		}
		if env.ID != "" {
			// Slack repeats what is not acknowledged within three seconds.
			// Polling covers an event lost after this point.
			ack, _ := json.Marshal(object{"envelope_id": env.ID})
			write, done := context.WithTimeout(ctx, 5*time.Second)
			err = conn.Write(write, websocket.MessageText, ack)
			done()
			if err != nil {
				return lost
			}
		}
		switch env.Type {
		case "hello":
			a.mu.Lock()
			app := a.auth.App.ID
			a.mu.Unlock()
			if app != "" && env.Info.App != "" && env.Info.App != app {
				return &SocketError{"wrong_app", otherApp}
			}
			state(true, nil)
		case "disconnect":
			if env.Reason == "link_disabled" {
				return &SocketError{"socket_mode_off", noSocketMode}
			}
			if !asked {
				asked = true
				refresh()
			}
		case "events_api":
			var c callback
			if json.Unmarshal(env.Payload, &c) != nil || c.EventID != "" && !seen.add(c.EventID) {
				continue
			}
			if events := a.events(ctx, c); len(events) > 0 {
				handle(events)
			}
		}
	}
}

// events maps a callback for this owner. Anything else is ignored.
func (a *Adapter) events(ctx context.Context, c callback) []p.Event {
	a.mu.Lock()
	defer a.mu.Unlock()
	mine := len(c.Authorizations) == 0 && c.Team == a.teamID()
	for _, auth := range c.Authorizations {
		mine = mine || auth.User == a.user && (auth.Team == a.teamID() || c.Team == a.teamID())
	}
	if !mine || a.team == "" || a.user == "" {
		return nil
	}
	var e struct {
		message
		Type, Channel, Reaction string
		Changed                 message `json:"message"`
		Previous                message `json:"previous_message"`
		DeletedTS               string  `json:"deleted_ts"`
		Item                    struct{ Type, Channel, TS string }
	}
	// Keep a credential that someone pasted into a message out of the
	// database, as reads through the Web API do.
	if json.Unmarshal(credentialText.ReplaceAll(c.Event, []byte("[redacted]")), &e) != nil {
		return nil
	}
	switch e.Type {
	case "reaction_added", "reaction_removed":
		if e.Item.Type != "message" {
			return nil
		}
		return []p.Event{{Conversation: e.Item.Channel, Reaction: &p.ReactionChange{MessageID: e.Item.TS, Emoji: glyph(e.Reaction), User: e.User, Removed: e.Type == "reaction_removed"}}}
	case "message":
	default:
		return nil
	}
	x, revised := e.message, false
	switch e.Subtype {
	case "message_changed":
		x, revised = e.Changed, true
	case "message_deleted":
		x, revised = message{TS: e.DeletedTS, Thread: e.Previous.Thread, Subtype: "tombstone"}, true
	case "message_replied":
		return nil
	}
	at, err := parseTS(x.TS)
	if err != nil {
		return nil
	}
	source := p.Source{Target: e.Channel, ConversationID: e.Channel, Profile: a.team}
	a.ensureUsers()
	lookups := 0
	m, err := a.convert(x, at, source, "", func(id string) string {
		if name := a.names[id]; name != "" || lookups >= 3 {
			return name
		}
		lookups++
		look, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		return a.userName(look, id)
	})
	if err != nil {
		return nil
	}
	return []p.Event{{Conversation: e.Channel, Message: &m, Revised: revised}}
}

// recent is a bounded set of event IDs.
type recent struct {
	mu    sync.Mutex
	ids   map[string]bool
	order []string
	next  int
}

func newRecent(n int) *recent { return &recent{ids: map[string]bool{}, order: make([]string, n)} }
func (r *recent) add(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ids[id] {
		return false
	}
	delete(r.ids, r.order[r.next])
	r.order[r.next], r.ids[id] = id, true
	r.next = (r.next + 1) % len(r.order)
	return true
}
