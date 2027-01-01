package linkedin

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/internal/owner"
	p "github.com/alibaba/cc-stand/platform"
)

// Unnamed stands in for a person LinkedIn has not named yet. The hub replaces
// it once a name arrives.
const Unnamed = "LinkedIn member"

var (
	otherAccount = owner.Say("linkedin.other_account", "This conversation belongs to another LinkedIn account.")
	usedUp       = owner.Say("linkedin.reads_used", "Today’s LinkedIn reads are used up. They start again tomorrow.")
	notDue       = owner.Say("linkedin.not_due", "The next LinkedIn read is not due yet.")
)

func (*Adapter) Installed() bool  { return true }
func (a *Adapter) LoggedIn() bool { return a.ready() == nil }

// NeedsSignIn reports an account whose session LinkedIn ended.
func (a *Adapter) NeedsSignIn() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.st.Account != "" && a.st.Status != ""
}
func (a *Adapter) Connected() bool { id, _ := a.snapshot(); return id != "" }
func (a *Adapter) Self() Person    { _, self := a.snapshot(); return self }

func (a *Adapter) Diagnostic() owner.Said {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.problem.Text != "" {
		return a.problem
	}
	if a.unsaved {
		return owner.Say("linkedin.unsaved", "This device could not store what was read from LinkedIn. Free some disk space. Until then a restart would lose the latest state.")
	}
	a.st.trust(a.now())
	if a.st.ListedAt == 0 {
		return owner.Said{}
	}
	if a.waiting() > 0 {
		return owner.Say("linkedin.earlier", "Reading earlier conversations a few at a time.")
	}
	return owner.Say("linkedin.read_at", "Read at {time}, next about {next}.", "time", a.clock(a.st.ListedAt), "next", a.clock(max(a.st.NextList, a.st.Backoff, a.st.Quiet)))
}

func (a *Adapter) ActiveProfileSelectors(context.Context) ([]string, error) {
	if err := a.ready(); err != nil {
		return nil, a.note(err)
	}
	_, self := a.snapshot()
	return []string{self.ID}, nil
}

// Identity answers from the stored sign-in. The connector is asked again only
// when it refuses something.
func (a *Adapter) Identity(_ context.Context, profile string) (*p.SelfInfo, error) {
	if err := a.ready(); err != nil {
		return nil, err
	}
	_, self := a.snapshot()
	if self.ID == "" || profile != self.ID {
		return nil, refuse(otherAccount)
	}
	return &p.SelfInfo{OpenID: self.ID, Name: first(self.Name, "LinkedIn"), Workspace: first(self.Name, "LinkedIn"), Avatar: self.Avatar, Source: "linkedin"}, nil
}

// waiting counts listed chats still to be read. The lock is held.
func (a *Adapter) waiting() int {
	n := 0
	for _, c := range a.list {
		if a.moved(c) {
			n++
		}
	}
	return n
}

// moved reports news since the chat was last read. An old, read conversation
// seen for the first time is not worth a call: opening it loads it.
func (a *Adapter) moved(c listed) bool {
	last := c.Last.UnixMilli()
	if c.Last.IsZero() {
		return false
	}
	if read, ok := a.st.Read[string(c.ID)]; ok {
		return last > read
	}
	return a.now().Sub(c.Last.Time) < coldAge || c.Unread > 0 || c.IsUnread.on
}

// ReadDue says whether a sync should ask LinkedIn anything now. The clock
// reads at the owner's interval. The owner may ask in between, not in a burst.
func (a *Adapter) ReadDue(asked bool) error {
	if err := a.paused(); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	more := now.Sub(a.batchAt) >= batchGap && a.waiting() > 0
	if asked {
		if wait := askedGap - now.Sub(time.UnixMilli(a.st.ListedAt)); wait > 0 && a.st.ListedAt > 0 && !more {
			return refuse(owner.Say("linkedin.just_read", "LinkedIn was read a moment ago. Try again after {time}.", "time", a.clock(now.Add(wait).UnixMilli())))
		}
		a.asked = true
		return nil
	}
	if now.UnixMilli() < a.st.Quiet {
		return refuse(notDue)
	}
	if more || now.UnixMilli() >= a.st.NextList {
		return nil
	}
	return refuse(notDue)
}

// HistoryLimited ends a batch before the connector's limit per minute does.
func (a *Adapter) HistoryLimited() bool {
	if a.paused() != nil {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.batch >= readsPerBatch
}

// Conversations lists both inboxes when a list is due and otherwise answers
// from the last one, so chats left over from a batch cost no further list.
func (a *Adapter) Conversations(ctx context.Context) ([]p.ActiveConversation, error) {
	a.op.Lock()
	defer a.op.Unlock()
	now := a.now()
	a.mu.Lock()
	a.st.trust(now)
	due := a.asked || a.list == nil || now.UnixMilli() >= a.st.NextList
	asked, stale := a.asked, a.st.Status != ""
	fresh := now.Sub(time.UnixMilli(a.st.ListedAt)) < askedGap && a.list != nil
	a.asked, a.batch, a.batchAt = false, 0, now
	a.mu.Unlock()
	if stale && a.KeyConfigured() {
		if err := a.refreshStatus(ctx); err != nil {
			return nil, a.note(err)
		}
	}
	if err := a.ready(); err != nil {
		a.update(func(s *state) { s.NextList = now.Add(a.period()).UnixMilli() })
		return nil, a.note(err)
	}
	if err := a.paused(); err != nil {
		if a.directoryKnown() {
			return a.directory(), nil
		}
		return nil, a.note(err)
	}
	if due && (!asked || !fresh) {
		if err := a.relist(ctx, now); err != nil {
			a.failed(ctx, err)
			// Say what a refusal turned out to mean, if it ended the session.
			return nil, a.note(first1(a.ready(), err))
		}
	}
	_ = a.note(nil)
	return a.directory(), nil
}

func first1(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (a *Adapter) directoryKnown() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.list != nil }

func (a *Adapter) relist(ctx context.Context, now time.Time) error {
	id, _ := a.snapshot()
	a.mu.Lock()
	since := a.st.ListedAt
	a.mu.Unlock()
	seen := map[string]bool{}
	var rows []listed
	for _, inbox := range []string{primaryInbox, inmailInbox} {
		cursor := ""
		for n := 0; n < maxListPages; n++ {
			if !a.spend("chats", listsPerDay, false) {
				if n > 0 {
					break
				}
				next := now.UTC().Truncate(24 * time.Hour).Add(24*time.Hour + a.jitter(readEvery))
				a.update(func(s *state) { s.NextList = next.UnixMilli() })
				return refuse(owner.Say("linkedin.reads_used_until", "Today’s LinkedIn reads are used up. The next one is after {time}.", "time", a.clock(next.UnixMilli())))
			}
			page, next, err := a.api.chats(ctx, id, inbox, chatsPerPage, cursor)
			if err != nil {
				return err
			}
			oldest := now
			for _, c := range page {
				if c.ID == "" {
					return &Error{Said: unexpected}
				}
				if !c.Last.IsZero() && c.Last.Before(oldest) {
					oldest = c.Last.Time
				}
				if !seen[string(c.ID)] {
					seen[string(c.ID)] = true
					rows = append(rows, listed{c, inbox})
				}
			}
			cursor = next
			// The first list takes two pages of the main inbox. Later ones
			// page back only as far as the last list.
			if next == "" || len(page) == 0 || since == 0 && (n > 0 || inbox != primaryInbox) || since > 0 && oldest.Before(time.UnixMilli(since).Add(-listOverlap)) {
				break
			}
		}
	}
	slices.SortStableFunc(rows, func(x, y listed) int { return y.Last.Compare(x.Last.Time) })
	a.mu.Lock()
	// Chats beyond the pages just read stay known.
	for _, old := range a.list {
		if !seen[string(old.ID)] {
			rows = append(rows, old)
		}
	}
	a.list = rows
	a.mu.Unlock()
	a.update(func(s *state) {
		s.ListedAt = now.UnixMilli()
		s.NextList = now.Add(a.period() + a.jitter(readJitter)).UnixMilli()
		if s.People == nil {
			s.People = map[string]Person{}
		}
		for _, c := range rows {
			s.learn(c.User.V.person())
			if c.direct() && c.UserID != "" {
				s.learn(Person{ID: string(c.UserID), Name: c.title(), Avatar: https(string(c.Picture))})
			}
		}
	})
	a.nameSome(ctx, id, rows)
	return nil
}

func (c listed) direct() bool {
	if c.Direct.set {
		return c.Direct.on
	}
	return c.Group.set && !c.Group.on
}
func (c listed) title() string { return first(string(c.Name), string(c.Label), c.User.V.name()) }

// learn keeps what is known about a person, never replacing it with nothing.
func (s *state) learn(who Person) {
	if who.ID == "" || who.Name == "" && who.Avatar == "" && who.Title == "" {
		return
	}
	if s.People == nil {
		s.People = map[string]Person{}
	}
	old := s.People[who.ID]
	s.People[who.ID] = Person{ID: who.ID, Name: first(who.Name, old.Name), Slug: first(who.Slug, old.Slug), Title: first(who.Title, old.Title), Avatar: first(who.Avatar, old.Avatar)}
}

func (a *Adapter) known(id string) Person { a.mu.Lock(); defer a.mu.Unlock(); return a.st.People[id] }

// nameSome looks up a few people the lists left without a name. Each look is a
// profile visit at LinkedIn, so most of the day's share stays for the owner.
func (a *Adapter) nameSome(ctx context.Context, id string, rows []listed) {
	left := namesPerList
	for _, c := range rows {
		person := string(c.UserID)
		if left == 0 || !c.direct() || person == "" || a.known(person).Name != "" {
			continue
		}
		if !a.spend("views", automaticViews, false) {
			return
		}
		left--
		u, err := a.api.profile(ctx, id, person)
		if err != nil {
			a.failed(ctx, err)
			return
		}
		found := Person{ID: person, Name: Unnamed}
		if u != nil && u.name() != "" {
			found = u.person()
			found.ID = person
		}
		a.update(func(s *state) { s.learn(found) })
	}
}

func (a *Adapter) directory() []p.ActiveConversation {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]p.ActiveConversation, 0, len(a.list))
	for _, c := range a.list {
		source := p.Source{Type: "group", Target: string(c.ID), ConversationID: string(c.ID), Profile: a.st.Self.ID}
		who, title := Person{Avatar: https(string(c.Picture))}, first(c.title(), "LinkedIn group")
		if c.direct() {
			source.Type, source.TargetOpenID = "user", string(c.UserID)
			who = a.st.People[string(c.UserID)]
			title = first(who.Name, c.title(), Unnamed)
		}
		unread := int(c.Unread)
		if unread == 0 && c.IsUnread.on {
			unread = 1
		}
		raw := map[string]any{"buffered": a.moved(c), "avatar": who.Avatar}
		row := p.ActiveConversation{ID: string(c.ID), Title: title, Type: source.Type, UnreadCount: unread, Source: source, Raw: raw}
		if !c.Last.IsZero() {
			row.LastMessageCreateUnixMilli = c.Last.UnixMilli()
		}
		out = append(out, row)
	}
	return out
}

// OpenDue says whether opening a chat may read it again.
func (a *Adapter) OpenDue(chatID string) error {
	if err := a.paused(); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if now.Sub(a.opened[chatID]) < openGap {
		return refuse(owner.Say("linkedin.just_opened", "This conversation was read a moment ago."))
	}
	if a.st.Day == now.UTC().Format(time.DateOnly) && a.st.Used["messages"] >= openReads {
		return refuse(usedUp)
	}
	return nil
}

func (a *Adapter) bound(s p.Source) (string, error) {
	if err := a.ready(); err != nil {
		return "", err
	}
	id, self := a.snapshot()
	if s.Profile == "" || s.Profile != self.ID || s.ConversationID == "" {
		return "", refuse(otherAccount)
	}
	return id, nil
}

// Read takes the newest messages back to From. Without a lower bound it takes
// one page on the clock, and up to 200 messages when the owner opened the chat.
func (a *Adapter) Read(ctx context.Context, r p.ReadRequest, emit func(p.ReadPage) error) (p.ReadResult, error) {
	id, err := a.bound(r.Source)
	if err == nil {
		err = a.paused()
	}
	if err != nil {
		return p.ReadResult{}, err
	}
	chatID := r.Source.ConversationID
	open := r.From.Unix() <= 0
	size, pages, limit := 30, 4, 100
	if open {
		size = 50
	}
	if r.Buffered {
		limit = autoReads
		a.mu.Lock()
		a.batch++
		a.mu.Unlock()
		if open {
			size, pages = 30, 1
		}
	}
	var rows []message
	cursor, reached := "", false
	for n := 0; n < pages; n++ {
		if !a.spend("messages", limit, n == 0 && !r.Buffered) {
			if n > 0 {
				break
			}
			a.mu.Lock()
			a.batch = readsPerBatch
			a.mu.Unlock()
			return p.ReadResult{}, refuse(usedUp)
		}
		page, next, err := a.api.messages(ctx, id, chatID, size, cursor)
		if err != nil {
			a.failed(ctx, err)
			return p.ReadResult{}, err
		}
		rows = append(rows, page...)
		cursor = next
		if next == "" || len(page) > 0 && page[len(page)-1].At.Before(r.From) {
			reached = true
			break
		}
	}
	slices.SortStableFunc(rows, func(x, y message) int { return x.At.Compare(y.At.Time) })
	out := p.ReadPage{Messages: []p.Message{}}
	var newest int64
	for _, m := range rows {
		if !r.Through.IsZero() && m.At.After(r.Through) {
			continue
		}
		newest = max(newest, m.At.UnixMilli())
		if m.At.Before(r.From) {
			continue
		}
		out.Messages = append(out.Messages, a.message(r.Source, m))
	}
	if err := emit(out); err != nil {
		return p.ReadResult{}, err
	}
	a.mu.Lock()
	for _, c := range a.list {
		if string(c.ID) == chatID && !c.Last.IsZero() {
			newest = max(newest, c.Last.UnixMilli())
		}
	}
	if !r.Buffered {
		a.opened[chatID] = a.now()
	}
	a.mu.Unlock()
	a.update(func(s *state) {
		if s.Read == nil {
			s.Read = map[string]int64{}
		}
		s.Read[chatID] = max(s.Read[chatID], newest)
		for _, m := range rows {
			s.learn(m.Sender.V.person())
		}
	})
	result := p.ReadResult{Complete: reached}
	if open {
		result.Start, result.Cursor = cursor == "", cursor
	} else if !reached && len(rows) > 0 {
		result.Skipped, result.Cursor = rows[0].At.Time, cursor
	}
	return result, nil
}

func (a *Adapter) message(s p.Source, m message) p.Message {
	out := p.Message{Platform: "linkedin", Profile: s.Profile, ConversationID: s.ConversationID, ID: string(m.ID), OpenMessageID: string(m.ID), IsSelf: m.IsSender.on, Content: strings.TrimSpace(string(m.Text)), CreateTimeUnixMilli: m.At.UnixMilli(), CreateTime: m.At.UTC().Format(time.RFC3339)}
	if m.IsSender.on {
		out.SenderOpenID = s.Profile
	} else {
		// In a direct chat everything that is not ours is theirs, in whichever
		// form the connector writes their ID.
		out.SenderOpenID = first(s.TargetOpenID, string(m.SenderID), string(m.Sender.V.ID))
		who := a.known(out.SenderOpenID)
		out.Sender = first(m.Sender.V.name(), who.Name, Unnamed)
		out.Avatar = first(https(string(m.Sender.V.Picture)), who.Avatar)
	}
	for _, f := range m.Attachments.V {
		if f.ID == "" {
			continue
		}
		mime := first(string(f.Mimetype), string(f.MimeType))
		kind := "file"
		if strings.HasPrefix(mime, "video/") || strings.EqualFold(string(f.Type), "video") {
			kind = "video"
		}
		out.Attachments = append(out.Attachments, p.Attachment{Kind: kind, FileName: first(string(f.FileName), string(f.Name), attachmentName(string(f.Type))), MimeType: mime, ResourceID: string(f.ID), Size: int64(max(f.Size, f.FileSize))})
	}
	if out.Content == "" && len(out.Attachments) == 0 {
		out.Content = "(no text)"
	}
	return out
}

func attachmentName(kind string) string {
	switch strings.ToLower(kind) {
	case "img", "image":
		return "Image"
	case "video":
		return "Video"
	case "audio", "voice":
		return "Voice message"
	}
	return "Attachment"
}

func (a *Adapter) DownloadMedia(ctx context.Context, m p.Message, resource, path string) error {
	id, err := a.bound(p.Source{Profile: m.Profile, ConversationID: m.ConversationID})
	if err == nil {
		err = a.paused()
	}
	if err != nil {
		return err
	}
	if !a.spend("files", filesPerDay, false) {
		return refuse(owner.Say("linkedin.files_used", "Today’s LinkedIn downloads are used up. They start again tomorrow."))
	}
	if err := a.api.attachment(ctx, id, m.ConversationID, m.OpenMessageID, resource, path); err != nil {
		a.failed(ctx, err)
		return err
	}
	return nil
}
