package gmail

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alibaba/cc-stand/internal/owner"
	p "github.com/alibaba/cc-stand/platform"
)

const (
	pollMax     = 500              // Messages taken per poll. The newer rest wait for the next one.
	pollOverlap = 10 * time.Minute // Gmail can index a mail late.
	pollWindow  = 24 * time.Hour   // Span of one list after a long break: Gmail lists newest first.
	historySpan = 30 * 24 * time.Hour
	firstMax    = 200 // Conversations of the first sync.

	sentMargin = 2 * time.Minute // Clock difference between this computer and Gmail.
	sentMax    = 50
)

type fault int

const (
	faultRefused fault = iota // The service answered no. Nothing changed.
	faultLogin                // The sign-in is no longer accepted.
	faultLimited              // Too many requests for now.
	faultOffline              // The request never left this computer.
	faultSilent               // No usable answer. A send may have happened.
)

type failure struct {
	fault
	said owner.Said // Never a secret. Protocol text only as its detail.
	wait time.Duration
	code int
}

func (f *failure) Error() string        { return f.said.Text }
func (f *failure) Unwrap() error        { return f.said }
func (f *failure) OutcomeUnknown() bool { return f.fault == faultSilent }
func faultOf(err error) (fault, bool) {
	var f *failure
	if errors.As(err, &f) {
		return f.fault, true
	}
	return faultSilent, false
}

var (
	signedOut   = owner.Say("gmail.signed_out", "This mailbox is signed out. Sign in again. Your mail stays here.")
	silence     = owner.Say("gmail.silent", "Gmail did not answer. The app keeps trying. If this stays, check your network, proxy or VPN.")
	unsent      = owner.Say("gmail.unsent", "Gmail did not answer. Nothing was sent.")
	unconfirmed = owner.Say("gmail.unconfirmed", "Gmail did not confirm the mail. Look in Sent before you send it again.")
	unreadable  = owner.Say("gmail.unreadable", "Gmail’s answer could not be read. Try again in a moment.")
	unmade      = owner.Say("gmail.failed", "The request to Gmail could not be made. Try again.")
	waiting     = owner.Say("gmail.wait", "Gmail asks to wait a little. The app goes on by itself.")
	noAccess    = owner.Say("gmail.no_access", "Google gave no lasting access. Start again.")
	notGranted  = owner.Say("gmail.permissions", "Google did not allow reading and sending mail. Connect again and check both boxes.")
	noFile      = owner.Say("gmail.attachment_gone", "Gmail no longer has this attachment.")
	cancelled   = owner.Say("gmail.cancelled", "Cancelled. Nothing was sent.")
)

type ref struct{ id, thread string }

// state is where the next poll goes on from. It is written to disk only after
// the hub has stored what the last one found.
type state struct {
	Watermark int64             `json:"watermark,omitempty"`
	Folders   map[string]cursor `json:"folders,omitempty"`
}
type cursor struct {
	Validity uint32 `json:"validity"`
	UID      uint32 `json:"uid"`
}

// batch is what one poll found. err leaves the state where it was, so what is
// missing is read again. What was read is still delivered.
type batch struct {
	threads map[string][]*mail
	unread  map[string]int
	next    state
	err     error
}

type copyOf struct{ id, thread, messageID string }

// box is one mailbox, over Google's API or over IMAP and SMTP.
type box interface {
	poll(ctx context.Context, from state, seen func(string) bool, now time.Time) (batch, error)
	thread(ctx context.Context, id string) ([]*mail, error)
	send(ctx context.Context, o *outgoing, thread string) (sent copyOf, refused []string, err error)
	// find looks for copies of a send whose outcome was never learned. absent
	// means that none exists, which proves that it did not happen.
	find(ctx context.Context, q sentQuery) (found []copyOf, absent bool, err error)
	attachment(ctx context.Context, messageID, partID string, w io.Writer) error
	// body reads one mail with its text parts, whole.
	body(ctx context.Context, messageID string) (*mail, error)
	picture(ctx context.Context, messageID, partID string, w io.Writer) error
	check(ctx context.Context) error
	// clock turns a time of this computer into the service's, as far as it is known.
	clock(now time.Time) time.Time
}

type sentQuery struct {
	To        string `json:"to"`
	Subject   string `json:"subject"`
	Since     int64  `json:"since"`
	Text      string `json:"text"` // Digest of the text without its line breaks.
	MessageID string `json:"messageId,omitempty"`
	File      bool   `json:"file,omitempty"` // It may have taken fileLimit to send.
	// known says that a message is already the copy of another send.
	known func(string) bool
}

type apiBox struct {
	at     Endpoints
	mu     sync.Mutex
	grant  credential
	access string
	until  time.Time
	own    func(string) bool
	save   func(credential) // A renewed grant.
	tried  map[string]int   // Threads that Gmail failed to return.
	ahead  time.Duration    // How far Gmail's clock is ahead of this computer's.
}

// heard learns Gmail's time from the Date of an answer.
func (b *apiBox) heard(res *http.Response) {
	if t, err := http.ParseTime(res.Header.Get("Date")); err == nil {
		b.mu.Lock()
		b.ahead = t.Sub(time.Now().Round(0))
		b.mu.Unlock()
	}
}

// clock is the local time now in Gmail's time.
func (b *apiBox) clock(now time.Time) time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return now.Add(b.ahead)
}

func (b *apiBox) client(timeout time.Duration) *http.Client {
	return &http.Client{Transport: b.at.HTTP, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// tokenRequest talks to Google's token endpoint. Its answers hold secrets, so
// only known error codes and the status go into an error.
func tokenRequest(ctx context.Context, at Endpoints, form url.Values, out any) error {
	r, err := http.NewRequestWithContext(ctx, "POST", at.Token, strings.NewReader(form.Encode()))
	if err != nil {
		return &failure{fault: faultRefused, said: silence}
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := http.Client{Transport: at.HTTP, Timeout: 25 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(r)
	if err != nil {
		return &failure{fault: faultOffline, said: silence}
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	var problem struct{ Error string }
	_ = json.Unmarshal(body, &problem)
	switch {
	case err == nil && res.StatusCode == 200 && json.Unmarshal(body, out) == nil:
		return nil
	case problem.Error == "invalid_grant":
		return &failure{fault: faultLogin, code: res.StatusCode, said: signedOut.With("invalid_grant")}
	case problem.Error == "invalid_client" || problem.Error == "unauthorized_client" || problem.Error == "deleted_client":
		return &failure{fault: faultLogin, code: res.StatusCode, said: owner.Say("gmail.client_refused", "Google does not accept this OAuth client. Check the client ID and secret, then connect again.").With(problem.Error)}
	case problem.Error == "redirect_uri_mismatch":
		return &failure{fault: faultRefused, code: res.StatusCode, said: owner.Say("gmail.client_type", "This OAuth client has the wrong type. Create one with the type Desktop app, then connect again.").With(problem.Error)}
	case res.StatusCode == 429:
		return &failure{fault: faultLimited, code: 429, wait: retryAfter(res), said: p.SlowDown}
	}
	return &failure{fault: faultOffline, code: res.StatusCode, said: owner.Say("gmail.google_failed", "Google did not complete the sign-in (HTTP {status}). Try again later.", "status", res.StatusCode)}
}

func (b *apiBox) token(ctx context.Context) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.access != "" && time.Now().Before(b.until) {
		return b.access, nil
	}
	var res tokenReply
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {b.grant.Refresh}, "client_id": {b.grant.Client}}
	if b.grant.Secret != "" {
		form.Set("client_secret", b.grant.Secret)
	}
	if err := tokenRequest(ctx, b.at, form, &res); err != nil {
		return "", err
	}
	if res.Access == "" {
		return "", &failure{fault: faultOffline, said: noAccess}
	}
	b.access, b.until = res.Access, time.Now().Add(time.Duration(res.TTL)*time.Second-time.Minute)
	if res.Refresh != "" && res.Refresh != b.grant.Refresh {
		b.grant.Refresh = res.Refresh
		b.save(b.grant)
	}
	return b.access, nil
}

func (b *apiBox) drop(token string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.access == token {
		b.access = ""
	}
}

func retryAfter(res *http.Response) time.Duration {
	if n, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && n >= 0 {
		return min(time.Duration(n)*time.Second, time.Hour)
	}
	if t, err := http.ParseTime(res.Header.Get("Retry-After")); err == nil {
		from, err := http.ParseTime(res.Header.Get("Date"))
		if err != nil {
			from = time.Now()
		}
		return max(0, min(t.Sub(from), time.Hour))
	}
	return time.Minute
}

// refusal explains an error answer in words the owner can act on.
func refusal(res *http.Response, body []byte) *failure {
	var e struct {
		Error struct {
			Message string
			Errors  []struct{ Reason string }
			Status  string
		}
	}
	_ = json.Unmarshal(body, &e)
	reason := e.Error.Status
	if len(e.Error.Errors) > 0 {
		reason = e.Error.Errors[0].Reason
	}
	f := &failure{fault: faultRefused, code: res.StatusCode}
	switch {
	case res.StatusCode == 401:
		f.fault, f.said = faultLogin, signedOut
	case res.StatusCode == 429 || strings.Contains(strings.ToLower(reason), "ratelimitexceeded") || reason == "quotaExceeded" || reason == "RESOURCE_EXHAUSTED":
		f.fault, f.wait, f.said = faultLimited, retryAfter(res), owner.Say("gmail.limit", "Gmail’s request limit is reached. Syncing goes on later.")
	case reason == "dailyLimitExceeded":
		f.fault, f.wait, f.said = faultLimited, time.Hour, owner.Say("gmail.daily_limit", "Gmail’s request limit for today is reached. Syncing goes on later.")
	case reason == "accessNotConfigured" || reason == "SERVICE_DISABLED" || strings.Contains(e.Error.Message, "has not been used in project"):
		f.said = owner.Say("gmail.api_off", "The Gmail API is off for your OAuth client. Turn on the Gmail API in its Google Cloud project, wait a few minutes, then try again.")
	case reason == "insufficientPermissions" || strings.Contains(e.Error.Message, "insufficient authentication scopes"):
		f.fault, f.said = faultLogin, notGranted
	case res.StatusCode >= 500:
		f.fault, f.said = faultSilent, owner.Say("gmail.down", "Gmail has a problem of its own (HTTP {status}). The app tries again later.", "status", res.StatusCode)
	case res.StatusCode == 404:
		f.said = owner.Say("gmail.message_gone", "Gmail no longer has this message.")
	default:
		f.said = owner.Say("gmail.refused", "Gmail refused the request (HTTP {status}). Try again later.", "status", res.StatusCode)
	}
	f.said = f.said.With(cut(line(e.Error.Message), 160))
	return f
}

func (b *apiBox) get(ctx context.Context, path string, query url.Values, out any) error {
	target := b.at.API + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	renewed := false
	for try := 0; ; try++ {
		token, err := b.token(ctx)
		if err != nil {
			return err
		}
		r, err := http.NewRequestWithContext(ctx, "GET", target, nil)
		if err != nil {
			return &failure{fault: faultRefused, said: unmade}
		}
		r.Header.Set("Authorization", "Bearer "+token)
		res, err := b.client(60 * time.Second).Do(r)
		var f *failure
		if err != nil {
			f = &failure{fault: faultSilent, said: silence}
		} else {
			b.heard(res)
			body, e := io.ReadAll(io.LimitReader(res.Body, 64<<20))
			_ = res.Body.Close()
			switch {
			case e != nil:
				f = &failure{fault: faultSilent, said: silence.With("The connection broke off.")}
			case res.StatusCode == 200:
				if json.Unmarshal(body, out) != nil {
					return &failure{fault: faultSilent, said: unreadable}
				}
				return nil
			default:
				f = refusal(res, body)
			}
		}
		if f.code == 401 && !renewed {
			// An access token can end before its time. The grant itself is
			// lost only when renewing it fails too.
			renewed = true
			b.drop(token)
			continue
		}
		if f.fault != faultSilent || try >= 2 || ctx.Err() != nil {
			return f
		}
		select {
		case <-ctx.Done():
			return f
		case <-time.After(time.Second << try):
		}
	}
}

type apiPart struct {
	ID       string `json:"partId"`
	MimeType string
	Filename string
	Headers  []struct{ Name, Value string }
	Body     struct {
		AttachmentID string `json:"attachmentId"`
		Size         int64
		Data         string
	}
	Parts []apiPart
}
type apiMessage struct {
	ID       string
	ThreadID string   `json:"threadId"`
	Labels   []string `json:"labelIds"`
	Date     string   `json:"internalDate"`
	Payload  apiPart
}

func (a apiPart) headers() headers {
	h := headers{}
	for _, v := range a.Headers {
		name := strings.ToLower(v.Name)
		h[name] = append(h[name], v.Value)
	}
	return h
}

func (a apiPart) part(depth int) *part {
	h := a.headers()
	kind, params := contentType(h.get("Content-Type"))
	disposition, _ := contentType(h.get("Content-Disposition"))
	n := &part{id: firstOf(a.ID, "0"), kind: firstOf(strings.ToLower(a.MimeType), kind, "text/plain"), name: headerText(a.Filename), disposition: disposition,
		cid: h.get("Content-ID"), charset: params["charset"], flowed: strings.EqualFold(params["format"], "flowed"), size: a.Body.Size, attachment: a.Body.AttachmentID}
	if a.Body.Data != "" {
		n.data, _ = base64.URLEncoding.DecodeString(a.Body.Data)
		if len(n.data) == 0 {
			n.data, _ = base64.RawURLEncoding.DecodeString(strings.TrimRight(a.Body.Data, "="))
		}
	}
	if depth < 30 {
		for _, c := range a.Parts {
			n.parts = append(n.parts, c.part(depth+1))
		}
	}
	return n
}

func (m apiMessage) mail(ctx context.Context, own func(string) bool) *mail {
	ms, _ := strconv.ParseInt(m.Date, 10, 64)
	out := &mail{id: m.ID, thread: m.ThreadID, labels: m.Labels, at: time.UnixMilli(ms), head: m.Payload.headers(), body: m.Payload.part(0)}
	out.read(ctx, own)
	return out
}

func (b *apiBox) thread(ctx context.Context, id string) ([]*mail, error) {
	var res struct{ Messages []apiMessage }
	if err := b.get(ctx, "threads/"+url.PathEscape(id), url.Values{"format": {"full"}}, &res); err != nil {
		return nil, err
	}
	out := []*mail{}
	for _, m := range res.Messages {
		if m.ID == "" || m.ThreadID != id || slices.Contains(m.Labels, "DRAFT") || slices.Contains(m.Labels, "CHAT") {
			continue
		}
		parsed := m.mail(ctx, b.own)
		// A long text part is handed over like an attachment.
		long := false
		for _, kind := range []string{"text/plain", "text/html"} {
			if n := parsed.body.text(kind); n != nil && len(n.data) == 0 && n.attachment != "" && n.size < 4*htmlReach {
				var err error
				if n.data, err = b.blob(ctx, m.ID, n.attachment); err != nil {
					return nil, err
				}
				long = true
			}
		}
		if long {
			parsed = &mail{id: parsed.id, thread: parsed.thread, labels: parsed.labels, at: parsed.at, head: parsed.head, body: parsed.body}
			parsed.read(ctx, b.own)
		}
		out = append(out, parsed)
	}
	return out, ctx.Err()
}

func (b *apiBox) blob(ctx context.Context, message, attachment string) ([]byte, error) {
	var res struct{ Data string }
	if err := b.get(ctx, "messages/"+url.PathEscape(message)+"/attachments/"+url.PathEscape(attachment), nil, &res); err != nil {
		return nil, err
	}
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(res.Data, "="))
	if err != nil {
		return nil, &failure{fault: faultRefused, said: unreadable}
	}
	return data, nil
}

func (b *apiBox) body(ctx context.Context, message string) (*mail, error) {
	var m apiMessage
	if err := b.get(ctx, "messages/"+url.PathEscape(message), url.Values{"format": {"full"}}, &m); err != nil {
		return nil, err
	}
	out := &mail{id: m.ID, head: m.Payload.headers(), body: m.Payload.part(0)}
	for _, kind := range []string{"text/plain", "text/html"} {
		if n := out.body.text(kind); n != nil && len(n.data) == 0 && n.attachment != "" && n.size < 4*htmlReach {
			var err error
			if n.data, err = b.blob(ctx, message, n.attachment); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func (b *apiBox) picture(ctx context.Context, message, id string, w io.Writer) error {
	return b.attachment(ctx, message, id, w)
}

func (b *apiBox) attachment(ctx context.Context, message, id string, w io.Writer) error {
	var m apiMessage
	if err := b.get(ctx, "messages/"+url.PathEscape(message), url.Values{"format": {"full"}}, &m); err != nil {
		return err
	}
	n := m.Payload.part(0).find(id)
	if n == nil {
		return &failure{fault: faultRefused, said: noFile}
	}
	data := n.data
	if n.attachment != "" {
		var err error
		if data, err = b.blob(ctx, message, n.attachment); err != nil {
			return err
		}
	}
	_, err := w.Write(data)
	return err
}

// list pages through messages, newest first, until enough says stop.
func (b *apiBox) list(ctx context.Context, query string, spam bool, enough func([]ref) bool) ([]ref, error) {
	var found []ref
	q := url.Values{"q": {query}, "maxResults": {"500"}, "includeSpamTrash": {strconv.FormatBool(spam)}}
	for {
		var res struct {
			Messages []struct {
				ID       string
				ThreadID string `json:"threadId"`
			}
			Next string `json:"nextPageToken"`
		}
		if err := b.get(ctx, "messages", q, &res); err != nil {
			return nil, err
		}
		for _, m := range res.Messages {
			found = append(found, ref{m.ID, m.ThreadID})
		}
		if res.Next == "" || enough(found) {
			return found, nil
		}
		q.Set("pageToken", res.Next)
	}
}

// giveUp says that a thread failed in five polls. An outage fails for all, and
// shows in the list before any thread is asked for.
func (b *apiBox) giveUp(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.tried == nil || len(b.tried) > 1000 {
		b.tried = map[string]int{}
	}
	b.tried[id]++
	return b.tried[id] >= 5
}

func distinct(list []ref) int {
	seen := map[string]bool{}
	for _, r := range list {
		seen[r.thread] = true
	}
	return len(seen)
}

// since is where reading goes on. A position ahead of the time comes from a clock
// that ran fast, and nobody knows how long it did, so the whole span is read
// again. What is known already is not new for that.
func (s state) since(now time.Time) time.Time {
	at, oldest := time.UnixMilli(s.Watermark), now.Add(-historySpan)
	if at.Before(oldest) || at.After(now.Add(pollOverlap)) {
		return oldest
	}
	return at
}

// span is what one poll asks for, in Gmail's time.
func span(from state, now time.Time) (query string, next int64) {
	start, until := from.since(now), now
	if from.Watermark != 0 {
		if t := start.Add(pollWindow); t.Before(now) && time.UnixMilli(from.Watermark).Before(now) {
			until = t
		}
		start = start.Add(-pollOverlap)
	}
	query = fmt.Sprintf("-in:drafts -in:chats after:%d", start.Unix())
	if until.Before(now) {
		query += fmt.Sprintf(" before:%d", until.Unix())
	}
	return query, until.UnixMilli()
}

func (b *apiBox) poll(ctx context.Context, from state, seen func(string) bool, now time.Time) (batch, error) {
	out := batch{threads: map[string][]*mail{}, unread: map[string]int{}}
	first := from.Watermark == 0
	var found []ref
	for again := false; ; again = true {
		at := b.clock(now)
		var query string
		query, out.next.Watermark = span(from, at)
		var err error
		found, err = b.list(ctx, query, !first, func(list []ref) bool { return first && distinct(list) >= firstMax })
		if err != nil {
			return out, err
		}
		// The answer tells Gmail's time. If the question was asked by a wrong
		// clock, it is asked again. The position is never this computer's time.
		if again || b.clock(now).Sub(at).Abs() < time.Minute {
			break
		}
	}
	unread, err := b.list(ctx, "is:unread in:inbox", false, func(list []ref) bool { return len(list) >= 2000 })
	if err != nil {
		return out, err
	}
	for _, r := range unread {
		out.unread[r.thread]++
	}
	var last string
	if first {
		n := 0
		got := map[string]bool{}
		for n < len(found) && (got[found[n].thread] || len(got) < firstMax) {
			got[found[n].thread] = true
			n++
		}
		found = found[:n]
		slices.Reverse(found)
	} else if slices.Reverse(found); len(found) > pollMax {
		found = found[:pollMax]
		last = found[pollMax-1].id
	}
	var threads []string
	for _, r := range found {
		if !seen(r.id) && !slices.Contains(threads, r.thread) {
			threads = append(threads, r.thread)
		}
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	work := make(chan string)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range work {
				mu.Lock()
				stop := out.err != nil
				mu.Unlock()
				if stop {
					continue
				}
				list, err := b.thread(ctx, id)
				mu.Lock()
				var f *failure
				if errors.As(err, &f) && f.code == 404 {
					err = nil // Deleted since it was listed.
				} else if f != nil && (f.fault == faultRefused || f.fault == faultSilent) && ctx.Err() == nil && b.giveUp(id) {
					err = nil // One bad thread must not hold back all mail after it.
				} else if err == nil {
					out.threads[id] = list
				}
				out.err = errors.Join(out.err, err)
				mu.Unlock()
			}
		}()
	}
	for _, id := range threads {
		work <- id
	}
	close(work)
	wg.Wait()
	if last != "" {
		// More arrived than one poll takes. Go on from the last one taken.
		reached := from.since(b.clock(now)).UnixMilli()
		out.next.Watermark = reached
		for _, list := range out.threads {
			for _, m := range list {
				if m.id == last {
					out.next.Watermark = max(reached, m.at.UnixMilli())
				}
			}
		}
	}
	return out, nil
}

func (b *apiBox) check(ctx context.Context) error {
	var res struct{ EmailAddress string }
	return b.get(ctx, "profile", nil, &res)
}

type tracked struct {
	io.Reader
	ctx  context.Context
	sent int64
}

func (t *tracked) Read(b []byte) (int, error) {
	n, err := t.Reader.Read(b)
	t.sent += int64(n)
	p.ReportTransfer(t.ctx, t.sent*3/4) // Base64 makes four bytes out of three.
	return n, err
}

// send tries exactly once. An answer that does not come may still be a mail
// that was sent, so only find settles it, never a second try.
func (b *apiBox) send(ctx context.Context, o *outgoing, thread string) (copyOf, []string, error) {
	token, err := b.token(ctx)
	if err != nil {
		var f *failure
		if errors.As(err, &f) && f.fault == faultSilent {
			f.fault = faultOffline
		}
		return copyOf{}, nil, err
	}
	meta := map[string]string{}
	if thread != "" {
		meta["threadId"] = thread
	}
	var r *http.Request
	timeout := time.Minute
	if o.file == "" {
		var raw bytes.Buffer
		if err = o.write(&raw); err != nil {
			return copyOf{}, nil, &failure{fault: faultRefused, said: owner.Say("gmail.mail_unwritten", "The mail could not be written. Nothing was sent.")}
		}
		meta["raw"] = base64.URLEncoding.EncodeToString(raw.Bytes())
		body, _ := json.Marshal(meta)
		r, err = http.NewRequestWithContext(ctx, "POST", b.at.API+"messages/send", bytes.NewReader(body))
		if err == nil {
			r.Header.Set("Content-Type", "application/json")
		}
	} else {
		// A file does not fit the JSON form. The upload form takes the mail as it is.
		timeout = fileLimit
		size, e := o.size()
		if e != nil {
			return copyOf{}, nil, &failure{fault: faultRefused, said: owner.Say("gmail.file_unread", "The file could not be read. Nothing was sent.")}
		}
		info, _ := json.Marshal(meta)
		const mark = "=_ccstand_upload"
		head := "--" + mark + "\r\nContent-Type: application/json; charset=UTF-8\r\n\r\n" + string(info) + "\r\n--" + mark + "\r\nContent-Type: message/rfc822\r\n\r\n"
		tail := "\r\n--" + mark + "--\r\n"
		pr, pw := io.Pipe()
		go func() { pw.CloseWithError(o.write(pw)) }()
		defer func() { _ = pr.Close() }()
		r, err = http.NewRequestWithContext(ctx, "POST", b.at.Upload+"messages/send?uploadType=multipart", io.MultiReader(strings.NewReader(head), &tracked{Reader: pr, ctx: o.report}, strings.NewReader(tail)))
		if err == nil {
			r.ContentLength = int64(len(head)+len(tail)) + size
			r.Header.Set("Content-Type", "multipart/related; boundary=\""+mark+"\"")
		}
	}
	if err != nil {
		return copyOf{}, nil, &failure{fault: faultRefused, said: unmade}
	}
	r.Header.Set("Authorization", "Bearer "+token)
	res, err := b.client(timeout).Do(r)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" || errors.Is(err, os.ErrNotExist) {
			return copyOf{}, nil, &failure{fault: faultOffline, said: unsent}
		}
		return copyOf{}, nil, &failure{fault: faultSilent, said: unconfirmed}
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != 200 {
		f := refusal(res, body)
		if f.code == 401 {
			b.drop(token)
			f.fault, f.said = faultRefused, owner.Say("gmail.send_refused", "Gmail did not accept the sign-in for this mail. Nothing was sent. Try again.")
		}
		return copyOf{}, nil, f
	}
	var sent apiMessage
	if err != nil || json.Unmarshal(body, &sent) != nil || sent.ID == "" || sent.ThreadID == "" {
		return copyOf{}, nil, &failure{fault: faultSilent, said: unconfirmed.With("no id")}
	}
	out := copyOf{id: sent.ID, thread: sent.ThreadID}
	// Gmail writes a Message-ID of its own, the one a later mail has to name.
	// The mail is sent whether or not it can be read now.
	if m, err := b.meta(ctx, sent.ID); err == nil {
		out.messageID = m.messageID
	}
	return out, nil, nil
}

func (b *apiBox) meta(ctx context.Context, id string) (*mail, error) {
	var m apiMessage
	if err := b.get(ctx, "messages/"+url.PathEscape(id), url.Values{"format": {"metadata"}, "metadataHeaders": headerNames}, &m); err != nil {
		return nil, err
	}
	return m.mail(ctx, b.own), nil
}

func (b *apiBox) find(ctx context.Context, q sentQuery) ([]copyOf, bool, error) {
	since := time.UnixMilli(q.Since).Add(-sentMargin)
	listed, err := b.list(ctx, fmt.Sprintf("in:sent to:%s after:%d", q.To, since.Unix()), true, func([]ref) bool { return true })
	if err != nil {
		return nil, false, err
	}
	absent := len(listed) <= sentMax
	var hits []*mail
	for _, r := range listed[:min(len(listed), sentMax)] {
		if q.known(r.id) {
			continue
		}
		m, err := b.meta(ctx, r.id)
		if err != nil {
			return nil, false, err
		}
		if collapse(m.subject) != collapse(q.Subject) || m.at.Before(since) || len(m.to) == 0 || m.to[0].Email != q.To {
			continue
		}
		// The same people get the same subject all the time in a thread, so
		// the words decide.
		var full apiMessage
		if err := b.get(ctx, "messages/"+url.PathEscape(r.id), url.Values{"format": {"full"}}, &full); err != nil {
			return nil, false, err
		}
		whole := full.mail(ctx, b.own)
		if textDigest(whole.text) != q.Text {
			// The same mail in other words, or a near copy. Say neither.
			absent = false
			continue
		}
		hits = append(hits, whole)
	}
	slices.SortFunc(hits, func(x, y *mail) int { return x.at.Compare(y.at) })
	var out []copyOf
	for _, m := range hits {
		out = append(out, copyOf{m.id, m.thread, m.messageID})
	}
	return out, absent, nil
}
