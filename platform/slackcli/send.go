package slackcli

import (
	"context"
	"os"
	"regexp"
	"strings"
	"time"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	"github.com/alibaba/cc-stand/internal/owner"
	p "github.com/alibaba/cc-stand/platform"
)

var errCustomizeScope = cli.Failure{Kind: "missing Slack customization scope"}

var idPattern = regexp.MustCompile(`^[UW][A-Z0-9]+$`)

func (a *Adapter) OpenDirect(ctx context.Context, profile, handle string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !idPattern.MatchString(handle) || a.team == "" || profile != a.team || handle == "USLACKBOT" {
		return "", cli.Reject()
	}
	var reply struct{ Channel struct{ ID, User string } }
	if err := a.apiLocked(ctx, "conversations.open", object{"users": handle}, &reply); err != nil {
		return "", err
	}
	if !strings.HasPrefix(reply.Channel.ID, "D") || reply.Channel.User != "" && reply.Channel.User != handle {
		return "", cli.Unknown()
	}
	a.expires = time.Time{}
	return reply.Channel.ID, nil
}
func (*Adapter) DeliveryFeatures() p.DeliveryFeatures {
	return p.DeliveryFeatures{Mentions: true, Attachments: true}
}

func (*Adapter) SupportsAttachmentCaption() bool { return true }

const maxSlackUploadBytes = 20 << 20

func applySlackDisclosure(body, tag string) string {
	tag = strings.ReplaceAll(tag, "\r\n", "\n")
	core := strings.TrimSpace(tag)
	if core == "" {
		return body
	}
	isPrefix := strings.HasSuffix(tag, " ") && !strings.HasPrefix(tag, "\n")
	if strings.TrimSpace(body) == "" {
		return core
	}
	if isPrefix {
		prefix := core + " "
		if strings.HasPrefix(body, prefix) || strings.HasPrefix(body, tag) {
			return body
		}
		return prefix + body
	}
	if body == core || strings.HasSuffix(body, "\n"+core) {
		return body
	}
	return body + "\n" + core
}

func slackOutboundText(o p.Outbound) (string, bool) {
	if !o.AITag && strings.TrimSpace(o.DisclosureText) != "" {
		return "", false
	}
	body := o.Text
	if o.AITag {
		if strings.TrimSpace(o.DisclosureText) != "" {
			body = applySlackDisclosure(body, o.DisclosureText)
		} else if strings.TrimSpace(body) == "" {
			return "", false
		}
	}
	if len(o.Mentions) > 0 && strings.TrimSpace(body) == "" {
		return "", false
	}
	if len(o.Mentions) == 0 {
		return body, true
	}
	var b strings.Builder
	for _, id := range o.Mentions {
		b.WriteString("<@" + id + "> ")
	}
	b.WriteString(body)
	return b.String(), true
}

func (*Adapter) Prepare(ctx context.Context, o p.Outbound) (p.Outbound, error) {
	if o.Source.Profile == "" || o.Source.ConversationID == "" || o.OperationID == "" || o.Quote {
		return o, cli.Reject()
	}

	if o.FilePath == "" && (strings.TrimSpace(o.Text) == "" || o.MediaType != "") {
		return o, cli.Reject()
	}
	if o.Thread {
		if o.Original.ConversationID != o.Source.ConversationID || o.Original.Profile != "" && o.Original.Profile != o.Source.Profile {
			return o, cli.Reject()
		}
		if _, e := parseTS(first(o.Original.ThreadID, o.Original.OpenMessageID)); e != nil {
			return o, cli.Reject()
		}
	}
	for _, u := range o.Mentions {
		if !idPattern.MatchString(u) {
			return o, cli.Reject()
		}
	}
	comment, ok := slackOutboundText(o)
	if !ok {
		return o, cli.Reject()
	}
	if o.FilePath != "" || o.MediaType != "" {
		if o.FilePath == "" || (o.MediaType != "file" && o.MediaType != "image" && o.MediaType != "video") {
			return o, cli.Reject()
		}
		stat, e := os.Lstat(o.FilePath)
		if e != nil || !stat.Mode().IsRegular() || stat.Size() < 1 || stat.Size() > maxSlackUploadBytes {
			return o, cli.Reject()
		}
		return o, nil
	}
	if strings.TrimSpace(comment) == "" {
		return o, cli.Reject()
	}
	return o, nil
}
func (a *Adapter) bound(s p.Source) bool {
	return a.team != "" && s.Profile == a.team && s.ConversationID != "" && a.user != ""
}
func (a *Adapter) Deliver(ctx context.Context, o p.Outbound) (p.Delivery, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	rejected := p.Delivery{State: p.DeliveryRejected}
	if _, e := a.Prepare(ctx, o); e != nil || !a.bound(o.Source) {
		return rejected, cli.Reject()
	}
	if o.FilePath != "" {
		return a.upload(ctx, o)
	}
	text, _ := slackOutboundText(o)
	params := object{"channel": o.Source.ConversationID, "text": text, "client_msg_id": o.OperationID}
	if o.Thread {
		params["thread_ts"] = first(o.Original.ThreadID, o.Original.OpenMessageID)
	}
	if a.auth.App.Bot {
		generation := a.generation
		lookup, cancel := context.WithTimeout(ctx, 3*time.Second)
		name := a.userName(lookup, a.user)
		cancel()
		if generation != a.generation || !a.bound(o.Source) || a.authInvalid {
			return rejected, cli.Reject()
		}
		u := a.members[a.user]
		if name != "" && !u.Bot && !u.App && strings.HasPrefix(u.avatar(), "https://") {
			params["username"], params["icon_url"] = name, u.avatar()
		}
	}
	var d struct{ TS, Channel string }
	e := a.apiLocked(ctx, "chat.postMessage", params, &d)
	// Retry only a definite rejection. Preserve the operation ID and thread.
	if e == errCustomizeScope {
		delete(params, "username")
		delete(params, "icon_url")
		e = a.apiLocked(ctx, "chat.postMessage", params, &d)
	}
	if e != nil {
		if !p.IsUnknownMutation(e) {
			if rejected.Explain(postHint(a.apiError)); time.Now().Before(a.retry["chat.postMessage"]) {
				rejected.Explain(p.SlowDown)
			}
			return rejected, e
		}
		return p.Delivery{}, e
	}
	if _, e := parseTS(d.TS); e != nil || d.Channel != o.Source.ConversationID {
		return p.Delivery{}, cli.Unknown()
	}
	return p.Delivery{State: p.DeliveryConfirmed, MessageID: d.TS, Receipt: p.SendReceipt{OpenMessageID: d.TS, OpenConversationID: d.Channel, ConversationID: d.Channel, Profile: o.Source.Profile}}, nil
}

// postHint says why Slack did not take a message.
func postHint(code string) owner.Said {
	switch code {
	case "ratelimited", "rate_limited", "not_in_channel", "channel_not_found", "is_archived":
		return uploadHint(code)
	case "restricted_action", "restricted_action_read_only_channel", "restricted_action_thread_only_channel", "restricted_action_non_threadable_channel", "method_not_supported_for_channel_type":
		return owner.Say("slack.post_blocked", "This Slack workspace or channel does not let you post here.")
	case "msg_too_long":
		return owner.Say("slack.too_long", "This message is too long for Slack.")
	case "missing_scope", "ekm_access_denied":
		return owner.Say("slack.post_permission", "Slack does not allow Stand to post. Review the permissions in Connections.")
	}
	if invalidLogin(code) {
		return owner.Say("slack.signed_out", "Slack asks you to sign in again. Reconnect the workspace in Connections.")
	}
	return owner.Say("slack.not_taken", "Slack did not take this message. Check the workspace in Connections.").With(errorHint(code))
}
func (a *Adapter) Recall(ctx context.Context, profile, channel, id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, e := parseTS(id); e != nil || !a.bound(p.Source{Profile: profile, ConversationID: channel}) {
		return cli.Reject()
	}
	return a.apiLocked(ctx, "chat.delete", object{"channel": channel, "ts": id}, nil)
}
func (a *Adapter) reaction(ctx context.Context, s p.Source, m p.Message, name, method string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	emoji := ReactionName(name)
	if _, e := parseTS(m.OpenMessageID); e != nil || !a.bound(s) || m.ConversationID != s.ConversationID || m.Profile != "" && m.Profile != s.Profile || emoji == "" {
		return cli.Reject()
	}
	return a.apiLocked(ctx, method, object{"channel": s.ConversationID, "timestamp": m.OpenMessageID, "name": emoji}, nil)
}
func (a *Adapter) AddEmoji(ctx context.Context, s p.Source, m p.Message, name string) error {
	return a.reaction(ctx, s, m, name, "reactions.add")
}
func (a *Adapter) RemoveEmoji(ctx context.Context, s p.Source, m p.Message, name string) error {
	return a.reaction(ctx, s, m, name, "reactions.remove")
}
func (*Adapter) AddTextEmotion(context.Context, p.Source, p.Message, string) error {
	return p.ErrUnsupported
}
