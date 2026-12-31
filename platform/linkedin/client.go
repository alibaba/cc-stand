// Package linkedin reads and sends the owner's LinkedIn conversations through
// Unipile's v2 REST API, which holds a session the owner signed in to once.
package linkedin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/internal/owner"
	p "github.com/alibaba/cc-stand/platform"
)

const (
	defaultAPI    = "https://api.unipile.com"
	callTimeout   = 20 * time.Second
	primaryInbox  = "CLASSIC_PRIMARY"
	inmailInbox   = "CLASSIC_INMAIL"
	maxAnswer     = 8 << 20
	maxAttachment = 100 << 20
)

var (
	silent     = owner.Say("linkedin.silent", "LinkedIn did not answer. Try again in a moment.")
	unexpected = owner.Say("linkedin.unreadable", "LinkedIn’s answer could not be read. Try again later.")
	noKey      = owner.Say("linkedin.key_missing", "The Unipile service key is missing. Add it first.")
	unmade     = owner.Say("linkedin.failed", "The request to LinkedIn could not be made. Try again.")
)

// Error is a failed connector call. What it says is for the owner. Status
// is 0 when no usable answer came, so a write may still have reached LinkedIn.
type Error struct {
	Status int
	Type   string
	Said   owner.Said
	Wait   time.Duration // Retry-After, when the connector names one.
	local  bool          // Nothing left this machine.
}

func (e *Error) Error() string        { return e.Said.Text }
func (e *Error) Unwrap() error        { return e.Said }
func (e *Error) OutcomeUnknown() bool { return !e.local && (e.Status == 0 || e.Status >= 500) }

func refuse(why owner.Said) error { return &Error{Said: why, local: true} }

func status(err error) int {
	var e *Error
	if errors.As(err, &e) && !e.local {
		return e.Status
	}
	return -1
}

type client struct {
	base string
	key  func() string
	http *http.Client
}

// apiBase accepts a replacement only over TLS or on this machine: the service
// key goes to whatever it names.
func apiBase(raw string) string {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return defaultAPI
	}
	if u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost") {
		return u.String()
	}
	return defaultAPI
}

func newClient(base string, key func() string, transport http.RoundTripper) *client {
	return &client{base: apiBase(base), key: key, http: &http.Client{
		Transport: transport, Timeout: callTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// request makes one attempt. A write that timed out may have reached LinkedIn,
// so nothing here ever repeats a call.
func (c *client) request(ctx context.Context, method string, query url.Values, body any, segments ...string) (*http.Response, error) {
	key := c.key()
	if key == "" {
		return nil, refuse(noKey)
	}
	path := "/v2"
	for _, s := range segments {
		if s == "" || s == "." || s == ".." {
			return nil, refuse(unmade.With("missing identifier"))
		}
		path += "/" + strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	var payload io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, refuse(unmade)
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, payload)
	if err != nil {
		return nil, refuse(unmade)
	}
	req.Header.Set("X-API-KEY", key)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method == http.MethodGet {
		// The connector answers a repeated read from an hour-old copy otherwise.
		req.Header.Set("Cache-Control", "no-cache")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if os.IsTimeout(err) || errors.Is(err, context.DeadlineExceeded) {
			return nil, &Error{Said: silent.With("timeout")}
		}
		return nil, &Error{Said: silent.With("connection failed")}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var answer struct {
		Type   any `json:"type"`
		Detail any `json:"detail"`
	}
	_ = json.Unmarshal(raw, &answer)
	failure := &Error{Status: resp.StatusCode, Said: owner.Say("linkedin.refused", "LinkedIn did not accept this (HTTP {status}). Try again later.", "status", resp.StatusCode), Wait: retryAfter(resp.Header.Get("Retry-After"))}
	if resp.StatusCode == 429 {
		failure.Said = p.SlowDown
	}
	failure.Type, _ = answer.Type.(string)
	if detail, _ := answer.Detail.(string); strings.Contains(strings.ToLower(detail), "invalid user id") {
		// Never propagate free-form service errors, which can echo message
		// bodies or credentials. Keep the one classification used by profile.
		failure.Said = failure.Said.With("invalid user id")
	}
	return nil, failure
}

func retryAfter(value string) time.Duration {
	if n, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && n > 0 {
		return time.Duration(min(n, 24*3600)) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil {
		return min(max(0, time.Until(at)), 24*time.Hour)
	}
	return 0
}

func (c *client) get(ctx context.Context, out any, query url.Values, segments ...string) error {
	resp, err := c.request(ctx, http.MethodGet, query, nil, segments...)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(out) != nil {
		return &Error{Said: unexpected}
	}
	return nil
}

// write sends once. Any 2xx did what was asked, whatever its body holds: an
// error here would read as "not sent".
func (c *client) write(ctx context.Context, body any, segments ...string) (map[string]json.RawMessage, error) {
	resp, err := c.request(ctx, http.MethodPost, nil, body, segments...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]json.RawMessage
	_ = json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(&out)
	return out, nil
}

func missing(err error) bool { return status(err) == 404 }

// --- Shapes. Unknown fields are ignored, and an optional field of another
// type reads as missing instead of losing the whole answer. ---

type text string

func (t *text) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*t = text(s)
		return nil
	}
	var n json.Number
	if json.Unmarshal(b, &n) == nil {
		*t = text(n.String())
	}
	return nil
}

type flag struct{ set, on bool }

func (f *flag) UnmarshalJSON(b []byte) error {
	f.set = json.Unmarshal(b, &f.on) == nil && string(b) != "null"
	return nil
}

type count int

func (n *count) UnmarshalJSON(b []byte) error {
	var v float64
	if json.Unmarshal(b, &v) == nil && v > 0 && v < 1e9 {
		*n = count(v)
	}
	return nil
}

type stamp struct{ time.Time }

func (s *stamp) UnmarshalJSON(b []byte) error {
	var v string
	if json.Unmarshal(b, &v) == nil {
		if at, err := time.Parse(time.RFC3339, v); err == nil {
			s.Time = at
		}
	}
	return nil
}

// loose keeps a nested object that has another type from failing its parent.
type loose[T any] struct{ V T }

func (l *loose[T]) UnmarshalJSON(b []byte) error {
	var v T
	if json.Unmarshal(b, &v) == nil {
		l.V = v
	}
	return nil
}

type account struct {
	ID, Provider, Status text
	UserID               text `json:"user_id"`
	Name                 text
}

type user struct {
	ID          text
	Slug        text `json:"public_identifier"`
	DisplayName text `json:"display_name"`
	FirstName   text `json:"first_name"`
	LastName    text `json:"last_name"`
	Headline    text
	Picture     text `json:"public_picture_url"`
	Specifics   loose[struct {
		Distance   text                           `json:"network_distance"`
		CanInMail  flag                           `json:"can_send_inmail"`
		Invitation loose[struct{ ID, Type text }] `json:"relation_request"`
		State      text                           `json:"relation_request_status"`
	}]
}

func (u user) name() string {
	return first(strings.TrimSpace(string(u.DisplayName)), strings.TrimSpace(string(u.FirstName)+" "+string(u.LastName)))
}
func (u user) person() Person {
	return Person{ID: string(u.ID), Name: u.name(), Slug: string(u.Slug), Title: string(u.Headline), Avatar: https(string(u.Picture))}
}

// pending reports an invitation the owner sent that still waits. LinkedIn's
// answer about a person often leaves it out, so its absence proves nothing.
func (u user) pending() bool {
	r := u.Specifics.V
	if r.Invitation.V.ID == "" && r.Invitation.V.Type == "" && r.State == "" {
		return false
	}
	return !strings.EqualFold(string(r.Invitation.V.Type), "received") && (r.State == "" || strings.EqualFold(string(r.State), "pending"))
}

type chat struct {
	ID       text
	UserID   text  `json:"user_id"`
	Direct   flag  `json:"is_1to1"`
	Group    flag  `json:"is_group"`
	Last     stamp `json:"last_message_timestamp"`
	Name     text
	Label    text
	Picture  text  `json:"public_picture_url"`
	Unread   count `json:"unread_count"`
	IsUnread flag  `json:"is_unread"`
	User     loose[user]
}

type message struct {
	ID          text
	ChatID      text  `json:"chat_id"`
	SenderID    text  `json:"sender_id"`
	IsSender    flag  `json:"is_sender"`
	At          stamp `json:"timestamp"`
	Text        text
	IsEvent     flag `json:"is_event"`
	Sender      loose[user]
	Attachments loose[[]struct {
		ID, Type, Name text
		FileName       text `json:"file_name"`
		Mimetype       text
		MimeType       text `json:"mime_type"`
		Size           count
		FileSize       count `json:"file_size"`
	}]
}

type invitation struct {
	ID   text
	User loose[user]
}

type page[T any] struct {
	Data, Items *[]T
	Cursor      text `json:"next_cursor"`
}

func (p page[T]) rows() ([]T, error) {
	if p.Data != nil {
		return *p.Data, nil
	}
	if p.Items != nil {
		return *p.Items, nil
	}
	return nil, &Error{Said: unexpected}
}

func pageQuery(limit int, cursor string) url.Values {
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	return q
}

// --- Calls ---

// authLink is the hosted page where the owner signs in to LinkedIn. With an
// account it signs that one in again instead of adding another.
func (c *client) authLink(ctx context.Context, redirect, state, accountID, domain string, expires time.Time) (string, error) {
	body := map[string]any{
		"expires_on": expires.UTC().Format(time.RFC3339), "redirect_uri": redirect, "state": state,
		"config": map[string]any{"linkedin": map[string]any{"allow_methods": []string{"credentials"}, "allow_product_selection": false, "products": []string{"classic"}}},
	}
	if accountID != "" {
		body["account_id"] = accountID
	} else {
		body["providers"] = "linkedin"
	}
	if domain != "" {
		body["domain"] = domain
	}
	out, err := c.write(ctx, body, "auth", "link")
	if err != nil {
		return "", err
	}
	link := rawText(out["link"])
	if u, err := url.Parse(link); err != nil || u.Host == "" || u.User != nil || u.Scheme != "https" && (u.Scheme != "http" || u.Hostname() != "127.0.0.1") {
		return "", &Error{Said: unexpected}
	}
	return link, nil
}

// account is nil when the connector holds no such account.
func (c *client) account(ctx context.Context, id string) (*account, error) {
	var a account
	if err := c.get(ctx, &a, nil, "accounts", id); err != nil {
		if missing(err) {
			return nil, nil
		}
		return nil, err
	}
	if string(a.ID) != id || a.Provider == "" || a.Status == "" {
		return nil, &Error{Said: unexpected}
	}
	return &a, nil
}

func (c *client) remove(ctx context.Context, id string) error {
	resp, err := c.request(ctx, http.MethodDelete, nil, nil, "accounts", id)
	if err != nil {
		if missing(err) {
			return nil
		}
		return err
	}
	return resp.Body.Close()
}

// profile is a visit LinkedIn counts. It is nil when there is no such person.
func (c *client) profile(ctx context.Context, account, who string) (*user, error) {
	var u user
	if err := c.get(ctx, &u, nil, account, "users", who); err != nil {
		if said, _ := owner.Find(err); missing(err) || status(err) == 400 && strings.Contains(strings.ToLower(said.Detail), "invalid user id") {
			return nil, nil
		}
		return nil, err
	}
	if u.ID == "" {
		return nil, &Error{Said: unexpected}
	}
	return &u, nil
}

// chatWith is the conversation in which something was said, the primary
// inbox's first, or "" when there is none.
func (c *client) chatWith(ctx context.Context, account, person string) (string, error) {
	var found struct {
		Data *[]struct {
			ID      text `json:"chat_id"`
			Inbox   text `json:"inbox_id"`
			History flag `json:"has_history"`
		}
	}
	if err := c.get(ctx, &found, nil, account, "users", person, "chat"); err != nil {
		if missing(err) {
			return "", nil
		}
		return "", err
	}
	if found.Data == nil {
		return "", &Error{Said: unexpected}
	}
	id := ""
	for _, row := range *found.Data {
		if row.ID == "" || row.History.set && !row.History.on {
			continue
		}
		if row.Inbox == primaryInbox {
			return string(row.ID), nil
		}
		id = first(id, string(row.ID))
	}
	return id, nil
}

func (c *client) chats(ctx context.Context, account, inbox string, limit int, cursor string) ([]chat, string, error) {
	var p page[chat]
	if err := c.get(ctx, &p, pageQuery(limit, cursor), account, "inboxes", inbox, "chats"); err != nil {
		return nil, "", err
	}
	rows, err := p.rows()
	return rows, string(p.Cursor), err
}

// messages is one page, newest first, without the entries nobody wrote.
func (c *client) messages(ctx context.Context, account, chatID string, limit int, cursor string) ([]message, string, error) {
	var p page[message]
	if err := c.get(ctx, &p, pageQuery(limit, cursor), account, "chats", chatID, "messages"); err != nil {
		return nil, "", err
	}
	rows, err := p.rows()
	if err != nil {
		return nil, "", err
	}
	kept := rows[:0]
	for _, m := range rows {
		if m.IsEvent.on {
			continue
		}
		// A message whose writer or time is unknown must not pass for a reply.
		if m.ID == "" || !m.IsSender.set || m.At.IsZero() || m.ChatID != "" && string(m.ChatID) != chatID {
			return nil, "", &Error{Said: unexpected}
		}
		kept = append(kept, m)
	}
	return kept, string(p.Cursor), nil
}

func (c *client) sendMessage(ctx context.Context, account, chatID, body string) (string, error) {
	out, err := c.write(ctx, map[string]any{"text": body}, account, "chats", chatID, "messages", "send")
	return firstID(out["message_id"]), err
}

func (c *client) startChat(ctx context.Context, account, person, body string, inmail bool) (string, string, error) {
	payload := map[string]any{"text": body, "users_ids": person}
	if inmail {
		payload["specifics"] = map[string]any{"linkedin": map[string]any{"classic": map[string]any{"inmail": true}}}
	}
	out, err := c.write(ctx, payload, account, "inboxes", primaryInbox, "chats", "send")
	return rawText(out["chat_id"]), firstID(out["message_id"]), err
}

func (c *client) invite(ctx context.Context, account, person, note string) (string, error) {
	out, err := c.write(ctx, map[string]any{"user_id": person, "message": note}, account, "users", "me", "relation-requests")
	return first(rawText(out["id"]), rawText(out["invitation_id"])), err
}

func (c *client) invitations(ctx context.Context, account, cursor string) ([]invitation, string, error) {
	q := pageQuery(100, cursor)
	q.Set("type", "sent")
	var p page[invitation]
	if err := c.get(ctx, &p, q, account, "users", "me", "relation-requests"); err != nil {
		return nil, "", err
	}
	rows, err := p.rows()
	return rows, string(p.Cursor), err
}

func (c *client) attachment(ctx context.Context, account, chatID, messageID, id, path string) error {
	files := *c
	files.http = &http.Client{Transport: c.http.Transport, Timeout: 5 * time.Minute, CheckRedirect: c.http.CheckRedirect}
	resp, err := files.request(ctx, http.MethodGet, nil, nil, account, "chats", chatID, "messages", messageID, "attachments", id)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return refuse(owner.Say("linkedin.file_not_stored", "The file could not be stored. Check disk space and permissions, then try again."))
	}
	n, err := io.Copy(f, io.LimitReader(resp.Body, maxAttachment+1))
	if f.Close() != nil || err != nil || n > maxAttachment {
		_ = os.Remove(path)
		return &Error{Said: owner.Say("linkedin.file_failed", "The file could not be downloaded. Try again.")}
	}
	return nil
}

func rawText(raw json.RawMessage) string {
	var t text
	if len(raw) > 0 {
		_ = t.UnmarshalJSON(raw)
	}
	return string(t)
}

// firstID reads one id or a list of them.
func firstID(raw json.RawMessage) string {
	var list []text
	if json.Unmarshal(raw, &list) == nil && len(list) > 0 {
		return string(list[0])
	}
	return rawText(raw)
}

func https(raw string) string {
	if strings.HasPrefix(raw, "https://") {
		return raw
	}
	return ""
}

func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
