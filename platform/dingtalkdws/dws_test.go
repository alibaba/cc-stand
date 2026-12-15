package dingtalkdws

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
)

func TestSanitizeSearchQuery(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"hello", "hello"},
		{"hello world", "hello world"},
		{"【内】saGegse(gsegsegage)", "内 saGegse gsegsegage"},
		{"(test)", "test"},
		{"[test]", "test"},
		{"test【群】name", "test 群 name"},
		{"你好世界", "你好世界"},
		{"abc123", "abc123"},
		{"  spaces  ", "spaces"},
		{"a  (b)  c", "a b c"},
		{"!!!@@@###", ""},
		{"", ""},
		{"   ", ""},
		{"hello「world」", "hello world"},
		{"test{foo}bar", "test foo bar"},
		{"a/b\\c", "a b c"},
		{"name+surname", "name surname"},
		{"query&param=val", "query param val"},
		{"日本語テスト", "日本語テスト"},
		{"café résumé", "café résumé"},
		{"【内】百炼MU部署模型问题(株洲千金药业股份有限公司)", "内 百炼MU部署模型问题 株洲千金药业股份有限公司"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := sanitizeSearchQuery(tt.input)
			if got != tt.want {
				t.Errorf("sanitizeSearchQuery(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestSendTrackedParsesTaskIDAndPassesStableUUID(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\necho '{\"success\":true,\"result\":{\"openTaskId\":\"task-42\"}}'\n", calls)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})
	receipt, err := adapter.SendTracked(context.Background(), platformapi.Source{Type: "group", Target: "cid-1"}, Message{ConversationID: "cid-1"}, "hello", nil, true, "delivery-uuid")
	if err != nil {
		t.Fatal(err)
	}
	if receipt.OpenTaskID != "task-42" || receipt.UUID != "delivery-uuid" || receipt.ConversationID != "cid-1" {
		t.Fatalf("receipt = %#v", receipt)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "chat message send --group cid-1") || !strings.Contains(string(data), "--uuid delivery-uuid") || !strings.Contains(string(data), "--format json") {
		t.Fatalf("calls = %s", data)
	}
}

func TestSendAttachmentTrackedUsesLocalFileAndStableUUID(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\necho '{\"success\":true,\"result\":{\"openTaskId\":\"task-file\"}}'\n", calls)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})
	receipt, err := adapter.SendAttachmentTracked(
		context.Background(),
		platformapi.Source{Type: "group", Target: "cid-1"},
		Message{ConversationID: "cid-1"},
		"file",
		"/tmp/demo.zip",
		"delivery-file-uuid",
	)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.OpenTaskID != "task-file" || receipt.UUID != "delivery-file-uuid" || receipt.ConversationID != "cid-1" {
		t.Fatalf("receipt = %#v", receipt)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	want := "chat message send --group cid-1 --msg-type file --file-path /tmp/demo.zip --uuid delivery-file-uuid"
	if !strings.Contains(string(data), want) || !strings.Contains(string(data), "--format json") {
		t.Fatalf("calls = %s, want %q", data, want)
	}
}

func TestSendAttachmentTrackedRejectsUnsupportedLocalMediaBeforeDWS(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\n", calls)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})
	for _, mediaType := range []string{"image", "audio", "video"} {
		t.Run(mediaType, func(t *testing.T) {
			_, err := adapter.SendAttachmentTracked(
				context.Background(),
				platformapi.Source{Type: "group", Target: "cid-1"},
				Message{ConversationID: "cid-1"},
				mediaType,
				"/tmp/demo.bin",
				"delivery-unsupported-uuid",
			)
			if err == nil || !strings.Contains(err.Error(), "unsupported attachment media type") {
				t.Fatalf("error = %v", err)
			}
		})
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Fatalf("DWS command ran for unsupported local media: %v", err)
	}
}

func TestSendAttachmentTrackedDirectTargetResolution(t *testing.T) {
	tests := []struct {
		name        string
		source      platformapi.Source
		original    Message
		wantOpenID  string
		wantErrText string
	}{
		{
			name:       "message sender",
			source:     platformapi.Source{Type: "user"},
			original:   Message{SenderOpenID: "open-sender"},
			wantOpenID: "open-sender",
		},
		{
			name:       "self message falls back to subscription target",
			source:     platformapi.Source{Type: "user", TargetOpenID: "open-target"},
			original:   Message{SenderOpenID: "open-self", IsSelf: true},
			wantOpenID: "open-target",
		},
		{
			name:        "missing open id",
			source:      platformapi.Source{Type: "user"},
			wantErrText: "missing open_dingtalk_id for direct attachment",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "dws")
			calls := filepath.Join(dir, "calls")
			script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\necho '{\"success\":true,\"result\":{\"openTaskId\":\"task-direct\"}}'\n", calls)
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})
			_, err := adapter.SendAttachmentTracked(
				context.Background(),
				tt.source,
				tt.original,
				"file",
				"/tmp/demo.zip",
				"delivery-direct-uuid",
			)
			if tt.wantErrText != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErrText) {
					t.Fatalf("error = %v, want %q", err, tt.wantErrText)
				}
				if _, statErr := os.Stat(calls); !os.IsNotExist(statErr) {
					t.Fatalf("DWS command ran before target validation: %v", statErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			want := "chat message send --open-dingtalk-id " + tt.wantOpenID + " --msg-type file --file-path /tmp/demo.zip --uuid delivery-direct-uuid"
			if !strings.Contains(string(data), want) {
				t.Fatalf("calls = %s, want %q", data, want)
			}
		})
	}
}

func TestRecallUsesPersonalMessageRecallWithProfile(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\necho '{\"success\":true,\"result\":{}}'\n", calls)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})
	if err := adapter.Recall(context.Background(), "corp-secondary", "cid-1", "msg-1"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	want := "chat message recall --conversation-id cid-1 --msg-id msg-1 --format json --profile corp-secondary"
	if !strings.Contains(string(data), want) {
		t.Fatalf("calls = %s, want %q", data, want)
	}
}

func TestExtractAttachmentsFindsImageMediaIDs(t *testing.T) {
	got := extractAttachments("[图片消息](mediaId=$abc) hello [图片消息](mediaId=@def)")
	if len(got) != 2 {
		t.Fatalf("attachments len = %d, want 2", len(got))
	}
	if got[0].Kind != "image" || got[0].Type != "mediaId" || got[0].ResourceID != "$abc" {
		t.Fatalf("first attachment = %#v", got[0])
	}
	if got[1].ResourceID != "@def" {
		t.Fatalf("second resource id = %q", got[1].ResourceID)
	}
}

func TestStripImageMarkup(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{
			"removes marker and hint",
			"[图片消息](mediaId=$abc) 注意：如需下载使用dws chat message download-media命令下载",
			"",
		},
		{
			"preserves surrounding text",
			"hello [图片消息](mediaId=$abc) 注意：如需下载使用dws chat message download-media命令下载 world",
			"hello world",
		},
		{
			"multiple images",
			"[图片消息](mediaId=$abc) [图片消息](mediaId=@def) 注意：如需下载使用dws chat message download-media命令下载",
			"",
		},
		{
			"no image markup",
			"just text",
			"just text",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := stripImageMarkup(tt.in)
			if got != tt.want {
				t.Errorf("stripImageMarkup(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestExtractRichRefsFromContent(t *testing.T) {
	msg := normalizeMessage(map[string]any{
		"openMessageId": "m1",
		"content":       `看这个 https://alidocs.dingtalk.com/i/nodes/abc123 和听记 https://shanji.dingtalk.com/pages/min-456`,
	})
	if len(msg.RichRefs) != 2 {
		t.Fatalf("RichRefs len = %d, want 2: %#v", len(msg.RichRefs), msg.RichRefs)
	}
	if msg.RichRefs[0].Kind != "doc" || msg.RichRefs[0].ID != "doc_1" || msg.RichRefs[0].NodeID != "abc123" {
		t.Fatalf("doc ref = %#v", msg.RichRefs[0])
	}
	if msg.RichRefs[1].Kind != "minutes" || msg.RichRefs[1].ID != "minutes_1" || msg.RichRefs[1].MinutesID != "min-456" {
		t.Fatalf("minutes ref = %#v", msg.RichRefs[1])
	}
}

func TestNormalizeMessagePreservesSenderIdentityForSelfClassification(t *testing.T) {
	for _, key := range []string{"senderOpenDingtalkId", "senderOpenDingTalkId", "senderOpenId", "sender_open_id"} {
		t.Run(key, func(t *testing.T) {
			msg := normalizeMessage(map[string]any{
				"openMessageId": key,
				key:             "open-self",
				"content":       "self message",
			})
			if msg.SenderOpenID != "open-self" {
				t.Fatalf("SenderOpenID = %q, want open-self", msg.SenderOpenID)
			}
		})
	}
}

// TestNormalizeMessageReportsAgentSent pins the one bit R1 depends on: DingTalk
// stamps messageAiSendFlag=DWS on messages an AI sent through the account and
// omits the field for messages a human typed in the client, so on this platform
// absence is a positive "human" answer (AgentSentNo) and not AgentSentUnknown.
// Reporting Unknown here instead would push every DingTalk human reply into the
// bridge's fallback path, which is not where that verdict belongs.
func TestNormalizeMessageReportsAgentSent(t *testing.T) {
	cases := []struct {
		name string
		raw  map[string]any
		want platformapi.AgentSentState
	}{
		{"agent sent (DWS flag)", map[string]any{"messageAiSendFlag": "DWS"}, platformapi.AgentSentYes},
		{"agent sent (alt casing)", map[string]any{"messageAISendFlag": "DWS"}, platformapi.AgentSentYes},
		{"agent sent (snake case)", map[string]any{"message_ai_send_flag": "DWS"}, platformapi.AgentSentYes},
		{"human typed (field absent)", map[string]any{}, platformapi.AgentSentNo},
		{"human typed (empty value)", map[string]any{"messageAiSendFlag": "  "}, platformapi.AgentSentNo},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.raw["openMessageId"] = "m1"
			tc.raw["content"] = "body"
			if got := normalizeMessage(tc.raw).AgentSent; got != tc.want {
				t.Fatalf("AgentSent = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestExtractRichRefsFromRawFields(t *testing.T) {
	msg := normalizeMessage(map[string]any{
		"openMessageId": "m1",
		"content":       "分享材料",
		"body": map[string]any{
			"cards": []any{
				map[string]any{"title": "方案", "nodeId": "node-1"},
				map[string]any{"title": "听记", "taskUuid": "minutes-1"},
			},
		},
	})
	if len(msg.RichRefs) != 2 {
		t.Fatalf("RichRefs len = %d, want 2: %#v", len(msg.RichRefs), msg.RichRefs)
	}
	if msg.RichRefs[0].Kind != "doc" || msg.RichRefs[0].Title != "方案" || msg.RichRefs[0].NodeID != "node-1" {
		t.Fatalf("doc ref = %#v", msg.RichRefs[0])
	}
	if msg.RichRefs[1].Kind != "minutes" || msg.RichRefs[1].MinutesID != "minutes-1" {
		t.Fatalf("minutes ref = %#v", msg.RichRefs[1])
	}
}

func TestMinutesURLDetectionIsStrict(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want bool
	}{
		{
			name: "shanji web url",
			raw:  "https://shanji.dingtalk.com/app/transcribes/minutes-1",
			want: true,
		},
		{
			name: "dingtalk flash minutes url",
			raw:  "dingtalk://dingtalkclient/page/flash_minutes_detail?minutesId=minutes-1&from=8",
			want: true,
		},
		{
			name: "ordinary url with minutes word",
			raw:  "https://example.com/project/minutes",
			want: false,
		},
		{
			name: "alidocs url with minutes query",
			raw:  "https://alidocs.dingtalk.com/i/nodes/abc?title=minutes",
			want: false,
		},
		{
			name: "spoofed shanji host",
			raw:  "https://shanji.dingtalk.com.example.com/app/transcribes/minutes-1",
			want: false,
		},
		{
			name: "non-http shanji URL",
			raw:  "javascript://shanji.dingtalk.com/app/transcribes/minutes-1",
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isMinutesURL(tt.raw); got != tt.want {
				t.Fatalf("isMinutesURL(%q) = %v, want %v", tt.raw, got, tt.want)
			}
		})
	}

	msg := normalizeMessage(map[string]any{
		"openMessageId": "m1",
		"content":       "普通链接 https://example.com/project/minutes",
	})
	if len(msg.RichRefs) != 0 {
		t.Fatalf("RichRefs len = %d, want 0: %#v", len(msg.RichRefs), msg.RichRefs)
	}
}

func TestDingDocURLDetectionIsStrict(t *testing.T) {
	for _, tt := range []struct {
		raw  string
		want bool
	}{
		{raw: "https://alidocs.dingtalk.com/i/nodes/node-1", want: true},
		{raw: "https://sub.alidocs.dingtalk.com/i/nodes/node-1", want: true},
		{raw: "https://alidocs.dingtalk.com.example.com/i/nodes/node-1", want: false},
		{raw: "ftp://alidocs.dingtalk.com/i/nodes/node-1", want: false},
		{raw: "https://example.com/i/nodes/node-1", want: false},
	} {
		if got := isDingDocURL(tt.raw); got != tt.want {
			t.Fatalf("isDingDocURL(%q) = %v, want %v", tt.raw, got, tt.want)
		}
	}
}

func TestRichSearchResultsRequireReadableLocator(t *testing.T) {
	tests := []struct {
		name      string
		kind      string
		payload   string
		wantID    string
		wantNode  string
		wantTitle string
		wantLen   int
		wantErr   string
	}{
		{
			name:      "minutes taskUuid",
			kind:      "minutes",
			payload:   `{"result":[{"title":"周会","taskUuid":"minutes-1"}]}`,
			wantID:    "minutes-1",
			wantTitle: "周会",
			wantLen:   1,
		},
		{
			name:    "minutes compatibility aliases",
			kind:    "minutes",
			payload: `{"result":[{"title":"A","taskUUID":"minutes-a"},{"title":"B","minutesID":"minutes-b"}]}`,
			wantID:  "minutes-a",
			wantLen: 2,
		},
		{
			name:    "minutes URL",
			kind:    "minutes",
			payload: `{"result":[{"title":"周会","url":"https://shanji.dingtalk.com/app/transcribes/minutes-url"}]}`,
			wantID:  "minutes-url",
			wantLen: 1,
		},
		{
			name:     "document URL",
			kind:     "doc",
			payload:  `{"result":[{"title":"方案","url":"https://alidocs.dingtalk.com/i/nodes/node-url"}]}`,
			wantNode: "node-url",
			wantLen:  1,
		},
		{
			name:    "title only minutes candidate",
			kind:    "minutes",
			payload: `{"result":[{"title":"周会"}]}`,
			wantErr: "without taskUuid",
		},
		{
			name:    "generic id is not a minutes locator",
			kind:    "minutes",
			payload: `{"result":[{"title":"周会","id":"row-1"}]}`,
			wantErr: "without taskUuid",
		},
		{
			name:    "external minutes URL is not a locator",
			kind:    "minutes",
			payload: `{"result":[{"title":"周会","url":"https://example.com/transcribes/not-minutes"}]}`,
			wantErr: "recognized minutes URL",
		},
		{
			name:    "title only document candidate",
			kind:    "doc",
			payload: `{"result":[{"title":"方案"}]}`,
			wantErr: "without nodeId",
		},
		{
			name:    "external document URL is not a locator",
			kind:    "doc",
			payload: `{"result":[{"title":"方案","url":"https://example.com/i/nodes/not-a-ding-doc"}]}`,
			wantErr: "recognized document URL",
		},
		{
			name:    "valid candidate wins over incomplete sibling",
			kind:    "minutes",
			payload: `{"result":[{"title":"坏候选"},{"title":"周会","taskUuid":"minutes-1"}]}`,
			wantID:  "minutes-1",
			wantLen: 1,
		},
		{
			name:    "empty result",
			kind:    "minutes",
			payload: `{"result":[]}`,
			wantLen: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := richSearchResultsFromJSON(tt.kind, []byte(tt.payload), 10)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != tt.wantLen {
				t.Fatalf("results = %#v, want len %d", got, tt.wantLen)
			}
			if tt.wantLen == 0 {
				return
			}
			if got[0].MinutesID != tt.wantID || got[0].NodeID != tt.wantNode || (tt.wantTitle != "" && got[0].Title != tt.wantTitle) {
				t.Fatalf("result[0] = %#v", got[0])
			}
		})
	}
}

func TestReadMinutesCombinesTranscriptionPagesUnderOneHeading(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dws")
	script := `#!/bin/sh
args="$*"
case "$args" in
  *"minutes get summary"*)
    echo '{"summary":""}'
    ;;
  *"minutes get todos"*)
    echo '{"todos":""}'
    ;;
  *"minutes get transcription"*"--next-token n2"*)
    echo '{"transcription":"第二页转写"}'
    ;;
  *"minutes get transcription"*)
    echo '{"transcription":"第一页转写","nextToken":"n2"}'
    ;;
  *)
    echo '{"result":{}}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	adapter := &Adapter{DWSBin: bin}
	got, err := adapter.ReadMinutes(context.Background(), RichRef{Kind: "minutes", MinutesID: "minutes-1"}, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(got.Text, "## transcription") != 1 {
		t.Fatalf("transcription heading count = %d, text:\n%s", strings.Count(got.Text, "## transcription"), got.Text)
	}
	if !strings.Contains(got.Text, "第一页转写") || !strings.Contains(got.Text, "第二页转写") {
		t.Fatalf("missing transcription pages, text:\n%s", got.Text)
	}
}

func TestDownloadMediaFallsBackToDownloadURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("image-bytes"))
	}))
	defer srv.Close()

	bin := filepath.Join(t.TempDir(), "dws")
	script := "#!/bin/sh\nprintf 'downloadUrl: " + srv.URL + "/image.jpg\\n'\nexit 5\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(t.TempDir(), "image.jpg")
	adapter := &Adapter{DWSBin: bin}
	msg := Message{OpenMessageID: "msg-1", ConversationID: "cid-1"}
	if err := adapter.DownloadMedia(context.Background(), msg, "$media", out); err != nil {
		t.Fatalf("DownloadMedia returned error: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "image-bytes" {
		t.Fatalf("downloaded data = %q", string(data))
	}
}

func TestExtractDownloadURLIgnoresOtherLines(t *testing.T) {
	text := strings.Join([]string{
		"debug line",
		"downloadUrl: http://example.com/file.jpg?x=1",
		`{"error":{"message":"failed"}}`,
	}, "\n")
	if got := extractDownloadURL(text); got != "http://example.com/file.jpg?x=1" {
		t.Fatalf("extractDownloadURL = %q", got)
	}
}

func TestParseUnreadConversationsNormalizesGroupAndDirect(t *testing.T) {
	root := map[string]any{
		"result": map[string]any{
			"conversations": []any{
				map[string]any{
					"openConversationId": "cid-group-1",
					"title":              "项目群",
					"singleChat":         false,
					"unreadCount":        float64(3),
					"lastMsgCreateAt":    float64(1782727200000),
				},
				map[string]any{
					"title":          "张三",
					"singleChat":     true,
					"userId":         "123",
					"openDingTalkId": "open-123",
					"unreadCount":    float64(1),
				},
			},
		},
	}

	got := parseUnreadConversations(root)
	if len(got) != 2 {
		t.Fatalf("parseUnreadConversations len = %d, want 2: %#v", len(got), got)
	}
	if got[0].Source.Type != "group" || got[0].Source.Target != "cid-group-1" {
		t.Fatalf("group source = %#v", got[0].Source)
	}
	if got[0].Title != "项目群" || got[0].UnreadCount != 3 {
		t.Fatalf("group metadata = %#v", got[0])
	}
	if got[0].LastMessageCreateUnixMilli != 1782727200000 {
		t.Fatalf("group last message time = %d, want 1782727200000", got[0].LastMessageCreateUnixMilli)
	}
	if got[1].Source.Type != "user" || got[1].Source.Target != "123" || got[1].Source.TargetOpenID != "open-123" {
		t.Fatalf("direct source = %#v", got[1].Source)
	}
}

func TestUnreadGroupMessagesUsesUnreadWindow(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	argsFile := filepath.Join(dir, "args")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" > %q
cat <<'JSON'
{"success":true,"result":{"messages":[{"openMessageId":"msg-new","openConversationId":"cid-group","sender":"张三","content":"@邓鑫怀 看下","createTime":"2026-06-29 10:00:00"}]}}
JSON
`, argsFile)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})

	msgs, err := adapter.UnreadGroupMessages(context.Background(), ActiveConversation{
		Source:                     platformapi.Source{Type: "group", Target: "cid-group"},
		UnreadCount:                2,
		LastMessageCreateUnixMilli: time.Date(2026, 6, 29, 10, 0, 0, 0, time.Local).UnixMilli(),
	}, 0)
	if err != nil {
		t.Fatalf("UnreadGroupMessages() error = %v", err)
	}
	if len(msgs) != 1 || msgs[0].ID != "msg-new" {
		t.Fatalf("messages = %#v, want msg-new", msgs)
	}
	argsBytes, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read args: %v", err)
	}
	args := string(argsBytes)
	for _, want := range []string{"chat message list", "--group cid-group", "--forward=false", "--limit 2"} {
		if !strings.Contains(args, want) {
			t.Fatalf("args %q missing %q", args, want)
		}
	}
}

func TestUnreadConversationsResolvesDirectTitle(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"list-unread-conversations"*)
    cat <<'JSON'
{"success":true,"result":{"conversations":[{"openConversationId":"cid-direct-only","singleChat":true,"title":"何涛","unreadPoint":1}]}}
JSON
    ;;
  *"aisearch search"*)
    cat <<'JSON'
{"success":true,"result":[{"title":"何涛","userId":"u-het","openDingTalkId":"open-het","meta":{"name":"何涛"}}]}
JSON
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})

	got, err := adapter.UnreadConversations(context.Background(), 10, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("UnreadConversations len = %d, want 1: %#v", len(got), got)
	}
	if got[0].Source.Type != "user" || got[0].Source.Target != "u-het" || got[0].Source.TargetOpenID != "open-het" {
		t.Fatalf("direct source = %#v", got[0].Source)
	}
	if got[0].UnreadCount != 1 {
		t.Fatalf("UnreadCount = %d, want 1", got[0].UnreadCount)
	}
}

func fakeSendBin(t *testing.T, logPath string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "dws")
	script := `#!/bin/sh
printf '%s\n' "$*" >> ` + logPath + `
echo '{"result":{}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func fakeMessageListBin(t *testing.T, logPath string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "dws")
	script := `#!/bin/sh
{
  echo CALL
  for arg in "$@"; do
    printf '%s\n' "$arg"
  done
} >> ` + logPath + `
echo '{"success":true,"result":{"messages":[]}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestPollAndHistoryUseCobraCompatibleForwardFlag(t *testing.T) {
	tests := []struct {
		name       string
		call       func(*Adapter) error
		wantPrefix []string
	}{
		{
			name: "poll user",
			call: func(adapter *Adapter) error {
				_, err := adapter.Poll(context.Background(), platformapi.Source{
					Type:         "user",
					Target:       "u-1",
					TargetOpenID: "open-1",
				}, time.Unix(100, 0), time.Unix(200, 0), 10)
				return err
			},
			wantPrefix: []string{"chat", "message", "list-direct"},
		},
		{
			name: "history user",
			call: func(adapter *Adapter) error {
				_, err := adapter.History(context.Background(), platformapi.Source{
					Type:         "user",
					Target:       "u-1",
					TargetOpenID: "open-1",
				}, time.Unix(100, 0), time.Unix(200, 0), 10)
				return err
			},
			wantPrefix: []string{"chat", "message", "list-direct"},
		},
		{
			name: "poll group",
			call: func(adapter *Adapter) error {
				_, err := adapter.Poll(context.Background(), platformapi.Source{
					Type:   "group",
					Target: "cid-1",
				}, time.Unix(100, 0), time.Unix(200, 0), 10)
				return err
			},
			wantPrefix: []string{"chat", "message", "list"},
		},
		{
			name: "history group",
			call: func(adapter *Adapter) error {
				_, err := adapter.History(context.Background(), platformapi.Source{
					Type:   "group",
					Target: "cid-1",
				}, time.Unix(100, 0), time.Unix(200, 0), 10)
				return err
			},
			wantPrefix: []string{"chat", "message", "list"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logPath := filepath.Join(t.TempDir(), "calls.log")
			adapter := &Adapter{DWSBin: fakeMessageListBin(t, logPath)}

			if err := tt.call(adapter); err != nil {
				t.Fatalf("%s failed: %v", tt.name, err)
			}

			data, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			args := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(args) < 2 || args[0] != "CALL" {
				t.Fatalf("unexpected call log:\n%s", data)
			}
			args = args[1:]
			for i, want := range tt.wantPrefix {
				if len(args) <= i || args[i] != want {
					t.Fatalf("args prefix = %#v, want %#v; full args: %#v", args[:min(len(args), len(tt.wantPrefix))], tt.wantPrefix, args)
				}
			}
			if !containsArg(args, "--forward=true") {
				t.Fatalf("expected --forward=true as one argv, got %#v", args)
			}
			for i, arg := range args {
				if arg == "--forward" {
					t.Fatalf("expected no split --forward flag at arg %d, got %#v", i, args)
				}
			}
		})
	}
}

func containsArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func TestSendUserIsSelfUsesTargetOpenID(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "calls.log")
	adapter := &Adapter{DWSBin: fakeSendBin(t, logPath)}

	source := platformapi.Source{
		Type:         "user",
		Target:       "u-target",
		TargetOpenID: "TARGET_OPEN_ID",
	}
	original := Message{
		SenderOpenID: "SELF_OPEN_ID",
		IsSelf:       true,
	}

	err := adapter.Send(context.Background(), source, original, "hello", nil, true)
	if err != nil {
		t.Fatalf("Send failed: %v", err)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(data))
	if !strings.Contains(line, "--open-dingtalk-id TARGET_OPEN_ID") {
		t.Fatalf("expected TARGET_OPEN_ID as recipient, got:\n%s", line)
	}
	if strings.Contains(line, "SELF_OPEN_ID") {
		t.Fatalf("should NOT send to self, got:\n%s", line)
	}
}

func TestSendUserNotSelfUsesSenderOpenID(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "calls.log")
	adapter := &Adapter{DWSBin: fakeSendBin(t, logPath)}

	source := platformapi.Source{
		Type:         "user",
		Target:       "u-target",
		TargetOpenID: "TARGET_OPEN_ID",
	}
	original := Message{
		SenderOpenID: "OTHER_USER_OPEN_ID",
		IsSelf:       false,
	}

	err := adapter.Send(context.Background(), source, original, "reply", nil, true)
	if err != nil {
		t.Fatalf("Send failed: %v", err)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(data))
	if !strings.Contains(line, "--open-dingtalk-id OTHER_USER_OPEN_ID") {
		t.Fatalf("expected OTHER_USER_OPEN_ID as recipient, got:\n%s", line)
	}
}

func TestSendWithAITagFalseDisablesDWSAITag(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "calls.log")
	adapter := &Adapter{DWSBin: fakeSendBin(t, logPath)}

	source := platformapi.Source{Type: "group", Target: "cid-1"}
	original := Message{ConversationID: "cid-1"}

	err := adapter.Send(context.Background(), source, original, "reply", nil, false)
	if err != nil {
		t.Fatalf("Send failed: %v", err)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(data))
	if !strings.Contains(line, "chat message send") {
		t.Fatalf("expected send command, got:\n%s", line)
	}
	if !strings.Contains(line, "--ai-tag=false") {
		t.Fatalf("expected --ai-tag=false in send command, got:\n%s", line)
	}
}

func TestReplyUsesReferenceMessage(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "calls.log")
	adapter := &Adapter{DWSBin: fakeSendBin(t, logPath)}

	source := platformapi.Source{Type: "group", Target: "cid-fallback"}
	original := Message{
		OpenMessageID:  "msg-1",
		ConversationID: "cid-1",
		SenderOpenID:   "sender-open-1",
	}

	if err := adapter.Reply(context.Background(), source, original, "收到"); err != nil {
		t.Fatalf("Reply failed: %v", err)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(data))
	for _, want := range []string{
		"chat message reply",
		"--conversation-id cid-fallback",
		"--ref-msg-id msg-1",
		"--ref-sender sender-open-1",
		"--text 收到",
		"--format json",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("expected %q in reply command, got:\n%s", want, line)
		}
	}
}

func TestReplyTrackedQuotesAnchorWhileMentioningAnotherMember(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "calls.log")
	adapter := &Adapter{DWSBin: fakeSendBin(t, logPath)}

	source := platformapi.Source{Type: "group", Target: "cid-synthetic"}
	anchor := Message{
		OpenMessageID:  "msg-anchor-1",
		ConversationID: "cid-synthetic",
		SenderOpenID:   "open-member-1",
	}

	if _, err := adapter.ReplyTracked(context.Background(), source, anchor, "请看这条", []string{"open-member-2"}, true, ""); err != nil {
		t.Fatalf("ReplyTracked failed: %v", err)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(data))
	for _, want := range []string{
		"chat message reply",
		"--ref-msg-id msg-anchor-1",
		"--ref-sender open-member-1",
		"--at-open-dingtalk-ids open-member-2",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("expected %q in reply command, got:\n%s", want, line)
		}
	}
}

func TestReplyTrackedOmitsMentionsForDirectSource(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "calls.log")
	adapter := &Adapter{DWSBin: fakeSendBin(t, logPath)}

	source := platformapi.Source{Type: "user", Target: "peer-synthetic", TargetOpenID: "open-member-1"}
	anchor := Message{
		OpenMessageID:  "msg-anchor-1",
		ConversationID: "cid-synthetic",
		SenderOpenID:   "open-member-1",
	}

	if _, err := adapter.ReplyTracked(context.Background(), source, anchor, "请看这条", []string{"open-member-2"}, true, ""); err != nil {
		t.Fatalf("ReplyTracked failed: %v", err)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(data))
	if strings.Contains(line, "--at-open-dingtalk-ids") {
		t.Fatalf("direct reply must not pass --at-open-dingtalk-ids, got:\n%s", line)
	}
}

func TestDeliverQuoteForwardsMentions(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "calls.log")
	adapter := &Adapter{DWSBin: fakeSendBin(t, logPath)}

	out := platformapi.Outbound{
		Source: platformapi.Source{Type: "group", Target: "cid-synthetic"},
		Original: Message{
			OpenMessageID:  "msg-anchor-1",
			ConversationID: "cid-synthetic",
			SenderOpenID:   "open-member-1",
			Sender:         "成员甲",
		},
		Text:     "请成员乙看一下这条",
		Mentions: []string{"open-member-2"},
		Quote:    true,
		AITag:    true,
	}

	delivery, err := adapter.Deliver(context.Background(), out)
	if err != nil {
		t.Fatalf("Deliver failed: %v", err)
	}
	if delivery.State != platformapi.DeliveryAccepted {
		t.Fatalf("delivery state = %v", delivery.State)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(data))
	for _, want := range []string{
		"chat message reply",
		"--ref-msg-id msg-anchor-1",
		"--at-open-dingtalk-ids open-member-2",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("expected %q in deliver command, got:\n%s", want, line)
		}
	}
}

func TestReplyWithAITagFalseDisablesDWSAITag(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "calls.log")
	adapter := &Adapter{DWSBin: fakeSendBin(t, logPath)}

	source := platformapi.Source{Type: "group", Target: "cid-fallback"}
	original := Message{
		OpenMessageID:  "msg-1",
		ConversationID: "cid-1",
		SenderOpenID:   "sender-open-1",
	}

	if err := adapter.ReplyWithAITag(context.Background(), source, original, "收到", false); err != nil {
		t.Fatalf("ReplyWithAITag failed: %v", err)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(data))
	if !strings.Contains(line, "chat message reply") {
		t.Fatalf("expected quoted reply command, got:\n%s", line)
	}
	if !strings.Contains(line, "--ai-tag=false") {
		t.Fatalf("expected --ai-tag=false in reply command, got:\n%s", line)
	}
}

func TestSendRetriesRateLimitOnce(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	countPath := filepath.Join(dir, "send-count")
	bin := filepath.Join(dir, "dws")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
count=0
if [ -f %q ]; then count=$(cat %q); fi
count=$((count + 1))
printf '%%s' "$count" > %q
if [ "$count" -eq 1 ]; then
  echo '{"error":{"server_error_code":"RATE_LIMIT_ERROR"}}' >&2
  exit 1
fi
echo '{"success":true,"result":{}}'
`, logPath, countPath, countPath, countPath)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := &Adapter{DWSBin: bin, SendRetryBackoff: time.Millisecond}
	source := platformapi.Source{Type: "user", TargetOpenID: "peer-open"}
	original := Message{IsSelf: true}

	if err := adapter.Send(context.Background(), source, original, "确认一下", nil, true); err != nil {
		t.Fatalf("Send failed after rate-limit retry: %v", err)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "chat message send"); got != 2 {
		t.Fatalf("send calls = %d, want 2:\n%s", got, data)
	}
}

func TestReplyRetriesRateLimitOnce(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	countPath := filepath.Join(dir, "reply-count")
	bin := filepath.Join(dir, "dws")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
count=0
if [ -f %q ]; then count=$(cat %q); fi
count=$((count + 1))
printf '%%s' "$count" > %q
if [ "$count" -eq 1 ]; then
  echo 'RATE_LIMIT_ERROR' >&2
  exit 1
fi
echo '{"success":true,"result":{}}'
`, logPath, countPath, countPath, countPath)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := &Adapter{DWSBin: bin, SendRetryBackoff: time.Millisecond}
	source := platformapi.Source{Type: "group", Target: "cid-1"}
	original := Message{OpenMessageID: "msg-1", ConversationID: "cid-1", SenderOpenID: "sender-open"}

	if err := adapter.Reply(context.Background(), source, original, "收到"); err != nil {
		t.Fatalf("Reply failed after rate-limit retry: %v", err)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "chat message reply"); got != 2 {
		t.Fatalf("reply calls = %d, want 2:\n%s", got, data)
	}
}

func TestSendDoesNotRetryNonRateLimitError(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	bin := filepath.Join(dir, "dws")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
echo 'AUTH_PERMISSION_DENIED' >&2
exit 1
`, logPath)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := &Adapter{DWSBin: bin, SendRetryBackoff: time.Millisecond}
	source := platformapi.Source{Type: "user", TargetOpenID: "peer-open"}

	err := adapter.Send(context.Background(), source, Message{IsSelf: true}, "确认一下", nil, true)
	if err == nil || !strings.Contains(err.Error(), "AUTH_PERMISSION_DENIED") {
		t.Fatalf("Send error = %v, want permission error", err)
	}
	data, readErr := os.ReadFile(logPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if got := strings.Count(string(data), "chat message send"); got != 1 {
		t.Fatalf("send calls = %d, want no retry:\n%s", got, data)
	}
}

func TestSendExhaustsBoundedTransientRetryBudget(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	bin := filepath.Join(dir, "dws")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
echo 'RATE_LIMIT_ERROR' >&2
exit 1
`, logPath)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := &Adapter{DWSBin: bin, SendRetryBackoff: time.Millisecond}
	source := platformapi.Source{Type: "user", TargetOpenID: "peer-open"}

	err := adapter.Send(context.Background(), source, Message{IsSelf: true}, "确认一下", nil, true)
	if err == nil || !strings.Contains(err.Error(), dwsRateLimitErrorMarker) {
		t.Fatalf("Send error = %v, want final rate-limit error", err)
	}
	var sendErr *SendError
	if !errors.As(err, &sendErr) {
		t.Fatalf("Send error type = %T, want *SendError", err)
	}
	if sendErr.Kind != SendFailureTransient {
		t.Fatalf("SendError.Kind = %q, want transient", sendErr.Kind)
	}
	if len(sendErr.Attempts) != defaultSendAttempts {
		t.Fatalf("retry history = %d records, want %d", len(sendErr.Attempts), defaultSendAttempts)
	}
	for index, record := range sendErr.Attempts {
		if record.Attempt != index+1 || record.Kind != SendFailureTransient {
			t.Fatalf("retry record %d = %+v, want attempt %d transient", index, record, index+1)
		}
	}
	data, readErr := os.ReadFile(logPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if got := strings.Count(string(data), "chat message send"); got != defaultSendAttempts {
		t.Fatalf("send calls = %d, want bounded budget %d:\n%s", got, defaultSendAttempts, data)
	}
}

func TestAddEmojiUsesMessageID(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "calls.log")
	adapter := &Adapter{DWSBin: fakeSendBin(t, logPath)}

	source := platformapi.Source{Type: "group", Target: "cid-fallback"}
	original := Message{OpenMessageID: "msg-1", ConversationID: "cid-1"}

	if err := adapter.AddEmoji(context.Background(), source, original, "赞"); err != nil {
		t.Fatalf("AddEmoji failed: %v", err)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(data))
	for _, want := range []string{
		"chat message add-emoji",
		"--group cid-fallback",
		"--msg-id msg-1",
		"--emoji 赞",
		"--format json",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("expected %q in emoji command, got:\n%s", want, line)
		}
	}
}

func TestAddEmojiRejectsUnsupportedName(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "calls.log")
	adapter := &Adapter{DWSBin: fakeSendBin(t, logPath)}

	source := platformapi.Source{Type: "group", Target: "cid-1"}
	original := Message{OpenMessageID: "msg-1", ConversationID: "cid-1"}

	err := adapter.AddEmoji(context.Background(), source, original, "不存在的表情")
	if err == nil {
		t.Fatal("expected unsupported emoji error")
	}
	if !strings.Contains(err.Error(), "unsupported emoji") {
		t.Fatalf("unexpected error: %v", err)
	}
	if data, err := os.ReadFile(logPath); err == nil && strings.TrimSpace(string(data)) != "" {
		t.Fatalf("dws should not be called for unsupported emoji, got:\n%s", data)
	}
}

func TestAddTextEmotionCreatesAndAttachesToMessage(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "calls.log")
	bin := filepath.Join(t.TempDir(), "dws")
	script := `#!/bin/sh
printf '%s\n' "$*" >> ` + logPath + `
if [ "$1 $2 $3" = "chat message create-text-emotion" ]; then
  echo '{"success":true,"result":{"emotionId":"emotion-1","backgroundId":"im_bg_1"}}'
  exit 0
fi
echo '{"success":true,"result":{}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := &Adapter{DWSBin: bin}
	source := platformapi.Source{Type: "group", Target: "cid-fallback", Profile: "corp-secondary"}
	original := Message{OpenMessageID: "msg-1", ConversationID: "cid-1", Profile: "corp-secondary"}

	if err := adapter.AddTextEmotion(context.Background(), source, original, "懂了，主要跑这个👌"); err != nil {
		t.Fatalf("AddTextEmotion failed: %v", err)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(data)
	for _, want := range []string{
		"chat message create-text-emotion --emotion-name 文字评论 --text 懂了，主要跑这个👌 --format json",
		"chat message add-text-emotion --conversation-id cid-fallback --msg-id msg-1 --emotion-id emotion-1 --emotion-name 文字评论 --text 懂了，主要跑这个👌 --background-id im_bg_1 --format json",
		"--profile corp-secondary",
	} {
		if !strings.Contains(log, want) {
			t.Fatalf("expected %q in text-emotion commands, got:\n%s", want, log)
		}
	}
}

func TestCompactTextEmotion(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "already short", in: "懂了，主要跑这个👌", want: "懂了，主要跑这个👌"},
		{name: "last context clause", in: "明白，终态就是需求描述进、上线结果报告出👌", want: "上线结果报告出👌"},
		{name: "long clause", in: "这个方案需要继续完整验证一下👍", want: "这个方案需要继续👍"},
		{name: "collapse long whitespace", in: "  收到，\n按这个来👌  ", want: "按这个来👌"},
		{name: "collapse short whitespace", in: "收到  好的", want: "收到 好的"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := compactTextEmotion(tt.in)
			if got != tt.want {
				t.Fatalf("compactTextEmotion(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if count := len([]rune(got)); count > maxTextEmotionRunes {
				t.Fatalf("compacted rune count = %d, want <= %d", count, maxTextEmotionRunes)
			}
		})
	}
}

func TestAddTextEmotionRetriesRateLimitOnce(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	countPath := filepath.Join(dir, "create-count")
	bin := filepath.Join(dir, "dws")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
if [ "$1 $2 $3" = "chat message create-text-emotion" ]; then
  count=0
  if [ -f %q ]; then count=$(cat %q); fi
  count=$((count + 1))
  printf '%%s' "$count" > %q
  if [ "$count" -eq 1 ]; then
    echo '{"error":{"server_error_code":"RATE_LIMIT_ERROR"}}' >&2
    exit 1
  fi
  echo '{"success":true,"result":{"emotionId":"emotion-1","backgroundId":"im_bg_1"}}'
  exit 0
fi
echo '{"success":true,"result":{}}'
`, logPath, countPath, countPath, countPath)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := &Adapter{DWSBin: bin, textEmotionRetryDelay: time.Millisecond}
	source := platformapi.Source{Type: "group", Target: "cid-1"}
	original := Message{OpenMessageID: "msg-1", ConversationID: "cid-1"}

	if err := adapter.AddTextEmotion(context.Background(), source, original, "收到👌"); err != nil {
		t.Fatalf("AddTextEmotion failed after rate-limit retry: %v", err)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(data)
	if got := strings.Count(log, "chat message create-text-emotion"); got != 2 {
		t.Fatalf("create-text-emotion calls = %d, want 2:\n%s", got, log)
	}
	if got := strings.Count(log, "chat message add-text-emotion"); got != 1 {
		t.Fatalf("add-text-emotion calls = %d, want 1:\n%s", got, log)
	}
}

func TestAddTextEmotionRejectsIncompleteCreateResponse(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "calls.log")
	adapter := &Adapter{DWSBin: fakeSendBin(t, logPath)}
	source := platformapi.Source{Type: "group", Target: "cid-1"}
	original := Message{OpenMessageID: "msg-1", ConversationID: "cid-1"}

	err := adapter.AddTextEmotion(context.Background(), source, original, "收到👌")
	if err == nil || !strings.Contains(err.Error(), "missing emotionId or backgroundId") {
		t.Fatalf("AddTextEmotion error = %v, want missing identifiers", err)
	}
}

// 当 dws contact user get-self 失败时，GetSelf 应 fallback 到
// dws chat message list-unread-conversations：只要该接口返回 success=true
// 即证明登录态有效，返回空 SelfInfo + nil err。
func TestGetSelfFallsBackToUnreadConversations(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"contact user get-self"*)
    echo '{"error":{"category":"api","message":"business error: success=false"}}' >&2
    exit 1
    ;;
  *"chat message list-unread-conversations"*)
    cat <<'JSON'
{"success":true,"result":{"conversations":[{"openConversationId":"cid-1","title":"群A","unreadPoint":1}]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})

	info, err := adapter.GetSelf(context.Background())
	if err != nil {
		t.Fatalf("GetSelf fallback returned error: %v", err)
	}
	// fallback 验证认证 OK 但无身份,返回 (nil, nil)——调用方据此标记 degraded
	if info != nil {
		t.Fatalf("GetSelf fallback should return nil (degraded, no identity), got %#v", info)
	}
}

// get-self 失败且 list-unread-conversations 也失败时，应返回原始错误。
func TestGetSelfFallsBackAllFail(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"contact user get-self"*)
    echo '{"error":{"message":"business error: success=false"}}' >&2
    exit 1
    ;;
  *"chat message list-unread-conversations"*)
    echo '{"error":{"message":"network down"}}' >&2
    exit 1
    ;;
  *)
    echo '{}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})

	if _, err := adapter.GetSelf(context.Background()); err == nil {
		t.Fatal("expected error when both get-self and fallback fail")
	}
}

// list-unread-conversations 返回 success=false 时，fallback 不应成立，
// 应返回 get-self 的原始错误。
func TestGetSelfFallbackRejectsFailedUnread(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"contact user get-self"*)
    echo '{"error":{"message":"business error: success=false"}}' >&2
    exit 1
    ;;
  *"chat message list-unread-conversations"*)
    echo '{"success":false,"error":{"message":"permission denied"}}'
    ;;
  *)
    echo '{}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})

	if _, err := adapter.GetSelf(context.Background()); err == nil {
		t.Fatal("expected error when fallback returns success=false")
	}
}

// TopConversations 应调用 dws chat list-top-conversations (注意 --limit 不是 --count),
// 并复用 resolveUnreadDirectConversations 把单聊 title 解析成 userId/openDingTalkId。
func TestTopConversationsResolvesDirectTitle(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"list-top-conversations"*)
    cat <<'JSON'
{"success":true,"result":{"conversations":[{"openConversationId":"cid-direct-top","singleChat":true,"title":"何涛","unreadPoint":0}]}}
JSON
    ;;
  *"aisearch search"*)
    cat <<'JSON'
{"success":true,"result":[{"title":"何涛","userId":"u-het","openDingTalkId":"open-het","meta":{"name":"何涛"}}]}
JSON
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})

	got, err := adapter.TopConversations(context.Background(), 10, false)
	if err != nil {
		t.Fatalf("TopConversations returned error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("TopConversations len = %d, want 1: %#v", len(got), got)
	}
	if got[0].Source.Type != "user" || got[0].Source.Target != "u-het" || got[0].Source.TargetOpenID != "open-het" {
		t.Fatalf("direct source = %#v", got[0].Source)
	}
	if got[0].Title != "何涛" {
		t.Fatalf("title = %q, want 何涛", got[0].Title)
	}
}

// 搜不到对方身份时,TopConversations 应保留会话(Title 非空),Source.Target 留空,
// 由前端据此渲染 disabled 行提示用户走「搜人」tab 手动找。
func TestTopConversationsKeepsUnresolvedDirectTitle(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"list-top-conversations"*)
    cat <<'JSON'
{"success":true,"result":{"conversations":[{"openConversationId":"cid-unresolved","singleChat":true,"title":"bob","unreadPoint":0}]}}
JSON
    ;;
  *"aisearch search"*)
    echo '{"success":true,"result":[]}'
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})

	got, err := adapter.TopConversations(context.Background(), 10, false)
	if err != nil {
		t.Fatalf("TopConversations returned error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("TopConversations len = %d, want 1: %#v", len(got), got)
	}
	if got[0].Title != "bob" {
		t.Fatalf("title = %q, want bob", got[0].Title)
	}
	if got[0].Source.Target != "" || got[0].Source.TargetOpenID != "" {
		t.Fatalf("unresolved source should have empty target, got %#v", got[0].Source)
	}
}

// SearchPeople 在 aisearch 搜不到纯数字 keyword 时,应 fallback 把 keyword 当 userId,
// 用 list-direct + conversation-info 反推 Contact{Name, UserID, OpenDingTalkID}。
func TestSearchPeopleFallsBackToUserID(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"aisearch search"*)
    echo '{"success":true,"result":[]}'
    ;;
  *"chat message list-direct"*)
    cat <<'JSON'
{"success":true,"result":{"messages":[
  {"openMessageId":"msg-1","openConversationId":"cid-alice","sender":"alice","senderOpenDingTalkId":"mockOpenIdAlice","content":"hi","createTime":"2026-06-24 10:16:00"},
  {"openMessageId":"msg-2","openConversationId":"cid-alice","sender":"bob","senderOpenDingTalkId":"mockOpenIdSelf","content":"yo","createTime":"2026-06-24 10:16:01"}
]}}
JSON
    ;;
  *"chat conversation-info"*)
    cat <<'JSON'
{"success":true,"result":{"conversationInfo":{"title":"alice","memberCount":2,"singleChat":true}}}
JSON
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})

	got, err := adapter.SearchPeople(context.Background(), "100001", 10)
	if err != nil {
		t.Fatalf("SearchPeople returned error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("SearchPeople len = %d, want 1: %#v", len(got), got)
	}
	c := got[0]
	if c.UserID != "100001" {
		t.Fatalf("UserID = %q, want 100001", c.UserID)
	}
	if c.Name != "alice" {
		t.Fatalf("Name = %q, want alice", c.Name)
	}
	if c.OpenDingTalkID != "mockOpenIdAlice" {
		t.Fatalf("OpenDingTalkID = %q, want mockOpenIdAlice", c.OpenDingTalkID)
	}
}

// list-direct 拉不到消息(对方不存在或 30 天无对话)时,fallback 失败,SearchPeople 返回空。
func TestSearchPeopleFallbackEmptyWhenNoMessages(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"aisearch search"*)
    echo '{"success":true,"result":[]}'
    ;;
  *"chat message list-direct"*)
    echo '{"success":true,"result":{"messages":[]}}'
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})

	got, err := adapter.SearchPeople(context.Background(), "999999", 10)
	if err != nil {
		t.Fatalf("SearchPeople returned error: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("SearchPeople len = %d, want 0: %#v", len(got), got)
	}
}

// 对方从没发过消息时(所有消息 sender 都是当前用户),反推不到 openDingTalkId,
// 但 UserID + Name 仍应返回(用 conversation-info 的 title 作 Name)。
func TestSearchPeopleFallbackPeerNeverSent(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"aisearch search"*)
    echo '{"success":true,"result":[]}'
    ;;
  *"chat message list-direct"*)
    cat <<'JSON'
{"success":true,"result":{"messages":[
  {"openMessageId":"msg-1","openConversationId":"cid-peer","sender":"我自己","senderOpenDingTalkId":"my-open-id","content":"hello","createTime":"2026-06-24 10:16:00"}
]}}
JSON
    ;;
  *"chat conversation-info"*)
    cat <<'JSON'
{"success":true,"result":{"conversationInfo":{"title":"对方姓名","memberCount":2,"singleChat":true}}}
JSON
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})

	got, err := adapter.SearchPeople(context.Background(), "100001", 10)
	if err != nil {
		t.Fatalf("SearchPeople returned error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("SearchPeople len = %d, want 1: %#v", len(got), got)
	}
	c := got[0]
	if c.UserID != "100001" {
		t.Fatalf("UserID = %q, want 100001", c.UserID)
	}
	if c.Name != "对方姓名" {
		t.Fatalf("Name = %q, want 对方姓名", c.Name)
	}
	if c.OpenDingTalkID != "" {
		t.Fatalf("OpenDingTalkID should be empty when peer never sent, got %q", c.OpenDingTalkID)
	}
}

// LookupSelfByUserID 选项 B:用户填自己工号,cc-stand 从置顶/未读会话反推 OpenID。
// mock list-top-conversations 返回单聊"alice" + mock search-advanced 返回
// sender=alice(对方) + sender=bob(当前用户) 的消息,断言反推到 selfName=bob。
func TestLookupSelfByUserIDSuccess(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"list-top-conversations"*)
    cat <<'JSON'
{"success":true,"result":{"conversations":[{"openConversationId":"cid-alice","singleChat":true,"title":"alice","unreadPoint":0}]}}
JSON
    ;;
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
  *"search-advanced"*)
    cat <<'JSON'
{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-alice","messages":[
  {"openMessageId":"msg-1","openConversationId":"cid-alice","sender":"alice","senderOpenDingTalkId":"mockOpenIdAlice","content":"hi","createTime":"2026-06-24 10:16:00"},
  {"openMessageId":"msg-2","openConversationId":"cid-alice","sender":"bob","senderOpenDingTalkId":"mockOpenIdSelf","content":"yo","createTime":"2026-06-24 10:16:01"}
]}]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})

	info, err := adapter.LookupSelfByUserID(context.Background(), "我的工号")
	if err != nil {
		t.Fatalf("LookupSelfByUserID returned error: %v", err)
	}
	if info.UserID != "我的工号" {
		t.Fatalf("UserID = %q, want 我的工号", info.UserID)
	}
	if info.Name != "bob" {
		t.Fatalf("Name = %q, want bob", info.Name)
	}
	if info.OpenID != "mockOpenIdSelf" {
		t.Fatalf("OpenID = %q, want mockOpenIdSelf", info.OpenID)
	}
}

func TestLookupPrimarySelfByUserIDPinsStablePrimary(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	logPath := filepath.Join(dir, "calls.log")
	script := `#!/bin/sh
printf '%s\n' "$*" >> '` + logPath + `'
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-secondary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}'
    ;;
  *"list-top-conversations"*"--profile corp-primary"*)
    echo '{"success":true,"result":{"conversations":[{"openConversationId":"cid-peer","title":"对方","singleChat":true}]}}'
    ;;
  *"search-advanced"*"--profile corp-primary"*)
    echo '{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-peer","messages":[{"sender":"Primary Tester","senderOpenDingTalkId":"self-open"}]}]}}'
    ;;
  *"--profile corp-secondary"*)
    echo 'secondary profile must not be used' >&2
    exit 1
    ;;
  *)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})
	info, err := adapter.LookupPrimarySelfByUserID(context.Background(), "test-user")
	if err != nil {
		t.Fatal(err)
	}
	if info.UserID != "test-user" || info.OpenID != "self-open" || info.Name != "Primary Tester" {
		t.Fatalf("self info = %#v", info)
	}
	data := string(mustReadDWSFile(t, logPath))
	if strings.Contains(data, "--profile corp-secondary") || !strings.Contains(data, "--profile corp-primary") {
		t.Fatalf("manual self lookup was not primary-pinned:\n%s", data)
	}
}

// 用户在所有单聊里都没发过消息(所有消息 sender==title==对方)时,反推失败返回 error。
func TestLookupSelfByUserIDNeverSent(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"list-top-conversations"*)
    cat <<'JSON'
{"success":true,"result":{"conversations":[{"openConversationId":"cid-peer","singleChat":true,"title":"alice","unreadPoint":0}]}}
JSON
    ;;
  *"search-advanced"*)
    cat <<'JSON'
{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-peer","messages":[
  {"openMessageId":"msg-1","openConversationId":"cid-peer","sender":"alice","senderOpenDingTalkId":"mockOpenIdAlice","content":"hi","createTime":"2026-06-24 10:16:00"}
]}]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})

	if _, err := adapter.LookupSelfByUserID(context.Background(), "我的工号"); err == nil {
		t.Fatal("expected error when user never sent messages")
	}
}

// 没有任何置顶/未读单聊时,反推失败返回 error。
func TestLookupSelfByUserIDNoSingleChat(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"list-top-conversations"*)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})

	if _, err := adapter.LookupSelfByUserID(context.Background(), "我的工号"); err == nil {
		t.Fatal("expected error when no single-chat found")
	}
}

// lookupPeerOpenIDByCID 首选 chat +chat-messages 路径:
// mock 返回 self + peer 的消息,排除自己后取对方 senderId(即 openDingTalkId)。
// search-advanced 故意返回错误 openId,证明结果来自 chat-messages 而非兜底。
func TestLookupPeerOpenIDByCIDViaChatMessages(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"+chat-messages"*)
    cat <<'JSON'
{"success":true,"result":{"messages":[
  {"sender":"bob","senderId":"open-self","content":"yo","createTime":"2026-08-20 10:00:01"},
  {"sender":"alice","senderId":"mockOpenIdAlice","content":"hi","createTime":"2026-08-20 10:00:00"}
]}}
JSON
    ;;
  *"search-advanced"*)
    cat <<'JSON'
{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-alice","messages":[
  {"openMessageId":"msg-x","openConversationId":"cid-alice","sender":"alice","senderOpenDingTalkId":"WrongOpenIDFromSearchAdvanced","content":"hi","createTime":"2026-06-24 10:16:00"}
]}]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})

	openID, ok := adapter.lookupPeerOpenIDByCID(context.Background(), "cid-alice", "alice", "open-self")
	if !ok {
		t.Fatal("expected lookupPeerOpenIDByCID to succeed")
	}
	if openID != "mockOpenIdAlice" {
		t.Fatalf("openID = %q, want mockOpenIdAlice (chat-messages path should win over search-advanced)", openID)
	}
}

// chat-messages 最近几条全是我发的(排除 self 后无消息)时,回落 search-advanced 兜底。
func TestLookupPeerOpenIDByCIDChatMessagesAllSelfFallsBack(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"+chat-messages"*)
    cat <<'JSON'
{"success":true,"result":{"messages":[
  {"sender":"bob","senderId":"open-self","content":"yo","createTime":"2026-08-20 10:00:01"},
  {"sender":"bob","senderId":"open-self","content":"yo again","createTime":"2026-08-20 10:00:02"}
]}}
JSON
    ;;
  *"search-advanced"*)
    cat <<'JSON'
{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-alice","messages":[
  {"openMessageId":"msg-1","openConversationId":"cid-alice","sender":"alice","senderOpenDingTalkId":"mockOpenIdAlice","content":"hi","createTime":"2026-06-24 10:16:00"}
]}]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})

	openID, ok := adapter.lookupPeerOpenIDByCID(context.Background(), "cid-alice", "alice", "open-self")
	if !ok {
		t.Fatal("expected fallback to search-advanced to succeed")
	}
	if openID != "mockOpenIdAlice" {
		t.Fatalf("openID = %q, want mockOpenIdAlice", openID)
	}
}

// chat-messages 命令失败(接口不支持/报错)时,回落 search-advanced 兜底。
func TestLookupPeerOpenIDByCIDChatMessagesCommandFails(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"+chat-messages"*)
    echo 'unknown command' >&2
    exit 1
    ;;
  *"search-advanced"*)
    cat <<'JSON'
{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-alice","messages":[
  {"openMessageId":"msg-1","openConversationId":"cid-alice","sender":"alice","senderOpenDingTalkId":"mockOpenIdAlice","content":"hi","createTime":"2026-06-24 10:16:00"}
]}]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})

	openID, ok := adapter.lookupPeerOpenIDByCID(context.Background(), "cid-alice", "alice", "open-self")
	if !ok {
		t.Fatal("expected fallback to search-advanced to succeed")
	}
	if openID != "mockOpenIdAlice" {
		t.Fatalf("openID = %q, want mockOpenIdAlice", openID)
	}
}

// 拿不到自身 openDingTalkId(selfOpenID 为空)时谨慎降级:
// 跳过 chat-messages 路径(无法排除自己,不猜身份),回落 search-advanced。
// chat-messages 分支故意返回错误 openId,结果必须来自 search-advanced。
func TestLookupPeerOpenIDByCIDSelfUnknownSkipsChatMessages(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"+chat-messages"*)
    cat <<'JSON'
{"success":true,"result":{"messages":[
  {"sender":"whoever","senderId":"WrongOpenIDWithoutSelfExclusion","content":"hi","createTime":"2026-08-20 10:00:00"}
]}}
JSON
    ;;
  *"search-advanced"*)
    cat <<'JSON'
{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-alice","messages":[
  {"openMessageId":"msg-1","openConversationId":"cid-alice","sender":"alice","senderOpenDingTalkId":"mockOpenIdAlice","content":"hi","createTime":"2026-06-24 10:16:00"}
]}]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})

	openID, ok := adapter.lookupPeerOpenIDByCID(context.Background(), "cid-alice", "alice", "")
	if !ok {
		t.Fatal("expected lookupPeerOpenIDByCID to succeed via search-advanced fallback")
	}
	if openID != "mockOpenIdAlice" {
		t.Fatalf("openID = %q, want mockOpenIdAlice (chat-messages must be skipped when self unknown)", openID)
	}
}

// chat-messages 调用超时时放弃该路径(不拖垮轮询),回落 search-advanced 兜底。
func TestLookupPeerOpenIDByCIDChatMessagesTimeout(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"+chat-messages"*)
    sleep 5
    cat <<'JSON'
{"success":true,"result":{"messages":[
  {"sender":"alice","senderId":"mockOpenIdAlice","content":"hi","createTime":"2026-08-20 10:00:00"}
]}}
JSON
    ;;
  *"search-advanced"*)
    cat <<'JSON'
{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-alice","messages":[
  {"openMessageId":"msg-1","openConversationId":"cid-alice","sender":"alice","senderOpenDingTalkId":"FallbackOpenID","content":"hi","createTime":"2026-06-24 10:16:00"}
]}]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})
	// 不用更短的超时:高负载下 fork+exec mock 本身可能超过 200ms,会把兜底调用也误杀。
	// 1s 给进程启动留余量,仍远小于 hang 的 5s,足以证明 deadline 生效。
	adapter.SearchResolveTimeout = time.Second

	start := time.Now()
	openID, ok := adapter.lookupPeerOpenIDByCID(context.Background(), "cid-alice", "alice", "open-self")
	elapsed := time.Since(start)
	if !ok {
		t.Fatal("expected fallback to search-advanced after chat-messages timeout")
	}
	if openID != "FallbackOpenID" {
		t.Fatalf("openID = %q, want FallbackOpenID", openID)
	}
	// 语义证据是"拿到兜底结果"(超时触发、未干等 hang)。wall-clock 只防整体 hang,
	// 阈值给足 20s:200ms deadline + 进程 teardown(WaitDelay 上限 2s)在高负载
	// (实测整包 98s 的机器)下可能远超 8s,过紧阈值只会制造 flaky 红灯。
	if elapsed > 20*time.Second {
		t.Fatalf("lookup took %v, expected timeout to abandon chat-messages quickly", elapsed)
	}
}

// 拿不到自身身份时走 search-advanced 兜底(旧路径回归):
// mock 返回 sender=alice(对方) + sender=bob(当前用户) 的消息,title=alice,
// 断言反推到alice的 openId(DLnii...)。
func TestLookupPeerOpenIDByCIDSearchAdvancedSuccess(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"search-advanced"*)
    cat <<'JSON'
{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-alice","messages":[
  {"openMessageId":"msg-1","openConversationId":"cid-alice","sender":"alice","senderOpenDingTalkId":"mockOpenIdAlice","content":"hi","createTime":"2026-06-24 10:16:00"},
  {"openMessageId":"msg-2","openConversationId":"cid-alice","sender":"bob","senderOpenDingTalkId":"mockOpenIdSelf","content":"yo","createTime":"2026-06-24 10:16:01"}
]}]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})

	openID, ok := adapter.lookupPeerOpenIDByCID(context.Background(), "cid-alice", "alice", "")
	if !ok {
		t.Fatal("expected lookupPeerOpenIDByCID to succeed")
	}
	if openID != "mockOpenIdAlice" {
		t.Fatalf("openID = %q, want mockOpenIdAlice", openID)
	}
}

// 对方从没发过消息(所有消息 sender != title)时,反推失败返回 false。
func TestLookupPeerOpenIDByCIDPeerNeverSent(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"+chat-messages"*)
    cat <<'JSON'
{"success":true,"result":{"messages":[
  {"sender":"我自己","senderId":"my-open-id","content":"hello","createTime":"2026-08-20 10:00:00"}
]}}
JSON
    ;;
  *"search-advanced"*)
    cat <<'JSON'
{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-peer","messages":[
  {"openMessageId":"msg-1","openConversationId":"cid-peer","sender":"我自己","senderOpenDingTalkId":"my-open-id","content":"hello","createTime":"2026-06-24 10:16:00"}
]}]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})

	if _, ok := adapter.lookupPeerOpenIDByCID(context.Background(), "cid-peer", "对方姓名", "my-open-id"); ok {
		t.Fatal("expected lookupPeerOpenIDByCID to fail when peer never sent")
	}
}

// resolveUnreadDirectConversations 在 aisearch 搜不到时,应 fallback 用 cid 反推对方 openId。
func TestResolveUnreadDirectFallsBackToCID(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"aisearch search"*)
    echo '{"success":true,"result":[]}'
    ;;
  *"search-advanced"*)
    cat <<'JSON'
{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-dave","messages":[
  {"openMessageId":"msg-1","openConversationId":"cid-dave","sender":"dave","senderOpenDingTalkId":"DwusaqiOpenID123","content":"hi","createTime":"2026-06-24 10:16:00"}
]}]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})

	convs := []ActiveConversation{
		{ID: "cid-dave", Title: "dave", Type: "user", Source: platformapi.Source{Type: "user"}},
	}
	adapter.resolveUnreadDirectConversations(context.Background(), convs)
	if convs[0].Source.TargetOpenID != "DwusaqiOpenID123" {
		t.Fatalf("TargetOpenID = %q, want DwusaqiOpenID123", convs[0].Source.TargetOpenID)
	}
}

// resolveUnreadDirectConversations 首选 chat +chat-messages 反推:
// get-self 拿到自己的 openDingTalkId,chat-messages 返回 self + peer 消息,
// 排除自己后填对方 openId;search-advanced 不应被用到(故意返回错误值)。
func TestResolveUnreadDirectUsesChatMessages(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"contact user get-self"*)
    cat <<'JSON'
{"success":true,"result":[{"orgEmployeeModel":{"orgUserName":"庄某","nick":"我的花名","userId":"340282","openId":"open-self"}}]}
JSON
    ;;
  *"+chat-messages"*)
    cat <<'JSON'
{"success":true,"result":{"messages":[
  {"sender":"我","senderId":"open-self","content":"yo","createTime":"2026-08-20 10:00:01"},
  {"sender":"dave","senderId":"DwusaqiOpenID123","content":"hi","createTime":"2026-08-20 10:00:00"}
]}}
JSON
    ;;
  *"search-advanced"*)
    cat <<'JSON'
{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-dave","messages":[
  {"openMessageId":"msg-x","openConversationId":"cid-dave","sender":"dave","senderOpenDingTalkId":"WrongOpenIDFromSearchAdvanced","content":"hi","createTime":"2026-06-24 10:16:00"}
]}]}}
JSON
    ;;
  *"aisearch search"*)
    echo '{"success":true,"result":[]}'
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})

	convs := []ActiveConversation{
		{ID: "cid-dave", Title: "dave", Type: "user", Source: platformapi.Source{Type: "user"}},
	}
	adapter.resolveUnreadDirectConversations(context.Background(), convs)
	if convs[0].Source.TargetOpenID != "DwusaqiOpenID123" {
		t.Fatalf("TargetOpenID = %q, want DwusaqiOpenID123 (chat-messages path with self exclusion)", convs[0].Source.TargetOpenID)
	}
}

// F1 issue #694784 回归:aisearch hang 住时,resolveUnreadDirectConversations
// 必须在独立超时内放弃 SearchPeople(不抛错、不拖垮轮询周期),而不是
// 用裸 poll-cycle ctx 一直等到上层预算耗尽。
func TestResolveUnreadDirectSearchPeopleTimeout(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"aisearch search"*)
    sleep 5
    echo '{"success":true,"result":[]}'
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})
	// 1s 而非 200ms:高负载下 fork+exec mock 本身可能超过 200ms,造成假信号;
	// 仍远小于 hang 的 5s,足以证明独立 deadline 生效。
	adapter.SearchResolveTimeout = time.Second

	// conv.ID 为空 → 跳过 cid fallback,直接走 SearchPeople(唯一会 hang 的调用点)
	convs := []ActiveConversation{
		{ID: "", Title: "dave", Type: "user", Source: platformapi.Source{Type: "user"}},
	}
	start := time.Now()
	adapter.resolveUnreadDirectConversations(context.Background(), convs)
	elapsed := time.Since(start)

	// 1s deadline + 进程 teardown(WaitDelay 上限 2s)+ 负载裕度
	if elapsed > 8*time.Second {
		t.Fatalf("resolve took %v, expected aisearch to be abandoned at the independent timeout", elapsed)
	}
	if convs[0].Source.Target != "" || convs[0].Source.TargetOpenID != "" {
		t.Fatalf("expected unresolved source after aisearch timeout, got %+v", convs[0].Source)
	}
}

// cid fallback 成功时,应覆盖 SearchPeople(aisearch) 返回的 openId。
// 场景:aisearch 搜到carol返回错的 openId,但 cid fallback 从本会话消息反推到正确的 openId,
// 最终 source.target_open_id 应是 cid fallback 的(本会话语境更可靠)。
func TestResolveUnreadDirectCIDOverridesAisearch(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"aisearch search"*)
    cat <<'JSON'
{"success":true,"result":[{"title":"carol","userId":"100002","openDingTalkId":"WrongOpenIDFromAisearch","meta":{"name":"carol"}}]}
JSON
    ;;
  *"search-advanced"*)
    cat <<'JSON'
{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-carol","messages":[
  {"openMessageId":"msg-1","openConversationId":"cid-carol","sender":"carol","senderOpenDingTalkId":"CorrectOpenIDFromCID","content":"hi","createTime":"2026-06-24 10:16:00"}
]}]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})

	convs := []ActiveConversation{
		{ID: "cid-carol", Title: "carol", Type: "user", Source: platformapi.Source{Type: "user"}},
	}
	adapter.resolveUnreadDirectConversations(context.Background(), convs)
	if convs[0].Source.TargetOpenID != "CorrectOpenIDFromCID" {
		t.Fatalf("TargetOpenID = %q, want CorrectOpenIDFromCID (cid fallback should override aisearch)", convs[0].Source.TargetOpenID)
	}
	if convs[0].Source.Target != "100002" {
		t.Fatalf("Target = %q, want 100002 (userId from aisearch, cid fallback has no userId)", convs[0].Source.Target)
	}
}

// B3 回归:conv 已有 Target 但缺 TargetOpenID 时,应继续反推(不跳过),
// cid fallback 成功时覆盖 TargetOpenID。验证短路表达式加括号后的行为。
func TestResolveUnreadDirectKeepsResolvingWhenTargetOnly(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"search-advanced"*)
    cat <<'JSON'
{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-alice","messages":[
  {"openMessageId":"msg-1","openConversationId":"cid-alice","sender":"alice","senderOpenDingTalkId":"mockOpenIdAlice","content":"hi","createTime":"2026-06-24 10:16:00"}
]}]}}
JSON
    ;;
  *"aisearch search"*)
    echo '{"success":true,"result":[]}'
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})

	// conv 已有 Target(userId)但 TargetOpenID 空,应继续反推 TargetOpenID
	convs := []ActiveConversation{
		{ID: "cid-alice", Title: "alice", Type: "user",
			Source: platformapi.Source{Type: "user", Target: "100001"}},
	}
	adapter.resolveUnreadDirectConversations(context.Background(), convs)
	if convs[0].Source.TargetOpenID != "mockOpenIdAlice" {
		t.Fatalf("TargetOpenID = %q, want mockOpenIdAlice (should keep resolving when TargetOpenID empty)", convs[0].Source.TargetOpenID)
	}
	if convs[0].Source.Target != "100001" {
		t.Fatalf("Target = %q, want 100001 (should preserve existing)", convs[0].Source.Target)
	}
}

// B3 回归:conv Target 和 TargetOpenID 都非空时,跳过不反推。
func TestResolveUnreadDirectSkipsWhenBothFilled(t *testing.T) {
	adapter := New(map[string]any{"dws_bin": "/nonexistent"})
	convs := []ActiveConversation{
		{ID: "cid-alice", Title: "alice", Type: "user",
			Source: platformapi.Source{Type: "user", Target: "100001", TargetOpenID: "existingOpenId"}},
	}
	adapter.resolveUnreadDirectConversations(context.Background(), convs)
	if convs[0].Source.TargetOpenID != "existingOpenId" {
		t.Fatalf("TargetOpenID = %q, want existingOpenId (should not override when both filled)", convs[0].Source.TargetOpenID)
	}
}

// findSingleChats 边界:置顶列表里有群聊和单聊时,应跳过群聊只返回 singleChat=true 的单聊。
func TestFindSingleChatsSkipsGroups(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"list-top-conversations"*)
    cat <<'JSON'
{"success":true,"result":{"conversations":[
  {"openConversationId":"cid-group-1","singleChat":false,"title":"群A","unreadPoint":0},
  {"openConversationId":"cid-group-2","singleChat":false,"title":"群B","unreadPoint":0},
  {"openConversationId":"cid-alice","singleChat":true,"title":"alice","unreadPoint":0}
]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})

	chats, err := adapter.findSingleChats(context.Background())
	if err != nil {
		t.Fatalf("findSingleChats returned error: %v", err)
	}
	if len(chats) != 1 || chats[0].CID != "cid-alice" || chats[0].Title != "alice" {
		t.Fatalf("findSingleChats = %#v, want [{cid-alice alice}] (should skip groups)", chats)
	}
}

// LookupSelfByUserID 必须按 openConversationId == cid 二次过滤 search-advanced 返回。
// search-advanced 不一定按 cid 过滤,可能返回多个会话;不过滤会从别的会话取到错的 openId。
// 场景:目标会话 cid-alice 里 sender=bob(当前用户) openId=CorrectSelfOpenId;
//
//	别的会话 cid-other 里也有 sender=bob 同名,但 openId=WrongOpenId。
//
// 断言:只从 cid-alice 取,得到 CorrectSelfOpenId,不是 WrongOpenId。
func TestLookupSelfByUserIDFiltersByCID(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"list-top-conversations"*)
    cat <<'JSON'
{"success":true,"result":{"conversations":[{"openConversationId":"cid-alice","singleChat":true,"title":"alice","unreadPoint":0}]}}
JSON
    ;;
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
  *"search-advanced"*)
    cat <<'JSON'
{"success":true,"result":{"conversationMessagesList":[
  {"openConversationId":"cid-other","messages":[
    {"openMessageId":"msg-x","openConversationId":"cid-other","sender":"bob","senderOpenDingTalkId":"WrongOpenId","content":"yo","createTime":"2026-06-24 10:16:00"}
  ]},
  {"openConversationId":"cid-alice","messages":[
    {"openMessageId":"msg-1","openConversationId":"cid-alice","sender":"alice","senderOpenDingTalkId":"mockOpenIdAlice","content":"hi","createTime":"2026-06-24 10:16:01"},
    {"openMessageId":"msg-2","openConversationId":"cid-alice","sender":"bob","senderOpenDingTalkId":"CorrectSelfOpenId","content":"yo","createTime":"2026-06-24 10:16:02"}
  ]}
]}}
JSON
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})

	info, err := adapter.LookupSelfByUserID(context.Background(), "我的工号")
	if err != nil {
		t.Fatalf("LookupSelfByUserID returned error: %v", err)
	}
	if info.OpenID != "CorrectSelfOpenId" {
		t.Fatalf("OpenID = %q, want CorrectSelfOpenId (should filter by cid, not take from cid-other)", info.OpenID)
	}
	if info.Name != "bob" {
		t.Fatalf("Name = %q, want bob", info.Name)
	}
}

// 多个单聊时,第一个会话里当前用户没发过消息,应跳过试第二个,从第二个反推成功。
// 模拟用户场景:"杨潇康"会话里只有对方发过(sender==title),跳过;
// "小陟"会话里当前用户发过(sender!=title),反推成功。
func TestLookupSelfByUserIDSkipsChatWhereUserNeverSent(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"list-top-conversations"*)
    cat <<'JSON'
{"success":true,"result":{"conversations":[
  {"openConversationId":"cid-yangxiao","singleChat":true,"title":"杨潇康","unreadPoint":0},
  {"openConversationId":"cid-xiaozhi","singleChat":true,"title":"小陟","unreadPoint":0}
]}}
JSON
    ;;
  *"list-unread-conversations"*)
    echo '{"success":true,"result":{"conversations":[]}}'
    ;;
  *"search-advanced"*)
    # 根据 conversation-ids 参数返回不同会话的消息
    CID=""
    for arg in "$@"; do
      case "$arg" in cid-*) CID="$arg";; esac
    done
    case "$CID" in
      cid-yangxiao)
        cat <<'JSON'
{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-yangxiao","messages":[
  {"openMessageId":"msg-1","openConversationId":"cid-yangxiao","sender":"杨潇康","senderOpenDingTalkId":"WrongOpenId","content":"hi","createTime":"2026-06-24 10:16:00"}
]}]}}
JSON
        ;;
      cid-xiaozhi)
        cat <<'JSON'
{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-xiaozhi","messages":[
  {"openMessageId":"msg-2","openConversationId":"cid-xiaozhi","sender":"小陟","senderOpenDingTalkId":"PeerOpenId","content":"hi","createTime":"2026-06-24 10:16:01"},
  {"openMessageId":"msg-3","openConversationId":"cid-xiaozhi","sender":"myself","senderOpenDingTalkId":"CorrectSelfOpenId","content":"yo","createTime":"2026-06-24 10:16:02"}
]}]}}
JSON
        ;;
    esac
    ;;
  *)
    echo '{"success":true,"result":[]}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})

	info, err := adapter.LookupSelfByUserID(context.Background(), "我的工号")
	if err != nil {
		t.Fatalf("LookupSelfByUserID returned error: %v", err)
	}
	if info.OpenID != "CorrectSelfOpenId" {
		t.Fatalf("OpenID = %q, want CorrectSelfOpenId (should skip 杨潇康 chat, derive from 小陟 chat)", info.OpenID)
	}
	if info.Name != "myself" {
		t.Fatalf("Name = %q, want myself", info.Name)
	}
}

func TestNewParsesAdditionalProfiles(t *testing.T) {
	adapter := New(map[string]any{
		"dws_bin":  "/tmp/dws",
		"profiles": []any{" corp-secondary ", "corp-secondary", "corp-third, corp-fourth", 42},
	})
	if got, want := strings.Join(adapter.Profiles, ","), "corp-secondary,corp-third,corp-fourth"; got != want {
		t.Fatalf("Profiles = %q, want %q", got, want)
	}
	if !adapter.DiscoverProfiles {
		t.Fatal("DiscoverProfiles = false, want automatic DWS profile discovery by default")
	}
}

func TestConfiguredProfilesWithDiscoveryDisabledUsesOnlyExplicitProfiles(t *testing.T) {
	adapter := New(map[string]any{
		"dws_bin":           "/tmp/dws",
		"discover_profiles": false,
		"profiles":          []any{"corp-primary", "corp-secondary"},
	})

	profiles, err := adapter.configuredProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(profiles, ","), "corp-primary,corp-secondary"; got != want {
		t.Fatalf("configured profiles = %q, want explicit selectors only %q", got, want)
	}
	for _, profile := range profiles {
		if profile == "" {
			t.Fatal("configured profiles contain an unpinned blank selector")
		}
	}
}

func TestConfiguredProfilesCanonicalizesOrganizationNameToCorpID(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dws")
	script := `#!/bin/sh
echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","corpName":"阿里巴巴集团","status":"active"},{"corpId":"corp-secondary","corpName":"A货公司","status":"active"}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{
		"dws_bin":  bin,
		"profiles": []any{"A货公司", "corp-secondary"},
	})

	profiles, err := adapter.configuredProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(profiles, ","), "corp-primary,corp-secondary"; got != want {
		t.Fatalf("configured profiles = %q, want canonical deduplicated profiles %q", got, want)
	}
	if got, err := adapter.CanonicalProfileTag(context.Background(), "A货公司"); err != nil || got != "corp-secondary" {
		t.Fatalf("CanonicalProfileTag(A货公司) = %q, %v; want corp-secondary", got, err)
	}
}

func TestActiveProfileTagsExcludeConfiguredAndInactiveSelectors(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dws")
	script := `#!/bin/sh
echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-secondary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"},{"corpId":"corp-expired","status":"expired"}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{
		"dws_bin":  bin,
		"profiles": []any{"corp-configured", "corp-expired"},
	})

	configured, err := adapter.ProfileTags(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(configured, ","), ",corp-secondary,corp-configured,corp-expired"; got != want {
		t.Fatalf("ProfileTags() = %q, want %q", got, want)
	}
	active, err := adapter.ActiveProfileTags(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(active, ","), ",corp-secondary"; got != want {
		t.Fatalf("ActiveProfileTags() = %q, want %q", got, want)
	}
}

func TestActiveProfileTagsRequiresDiscovery(t *testing.T) {
	adapter := New(map[string]any{
		"discover_profiles": false,
		"profiles":          []any{"corp-a", "corp-b"},
	})
	if _, err := adapter.ActiveProfileTags(context.Background()); err == nil || !strings.Contains(err.Error(), "discovery is disabled") {
		t.Fatalf("ActiveProfileTags() error = %v, want disabled discovery", err)
	}
}

func TestActiveProfileTagsRejectsStaleDiscoveryAfterRefreshFailure(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	state := filepath.Join(dir, "state")
	if err := os.WriteFile(state, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
if [ "$(cat '` + state + `')" != "ok" ]; then
  echo 'NETWORK_TIMEOUT' >&2
  exit 1
fi
echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-secondary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})
	if tags, err := adapter.ActiveProfileTags(context.Background()); err != nil || strings.Join(tags, ",") != ",corp-secondary" {
		t.Fatalf("initial ActiveProfileTags() = %q, %v", strings.Join(tags, ","), err)
	}
	if err := os.WriteFile(state, []byte("fail"), 0o600); err != nil {
		t.Fatal(err)
	}
	adapter.InvalidateProfileCache()
	if tags, err := adapter.ActiveProfileTags(context.Background()); err == nil || len(tags) != 0 || !strings.Contains(err.Error(), "NETWORK_TIMEOUT") {
		t.Fatalf("stale ActiveProfileTags() = %q, %v; want no tags and refresh error", strings.Join(tags, ","), err)
	}
}

func TestConfiguredProfilesRejectsAmbiguousOrganizationName(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dws")
	script := `#!/bin/sh
echo '{"success":true,"primaryProfile":"corp-a","currentProfile":"corp-a","profiles":[{"corpId":"corp-a","corpName":"同名组织","status":"active"},{"corpId":"corp-b","corpName":"同名组织","status":"active"}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "profiles": []any{"同名组织"}})

	if _, err := adapter.configuredProfiles(context.Background()); err == nil || !strings.Contains(err.Error(), "use corpId") {
		t.Fatalf("configuredProfiles() error = %v, want ambiguous-name guidance", err)
	}
}

func TestPrimaryProfileCorpID(t *testing.T) {
	tests := []struct {
		name     string
		selector string
		want     string
	}{
		{name: "legacy corp id", selector: "corp-primary", want: "corp-primary"},
		{name: "legacy corp id trims whitespace", selector: " corp-primary ", want: "corp-primary"},
		{name: "compound identity", selector: "corp-primary:user-primary", want: "corp-primary"},
		{name: "compound identity trims fields", selector: " corp-primary : user-primary ", want: "corp-primary"},
		{name: "missing corp id stays invalid", selector: ":user-primary", want: ":user-primary"},
		{name: "missing user id stays invalid", selector: "corp-primary:", want: "corp-primary:"},
		{name: "multiple separators stay invalid", selector: "corp-primary:user-primary:extra", want: "corp-primary:user-primary:extra"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := primaryProfileCorpID(tt.selector); got != tt.want {
				t.Fatalf("primaryProfileCorpID(%q) = %q, want %q", tt.selector, got, tt.want)
			}
		})
	}
}

func TestConfiguredProfilesPrimaryProfileCompatibility(t *testing.T) {
	tests := []struct {
		name         string
		response     string
		wantProfiles []string
		wantError    bool
	}{
		{
			name:         "compound identity with multiple profiles",
			response:     `{"success":true,"primaryProfile":"corp-primary:user-primary","currentProfile":"corp-secondary:user-secondary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}`,
			wantProfiles: []string{"corp-primary", "corp-secondary"},
		},
		{
			name:         "legacy corp id with multiple profiles",
			response:     `{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-secondary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}`,
			wantProfiles: []string{"corp-primary", "corp-secondary"},
		},
		{
			name:         "empty primary with one profile",
			response:     `{"success":true,"primaryProfile":"","currentProfile":"corp-only","profiles":[{"corpId":"corp-only","status":"active"}]}`,
			wantProfiles: []string{""},
		},
		{
			name:      "empty primary with multiple profiles",
			response:  `{"success":true,"primaryProfile":"","currentProfile":"corp-secondary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}`,
			wantError: true,
		},
		{
			name:      "compound identity without corp id",
			response:  `{"success":true,"primaryProfile":":user-primary","currentProfile":"corp-secondary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}`,
			wantError: true,
		},
		{
			name:      "compound identity without user id",
			response:  `{"success":true,"primaryProfile":"corp-primary:","currentProfile":"corp-secondary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}`,
			wantError: true,
		},
		{
			name:      "compound identity with multiple separators",
			response:  `{"success":true,"primaryProfile":"corp-primary:user-primary:extra","currentProfile":"corp-secondary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}`,
			wantError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "dws")
			script := "#!/bin/sh\necho '" + tt.response + "'\n"
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			adapter := New(map[string]any{"dws_bin": bin})

			profiles, err := adapter.configuredProfiles(context.Background())
			if tt.wantError {
				if err == nil {
					t.Fatalf("configuredProfiles() = %#v, want stable-primary error", profiles)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(profiles) != len(tt.wantProfiles) ||
				strings.Join(profiles, ",") != strings.Join(tt.wantProfiles, ",") {
				t.Fatalf("configuredProfiles() = %#v, want %#v", profiles, tt.wantProfiles)
			}
		})
	}
}

func TestConfiguredProfilesPinsPrimaryWhenCurrentProfileChanges(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	currentPath := filepath.Join(dir, "current")
	if err := os.WriteFile(currentPath, []byte("corp-primary"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
current=$(cat '` + currentPath + `')
printf '{"success":true,"primaryProfile":"corp-primary","currentProfile":"%s","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}' "$current"
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})

	profiles, err := adapter.configuredProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(profiles, ","), "corp-primary,corp-secondary"; got != want {
		t.Fatalf("profiles before current switch = %q, want %q", got, want)
	}
	if err := os.WriteFile(currentPath, []byte("corp-secondary"), 0o600); err != nil {
		t.Fatal(err)
	}
	adapter.profileCache.mu.Lock()
	adapter.profileCache.expiresAt = time.Time{}
	adapter.profileCache.mu.Unlock()

	profiles, err = adapter.configuredProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(profiles, ","), "corp-primary,corp-secondary"; got != want {
		t.Fatalf("profiles after current switch = %q, want stable primary first %q", got, want)
	}
	if got, err := adapter.sourceProfile(context.Background(), platformapi.Source{}, Message{}); err != nil || got != "corp-primary" {
		t.Fatalf("legacy blank source resolved to %q, want stable primary profile", got)
	}
	if got := adapter.sourceTagForProfile("corp-primary"); got != "" {
		t.Fatalf("primary source tag = %q, want legacy blank tag", got)
	}
}

func TestConfiguredProfilesDoesNotPromoteSecondaryWhenPrimaryBecomesInactive(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	modePath := filepath.Join(dir, "mode")
	if err := os.WriteFile(modePath, []byte("active"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
if [ "$(cat '` + modePath + `')" = "inactive" ]; then
  echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-secondary","profiles":[{"corpId":"corp-primary","status":"expired"},{"corpId":"corp-secondary","status":"active"}]}'
  exit 0
fi
echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})
	if got, err := adapter.configuredProfiles(context.Background()); err != nil || strings.Join(got, ",") != "corp-primary,corp-secondary" {
		t.Fatalf("initial configured profiles = %#v, err=%v", got, err)
	}
	if err := os.WriteFile(modePath, []byte("inactive"), 0o600); err != nil {
		t.Fatal(err)
	}
	adapter.InvalidateProfileCache()

	profiles, err := adapter.configuredProfiles(context.Background())
	if err != nil {
		t.Fatalf("configuredProfiles should retain the last-known snapshot: %v", err)
	}
	if got, want := strings.Join(profiles, ","), "corp-primary,corp-secondary"; got != want {
		t.Fatalf("profiles after primary expiry = %q, want last-known %q", got, want)
	}
	if got, err := adapter.sourceProfile(context.Background(), platformapi.Source{}, Message{}); err != nil || got != "corp-primary" {
		t.Fatalf("blank source resolved to %q, err=%v; want last-known primary", got, err)
	}
}

func TestInitialInactivePrimaryDoesNotFallBackToOnlyActiveSecondary(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dws")
	script := `#!/bin/sh
echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-secondary","profiles":[{"corpId":"corp-primary","status":"expired"},{"corpId":"corp-secondary","status":"active"}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})
	if _, err := adapter.configuredProfiles(context.Background()); err == nil {
		t.Fatal("configuredProfiles succeeded by promoting the secondary profile")
	}
}

func TestConfiguredProfilesPreservesSingleProfileCompatibility(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dws")
	script := `#!/bin/sh
echo '{"success":true,"primaryProfile":"corp-only","currentProfile":"corp-only","profiles":[{"corpId":"corp-only","status":"active"}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})
	profiles, err := adapter.configuredProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 1 || profiles[0] != "" {
		t.Fatalf("single-profile selectors = %#v, want one legacy blank selector", profiles)
	}
}

func TestConfiguredSupplementKeepsPrimarySourceTagBlank(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","status":"active"}]}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{
		"dws_bin":  bin,
		"profiles": []any{"corp-secondary"},
	})
	profiles, err := adapter.configuredProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(profiles, ","), "corp-primary,corp-secondary"; got != want {
		t.Fatalf("configured profiles = %q, want %q", got, want)
	}
	if got := adapter.sourceTagForProfile("corp-primary"); got != "" {
		t.Fatalf("primary source tag = %q, want legacy blank tag", got)
	}
}

func TestProfileDiscoveryFailurePinsLastKnownPrimaryForSend(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	modePath := filepath.Join(dir, "mode")
	logPath := filepath.Join(dir, "calls.log")
	if err := os.WriteFile(modePath, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
printf '%s\n' "$*" >> '` + logPath + `'
if [ "$1 $2" = "profile list" ]; then
  if [ "$(cat '` + modePath + `')" = "fail" ]; then
    echo 'temporary profile discovery failure' >&2
    exit 1
  fi
  echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}'
  exit 0
fi
echo '{"success":true,"result":{}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})
	if got, err := adapter.configuredProfiles(context.Background()); err != nil || len(got) != 2 {
		t.Fatalf("initial configured profiles = %#v, want two profiles", got)
	}
	if err := os.WriteFile(modePath, []byte("fail"), 0o600); err != nil {
		t.Fatal(err)
	}
	adapter.profileCache.mu.Lock()
	adapter.profileCache.expiresAt = time.Time{}
	adapter.profileCache.mu.Unlock()

	if err := adapter.Send(context.Background(), platformapi.Source{Type: "group", Target: "cid-primary"}, Message{}, "reply", nil, true); err != nil {
		t.Fatalf("Send after transient discovery failure returned error: %v", err)
	}
	data := string(mustReadDWSFile(t, logPath))
	if !strings.Contains(data, "chat message send --group cid-primary") || !strings.Contains(data, "--profile corp-primary") {
		t.Fatalf("primary send was not pinned to last-known profile; calls:\n%s", data)
	}
}

func TestInitialProfileDiscoveryFailureBlocksBlankProfileSend(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	logPath := filepath.Join(dir, "calls.log")
	script := `#!/bin/sh
printf '%s\n' "$*" >> '` + logPath + `'
if [ "$1 $2" = "profile list" ]; then
  echo 'profile discovery unavailable' >&2
  exit 1
fi
echo '{"success":true,"result":{}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})
	err := adapter.Send(context.Background(), platformapi.Source{Type: "group", Target: "cid-primary"}, Message{}, "reply", nil, true)
	if err == nil {
		t.Fatal("Send succeeded without a known primary profile")
	}
	data := string(mustReadDWSFile(t, logPath))
	if strings.Contains(data, "chat message send") {
		t.Fatalf("write command ran after profile discovery failure; calls:\n%s", data)
	}
}

func TestListAllProfilePinsProfileTagsAndPaginates(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls.log")
	script := `#!/bin/sh
printf '%s\n' "$*" >> '` + calls + `'
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-secondary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}'
    ;;
  *"chat message list-all"*"--profile corp-primary"*)
    echo '{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-primary","title":"主群","singleChat":false,"messages":[{"openMessageId":"m-primary","openConversationId":"cid-primary","content":"primary","timestamp":1000}]}],"hasMore":false}}'
    ;;
  *"chat message list-all"*"--cursor next-2"*"--profile corp-secondary"*)
    echo '{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-secondary","title":"外部单聊","singleChat":true,"messages":[{"openMessageId":"m-secondary-2","openConversationId":"cid-secondary","senderOpenDingTalkId":"peer-open","content":"second","timestamp":2000}]}],"hasMore":false}}'
    ;;
  *"chat message list-all"*"--profile corp-secondary"*)
    echo '{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-secondary","title":"外部单聊","singleChat":true,"messages":[{"openMessageId":"m-secondary-1","openConversationId":"cid-secondary","senderOpenDingTalkId":"peer-open","content":"first","timestamp":1000}]}],"hasMore":true,"nextCursor":"next-2"}}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})
	tags, err := adapter.ProfileTags(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(tags, ","), ",corp-secondary"; got != want {
		t.Fatalf("ProfileTags() = %q, want %q", got, want)
	}
	start := time.Unix(0, 0)
	end := start.Add(time.Hour)
	primary, err := adapter.ListAllProfile(context.Background(), "", start, end, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(primary) != 1 || primary[0].Profile != "" || len(primary[0].Messages) != 1 || primary[0].Messages[0].Profile != "" {
		t.Fatalf("primary conversations = %#v", primary)
	}
	secondary, err := adapter.ListAllProfile(context.Background(), "corp-secondary", start, end, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(secondary) != 1 || !secondary[0].SingleChat || secondary[0].Profile != "corp-secondary" || len(secondary[0].Messages) != 2 {
		t.Fatalf("secondary conversations = %#v", secondary)
	}
	if secondary[0].Messages[0].ID != "m-secondary-1" || secondary[0].Messages[1].ID != "m-secondary-2" {
		t.Fatalf("secondary message order = %#v", secondary[0].Messages)
	}
	data := string(mustReadDWSFile(t, calls))
	if strings.Count(data, "chat message list-all") != 3 {
		t.Fatalf("list-all calls = %d, want 3; calls:\n%s", strings.Count(data, "chat message list-all"), data)
	}
}

func TestScopedUnreadAndMentionCollectorsPinProfile(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	calls := filepath.Join(dir, "calls.log")
	script := `#!/bin/sh
printf '%s\n' "$*" >> '` + calls + `'
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-secondary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}'
    ;;
  *"list-unread-conversations"*"--profile corp-primary"*)
    echo '{"success":true,"result":{"conversations":[{"openConversationId":"cid-primary","title":"主群","type":"group","unreadCount":1,"lastMsgCreateAt":1000}]}}'
    ;;
  *"list-unread-conversations"*"--profile corp-secondary"*)
    echo '{"success":true,"result":{"conversations":[{"openConversationId":"cid-secondary","title":"外部群","type":"group","unreadCount":2,"lastMsgCreateAt":2000}]}}'
    ;;
  *"chat message list-mentions"*"--cursor next-2"*"--profile corp-secondary"*)
    echo '{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-secondary","title":"外部群","singleChat":false,"messages":[{"openMessageId":"m-2","openConversationId":"cid-secondary","content":"second","timestamp":2000}]}],"hasMore":false}}'
    ;;
  *"chat message list-mentions"*"--profile corp-secondary"*)
    echo '{"success":true,"result":{"conversationMessagesList":[{"openConversationId":"cid-secondary","title":"外部群","singleChat":false,"messages":[{"openMessageId":"m-1","openConversationId":"cid-secondary","content":"first","timestamp":1000}]}],"hasMore":true,"nextCursor":"next-2"}}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})
	primary, err := adapter.UnreadConversationsProfile(context.Background(), "", 50, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(primary) != 1 || primary[0].Source.Profile != "" || primary[0].ID != "cid-primary" {
		t.Fatalf("primary unread = %#v", primary)
	}
	secondary, err := adapter.UnreadConversationsProfile(context.Background(), "corp-secondary", 50, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(secondary) != 1 || secondary[0].Source.Profile != "corp-secondary" || secondary[0].ID != "cid-secondary" {
		t.Fatalf("secondary unread = %#v", secondary)
	}
	mentions, err := adapter.ListMentionsProfile(context.Background(), "corp-secondary", time.Unix(0, 0), time.Unix(3600, 0), 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(mentions) != 1 || mentions[0].Profile != "corp-secondary" || len(mentions[0].Messages) != 2 {
		t.Fatalf("secondary mentions = %#v", mentions)
	}
	if mentions[0].Messages[0].ID != "m-1" || mentions[0].Messages[1].ID != "m-2" || mentions[0].Messages[1].Profile != "corp-secondary" {
		t.Fatalf("secondary mention order/profile = %#v", mentions[0].Messages)
	}
	data := string(mustReadDWSFile(t, calls))
	if !strings.Contains(data, "list-unread-conversations --count 50 --format json --profile corp-primary") ||
		!strings.Contains(data, "list-unread-conversations --count 50 --format json --profile corp-secondary") {
		t.Fatalf("unread collectors were not profile-pinned; calls:\n%s", data)
	}
	if strings.Count(data, "chat message list-mentions") != 2 {
		t.Fatalf("list-mentions calls = %d, want 2 pages; calls:\n%s", strings.Count(data, "chat message list-mentions"), data)
	}
}

func TestPollUsesSourceProfileAndTagsMessages(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	logPath := filepath.Join(dir, "calls.log")
	script := `#!/bin/sh
printf '%s\n' "$@" > '` + logPath + `'
cat <<'JSON'
{"success":true,"result":{"messages":[{"openMessageId":"msg-profile","openConversationId":"cid-profile","sender":"测试用户","content":"hello"}]}}
JSON
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})
	messages, err := adapter.Poll(context.Background(), platformapi.Source{
		Type:    "group",
		Target:  "cid-profile",
		Profile: "corp-secondary",
	}, time.Unix(100, 0), time.Unix(200, 0), 10)
	if err != nil {
		t.Fatalf("Poll returned error: %v", err)
	}
	if len(messages) != 1 || messages[0].Profile != "corp-secondary" {
		t.Fatalf("messages = %#v, want one message tagged with source profile", messages)
	}
	args := strings.Split(strings.TrimSpace(string(mustReadDWSFile(t, logPath))), "\n")
	if len(args) < 2 || args[len(args)-2] != "--profile" || args[len(args)-1] != "corp-secondary" {
		t.Fatalf("dws args = %#v, want one explicit profile selector", args)
	}
}

func TestUnreadConversationsAggregatesProfilesAndToleratesPartialFailure(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
case "$*" in
  *"--profile broken"*)
    echo 'profile unavailable' >&2
    exit 1
    ;;
  *"--profile corp-secondary"*)
    echo '{"success":true,"result":{"conversations":[{"openConversationId":"cid-shared","singleChat":false,"title":"跨组织群","unreadPoint":2}]}}'
    ;;
  *"profile list"*)
    echo '{"success":true,"primaryProfile":"corp-current","currentProfile":"corp-current","profiles":[{"corpId":"corp-current","status":"active"},{"corpId":"corp-secondary","status":"active"},{"corpId":"broken","status":"active"}]}'
    ;;
  *)
    echo '{"success":true,"result":{"conversations":[{"openConversationId":"cid-shared","singleChat":false,"title":"当前组织群","unreadPoint":1}]}}'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})
	conversations, err := adapter.UnreadConversations(context.Background(), 10, false)
	if err != nil {
		t.Fatalf("UnreadConversations returned partial failure: %v", err)
	}
	if len(conversations) != 2 {
		t.Fatalf("conversations len = %d, want 2: %#v", len(conversations), conversations)
	}
	if conversations[0].Source.Profile != "" || conversations[1].Source.Profile != "corp-secondary" {
		t.Fatalf("conversation profiles = %q, %q", conversations[0].Source.Profile, conversations[1].Source.Profile)
	}
	if conversations[0].ID != conversations[1].ID {
		t.Fatalf("test requires same conversation ID across profiles: %#v", conversations)
	}
}

func TestAggregateProfileQueriesRespectTotalLimit(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	script := `#!/bin/sh
profile="primary"
case "$*" in
  *"--profile corp-secondary"*) profile="secondary" ;;
esac
case "$*" in
  "profile list --format json")
    echo '{"success":true,"primaryProfile":"corp-primary","currentProfile":"corp-primary","profiles":[{"corpId":"corp-primary","status":"active"},{"corpId":"corp-secondary","status":"active"}]}'
    ;;
  *"aisearch search"*)
    printf '{"success":true,"result":[{"title":"%s","userId":"user-%s","openDingTalkId":"open-%s","meta":{"name":"%s"}}]}\n' "$profile" "$profile" "$profile" "$profile"
    ;;
  *"chat search"*)
    printf '{"success":true,"result":{"groups":[{"title":"%s","openConversationId":"group-%s"}]}}\n' "$profile" "$profile"
    ;;
  *"list-unread-conversations"*)
    printf '{"success":true,"result":{"conversations":[{"openConversationId":"unread-%s","singleChat":false,"title":"%s","unreadPoint":1}]}}\n' "$profile" "$profile"
    ;;
  *"list-top-conversations"*)
    printf '{"success":true,"result":{"conversations":[{"openConversationId":"top-%s","singleChat":false,"title":"%s"}]}}\n' "$profile" "$profile"
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin})
	people, err := adapter.SearchPeople(context.Background(), "someone", 1)
	if err != nil || len(people) != 1 {
		t.Fatalf("SearchPeople() = %#v, %v; want one aggregate result", people, err)
	}
	groups, err := adapter.SearchGroups(context.Background(), "group", 1)
	if err != nil || len(groups) != 1 {
		t.Fatalf("SearchGroups() = %#v, %v; want one aggregate result", groups, err)
	}
	unread, err := adapter.UnreadConversations(context.Background(), 1, false)
	if err != nil || len(unread) != 1 {
		t.Fatalf("UnreadConversations() = %#v, %v; want one aggregate result", unread, err)
	}
	top, err := adapter.TopConversations(context.Background(), 1, false)
	if err != nil || len(top) != 1 {
		t.Fatalf("TopConversations() = %#v, %v; want one aggregate result", top, err)
	}
}

func TestSendRejectsMessageProfileFallbackAndDownloadUsesMessageProfile(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	logPath := filepath.Join(dir, "calls.log")
	script := `#!/bin/sh
printf 'CALL' >> '` + logPath + `'
for arg in "$@"; do printf '\n%s' "$arg" >> '` + logPath + `'; done
printf '\n' >> '` + logPath + `'
echo '{"success":true,"result":{}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "profiles": []any{"ignored-profile"}, "discover_profiles": false})
	message := Message{
		OpenMessageID:  "msg-1",
		ConversationID: "cid-1",
		SenderOpenID:   "sender-1",
		Profile:        "corp-secondary",
	}
	if err := adapter.Send(context.Background(), platformapi.Source{Type: "group", Target: "cid-1"}, message, "reply", nil, true); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("Send error = %v, want source/message profile mismatch", err)
	}
	if err := adapter.DownloadMedia(context.Background(), message, "resource-1", filepath.Join(dir, "media.bin")); err != nil {
		t.Fatalf("DownloadMedia returned error: %v", err)
	}
	data := string(mustReadDWSFile(t, logPath))
	if got := strings.Count(data, "\n--profile\ncorp-secondary\n"); got != 1 {
		t.Fatalf("profile selector count = %d, want only the media command; calls:\n%s", got, data)
	}
	if strings.Contains(data, "\nchat\nmessage\nsend\n") {
		t.Fatalf("send command ran despite source/message profile mismatch:\n%s", data)
	}
	if strings.Contains(data, "ignored-profile") || strings.Contains(data, "corp-secondary,ignored-profile") {
		t.Fatalf("write-like command used multiple profiles:\n%s", data)
	}
}

func TestOutboundWritesFailClosedOnProfileMismatch(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	logPath := filepath.Join(dir, "calls.log")
	script := "#!/bin/sh\necho called >> '" + logPath + "'\necho '{\"success\":true}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})
	source := platformapi.Source{Type: "group", Target: "cid-1", Profile: "corp-source"}
	message := Message{
		OpenMessageID:  "msg-1",
		ConversationID: "cid-1",
		SenderOpenID:   "sender-1",
		Profile:        "corp-message",
	}
	checks := []struct {
		name string
		run  func() error
	}{
		{name: "send", run: func() error { return adapter.Send(context.Background(), source, message, "reply", nil, true) }},
		{name: "reply", run: func() error { return adapter.Reply(context.Background(), source, message, "reply") }},
		{name: "emoji", run: func() error { return adapter.AddEmoji(context.Background(), source, message, "收到") }},
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			if err := check.run(); err == nil || !strings.Contains(err.Error(), "does not match") {
				t.Fatalf("error = %v, want source/message profile mismatch", err)
			}
		})
	}
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Fatalf("DWS command ran for mismatched profile: %v", err)
	}
}

func TestBlankProfileFailsClosedInProfilesOnlyMode(t *testing.T) {
	adapter := New(map[string]any{
		"discover_profiles": false,
		"profiles":          []any{"corp-a", "corp-b"},
	})
	source := platformapi.Source{Type: "group", Target: "cid-1"}
	message := Message{OpenMessageID: "msg-1", ConversationID: "cid-1", SenderOpenID: "sender-1"}
	if err := adapter.Send(context.Background(), source, message, "reply", nil, true); err == nil || !strings.Contains(err.Error(), "blank DWS source profile is ambiguous") {
		t.Fatalf("Send error = %v, want blank profiles-only routing error", err)
	}
	if err := adapter.DownloadMedia(context.Background(), message, "resource-1", filepath.Join(t.TempDir(), "media.bin")); err == nil || !strings.Contains(err.Error(), "blank DWS message profile is ambiguous") {
		t.Fatalf("DownloadMedia error = %v, want blank profiles-only routing error", err)
	}
}

func TestSendRejectsCSVProfileSelector(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	logPath := filepath.Join(dir, "calls.log")
	script := "#!/bin/sh\necho called >> '" + logPath + "'\necho '{\"success\":true}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})
	err := adapter.Send(context.Background(), platformapi.Source{
		Type:    "group",
		Target:  "cid-1",
		Profile: "corp-a,corp-b",
	}, Message{}, "reply", nil, true)
	if err == nil || !strings.Contains(err.Error(), "exactly one profile") {
		t.Fatalf("Send error = %v, want single-profile validation error", err)
	}
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Fatalf("DWS command ran for a CSV profile selector: %v", err)
	}
}

func mustReadDWSFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestRunWaitDelayUnblocksOnLingeringChild verifies the global Cmd.WaitDelay:
// a dws command that exits normally but leaves a background grandchild holding
// the stdout pipe must not make run()/Output() block on that pipe. Without
// WaitDelay, Output() blocks until the grandchild closes stdout (here ~30s);
// with it, run returns near commandWaitDelay.
func TestRunWaitDelayUnblocksOnLingeringChild(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	// The script exits 0 immediately, but `sleep 30 &` inherits fd 1 (stdout),
	// keeping the pipe's write end open after the parent exits. The sleep must
	// comfortably exceed the upper bound below so the WaitDelay-broken case (a
	// ~30s block) is distinguishable; the tradeoff is an orphaned `sleep` that
	// lingers ~28s after the test returns. Do NOT shorten it toward the bound.
	script := "#!/bin/sh\nsleep 30 &\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	a := New(map[string]any{"dws_bin": bin, "discover_profiles": false})

	start := time.Now()
	_, err := a.run(context.Background(), "profile", "list")
	elapsed := time.Since(start)

	// Pin both ends so the test can't pass for the wrong reason:
	// upper bound proves WaitDelay unblocked the lingering pipe (else ~30s);
	// lower bound + error text prove the scenario actually reproduced (the pipe
	// lingered and WaitDelay fired) rather than run() returning fast/erroring for
	// an unrelated reason. run() wraps the error as a string, so match the text
	// instead of errors.Is(exec.ErrWaitDelay).
	if elapsed > 10*time.Second {
		t.Fatalf("run blocked %v; Cmd.WaitDelay (%v) should bound the lingering-pipe wait", elapsed, commandWaitDelay)
	}
	if elapsed < commandWaitDelay-500*time.Millisecond {
		t.Fatalf("run returned in %v, before WaitDelay (%v) could fire: the lingering-pipe scenario was not reproduced", elapsed, commandWaitDelay)
	}
	if err == nil || !strings.Contains(err.Error(), "WaitDelay") {
		t.Fatalf("err = %v, want a WaitDelay-expired error confirming the pipe was force-closed", err)
	}
}
