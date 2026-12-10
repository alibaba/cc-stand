package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// secretishContent stands in for private message text; the assertions below fail
// if any part of it survives the metadata projection.
const secretishContent = "Q3 绩效校准名单：张三 3.75"

// senderDisplayName is the per-message DingTalk display name, which the
// projection drops: in a corporate directory it is a real person's name. The
// subscription label stays, because it is the operator's own name for the
// conversation and the output is useless without it.
const senderDisplayName = "李四（真人显示名）"

// metadataLeakProbes are the payload shapes that must never survive into a
// -metadata-only view, whatever the output format. One shared list is used by
// every combination test so a new probe automatically covers all of them.
var metadataLeakProbes = []struct{ label, needle string }{
	{"message body", secretishContent},
	{"sender display name", senderDisplayName},
	{"decision reasoning", "对方询问"},
	{"raw error string", "send failed for"},
	{"attachment file name", "名单.xlsx"},
	{"raw DWS payload key", "senderOpenDingTalkId"},
	{"raw reaction payload", "emotionReplyList"},
	{"reply draft", "拟回复："},
}

func metadataTestItem() bridge.InboxItem {
	sentAt := time.Now()
	return bridge.InboxItem{
		ID:             "sub_a-3-1",
		SubscriptionID: "sub_a",
		Subscription:   "张三",
		Status:         bridge.StatusDraft,
		CreatedAt:      time.Now().Add(-time.Minute),
		UpdatedAt:      time.Now(),
		Source:         dingconfig.SourceConfig{Type: "user", Target: "u1", TargetOpenID: "open-u1"},
		Mode:           dingconfig.ModeTranslatePrivate,
		SendPolicy:     dingconfig.SendPolicyApproval,
		OriginItemID:   "sub_a-2-1",
		Revision:       4,
		SentAt:         &sentAt,
		Message: platformapi.Message{
			ID: "m1", OpenMessageID: "open-m1", ConversationID: "cid-1",
			Sender: senderDisplayName, SenderUserID: "uid-1", SenderOpenID: "open-sender-1",
			Content: secretishContent, CreateTimeUnixMilli: 1_700_000_000_000,
			Attachments: []platformapi.Attachment{{Kind: "file", FileName: "名单.xlsx"}},
			Raw: map[string]any{
				"openConversationId":   "cid-1",
				"senderOpenDingTalkId": "open-sender-1",
				"emotionReplyList":     []any{"👍"},
				"text":                 map[string]any{"content": secretishContent},
			},
		},
		ReplyDraft:          "拟回复：" + secretishContent,
		ExecutionResult:     "执行结果包含 " + secretishContent,
		Error:               "send failed for " + secretishContent,
		TriggeredMessageIDs: []string{"m1"},
		Decision: &bridge.Decision{
			Action:     "reply",
			Reasoning:  "对方询问 " + secretishContent,
			ReplyDraft: secretishContent,
		},
		Events: []bridge.EventRecord{
			{Role: "proxy", Type: "text", Content: secretishContent, ToolInput: secretishContent},
			{Role: "execution", Type: "result", Content: secretishContent, Done: true},
		},
		Instructions: []bridge.UserInstruction{{Content: secretishContent}},
		ExecResults: []bridge.ExecResultEvent{{
			ExecID: "exec-1", ItemID: "sub_a-2-1", Result: secretishContent,
		}},
		ActionPlan: &bridge.ActionPlan{
			PlanID: "plan-1", Revision: 4, ContinueTurn: false,
			Actions: []bridge.Action{{
				ActionID: "a1",
				ActionRequest: bridge.ActionRequest{
					Type: bridge.ActionTypeReply, Content: secretishContent,
				},
			}},
		},
		ActionAttempts: []bridge.ActionAttempt{{
			PlanID: "plan-1", ActionID: "a1", Type: bridge.ActionTypeReply,
			Status: bridge.ActionDeliverySent, RemoteMessageID: "remote-m1",
			Error: "earlier failure mentioning " + secretishContent,
		}},
	}
}

// TestInboxItemMetadataDropsPayloads is the core guarantee of -metadata-only:
// no message body, no raw DWS envelope, no agent-authored text. The projection
// is an allowlist, so this asserts on the serialized form rather than on
// individual fields — a newly added payload field must fail here.
func TestInboxItemMetadataDropsPayloads(t *testing.T) {
	meta := inboxItemMetadataOf(metadataTestItem())
	blob, err := json.Marshal(meta)
	if err != nil {
		t.Fatalf("marshal metadata: %v", err)
	}
	encoded := string(blob)
	for _, forbidden := range []string{
		secretishContent,
		senderDisplayName,  // per-message display name is a real person's name
		"名单.xlsx",          // attachment name
		"emotionReplyList", // raw DWS envelope keys
		"senderOpenDingTalkId",
		`"raw"`,
	} {
		if strings.Contains(encoded, forbidden) {
			t.Errorf("metadata output still contains %q:\n%s", forbidden, encoded)
		}
	}
	// Correlation identifiers and delivery state must survive: that is the point
	// of the mode.
	for _, wanted := range []string{
		"sub_a-3-1", "sub_a", "draft", "open-m1", "cid-1", "open-sender-1", "uid-1",
		"sub_a-2-1", "plan-1", "remote-m1", `"decision_action":"reply"`,
	} {
		if !strings.Contains(encoded, wanted) {
			t.Errorf("metadata output is missing %q:\n%s", wanted, encoded)
		}
	}
	if meta.MessageCount != 1 || len(meta.Messages) != 1 {
		t.Fatalf("message count = %d/%d, want 1", meta.MessageCount, len(meta.Messages))
	}
	if meta.Messages[0].ContentBytes != len(secretishContent) {
		t.Fatalf("content_bytes = %d, want the body length %d", meta.Messages[0].ContentBytes, len(secretishContent))
	}
	if meta.EventCount != 2 || meta.InstructionCount != 1 || meta.ExecResultCount != 1 {
		t.Fatalf("counts = events %d instructions %d exec %d, want 2/1/1",
			meta.EventCount, meta.InstructionCount, meta.ExecResultCount)
	}
	if !meta.HasError {
		t.Fatal("has_error must report that an error exists without carrying its text")
	}
	if meta.ActionPlan == nil || len(meta.ActionPlan.Actions) != 1 {
		t.Fatal("action plan summary must survive")
	}
	action := meta.ActionPlan.Actions[0]
	if action.Status != string(bridge.ActionDeliverySent) || action.RemoteMsgID != "remote-m1" {
		t.Fatalf("action = %+v, want the sent delivery state", action)
	}
	if !action.HasError {
		t.Fatal("attempt error must be reported as a flag, not as text")
	}
}

// TestInboxItemMetadataDoesNotMutateInput guards the read-only contract: the
// projection runs on items fetched from the live API and must not alter them.
func TestInboxItemMetadataDoesNotMutateInput(t *testing.T) {
	item := metadataTestItem()
	before, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	_ = inboxItemMetadataOf(item)
	after, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("inboxItemMetadataOf mutated its input")
	}
}

// TestInboxMetadataRenamesAgentInputCounter pins the peer review's R7: the
// projection must not expose `delivered_msg_count`. That counter is the agent
// turn-input cursor (how many inbound messages the model has already seen), not
// a count of messages delivered to DingTalk, and reading it as the latter sent a
// peer team down a 20-minute "status=sent but silently failed" investigation
// (peer coordination review §5-R7 / §8-F5).
func TestInboxMetadataRenamesAgentInputCounter(t *testing.T) {
	item := metadataTestItem()
	item.DeliveredMsgCount = 3

	meta := inboxItemMetadataOf(item)
	if meta.AgentInputMsgCount != 3 {
		t.Fatalf("AgentInputMsgCount = %d, want the turn-input cursor 3", meta.AgentInputMsgCount)
	}

	encoded, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"agent_input_msg_count":3`) {
		t.Errorf("projection = %s, want agent_input_msg_count", encoded)
	}
	if strings.Contains(string(encoded), "delivered_msg_count") {
		t.Errorf("projection = %s, must not expose the ambiguous delivered_msg_count name", encoded)
	}

	out := inboxMetadataDetailString(meta)
	if !strings.Contains(out, "agent_input_msgs:") {
		t.Errorf("text view = %q, want an agent_input_msgs line", out)
	}
	if strings.Contains(out, "delivered_msgs") {
		t.Errorf("text view = %q, must not print delivered_msgs", out)
	}
}

// TestIsOpenInboxItemMatchesConsoleRule pins the CLI to the web console's
// open-item rule. `pending_reply` is the Agent talking to the operator
// ("对你说"), not a todo waiting to be cleared — the console already excludes it
// from badges, while `inbox list` used to show it as an ordinary open row, which
// is what made finished console rounds look like a permanent backlog.
func TestIsOpenInboxItemMatchesConsoleRule(t *testing.T) {
	open := []bridge.InboxStatus{bridge.StatusDraft, bridge.StatusFailed}
	closed := []bridge.InboxStatus{
		bridge.StatusSent, bridge.StatusIgnored, bridge.StatusSuperseded,
		bridge.StatusPendingReply, bridge.StatusQueued, bridge.StatusProcessing,
	}
	for _, status := range open {
		if !isOpenInboxItem(bridge.InboxItem{Status: status}) {
			t.Errorf("status %q must count as open", status)
		}
	}
	for _, status := range closed {
		if isOpenInboxItem(bridge.InboxItem{Status: status}) {
			t.Errorf("status %q must not count as open", status)
		}
	}
}

// TestInboxShowReportsRelatedRoundsLookupFailure covers the silent-degradation
// fix at the command level: a failed sibling lookup used to return without a
// word, so "this round has no related rounds" and "cc-stand could not look them
// up" were indistinguishable. The command must still succeed (the item itself
// prints) but say so on stderr, keeping stdout pipeable. Every output mode has
// to report it, because the note is emitted where the lookup happens.
func TestInboxShowReportsRelatedRoundsLookupFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/inbox/sub_a-3-1" {
			_ = json.NewEncoder(w).Encode(bridge.InboxItem{
				ID: "sub_a-3-1", SubscriptionID: "sub_a", Status: bridge.StatusIgnored,
			})
			return
		}
		if r.URL.Path == "/api/inbox" {
			http.Error(w, `{"error":"boom"}`, http.StatusInternalServerError)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	cfgPath := writeExecuteTestConfig(t, srv.URL)

	for _, mode := range [][]string{
		{"-config", cfgPath, "sub_a-3-1"},
		{"-config", cfgPath, "-metadata-only", "sub_a-3-1"},
		{"-config", cfgPath, "-json", "sub_a-3-1"},
		{"-config", cfgPath, "-json", "-metadata-only", "sub_a-3-1"},
	} {
		var stdout string
		stderr := captureStderrForTest(t, func() {
			stdout = captureStdout(t, func() { inboxShow(mode) })
		})
		if !strings.Contains(stderr, "无法列出关联轮次") {
			t.Errorf("%v: stderr = %q, want an explicit lookup-failure note", mode, stderr)
			continue
		}
		if !strings.Contains(stderr, "boom") {
			t.Errorf("%v: stderr = %q, want the underlying cause", mode, stderr)
		}
		if !strings.Contains(stdout, "sub_a-3-1") {
			t.Errorf("%v: stdout = %q, want the item itself still emitted", mode, stdout)
		}
	}
}

// TestRenderRelatedRoundsFollowsOriginLink covers the happy path: the derived
// round is reachable from the origin round through origin_item_id, without
// parsing the deterministic result-round ID.
func TestRenderRelatedRoundsFollowsOriginLink(t *testing.T) {
	origin := bridge.InboxItem{ID: "sub_a-3-1", SubscriptionID: "sub_a", Status: bridge.StatusPendingReply}
	derived := bridge.InboxItem{
		ID: "sub_a-exec-abc", SubscriptionID: "sub_a", Status: bridge.StatusIgnored,
		OriginItemID: "sub_a-3-1", Decision: &bridge.Decision{Action: "ignore"},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/inbox/sub_a-3-1" {
			_ = json.NewEncoder(w).Encode(origin)
			return
		}
		if r.URL.Path == "/api/inbox" {
			_ = json.NewEncoder(w).Encode([]bridge.InboxItem{origin, derived})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	cfgPath := writeExecuteTestConfig(t, srv.URL)
	related, err := resolveRelatedRounds(cfgPath, &origin)
	if err != nil {
		t.Fatalf("resolveRelatedRounds: %v", err)
	}
	stdout := captureStdout(t, func() {
		renderRelatedRounds(related)
	})
	if !strings.Contains(stdout, "related rounds:") {
		t.Fatalf("stdout = %q, want a related-rounds section", stdout)
	}
	if !strings.Contains(stdout, "sub_a-exec-abc") || !strings.Contains(stdout, "decision=ignore") {
		t.Fatalf("stdout = %q, want the derived round and its decision", stdout)
	}
}

func captureStderrForTest(t *testing.T, fn func()) string {
	t.Helper()
	original := os.Stderr
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = writer
	captured := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(reader)
		captured <- buf.String()
	}()
	fn()
	_ = writer.Close()
	os.Stderr = original
	out := <-captured
	_ = reader.Close()
	return out
}

// TestResolveRelatedRoundsLabelsDirection covers the single resolver that every
// output mode shares. Both directions must be reachable through origin_item_id:
// the derived round carries the terminal decision while the origin round may
// still read pending_reply, so answering "did this round send anything?" from
// either item is the whole point of P8.
func TestResolveRelatedRoundsLabelsDirection(t *testing.T) {
	origin := bridge.InboxItem{ID: "sub_a-3-1", SubscriptionID: "sub_a", Status: bridge.StatusPendingReply}
	result := bridge.InboxItem{
		ID: "sub_a-exec-abc", SubscriptionID: "sub_a", Status: bridge.StatusIgnored,
		OriginItemID: "sub_a-3-1", Decision: &bridge.Decision{Action: "ignore"},
	}
	progress := bridge.InboxItem{
		ID: "sub_a-progress-def", SubscriptionID: "sub_a", Status: bridge.StatusSuperseded,
		OriginItemID: "sub_a-3-1",
	}
	unrelated := bridge.InboxItem{ID: "sub_a-9-9", SubscriptionID: "sub_a", Status: bridge.StatusDraft}

	srv := newRelatedRoundsServer(t, origin, []bridge.InboxItem{origin, result, progress, unrelated})
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	// From the origin round: both derived rounds are reachable, with the
	// decision that resolves the contradiction.
	got, err := resolveRelatedRounds(cfgPath, &origin)
	if err != nil {
		t.Fatalf("resolveRelatedRounds: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("related = %+v, want the two derived rounds", got)
	}
	byID := map[string]relatedRound{}
	for _, r := range got {
		byID[r.ID] = r
		if r.Direction != "derived" {
			t.Errorf("%s direction = %q, want derived", r.ID, r.Direction)
		}
	}
	if byID["sub_a-exec-abc"].DecisionAction != "ignore" {
		t.Errorf("result round decision = %q, want ignore", byID["sub_a-exec-abc"].DecisionAction)
	}
	if byID["sub_a-exec-abc"].Status != string(bridge.StatusIgnored) {
		t.Errorf("result round status = %q, want ignored", byID["sub_a-exec-abc"].Status)
	}
	if _, ok := byID["sub_a-9-9"]; ok {
		t.Error("an unlinked round must not be reported as related")
	}

	// From the derived round: the origin is reachable in the other direction.
	back, err := resolveRelatedRounds(cfgPath, &result)
	if err != nil {
		t.Fatalf("resolveRelatedRounds (derived): %v", err)
	}
	if len(back) != 1 || back[0].ID != "sub_a-3-1" || back[0].Direction != "origin" {
		t.Fatalf("related = %+v, want the origin round labelled origin", back)
	}
}

// TestInboxShowJSONCarriesRelatedRounds is the reviewer's point: the cross-links
// used to exist only in the terminal rendering, so a script or an agent asking
// "did this round send anything?" through -json still had to scan siblings
// itself. Both JSON modes must carry them.
func TestInboxShowJSONCarriesRelatedRounds(t *testing.T) {
	origin := bridge.InboxItem{
		ID: "sub_a-3-1", SubscriptionID: "sub_a", Status: bridge.StatusPendingReply,
		Message: platformapi.Message{ID: "m1", Content: secretishContent},
	}
	result := bridge.InboxItem{
		ID: "sub_a-exec-abc", SubscriptionID: "sub_a", Status: bridge.StatusIgnored,
		OriginItemID: "sub_a-3-1", Decision: &bridge.Decision{Action: "ignore"},
	}
	srv := newRelatedRoundsServer(t, origin, []bridge.InboxItem{origin, result})
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	t.Run("plain -json keeps the API object and adds related_items", func(t *testing.T) {
		out := captureStdout(t, func() { inboxShow([]string{"-config", cfgPath, "-json", "sub_a-3-1"}) })
		var decoded struct {
			ID           string         `json:"id"`
			Status       string         `json:"status"`
			RelatedItems []relatedRound `json:"related_items"`
			Message      struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal([]byte(out), &decoded); err != nil {
			t.Fatalf("output is not JSON: %v\n%s", err, out)
		}
		if decoded.ID != "sub_a-3-1" || decoded.Status != "pending_reply" {
			t.Fatalf("decoded = %+v, want the original item fields preserved", decoded)
		}
		if decoded.Message.Content != secretishContent {
			t.Fatal("plain -json must stay a verbatim dump of the API object")
		}
		if len(decoded.RelatedItems) != 1 || decoded.RelatedItems[0].ID != "sub_a-exec-abc" {
			t.Fatalf("related_items = %+v, want the derived round", decoded.RelatedItems)
		}
		if decoded.RelatedItems[0].Direction != "derived" || decoded.RelatedItems[0].DecisionAction != "ignore" {
			t.Fatalf("related_items[0] = %+v, want direction=derived decision=ignore", decoded.RelatedItems[0])
		}
	})

	t.Run("-metadata-only carries related_items without payloads", func(t *testing.T) {
		out := captureStdout(t, func() {
			inboxShow([]string{"-config", cfgPath, "-json", "-metadata-only", "sub_a-3-1"})
		})
		if strings.Contains(out, secretishContent) {
			t.Fatalf("metadata output leaked message content:\n%s", out)
		}
		var decoded inboxItemMetadata
		if err := json.Unmarshal([]byte(out), &decoded); err != nil {
			t.Fatalf("output is not JSON: %v\n%s", err, out)
		}
		if len(decoded.RelatedItems) != 1 || decoded.RelatedItems[0].ID != "sub_a-exec-abc" {
			t.Fatalf("related_items = %+v, want the derived round", decoded.RelatedItems)
		}
		if decoded.RelatedItems[0].DecisionAction != "ignore" {
			t.Fatalf("related_items[0] = %+v, want the decision that answers the question", decoded.RelatedItems[0])
		}
	})
}

// TestInboxShowMetadataOnlyTextModeDropsPayloads pins the fourth output
// combination, which used to be the only unsanitized one: without `-json` the
// flag merely suppressed the related-rounds section while renderInboxDetail
// still printed the message body, the sender's display name, the raw error
// string, execution_result, reply_draft and the whole Decision (reasoning
// included) — behind a flag whose help text promises "safe to log". The text
// view must go through the same allowlist projection as the JSON modes, and it
// must keep the related rounds, which are the safe part.
func TestInboxShowMetadataOnlyTextModeDropsPayloads(t *testing.T) {
	item := metadataTestItem()
	derived := bridge.InboxItem{
		ID: "sub_a-exec-abc", SubscriptionID: "sub_a", Status: bridge.StatusIgnored,
		OriginItemID: item.ID,
		Decision:     &bridge.Decision{Action: "ignore", Reasoning: "对方询问 " + secretishContent},
	}
	var listHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/inbox/" + item.ID:
			_ = json.NewEncoder(w).Encode(item)
		case "/api/inbox":
			listHits.Add(1)
			_ = json.NewEncoder(w).Encode([]bridge.InboxItem{item, derived})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	t.Run("text mode withholds payloads and keeps the safe fields", func(t *testing.T) {
		out := captureStdout(t, func() {
			inboxShow([]string{"-config", cfgPath, "-metadata-only", item.ID})
		})
		for _, probe := range metadataLeakProbes {
			if strings.Contains(out, probe.needle) {
				t.Errorf("%s leaked into the metadata text view:\n%s", probe.label, out)
			}
		}
		for _, want := range []string{
			"id:", item.ID, "status:", "draft", "decision:", "reply",
			"yes (text withheld)", "content_bytes=", "sender_open_id=open-sender-1",
			"related rounds:", "sub_a-exec-abc", "decision=ignore",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("metadata text view is missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("plain text mode keeps the body", func(t *testing.T) {
		// The other direction matters too: sanitizing the default view would
		// break the operator's normal `inbox show`.
		out := captureStdout(t, func() { inboxShow([]string{"-config", cfgPath, item.ID}) })
		if !strings.Contains(out, secretishContent) || !strings.Contains(out, senderDisplayName) {
			t.Fatalf("plain text view lost the message body or sender:\n%s", out)
		}
		if !strings.Contains(out, "related rounds:") {
			t.Fatalf("plain text view lost the related rounds:\n%s", out)
		}
	})

	t.Run("the sibling lookup happens once per invocation", func(t *testing.T) {
		// renderRelatedRounds used to resolve a second time, so the text view
		// paid for two fetches and could disagree with the JSON projections.
		before := listHits.Load()
		captureStdout(t, func() { inboxShow([]string{"-config", cfgPath, item.ID}) })
		captureStdout(t, func() { inboxShow([]string{"-config", cfgPath, "-metadata-only", item.ID}) })
		if got := listHits.Load() - before; got != 2 {
			t.Fatalf("list fetches = %d, want one per invocation", got)
		}
	})
}

// TestEveryMetadataOnlyCombinationWithholdsPayloads walks the full output matrix
// of the two verbs that accept -metadata-only. The leak this CR fixes lived in
// exactly one cell of that matrix (show, text mode), which is why per-mode tests
// are not enough: the guarantee belongs to the flag, not to one format.
func TestEveryMetadataOnlyCombinationWithholdsPayloads(t *testing.T) {
	item := metadataTestItem()
	derived := bridge.InboxItem{
		ID: "sub_a-exec-abc", SubscriptionID: "sub_a", Status: bridge.StatusIgnored,
		OriginItemID: item.ID,
		Decision:     &bridge.Decision{Action: "ignore", Reasoning: "对方询问 " + secretishContent},
	}
	srv := newRelatedRoundsServer(t, item, []bridge.InboxItem{item, derived})
	defer srv.Close()
	cfgPath := writeExecuteTestConfig(t, srv.URL)

	cases := []struct {
		name string
		run  func()
	}{
		{"inbox list -metadata-only", func() {
			inboxList([]string{"-config", cfgPath, "-metadata-only"})
		}},
		{"inbox list -json -metadata-only", func() {
			inboxList([]string{"-config", cfgPath, "-json", "-metadata-only"})
		}},
		{"inbox show -metadata-only", func() {
			inboxShow([]string{"-config", cfgPath, "-metadata-only", item.ID})
		}},
		{"inbox show -json -metadata-only", func() {
			inboxShow([]string{"-config", cfgPath, "-json", "-metadata-only", item.ID})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := captureStdout(t, tc.run)
			if strings.TrimSpace(out) == "" {
				t.Fatal("metadata view printed nothing, so the assertions below prove nothing")
			}
			for _, probe := range metadataLeakProbes {
				if strings.Contains(out, probe.needle) {
					t.Errorf("%s leaked into %s:\n%s", probe.label, tc.name, out)
				}
			}
		})
	}
}

func newRelatedRoundsServer(t *testing.T, single bridge.InboxItem, list []bridge.InboxItem) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/inbox/"+single.ID {
			_ = json.NewEncoder(w).Encode(single)
			return
		}
		if r.URL.Path == "/api/inbox" {
			_ = json.NewEncoder(w).Encode(list)
			return
		}
		http.NotFound(w, r)
	}))
}

// TestInboxMetadataCarriesDeliveryBlockReason pins the observability half of the
// duplicate-outbound gate (DO6): the safe metadata view must answer "why didn't
// this reply go out?" with the machine-readable enum and the sibling reference, so
// nobody has to read — or trust — a model's narration of it.
func TestInboxMetadataCarriesDeliveryBlockReason(t *testing.T) {
	item := metadataTestItem()
	sentAt := time.Now()
	// The projection walks the plan's actions and looks attempts up by id, so the
	// blocked action has to exist on both sides.
	item.ActionPlan.Actions = append(item.ActionPlan.Actions, bridge.Action{
		ActionID:      "blocked-1",
		ActionRequest: bridge.ActionRequest{Type: bridge.ActionTypeReply, Content: "第二条回复"},
	})
	item.ActionAttempts = append(item.ActionAttempts, bridge.ActionAttempt{
		PlanID: "plan-1", ActionID: "blocked-1", Type: bridge.ActionTypeReply,
		Status:                bridge.ActionDeliverySkipped,
		SentAt:                &sentAt,
		DeliveryBlockedReason: bridge.DeliveryBlockedDuplicateSameTurn,
		DeliveryBlockedRef:    "sub_a-exec-abc#action-first",
		Error:                 "同一轮已有另一条回复外发，本条已拦下（需人工显式重发）",
	})

	meta := inboxItemMetadataOf(item)
	var found *inboxActionMetadata
	for i := range meta.ActionPlan.Actions {
		if meta.ActionPlan.Actions[i].ActionID == "blocked-1" {
			found = &meta.ActionPlan.Actions[i]
		}
	}
	if found == nil {
		t.Fatal("the blocked action is missing from the projection")
	}
	if found.BlockedReason != "duplicate_outbound_same_turn" {
		t.Fatalf("BlockedReason = %q, want the enum", found.BlockedReason)
	}
	if found.BlockedRef != "sub_a-exec-abc#action-first" {
		t.Fatalf("BlockedRef = %q, want the sibling item#action", found.BlockedRef)
	}

	encoded, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"blocked_reason":"duplicate_outbound_same_turn"`) {
		t.Fatalf("projection = %s, want blocked_reason", encoded)
	}
	// The human sentence stays out of the projection: Error is reduced to a boolean
	// on purpose, and the block reason must not become a back door for prose.
	if strings.Contains(string(encoded), "需人工显式重发") {
		t.Fatalf("projection = %s, must not carry the prose reason", encoded)
	}

	out := inboxMetadataDetailString(meta)
	if !strings.Contains(out, "blocked_reason=duplicate_outbound_same_turn") || !strings.Contains(out, "blocked_ref=sub_a-exec-abc#action-first") {
		t.Fatalf("text view = %q, want the blocked reason and reference", out)
	}
}
