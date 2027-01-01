package wechatcli

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	p "github.com/alibaba/cc-stand/platform"
)

// QuoteRequest is the private stdin contract of messages send-quote. Missing
// metadata alone must never turn a failed native request into a text send.
type QuoteRequest struct {
	Reply       string `json:"reply"`
	ServerID    string `json:"svrid"`
	Legacy      bool   `json:"legacy"`
	Sender      string `json:"sender"`
	DisplayName string `json:"displayName"`
	Content     string `json:"content"`
	CreateTime  int64  `json:"createTime"`
}

func historyServerID(fields ...json.RawMessage) (string, bool) {
	invalid := false
	for _, field := range fields {
		if len(field) == 0 || string(field) == "null" || string(field) == `""` {
			continue
		}
		var value json.Number
		if json.Unmarshal(field, &value) != nil {
			invalid = true
			continue
		}
		if id, err := strconv.ParseUint(value.String(), 10, 64); err == nil && id != 0 {
			return strconv.FormatUint(id, 10), false
		}
		invalid = true
	}
	return "", invalid
}

func validQuote(o p.Outbound) bool {
	m := o.Original
	if o.MediaType != "" || o.FilePath != "" || m.ConversationID != o.Source.ConversationID ||
		m.Profile != o.Source.Profile || m.ID == "" || strings.TrimSpace(m.Content) == "" || m.Sender == "" {
		return false
	}
	if m.OpenMessageID == "" {
		return m.Raw["legacyQuote"] == true
	}
	id, err := strconv.ParseUint(m.OpenMessageID, 10, 64)
	return err == nil && id > 0 && strconv.FormatUint(id, 10) == m.OpenMessageID && m.SenderOpenID != ""
}

func (a *Adapter) sendQuote(ctx context.Context, o p.Outbound, out any) error {
	m := o.Original
	input, err := json.Marshal(QuoteRequest{
		Reply: o.Text, ServerID: m.OpenMessageID, Legacy: m.OpenMessageID == "",
		Sender: m.SenderOpenID, DisplayName: m.Sender, Content: m.Content, CreateTime: m.CreateTimeUnixMilli / 1000,
	})
	if err != nil {
		return cli.Reject()
	}
	a.mu.Lock()
	profile, dir := a.profile, a.configDir
	a.mu.Unlock()
	return runCLI(ctx, profile, dir, o.Source.Profile, input, out, "messages", "send-quote", "--operation-id", o.OperationID, "--to", o.Source.ConversationID)
}
