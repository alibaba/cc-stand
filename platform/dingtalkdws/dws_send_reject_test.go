package dingtalkdws

import (
	"context"
	"errors"
	"fmt"
	"testing"

	platformapi "github.com/alibaba/cc-stand/platform"
)

func fakeDWSEcho(t *testing.T, stdout string) string {
	t.Helper()
	return writeFakeDWS(t, fmt.Sprintf("echo %q\n", stdout))
}

func TestSendTrackedRejectsExitZeroErrorPayload(t *testing.T) {
	cases := []struct {
		name    string
		payload string
	}{
		{"success false with errorMsg", `{"success":false,"errorMsg":"target not reachable"}`},
		{"success false string", `{"success":"false","message":"denied"}`},
		{"top-level errorMsg", `{"errorMsg":"RATE_EXCEEDED"}`},
		{"error string", `{"error":"internal failure"}`},
		{"error object", `{"error":{"message":"conversation closed"}}`},
		{"errorCode only", `{"errorCode":"403"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			adapter := New(map[string]any{"dws_bin": fakeDWSEcho(t, tc.payload), "discover_profiles": false})
			_, err := adapter.SendTracked(context.Background(), platformapi.Source{Type: "group", Target: "cid-1"}, Message{ConversationID: "cid-1"}, "hello", nil, true, "delivery-uuid")
			if err == nil {
				t.Fatalf("SendTracked accepted exit-0 error payload %q", tc.payload)
			}
			var rejected *SendRejectedError
			if !errors.As(err, &rejected) {
				t.Fatalf("error %v is not SendRejectedError", err)
			}
		})
	}
}

func TestReplyTrackedRejectsExitZeroErrorPayload(t *testing.T) {
	adapter := New(map[string]any{"dws_bin": fakeDWSEcho(t, `{"success":false,"errorMsg":"ref message expired"}`), "discover_profiles": false})
	original := Message{ConversationID: "cid-1", OpenMessageID: "open-1", SenderOpenID: "sender-1"}
	_, err := adapter.ReplyTracked(context.Background(), platformapi.Source{Type: "group", Target: "cid-1"}, original, "quoted reply", nil, true, "delivery-uuid")
	if err == nil {
		t.Fatal("ReplyTracked accepted exit-0 error payload")
	}
	var rejected *SendRejectedError
	if !errors.As(err, &rejected) {
		t.Fatalf("error %v is not SendRejectedError", err)
	}
}

func TestSendAttachmentTrackedRejectsExitZeroErrorPayload(t *testing.T) {
	adapter := New(map[string]any{"dws_bin": fakeDWSEcho(t, `{"success":false,"errorMsg":"file too large"}`), "discover_profiles": false})
	_, err := adapter.SendAttachmentTracked(context.Background(), platformapi.Source{Type: "group", Target: "cid-1"}, Message{ConversationID: "cid-1"}, "file", "/tmp/demo.zip", "delivery-uuid")
	if err == nil {
		t.Fatal("SendAttachmentTracked accepted exit-0 error payload")
	}
	var rejected *SendRejectedError
	if !errors.As(err, &rejected) {
		t.Fatalf("error %v is not SendRejectedError", err)
	}
}

func TestOutboundSendErrorKeepsBenignPayloads(t *testing.T) {
	cases := []struct {
		name    string
		payload string
	}{
		{"success true", `{"success":true,"result":{"openTaskId":"task-1"}}`},
		{"success true with message", `{"success":true,"message":"queued"}`},
		{"empty output", ``},
		{"non-json output", `sent ok`},
		{"result only", `{"result":{"openTaskId":"task-2"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := outboundSendError([]byte(tc.payload)); err != nil {
				t.Fatalf("outboundSendError(%q) = %v, want nil", tc.payload, err)
			}
		})
	}
}
