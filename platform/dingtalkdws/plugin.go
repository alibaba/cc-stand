package dingtalkdws

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
)

func init() { platformapi.DefaultRegistry.MustRegister(Definition()) }
func Definition() platformapi.Definition {
	return platformapi.Definition{Type: "dingtalkdws", DisplayName: "钉钉", New: func(opts map[string]any) (platformapi.Transport, error) { return New(opts), nil },
		ValidateSource: func(source platformapi.Source) error {
			if strings.Contains(source.Profile, ",") {
				return fmt.Errorf("source.profile must identify exactly one DWS profile")
			}
			return nil
		}}
}

func (a *Adapter) Read(ctx context.Context, req platformapi.ReadRequest, consume func(platformapi.ReadPage) error) (platformapi.ReadResult, error) {
	complete, err := a.FetchHistoryPages(ctx, req.Source, req.From, req.Through, func(messages []Message, through time.Time) error {
		// DWS may repeat an overlap page older than the requested cursor.
		// Its latest message is not new coverage; Complete still reports exhaustion.
		if !through.IsZero() && through.Before(req.From) {
			through = time.Time{}
		}
		return consume(platformapi.ReadPage{Messages: messages, CoveredThrough: through})
	})
	return platformapi.ReadResult{Complete: complete}, err
}

func (a *Adapter) Prepare(ctx context.Context, out platformapi.Outbound) (platformapi.Outbound, error) {
	profile, err := a.ResolveWriteProfile(ctx, out.Source, out.Original)
	if err != nil {
		return out, err
	}
	out.Source.Profile = profile
	out.Text = FormatOutboundContent(out.Source, out.Original, out.Text, out.Mentions, out.DisclosureText)
	out.DisclosureText = ""
	return out, nil
}

// FormatOutboundContent is the wire text used by DWS and the historical echo
// reconstruction. A mention's platform encoding belongs to this adapter.
func FormatOutboundContent(source platformapi.Source, _ Message, content string, mentions []string, disclosure string) string {
	if disclosure != "" {
		content = strings.TrimRight(content, "\n") + "\n\n" + disclosure
	}
	if source.Type != "group" {
		return content
	}
	// DWS send requires both the mention IDs flag and matching native tokens
	// in the body. Display names are ordinary text, never mention identities.
	var tokens []string
	seen := make(map[string]bool, len(mentions))
	for _, raw := range mentions {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		token := "<@" + id + ">"
		if !strings.Contains(content, token) {
			tokens = append(tokens, token)
		}
	}
	if len(tokens) > 0 {
		content = strings.Join(tokens, " ") + " " + content
	}
	return content
}

func (a *Adapter) Deliver(ctx context.Context, out platformapi.Outbound) (platformapi.Delivery, error) {
	var receipt SendReceipt
	var err error
	switch {
	case out.FilePath != "":
		receipt, err = a.SendAttachmentTracked(ctx, out.Source, out.Original, out.MediaType, out.FilePath, out.OperationID)
	case out.Quote:
		receipt, err = a.ReplyTracked(ctx, out.Source, out.Original, out.Text, out.Mentions, out.AITag, out.OperationID)
	default:
		receipt, err = a.SendTracked(ctx, out.Source, out.Original, out.Text, out.Mentions, out.AITag, out.OperationID)
	}
	var repeated *RepeatedUUIDRejection
	if errors.As(err, &repeated) {
		receipt = SendReceipt{UUID: out.OperationID, ConversationID: out.Source.ConversationID, Profile: out.Source.Profile}
		if receipt.ConversationID == "" {
			receipt.ConversationID = out.Original.ConversationID
		}
		if receipt.ConversationID == "" && out.Source.Type == "group" {
			receipt.ConversationID = out.Source.Target
		}
		return platformapi.Delivery{State: platformapi.DeliveryAccepted, Receipt: receipt}, nil
	}
	if err != nil {
		var rejected *SendRejectedError
		if errors.As(err, &rejected) || !platformapi.IsUnknownMutation(err) {
			return platformapi.Delivery{State: platformapi.DeliveryRejected}, err
		}
		return platformapi.Delivery{}, err
	}
	return platformapi.Delivery{State: platformapi.DeliveryAccepted, Receipt: receipt}, nil
}

func (a *Adapter) ObserveDelivery(ctx context.Context, receipt SendReceipt) (platformapi.Delivery, error) {
	result, err := a.QuerySendStatus(ctx, receipt.Profile, receipt.OpenTaskID)
	if err != nil {
		return platformapi.Delivery{}, err
	}
	return NormalizeDeliveryStatus(result), nil
}
func NormalizeDeliveryStatus(result SendStatusResult) platformapi.Delivery {
	state := platformapi.DeliveryUnknown
	switch strings.ToUpper(strings.TrimSpace(result.SendStatus)) {
	case "SUCCESS":
		state = platformapi.DeliveryConfirmed
	case "FAIL", "FAILED", "SEND_FAIL", "SEND_FAILED":
		state = platformapi.DeliveryRejected
	}
	return platformapi.Delivery{State: state, MessageID: result.OpenMessageID, Detail: strings.ToUpper(strings.TrimSpace(result.SendStatus))}
}
func (a *Adapter) Identity(ctx context.Context, account string) (*SelfInfo, error) {
	return a.GetSelfProfile(ctx, account)
}

func (a *Adapter) ResolveSource(ctx context.Context, source platformapi.Source) (platformapi.Source, error) {
	if source.Type != "user" || strings.TrimSpace(source.Profile) != "" {
		return source, nil
	}
	profiles, err := a.ActiveProfileSelectors(ctx)
	if err != nil {
		return source, err
	}
	if len(profiles) == 0 {
		return source, fmt.Errorf("DWS 当前没有活跃组织")
	}
	source.Profile = profiles[0]
	return source, nil
}

func (*Adapter) DeliveryFeatures() platformapi.DeliveryFeatures {
	return platformapi.DeliveryFeatures{Quotes: true, Mentions: true, Attachments: true}
}

func (a *Adapter) SearchRichForSource(ctx context.Context, source platformapi.Source, kind, query string, limit int) ([]RichSearchResult, error) {
	profile, err := a.sourceProfile(ctx, source, Message{})
	if err != nil {
		return nil, err
	}
	return a.withProfile(profile).SearchRich(ctx, kind, query, limit)
}

func (a *Adapter) PrepareReaction(ctx context.Context, source platformapi.Source, original Message, reaction platformapi.Reaction) error {
	if _, err := a.ResolveWriteProfile(ctx, source, original); err != nil {
		return err
	}
	if reaction.Text == "" && !IsDefaultEmojiName(strings.TrimSpace(reaction.Emoji)) {
		return fmt.Errorf("unsupported emoji; use a default DingTalk emoji name")
	}
	if source.Target == "" && original.ConversationID == "" {
		return fmt.Errorf("missing conversation id for reaction")
	}
	if original.OpenMessageID == "" {
		return fmt.Errorf("missing message id for reaction")
	}
	return nil
}

func (*Adapter) ReactionEmojis() []string { return DefaultEmojiNames() }
