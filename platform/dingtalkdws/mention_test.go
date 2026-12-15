package dingtalkdws

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	platformapi "github.com/alibaba/cc-stand/platform"
)

func TestPrepareAndDeliverNativeMentions(t *testing.T) {
	for _, tc := range []struct {
		name, sourceType, text, wantText, wantIDs string
		mentions                                  []string
		quote                                     bool
	}{
		{name: "sender", sourceType: "group", text: "请确认材料", mentions: []string{"open-member-a"}, wantText: "<@open-member-a> 请确认材料", wantIDs: "open-member-a"},
		{name: "another-member", sourceType: "group", text: "请确认材料", mentions: []string{"open-member-b"}, wantText: "<@open-member-b> 请确认材料", wantIDs: "open-member-b"},
		{name: "multiple-members", sourceType: "group", text: "请确认材料", mentions: []string{"open-member-a", "open-member-b"}, wantText: "<@open-member-a> <@open-member-b> 请确认材料", wantIDs: "open-member-a,open-member-b"},
		{name: "quoted-other-member", sourceType: "group", text: "请确认材料", mentions: []string{"open-member-b"}, quote: true, wantText: "<@open-member-b> 请确认材料", wantIDs: "open-member-b"},
		{name: "existing-placeholder", sourceType: "group", text: "<@open-member-a> 请确认材料", mentions: []string{"open-member-a"}, wantText: "<@open-member-a> 请确认材料", wantIDs: "open-member-a"},
		{name: "plain-name-is-not-an-identity", sourceType: "group", text: "@成员甲 请确认材料", wantText: "@成员甲 请确认材料"},
		{name: "direct", sourceType: "user", text: "请确认材料", mentions: []string{"open-member-a"}, wantText: "请确认材料"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callsPath := filepath.Join(t.TempDir(), "calls.log")
			adapter := New(map[string]any{"dws_bin": fakeSendBin(t, callsPath), "discover_profiles": false})
			out, err := adapter.Prepare(context.Background(), platformapi.Outbound{
				Source:   platformapi.Source{Type: tc.sourceType, Target: "synthetic-target", TargetOpenID: "open-member-a"},
				Original: Message{ID: "synthetic-message", OpenMessageID: "remote-message", ConversationID: "synthetic-target", Sender: "成员甲", SenderOpenID: "open-member-a"},
				Text:     tc.text, Mentions: tc.mentions, Quote: tc.quote, DisclosureText: "AI 声明",
			})
			if err != nil {
				t.Fatal(err)
			}
			if want := tc.wantText + "\n\nAI 声明"; out.Text != want {
				t.Fatalf("wire text = %q, want %q", out.Text, want)
			}
			if _, err := adapter.Deliver(context.Background(), out); err != nil {
				t.Fatal(err)
			}
			calls, err := os.ReadFile(callsPath)
			if err != nil {
				t.Fatal(err)
			}
			command := "chat message send"
			if tc.quote {
				command = "chat message reply"
			}
			if !strings.Contains(string(calls), command) || !strings.Contains(string(calls), "--text "+out.Text) {
				t.Fatalf("DWS did not receive native mention text: %s", calls)
			}
			if tc.wantIDs != "" {
				if !strings.Contains(string(calls), "--at-open-dingtalk-ids "+tc.wantIDs) {
					t.Fatalf("DWS did not receive matching mention IDs: %s", calls)
				}
			} else if strings.Contains(string(calls), "--at-open-dingtalk-ids") {
				t.Fatalf("DWS received unexpected mentions: %s", calls)
			}
		})
	}
}
