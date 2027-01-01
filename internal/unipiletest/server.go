// Package unipiletest imitates the parts of Unipile's v2 REST API that the
// LinkedIn connector uses. It listens on loopback only and knows no real data.
package unipiletest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Key is an obvious fake the server accepts.
const Key = "test-unipile-key-1234567890"

type Message struct {
	ID          string           `json:"id"`
	ChatID      string           `json:"chat_id"`
	SenderID    string           `json:"sender_id"`
	IsSender    bool             `json:"is_sender"`
	Timestamp   string           `json:"timestamp"`
	Text        string           `json:"text"`
	IsEvent     bool             `json:"is_event"`
	Attachments []map[string]any `json:"attachments,omitempty"`
}

type Chat struct {
	ID       string
	Inbox    string
	Person   string // Member ID of the other side, empty for a group.
	Name     string
	Unread   int
	Messages []Message
}

type Person struct {
	ID, Slug, Name, Headline string
	Distance                 string // FIRST_DEGREE and so on.
	InMail                   bool
}

type Account struct {
	ID, Status string
	Me         Person
	People     []Person
	Chats      []*Chat
	Invited    []string // Member IDs with an invitation out.
}

// Fault answers matching calls with a status, or drops them for status 0.
// After lets the call take effect first, like a gateway that lost the answer.
type Fault struct {
	Method, Path string // Path is matched by substring.
	Status       int
	Type, Detail string
	RetryAfter   int
	Times        int
	After        bool
}

type Call struct{ Method, Path, Body string }

type Server struct {
	mu        sync.Mutex
	URL       string // Set by the owner of the listener, for hosted links.
	Now       func() time.Time
	Accounts  []*Account
	SignIn    *Account // Added when someone completes the hosted page.
	Faults    []*Fault
	PerMinute int // Calls a route takes in a minute, 10 like the real one.
	calls     []Call
	recent    map[string][]time.Time
	links     map[string]map[string]any
	seq       int
}

func New() *Server {
	return &Server{Now: time.Now, PerMinute: 10, recent: map[string][]time.Time{}, links: map[string]map[string]any{}}
}

// Demo is one account with a few conversations, for the end-to-end suite.
func Demo() *Server {
	s := New()
	ana := Person{ID: "ACoAAna0001", Slug: "ana-example", Name: "Ana Example", Headline: "Head of Research at Example", Distance: "FIRST_DEGREE"}
	ben := Person{ID: "ACoABen0002", Slug: "ben-example", Name: "Ben Example", Distance: "SECOND_DEGREE"}
	cleo := Person{ID: "ACoACleo0003", Slug: "cleo-example", Name: "Cleo Example", Distance: "SECOND_DEGREE", InMail: true}
	a := &Account{ID: "acc_00000000000000000000000001", Status: "running", Me: Person{ID: "ACoAMe0000", Slug: "owner-example", Name: "Owner Example", Distance: "SELF"}, People: []Person{ana, ben, cleo}}
	s.SignIn = a
	at := time.Now().Add(-3 * time.Hour)
	first := &Chat{ID: "2-YW5hLWNoYXQ=", Inbox: "CLASSIC_PRIMARY", Person: ana.ID, Unread: 1}
	first.Messages = []Message{
		{ID: "CLASSIC_1", SenderID: ana.ID, Timestamp: stamp(at), Text: "Good to meet you at the conference."},
		{ID: "CLASSIC_2", SenderID: a.Me.ID, IsSender: true, Timestamp: stamp(at.Add(time.Minute)), Text: "Likewise. I will write soon."},
		{ID: "CLASSIC_3", SenderID: ana.ID, Timestamp: stamp(at.Add(2 * time.Minute)), Text: "Could you share the slides?"},
	}
	a.Chats = []*Chat{first}
	return s
}

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// Do changes the server's data while it runs.
func (s *Server) Do(change func()) { s.mu.Lock(); defer s.mu.Unlock(); change() }

// Say adds a message from the other side of a chat.
func (s *Server) Say(chatID, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.Accounts {
		for _, c := range a.Chats {
			if c.ID == chatID {
				c.Unread++
				s.append(c, c.Person, false, text)
			}
		}
	}
}

func (s *Server) append(c *Chat, sender string, self bool, text string) string {
	s.seq++
	m := Message{ID: fmt.Sprintf("CLASSIC_n%d", s.seq), SenderID: sender, IsSender: self, Timestamp: stamp(s.Now()), Text: text}
	c.Messages = append(c.Messages, m)
	return m.ID
}

func (s *Server) Calls(method, path string) []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Call
	for _, c := range s.calls {
		if (method == "" || c.Method == method) && strings.Contains(c.Path, path) {
			out = append(out, c)
		}
	}
	return out
}

func (s *Server) Forget() { s.mu.Lock(); defer s.mu.Unlock(); s.calls = nil }

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var body map[string]any
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body)
	if strings.HasPrefix(r.URL.Path, "/hosted/") {
		s.hosted(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/test/") {
		s.control(w, r, body)
		return
	}
	raw, _ := json.Marshal(body)
	s.calls = append(s.calls, Call{r.Method, r.URL.RequestURI(), string(raw)})
	if r.Header.Get("X-API-KEY") != Key {
		problem(w, 401, "api/unauthorized", "Bad key "+r.Header.Get("X-API-KEY"))
		return
	}
	var fault *Fault
	for i, f := range s.Faults {
		if (f.Method == "" || f.Method == r.Method) && strings.Contains(r.URL.Path, f.Path) {
			if fault = f; f.Times > 0 {
				if f.Times--; f.Times == 0 {
					s.Faults = slices.Delete(s.Faults, i, i+1)
				}
			}
			break
		}
	}
	if fault != nil {
		if fault.After {
			s.route(discard{http.Header{}}, r, body)
		}
		if fault.Status == 0 {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
		if fault.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(fault.RetryAfter))
		}
		problem(w, fault.Status, fault.Type, fault.Detail)
		return
	}
	s.route(w, r, body)
}

type discard struct{ h http.Header }

func (d discard) Header() http.Header         { return d.h }
func (d discard) Write(b []byte) (int, error) { return len(b), nil }
func (d discard) WriteHeader(int)             {}

func problem(w http.ResponseWriter, status int, kind, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "Error", "status": status, "type": kind, "title": "Refused", "detail": detail})
}

func answer(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) route(w http.ResponseWriter, r *http.Request, body map[string]any) {
	path := strings.Split(strings.Trim(r.URL.EscapedPath(), "/"), "/")
	for i := range path {
		path[i], _ = url.PathUnescape(path[i])
	}
	if len(path) < 3 || path[0] != "v2" {
		problem(w, 404, "api/not_found", "No such route")
		return
	}
	path = path[1:]
	if path[0] == "auth" && path[1] == "link" && r.Method == "POST" {
		s.seq++
		id := fmt.Sprintf("link%d", s.seq)
		s.links[id] = body
		answer(w, map[string]any{"link": s.URL + "/hosted/" + id})
		return
	}
	if path[0] == "accounts" {
		i := slices.IndexFunc(s.Accounts, func(a *Account) bool { return a.ID == path[1] })
		if i < 0 {
			problem(w, 404, "api/not_found", "Account not found")
			return
		}
		a := s.Accounts[i]
		if r.Method == "DELETE" {
			s.Accounts = slices.Delete(s.Accounts, i, i+1)
			w.WriteHeader(204)
			return
		}
		answer(w, map[string]any{"id": a.ID, "provider": "linkedin", "status": a.Status, "is_locked": false, "user_id": a.Me.ID, "name": "sign-in name"})
		return
	}
	i := slices.IndexFunc(s.Accounts, func(a *Account) bool { return a.ID == path[0] })
	if i < 0 {
		problem(w, 404, "api/not_found", "Account not found")
		return
	}
	a := s.Accounts[i]
	if a.Status == "disconnected" {
		problem(w, 403, "api/account_disconnected", "The account is disconnected")
		return
	}
	name := template(r.Method, path)
	now := s.Now()
	calls := slices.DeleteFunc(s.recent[a.ID+name], func(at time.Time) bool { return now.Sub(at) >= time.Minute })
	if s.recent[a.ID+name] = append(calls, now); s.PerMinute > 0 && len(calls) >= s.PerMinute {
		w.Header().Set("Retry-After", "60")
		problem(w, 429, "api/too_many_requests", "Too many requests")
		return
	}
	q := r.URL.Query()
	switch name {
	case "GET users/:":
		p := a.find(path[2])
		if p == nil {
			problem(w, 404, "api/not_found", "User not found")
			return
		}
		answer(w, map[string]any{"object": "User", "id": p.ID, "public_identifier": p.Slug, "display_name": p.Name, "headline": p.Headline, "specifics": map[string]any{"network_distance": p.Distance, "can_send_inmail": p.InMail}})
	case "GET users/:/chat":
		rows := []map[string]any{}
		for _, c := range a.Chats {
			if c.Person == path[2] {
				rows = append(rows, map[string]any{"chat_id": c.ID, "inbox_id": c.Inbox, "has_history": len(c.Messages) > 0})
			}
		}
		answer(w, map[string]any{"data": rows})
	case "GET users/me/relation-requests":
		rows := []map[string]any{}
		for _, id := range a.Invited {
			rows = append(rows, map[string]any{"id": "inv-" + id, "created_at": stamp(now), "user": map[string]any{"id": id}})
		}
		paginate(w, q, rows)
	case "POST users/me/relation-requests":
		id, _ := body["user_id"].(string)
		if note, _ := body["message"].(string); a.find(id) == nil || len([]rune(note)) > 300 {
			problem(w, 422, "provider/unprocessable_entity", "Cannot invite")
			return
		}
		a.Invited = append(a.Invited, id)
		answer(w, map[string]any{"id": "inv-" + id})
	case "GET inboxes/:/chats":
		rows := []map[string]any{}
		chats := slices.Clone(a.Chats)
		slices.SortStableFunc(chats, func(x, y *Chat) int { return strings.Compare(y.last(), x.last()) })
		for _, c := range chats {
			if c.Inbox == path[2] {
				row := map[string]any{"id": c.ID, "is_1to1": c.Person != "", "is_group": c.Person == "", "last_message_timestamp": c.last(), "unread_count": c.Unread}
				if c.Person != "" {
					row["user_id"] = c.Person
				}
				if c.Name != "" {
					row["name"] = c.Name
				}
				rows = append(rows, row)
			}
		}
		paginate(w, q, rows)
	case "POST inboxes/:/chats/send":
		id, _ := body["users_ids"].(string)
		text, _ := body["text"].(string)
		p := a.find(id)
		inmail := strings.Contains(fmt.Sprint(body["specifics"]), "inmail:true")
		if p == nil || text == "" || p.Distance != "FIRST_DEGREE" && (!inmail || !p.InMail) {
			problem(w, 422, "provider/unprocessable_entity", "Cannot message this person")
			return
		}
		s.seq++
		inbox := "CLASSIC_PRIMARY"
		if inmail {
			inbox = "CLASSIC_INMAIL"
		}
		c := &Chat{ID: fmt.Sprintf("2-chat%d==", s.seq), Inbox: inbox, Person: id}
		a.Chats = append(a.Chats, c)
		answer(w, map[string]any{"chat_id": c.ID, "message_id": []string{s.append(c, a.Me.ID, true, text)}})
	case "GET chats/:/messages":
		c := a.chat(path[2])
		if c == nil {
			problem(w, 404, "api/not_found", "Chat not found")
			return
		}
		rows := make([]map[string]any, 0, len(c.Messages))
		for _, m := range slices.Backward(c.Messages) {
			m.ChatID = c.ID
			raw, _ := json.Marshal(m)
			var row map[string]any
			_ = json.Unmarshal(raw, &row)
			rows = append(rows, row)
		}
		paginate(w, q, rows)
	case "POST chats/:/messages/send":
		c := a.chat(path[2])
		text, _ := body["text"].(string)
		if c == nil || text == "" {
			problem(w, 422, "provider/unprocessable_entity", "Cannot send")
			return
		}
		answer(w, map[string]any{"message_id": s.append(c, a.Me.ID, true, text)})
	case "GET chats/:/messages/:/attachments/:":
		if strings.HasSuffix(r.URL.Path, "/video") {
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write([]byte("\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isomiso2 test video"))
			return
		}
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write([]byte("%PDF-1.4 test file"))
	default:
		problem(w, 404, "api/not_found", "No such route "+name)
	}
}

func template(method string, path []string) string {
	out := []string{}
	for i, part := range path[1:] {
		if i%2 == 1 && (part != "me" || len(path) <= 3) || i == 5 {
			part = ":"
		}
		out = append(out, part)
	}
	name := strings.Join(out, "/")
	for from, to := range map[string]string{"users/:/:": "users/:/chat", "chats/:/messages/:": "chats/:/messages/send"} {
		if name == from {
			name = to
		}
	}
	if strings.HasPrefix(name, "inboxes/:/chats/") {
		name = "inboxes/:/chats/send"
	}
	return method + " " + name
}

func (c *Chat) last() string {
	if len(c.Messages) == 0 {
		return ""
	}
	return c.Messages[len(c.Messages)-1].Timestamp
}

func (a *Account) chat(id string) *Chat {
	for _, c := range a.Chats {
		if c.ID == id {
			return c
		}
	}
	return nil
}

func (a *Account) find(who string) *Person {
	if who == "me" {
		return &a.Me
	}
	for i := range a.People {
		if a.People[i].ID == who || a.People[i].Slug == who {
			return &a.People[i]
		}
	}
	return nil
}

func paginate(w http.ResponseWriter, q url.Values, rows []map[string]any) {
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit < 1 || limit > 100 {
		limit = 20
	}
	from, _ := strconv.Atoi(q.Get("cursor"))
	from = min(max(0, from), len(rows))
	to := min(from+limit, len(rows))
	out := map[string]any{"object": "List", "data": rows[from:to], "next_cursor": nil}
	if to < len(rows) {
		out["next_cursor"] = strconv.Itoa(to)
	}
	answer(w, out)
}

// hosted stands for the page where the owner signs in. Opening it signs in at
// once, or with ?cancel=1 gives up, and returns the browser to the app.
func (s *Server) hosted(w http.ResponseWriter, r *http.Request) {
	link := s.links[strings.TrimPrefix(r.URL.Path, "/hosted/")]
	redirect, _ := link["redirect_uri"].(string)
	u, err := url.Parse(redirect)
	if link == nil || err != nil {
		http.NotFound(w, r)
		return
	}
	q := u.Query()
	id, _ := link["account_id"].(string)
	switch {
	case r.URL.Query().Has("cancel"):
		q.Set("error_type", "canceled")
	case id != "":
		for _, a := range s.Accounts {
			if a.ID == id {
				a.Status = "running"
			}
		}
		q.Set("account_id", id)
		q.Set("state", fmt.Sprint(link["state"]))
	default:
		for _, a := range s.Accounts {
			if a.Me.ID == s.SignIn.Me.ID {
				q.Set("error_type", "api/already_exists")
				q.Set("error_detail", a.ID)
				id = a.ID
			}
		}
		if id == "" {
			s.Accounts = append(s.Accounts, s.SignIn)
			q.Set("account_id", s.SignIn.ID)
			q.Set("provider", "linkedin")
			q.Set("state", fmt.Sprint(link["state"]))
		}
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

// control lets the end-to-end suite change the server from another process.
func (s *Server) control(w http.ResponseWriter, r *http.Request, body map[string]any) {
	text := func(k string) string { v, _ := body[k].(string); return v }
	switch strings.TrimPrefix(r.URL.Path, "/test/") {
	case "calls":
		answer(w, s.calls)
	case "say":
		for _, a := range s.Accounts {
			if c := a.chat(text("chat")); c != nil {
				c.Unread++
				s.append(c, c.Person, false, text("text"))
			}
		}
		answer(w, map[string]any{})
	case "fault":
		status, _ := body["status"].(float64)
		after, _ := body["after"].(bool)
		s.Faults = append(s.Faults, &Fault{Method: text("method"), Path: text("path"), Status: int(status), Type: text("type"), Detail: text("detail"), Times: 1, After: after})
		answer(w, map[string]any{})
	case "status":
		for _, a := range s.Accounts {
			a.Status = text("status")
		}
		answer(w, map[string]any{})
	default:
		http.NotFound(w, r)
	}
}
