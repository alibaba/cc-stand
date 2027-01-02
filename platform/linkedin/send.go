package linkedin

import (
	"context"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alibaba/cc-stand/internal/owner"
	p "github.com/alibaba/cc-stand/platform"
)

const (
	noteLimit       = 300
	invitationPages = 5
	routeAge        = 10 * time.Minute
	// InvitationPrefix marks the ID of a connection request, which no
	// conversation holds until the other side accepts.
	InvitationPrefix = "invitation:"
)

func (*Adapter) DeliveryFeatures() p.DeliveryFeatures { return p.DeliveryFeatures{} }
func (*Adapter) Attachments([]string) p.Attachments {
	return p.NoFiles(owner.Say("linkedin.no_files", "Files cannot be sent to LinkedIn from here yet. Send this one on LinkedIn."))
}

func (*Adapter) Prepare(_ context.Context, o p.Outbound) (p.Outbound, error) {
	if o.Source.Profile == "" || o.Source.ConversationID == "" || strings.TrimSpace(o.Text) == "" ||
		o.Quote || o.Thread || len(o.Mentions) > 0 || o.MediaType != "" || o.FilePath != "" {
		return o, refuse(owner.Say("linkedin.text_only", "LinkedIn takes text messages only."))
	}
	if o.AITag {
		tag := strings.TrimSpace(o.DisclosureText)
		if tag == "" {
			tag = "— CC-Stand AI 助手代拟"
		}
		if !strings.HasSuffix(o.Text, "\n"+tag) {
			if o.OperationID != "" {
				return o, refuse(unmade)
			}
			o.Text = strings.TrimRight(o.Text, "\n") + "\n" + tag
		}
	}
	return o, nil
}

var slugPattern = regexp.MustCompile(`^[\p{L}\p{N}_%.-]{2,200}$`)

// Slug is the profile name in a linkedin.com/in/ address, or a bare one.
func Slug(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.Contains(raw, "/") {
		if !strings.Contains(raw, "://") {
			raw = "https://" + raw
		}
		u, err := url.Parse(raw)
		if err != nil || u.User != nil || u.Scheme != "https" && u.Scheme != "http" {
			return ""
		}
		host := strings.ToLower(u.Hostname())
		if host != "linkedin.com" && !strings.HasSuffix(host, ".linkedin.com") {
			return ""
		}
		rest, ok := strings.CutPrefix(u.Path, "/in/")
		if !ok {
			return ""
		}
		raw, _, _ = strings.Cut(rest, "/")
	}
	if raw == "me" || strings.Trim(raw, ".") == "" || !slugPattern.MatchString(raw) {
		return ""
	}
	return raw
}

// look asks LinkedIn who someone is and how a message can reach them now.
func (a *Adapter) look(ctx context.Context, who string, forced bool) (Person, Outreach, error) {
	id, self := a.snapshot()
	if err := first1(a.ready(), a.paused()); err != nil {
		return Person{}, Outreach{}, err
	}
	if !a.spend("views", viewsPerDay, forced) {
		return Person{}, Outreach{}, refuse(owner.Say("linkedin.visits_used", "Today’s LinkedIn profile visits are used up. They start again tomorrow."))
	}
	person, route, err := a.route(ctx, id, self, who)
	if err != nil {
		a.failed(ctx, err)
		return Person{}, Outreach{}, err
	}
	a.update(func(s *state) {
		s.learn(person)
		if s.Routes == nil {
			s.Routes = map[string]savedRoute{}
		}
		s.Routes[person.ID] = savedRoute{Outreach: route, Chat: route.Chat, At: a.now().UnixMilli()}
	})
	return person, route, nil
}

func (a *Adapter) route(ctx context.Context, id string, self Person, who string) (Person, Outreach, error) {
	u, err := a.api.profile(ctx, id, who)
	if err != nil {
		return Person{}, Outreach{}, err
	}
	if u == nil {
		return Person{}, Outreach{}, refuse(owner.Say("linkedin.no_profile", "LinkedIn has no such profile. Check the address."))
	}
	person := u.person()
	distance := strings.ToUpper(string(u.Specifics.V.Distance))
	if distance == "SELF" || person.ID == self.ID {
		return Person{}, Outreach{}, refuse(owner.Say("linkedin.own_profile", "That is your own profile."))
	}
	chatID, err := a.api.chatWith(ctx, id, person.ID)
	if err != nil {
		return Person{}, Outreach{}, err
	}
	switch {
	case chatID != "" || distance == "FIRST_DEGREE":
		return person, Outreach{Kind: "message", Chat: chatID}, nil
	case u.Specifics.V.CanInMail.on:
		return person, Outreach{Kind: "inmail"}, nil
	}
	pending := u.pending()
	cursor := ""
	// LinkedIn's answer about a person does not reliably name an invitation to
	// them, so the owner's own list of sent ones is asked too.
	for n := 0; n < invitationPages && !pending; n++ {
		rows, next, err := a.api.invitations(ctx, id, cursor)
		if err != nil {
			return Person{}, Outreach{}, err
		}
		for _, row := range rows {
			pending = pending || string(row.User.V.ID) == person.ID
		}
		if cursor = next; next == "" {
			break
		}
	}
	if pending {
		return person, Outreach{Kind: "pending"}, nil
	}
	return person, Outreach{Kind: "invite", Limit: noteLimit}, nil
}

// Find looks up a profile address, which is a visit LinkedIn counts.
func (a *Adapter) Find(ctx context.Context, profile string) (Person, error) {
	slug := Slug(profile)
	if slug == "" {
		return Person{}, refuse(owner.Say("linkedin.profile_address", "Paste a profile address such as linkedin.com/in/their-name."))
	}
	person, _, err := a.look(ctx, slug, false)
	return person, err
}

// OpenDirect returns the conversation with someone, or their own ID when none
// exists yet and the first message has to start it.
func (a *Adapter) OpenDirect(ctx context.Context, profile, person string) (string, error) {
	if _, err := a.bound(p.Source{Profile: profile, ConversationID: person}); err != nil {
		return "", err
	}
	a.mu.Lock()
	saved, ok := a.st.Routes[person]
	a.mu.Unlock()
	if age := a.now().Sub(time.UnixMilli(saved.At)); ok && age >= -time.Minute && age < routeAge {
		return first(saved.Chat, person), nil
	}
	found, route, err := a.look(ctx, person, false)
	if err != nil {
		return "", err
	}
	if found.ID != person {
		return "", refuse(owner.Say("linkedin.other_person", "LinkedIn answered for another person. Try again."))
	}
	return first(route.Chat, person), nil
}

// Outreach is how the owner was last told a first message would travel.
func (a *Adapter) Outreach(person string) (Outreach, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	saved, ok := a.st.Routes[person]
	return saved.Outreach, ok
}

// Deliver sends once. Without an answer, or after a gateway failure, the
// message may have gone out: the state stays unknown and nothing repeats it.
func (a *Adapter) Deliver(ctx context.Context, o p.Outbound) (p.Delivery, error) {
	if strings.TrimSpace(o.OperationID) == "" {
		return rejected(refuse(unmade))
	}
	if _, err := a.Prepare(ctx, o); err != nil {
		return rejected(err)
	}
	id, err := a.bound(o.Source)
	if err == nil {
		err = a.paused()
	}
	if err != nil {
		return rejected(err)
	}
	receipt := p.SendReceipt{Profile: o.Source.Profile, ConversationID: o.Source.ConversationID}
	var remote string
	if o.Source.ConversationID != o.Source.TargetOpenID {
		receipt.OpenConversationID = o.Source.ConversationID
		remote, err = a.api.sendMessage(ctx, id, o.Source.ConversationID, o.Text)
	} else {
		shown, _ := a.Outreach(o.Source.TargetOpenID)
		_, route, e := a.look(ctx, o.Source.TargetOpenID, true)
		if e != nil {
			// Only questions were asked so far.
			return rejected(e)
		}
		switch {
		case route.Kind == "pending":
			return rejected(refuse(owner.Say("linkedin.pending", "An invitation to this person is already pending.")))
		case route.Kind != shown.Kind:
			return rejected(refuse(route.changed()))
		case route.Kind == "invite" && utf8.RuneCountInString(o.Text) > noteLimit:
			return rejected(refuse(owner.Say("linkedin.note_length", "A connection request takes a note of up to {limit} characters.", "limit", noteLimit)))
		case route.Kind == "invite":
			remote, err = a.api.invite(ctx, id, o.Source.TargetOpenID, o.Text)
			remote = InvitationPrefix + first(remote, o.OperationID)
		case route.Chat != "":
			receipt.OpenConversationID = route.Chat
			remote, err = a.api.sendMessage(ctx, id, route.Chat, o.Text)
		default:
			receipt.OpenConversationID, remote, err = a.api.startChat(ctx, id, o.Source.TargetOpenID, o.Text, route.Kind == "inmail")
		}
		a.update(func(s *state) {
			saved := s.Routes[o.Source.TargetOpenID]
			if err == nil && route.Kind == "invite" {
				saved.Outreach = Outreach{Kind: "pending"}
			}
			s.Routes[o.Source.TargetOpenID] = saved
		})
	}
	if err != nil {
		a.failed(ctx, err)
		if p.IsUnknownMutation(err) {
			// Look at the conversation soon: it settles whether this went out.
			a.update(func(s *state) { s.NextList = min(s.NextList, a.now().Add(askedGap).UnixMilli()) })
			out := p.Delivery{Receipt: receipt}
			out.Explain(Unconfirmed)
			return out, err
		}
		return rejected(err)
	}
	if remote == "" {
		out := p.Delivery{Receipt: receipt}
		out.Explain(Unconfirmed)
		return out, &Error{Said: Unconfirmed}
	}
	receipt.OpenMessageID = remote
	return p.Delivery{State: p.DeliveryConfirmed, MessageID: remote, Receipt: receipt}, nil
}

// Unconfirmed is what is known of a send without an answer.
var Unconfirmed = owner.Say("linkedin.unconfirmed", "LinkedIn did not confirm this message. Check the conversation before sending it again.")

func (o Outreach) changed() owner.Said {
	switch o.Kind {
	case "inmail":
		return owner.Say("linkedin.now_inmail", "LinkedIn changed how this would be sent. It would now use an InMail credit. Check it and send again.")
	case "invite":
		return owner.Say("linkedin.now_invite", "LinkedIn changed how this would be sent. It would now go as the note of a connection request. Check it and send again.")
	}
	return owner.Say("linkedin.now_message", "LinkedIn changed how this would be sent. It would now go as a message. Check it and send again.")
}

func rejected(err error) (p.Delivery, error) {
	why, ok := owner.Find(err)
	if !ok {
		why = owner.Say("linkedin.not_taken", "LinkedIn did not take the message.")
	}
	out := p.Delivery{State: p.DeliveryRejected}
	out.Explain(why)
	return out, err
}
