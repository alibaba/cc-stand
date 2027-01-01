package larkcli

import (
	"context"
	"crypto/sha256"

	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	"github.com/alibaba/cc-stand/internal/owner"
	p "github.com/alibaba/cc-stand/platform"
)

var inlineMention = regexp.MustCompile(`<@(ou_[a-zA-Z0-9_-]+)>`)
var openID = regexp.MustCompile(`^ou_[a-zA-Z0-9_-]+$`)

func (a *Adapter) OpenDirect(ctx context.Context, profile, handle string) (string, error) {
	if !openID.MatchString(handle) || profile == "" {
		return "", cli.Reject()
	}
	var result struct {
		Chats []struct {
			Chat string `json:"chat_id"`
			Peer string `json:"chatter_id"`
		} `json:"p2p_chats"`
	}
	err := a.call(ctx, profile, "", &result, "api", "POST", "/open-apis/im/v1/chat_p2p/batch_query", "--as", "user", "--params", cli.JSON(object{"chatter_id_type": "open_id"}), "--data", cli.JSON(object{"chatter_ids": []string{handle}}))
	if err != nil {
		return "", err
	}
	if len(result.Chats) == 0 {
		return handle, nil
	}
	if len(result.Chats) != 1 || !strings.HasPrefix(result.Chats[0].Chat, "oc_") || result.Chats[0].Peer != "" && result.Chats[0].Peer != handle {
		return "", cli.Reject()
	}
	return result.Chats[0].Chat, nil
}
func (a *Adapter) DeliveryFeatures() p.DeliveryFeatures {
	return p.DeliveryFeatures{Quotes: true, Mentions: true, Attachments: true}
}

const maxLarkUploadBytes = 30 << 20

func (a *Adapter) Prepare(ctx context.Context, o p.Outbound) (p.Outbound, error) {
	s := o.Source
	if (a.profile != "" && s.Profile != a.profile) || o.OperationID == "" || s.Profile == "" || (!strings.HasPrefix(s.ConversationID, "oc_") && !openID.MatchString(s.TargetOpenID)) {
		return o, cli.Reject()
	}
	if !o.AITag && strings.TrimSpace(o.DisclosureText) != "" {
		return o, cli.Reject()
	}
	if (o.Quote || o.Thread) && (!strings.HasPrefix(o.Original.OpenMessageID, "om_") || o.Original.ConversationID != s.ConversationID || o.Original.Profile != "" && o.Original.Profile != s.Profile) {
		return o, cli.Reject()
	}
	for _, id := range o.Mentions {
		if !openID.MatchString(id) {
			return o, cli.Reject()
		}
	}
	if o.FilePath != "" {
		// Lark CLI --file/+messages-send does not carry accompanying text or AI disclosure;
		// reject combined payloads so callers deliver via independent caption + file legs.
		if len(o.Mentions) != 0 || o.Text != "" || o.AITag || strings.TrimSpace(o.DisclosureText) != "" {
			return o, cli.Reject()
		}
		switch o.MediaType {
		case "file", "image":
		case "video":
			if o.PosterPath == "" {
				return o, cli.Reject()
			}
		default:
			return o, cli.Reject()
		}
		base := filepath.Base(o.FilePath)
		if base == "" || base == "." || base == ".." || strings.ContainsAny(base, "\x00\r\n") {
			return o, cli.Reject()
		}
		info, e := os.Lstat(o.FilePath)
		if e != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > maxLarkUploadBytes {
			return o, cli.Reject()
		}
	} else if strings.TrimSpace(o.Text) == "" || o.MediaType != "" {
		return o, cli.Reject()
	}
	return o, nil
}
func (a *Adapter) Deliver(ctx context.Context, o p.Outbound) (p.Delivery, error) {
	rejected := p.Delivery{State: p.DeliveryRejected, Detail: "Lark CLI could not start. Check the installation and profile."}
	if _, e := a.Prepare(ctx, o); e != nil {
		return rejected, e
	}
	if a.ReadOnly(o.Source.Profile) {
		rejected.Explain(owner.Say("lark.read_only", "Lark can only read messages right now. Authorize the user permission {scope} again, then try once more.", "scope", SendScope))
		return rejected, cli.Reject()
	}
	var kind string
	var content object
	if o.FilePath != "" {
		var e error
		if kind, content, e = a.uploadMedia(ctx, o); e == nil {
			ctx, e = p.CommitTransfer(ctx)
		}
		if e != nil {
			rejected.Explain(uploadFailure(e))
			return rejected, cli.Reject()
		}
	}
	args := []string{"im", "+messages-send", "--as", "user"}
	if o.Quote || o.Thread {
		args[1] = "+messages-reply"
		args = append(args, "--message-id", o.Original.OpenMessageID)
		if o.Thread {
			args = append(args, "--reply-in-thread")
		}
	} else if strings.HasPrefix(o.Source.ConversationID, "oc_") {
		args = append(args, "--chat-id", o.Source.ConversationID)
	} else {
		args = append(args, "--user-id", o.Source.TargetOpenID)
	}
	args = append(args, "--idempotency-key", fmt.Sprintf("%x", sha256.Sum256([]byte(o.OperationID)))[:48])
	if o.FilePath != "" {
		args = append(args, "--content", cli.JSON(content), "--msg-type", kind)
	} else {
		var text strings.Builder
		for _, id := range o.Mentions {
			fmt.Fprintf(&text, `<at user_id="%s"></at> `, id)
		}
		text.WriteString(inlineMention.ReplaceAllString(o.Text, `<at user_id="$1"></at>`))
		args = append(args, "--content", cli.JSON(object{"text": text.String()}), "--msg-type", "text")
	}
	var reply struct {
		ID       string `json:"message_id"`
		Chat     string `json:"chat_id"`
		FileKey  string `json:"file_key"`
		ImageKey string `json:"image_key"`
		Message  struct {
			ID   string `json:"message_id"`
			Chat string `json:"chat_id"`
		} `json:"message"`
	}
	if e := a.call(ctx, o.Source.Profile, "", &reply, args...); e != nil { // only sanitized cli.Failure values. Never persist raw stderr.
		result, unknown := rejected, p.IsUnknownMutation(e)
		var why owner.Said
		switch {
		case unknown:
			result, why = p.Delivery{}, owner.Say("lark.no_receipt", "No Lark receipt. Check the conversation before sending again.")
		case o.FilePath != "":
			why = owner.Say("lark.file_refused", "Lark refused to send this file to the chat.")
		default:
			why = owner.Say("lark.not_taken", "Lark did not take this message. Nothing was sent.")
		}
		if problem, ok := e.(cli.Failure); ok && problem != cli.Unknown() && problem != cli.Reject() {
			if known := failureWords(problem); known.Text != "" {
				why = known
			} else if problem.Code != 0 {
				why = why.With(fmt.Sprintf("code %d", problem.Code))
			}
		}
		result.Explain(why)
		return result, e
	}
	msgID := firstNonEmpty(reply.ID, reply.Message.ID)
	chatID := firstNonEmpty(reply.Chat, reply.Message.Chat)
	fileID := firstNonEmpty(reply.FileKey, reply.ImageKey)
	if !strings.HasPrefix(msgID, "om_") || chatID != "" && strings.HasPrefix(o.Source.ConversationID, "oc_") && chatID != o.Source.ConversationID {
		return p.Delivery{Detail: "Invalid Lark receipt. Check the conversation before sending again."}, cli.Unknown()
	}
	return p.Delivery{
		State:     p.DeliveryConfirmed,
		MessageID: msgID,
		Receipt: p.SendReceipt{
			FileID:             fileID,
			Profile:            o.Source.Profile,
			ConversationID:     o.Source.ConversationID,
			OpenMessageID:      msgID,
			OpenConversationID: chatID,
		},
	}, nil
}
func (a *Adapter) Recall(ctx context.Context, profile, chat, id string) error {
	if profile == "" || !strings.HasPrefix(id, "om_") {
		return cli.Reject()
	}
	return a.call(ctx, profile, "", nil, "im", "messages", "delete", "--as", "user", "--yes", "--params", cli.JSON(object{"message_id": id}))
}
func emoji(name string) string {
	return map[string]string{"赞": "THUMBSUP", "👍": "THUMBSUP", "爱心": "HEART", "❤️": "HEART", "暗中观察": "Onlooker", "👀": "Onlooker"}[name]
}
func (a *Adapter) AddTextEmotion(context.Context, p.Source, p.Message, string) error {
	return p.ErrUnsupported
}
func (a *Adapter) AddEmoji(ctx context.Context, s p.Source, m p.Message, name string) error {
	if !strings.HasPrefix(m.OpenMessageID, "om_") || emoji(name) == "" || s.Profile == "" {
		return cli.Reject()
	}
	return a.call(ctx, s.Profile, "", nil, "im", "reactions", "create", "--as", "user", "--params", cli.JSON(object{"message_id": m.OpenMessageID}), "--data", cli.JSON(object{"reaction_type": object{"emoji_type": emoji(name)}}))
}
func (a *Adapter) RemoveEmoji(ctx context.Context, s p.Source, m p.Message, name string) error {
	if !strings.HasPrefix(m.OpenMessageID, "om_") || emoji(name) == "" {
		return cli.Reject()
	}
	self, e := a.Identity(ctx, s.Profile)
	if e != nil {
		return e
	}
	return pages(func(token string) (pagination, error) {
		params := object{"message_id": m.OpenMessageID, "user_id_type": "open_id", "page_size": 50}
		if token != "" {
			params["page_token"] = token
		}
		var page struct {
			pagination
			Items []struct {
				ID       string `json:"reaction_id"`
				Operator struct {
					ID string `json:"operator_id"`
				}
				Type struct {
					Emoji string `json:"emoji_type"`
				} `json:"reaction_type"`
			}
		}
		if e := a.call(ctx, s.Profile, "", &page, "im", "reactions", "list", "--as", "user", "--params", cli.JSON(params)); e != nil {
			return pagination{}, e
		}
		for _, x := range page.Items {
			if x.Operator.ID == self.OpenID && x.ID != "" && strings.EqualFold(x.Type.Emoji, emoji(name)) {
				return pagination{}, a.call(ctx, s.Profile, "", nil, "im", "reactions", "delete", "--as", "user", "--params", cli.JSON(object{"reaction_id": x.ID, "message_id": m.OpenMessageID}))
			}
		}
		return page.pagination, nil
	})
}
func (a *Adapter) DownloadMedia(ctx context.Context, m p.Message, id, path string) error {
	if id == "" || m.Profile == "" || !strings.HasPrefix(m.OpenMessageID, "om_") {
		return cli.Reject()
	}
	kind := "file"
	for _, file := range m.Attachments {
		if file.ResourceID == id && file.Kind == "image" {
			kind = "image"
		}
	}
	if strings.HasPrefix(id, "img_") {
		kind = "image"
	} else if strings.HasPrefix(id, "file_") {
		kind = "file" // an image sent as a file
	}
	return a.callFor(ctx, mediaTimeout, m.Profile, filepath.Dir(path), nil, "im", "+messages-resources-download", "--as", "user", "--message-id", m.OpenMessageID, "--file-key", id, "--type", kind, "--output", "./"+filepath.Base(path))
}
