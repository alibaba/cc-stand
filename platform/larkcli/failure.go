package larkcli

import (
	"fmt"
	"slices"
	"strings"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	"github.com/alibaba/cc-stand/internal/owner"
)

// failureSaid is how to say the fixed copy below in the owner's language.
var failureSaid = []owner.Said{
	mediaScope,
	owner.Say("lark.send_scope", "Lark permission missing. Enable im:message.send_as_user for the app and authorize your account."),
	owner.Say("lark.denied", "Lark denied access. Check app permissions and whether you can post in this chat."),
	owner.Say("lark.auth", "Lark authentication failed. Sign in again."),
	owner.Say("lark.config", "Check your Lark profile and app configuration in Connections."),
	owner.Say("lark.rate", "Lark rate limit reached. Wait a minute before retrying."),
	owner.Say("lark.file_format", "Lark rejected the file attachment. Check file size and format."),
	owner.Say("lark.request", "Lark rejected the request. Check the recipient and message format."),
	owner.Say("lark.policy", "Lark requires approval. Check your organization's access policy."),
	owner.Say("lark.recipient", "Lark cannot deliver to this recipient or thread. Check the conversation."),
	owner.Say("lark.not_connected", "Could not connect to Lark. Check the network or proxy before retrying."),
	owner.Say("lark.interrupted", "Lark connection interrupted. Check the conversation before sending again."),
	owner.Say("lark.unconfirmed", "Lark could not confirm delivery. Check the conversation before sending again."),
}

// failureWords finds the sentence of a failure. Its numeric code is kept for support.
func failureWords(f cli.Failure) owner.Said {
	for _, s := range failureSaid {
		if code, ok := strings.CutPrefix(f.Kind, s.Text); ok {
			if code = strings.Trim(code, " ()"); code != "" {
				s = s.With(code)
			}
			return s
		}
	}
	return owner.Said{}
}

// lark-cli 1.0.98 emits typed errors on stderr. Message may contain a URL,
// credentials or the actual message. Only return fixed copy and numeric codes.
type larkProblem struct {
	Type, Kind, Category, Subtype, Message, Hint string
	Code                                         int
	Missing                                      []string `json:"missing_scopes"`
}

func (e larkProblem) missingScope() bool {
	return e.Subtype == "missing_scope" || e.Subtype == "token_scope_insufficient" || e.Subtype == "app_scope_not_applied" ||
		e.Code == 99991672 || e.Code == 99991676 || e.Code == 99991679
}

func (e larkProblem) resourceScope() bool {
	return slices.Contains(e.Missing, ResourceScope) || strings.Contains(strings.ToLower(e.Message), ResourceScope) ||
		strings.Contains(strings.ToLower(e.Hint), ResourceScope)
}

func (e larkProblem) denied() bool {
	kind := firstNonEmpty(e.Type, e.Kind, e.Category)
	return kind == "authorization" || kind == "permission" || kind == "forbidden" || kind == "permission_denied" || e.Code == 230027 || e.Code == 230035
}

func (e larkProblem) failure() cli.Failure {
	kind := firstNonEmpty(e.Type, e.Kind, e.Category)
	rejected := func(detail string) cli.Failure {
		if e.Code > 0 {
			detail += fmt.Sprintf(" (Lark %d)", e.Code)
		}
		return cli.Failure{Kind: detail}
	}
	switch {
	case e.missingScope():
		if e.resourceScope() {
			return rejected(resourcePermission)
		}
		return rejected("Lark permission missing. Enable im:message.send_as_user for the app and authorize your account.")
	case e.denied():
		return rejected("Lark denied access. Check app permissions and whether you can post in this chat.")
	case kind == "auth" || kind == "authentication" || e.Code == 99991663 || e.Code == 99991668 || e.Code == 99991671 || e.Code == 99991677:
		return rejected("Lark authentication failed. Sign in again.")
	case kind == "config":
		return rejected("Check your Lark profile and app configuration in Connections.")
	case e.rateLimited():
		return rejected("Lark rate limit reached. Wait a minute before retrying.")
	case e.Subtype == "file_too_large" || e.Subtype == "invalid_file" || e.Subtype == "unsupported_file_type" || e.Code == 234001 || e.Code == 234002 || e.Code == 234003 || e.Code == 234005 || e.Code == 234006 || e.Code == 234007 || e.Code == 234008:
		return rejected("Lark rejected the file attachment. Check file size and format.")
	case kind == "validation" || kind == "argument" || kind == "usage" || kind == "invalid_argument" || kind == "invalid_request" || e.Subtype == "invalid_parameters" || e.Code == 230001:
		return rejected("Lark rejected the request. Check the recipient and message format.")
	case kind == "confirmation" || e.Subtype == "access_denied" || e.Subtype == "challenge_required":
		return rejected("Lark requires approval. Check your organization's access policy.")
	case e.Code == 230002 || e.Code == 230019 || e.Code == 230029 || e.Code == 230034 || e.Subtype == "not_found" || e.Subtype == "permission_denied":
		return rejected("Lark cannot deliver to this recipient or thread. Check the conversation.")
	case kind == "network":
		// A peer disconnect or a read timeout can follow a successful POST.
		// Only a proven failure before connecting is safe for a new attempt.
		msg := strings.ToLower(e.Message)
		if e.Subtype == "dns" || strings.Contains(msg, "proxyconnect tcp:") || strings.Contains(msg, "dial tcp ") || strings.Contains(msg, "tls handshake timeout") || strings.Contains(msg, "failed to verify certificate") {
			return rejected("Could not connect to Lark. Check the network or proxy before retrying.")
		}
		return cli.Failure{Kind: "Lark connection interrupted. Check the conversation before sending again.", Unknown: true}
	}
	return cli.Failure{Kind: "Lark could not confirm delivery. Check the conversation before sending again.", Unknown: true}
}

func (e larkProblem) rateLimited() bool {
	kind := firstNonEmpty(e.Type, e.Kind, e.Category)
	return e.Code == 429 || e.Code == 99991400 || e.Code == 230020 || kind == "rate_limit" || kind == "rate_limited" || e.Subtype == "rate_limit"
}
