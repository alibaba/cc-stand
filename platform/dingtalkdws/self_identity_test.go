package dingtalkdws

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublicAccountRequiresOpenID(t *testing.T) {
	for _, info := range []*SelfInfo{nil, {}, {Nick: "公共账号"}, {UserID: "PUBLIC-ACCOUNT"}} {
		if info.HasIdentity() {
			t.Fatalf("placeholder/display identity considered usable: %#v", info)
		}
	}
	if !(&SelfInfo{UserID: "PUBLIC-ACCOUNT", OpenID: "open-self"}).HasIdentity() {
		t.Fatal("public account OpenID must be usable without an employee ID")
	}
}

func TestGetSelfRecoversFromDistinctUnreadDirectConversations(t *testing.T) {
	for _, tc := range []struct {
		name   string
		chats  [][]string
		direct bool
		want   string
	}{
		{"unique shared participant", [][]string{{"self", "peer-a"}, {"peer-b", "self"}}, true, "self"},
		{"one conversation", [][]string{{"self", "peer-a"}}, true, ""},
		{"only incoming", [][]string{{"peer-a"}, {"peer-b"}}, true, ""},
		{"same participants", [][]string{{"self", "peer-a"}, {"peer-a", "self"}}, true, ""},
		{"conflicting participants", [][]string{{"self", "peer-a"}, {"peer-b", "peer-c"}}, true, ""},
		{"third conflict", [][]string{{"self", "peer-a"}, {"self", "peer-b"}, {"peer-c", "peer-d"}}, true, ""},
		{"group cannot prove self", [][]string{{"self", "peer-a"}, {"self", "peer-b"}}, false, ""},
		{"more than two participants", [][]string{{"self", "peer-a", "peer-c"}, {"self", "peer-b"}}, true, ""},
		{"four conversation budget", [][]string{{"self", "peer-a"}, {"self", "peer-a"}, {"self", "peer-a"}, {"self", "peer-a"}, {"self", "peer-b"}}, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "dws")
			calls := filepath.Join(dir, "calls")
			var convs []map[string]any
			var cases strings.Builder
			for index, senders := range tc.chats {
				cid := fmt.Sprintf("cid-%d", index)
				convs = append(convs, map[string]any{"openConversationId": cid, "singleChat": tc.direct})
				var messages []map[string]any
				for _, sender := range senders {
					// Identical display names must have no influence on identity.
					messages = append(messages, map[string]any{"senderId": sender, "senderName": "Same Name", "conversationId": cid})
				}
				payload, _ := json.Marshal(map[string]any{"success": true, "result": map[string]any{"conversationId": cid, "messages": messages}})
				fmt.Fprintf(&cases, "  *\"--conversation-id %s\"*) echo '%s' ;;\n", cid, payload)
			}
			unread, _ := json.Marshal(map[string]any{"success": true, "result": map[string]any{"conversations": convs}})
			script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\ncase \"$*\" in\n  *\"contact user get-self\"*) exit 1 ;;\n  *\"list-unread-conversations\"*) echo '%s' ;;\n%s  *) exit 1 ;;\nesac\n", calls, unread, cases.String())
			if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			adapter := New(map[string]any{"dws_bin": bin}).withProfile("corp-public")
			info, err := adapter.GetSelf(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if info != nil {
					t.Fatalf("unproven identity = %#v", info)
				}
			} else if info == nil || info.OpenID != tc.want || info.UserID != "" || info.Source != "conversations" {
				t.Fatalf("recovered identity = %#v, want open-id-only %q", info, tc.want)
			}
			out, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(string(out), "+chat-messages") > 4 {
				t.Fatal("identity discovery exceeded its conversation budget")
			}
			for _, call := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				if !strings.HasSuffix(call, "--profile corp-public") {
					t.Fatalf("unscoped identity evidence: %s", call)
				}
			}
		})
	}
}

func TestSelfProbeRejectsInvalidEvidence(t *testing.T) {
	for _, payload := range []string{
		`{"success":false,"messages":[{"senderId":"a"},{"senderId":"b"}]}`,
		`{"success":true,"result":{"conversationId":"wrong","messages":[{"senderId":"a"},{"senderId":"b"}]}}`,
		`{"messages":[{"senderId":"a"},{"senderId":"b","conversationId":"wrong"}]}`,
		`{"messages":[{"senderId":"a"},{"senderName":"b"}]}`,
		`{"unknown":[{"senderId":"a"},{"senderId":"b"}]}`,
	} {
		bin := filepath.Join(t.TempDir(), "dws")
		if err := os.WriteFile(bin, []byte("#!/bin/sh\necho '"+payload+"'\n"), 0700); err != nil {
			t.Fatal(err)
		}
		if got := New(map[string]any{"dws_bin": bin}).selfProbeParticipants(context.Background(), "expected"); len(got) != 0 {
			t.Fatalf("accepted invalid evidence: %#v", got)
		}
	}
}

func TestUnreadPeerLookupUsesProfileCache(t *testing.T) {
	a := New(map[string]any{"dws_bin": "/nonexistent/dws", "discover_profiles": false})
	a.CachedSelf = func(profile string) *SelfInfo {
		if profile == "corp-second" {
			return &SelfInfo{OpenID: "secondary-open"}
		}
		return &SelfInfo{OpenID: "primary-open"}
	}
	if got := a.withProfile("corp-second").resolveSelfOpenIDForLookup(context.Background()); got != "secondary-open" {
		t.Fatalf("cached lookup=%q", got)
	}
}

func TestSinglePrimaryExplicitTagUsesCachedIdentity(t *testing.T) {
	dir := t.TempDir()
	bin, calls := filepath.Join(dir, "dws"), filepath.Join(dir, "calls")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$*" in
 "profile list --format json") echo '{"success":true,"primaryProfile":"corp-public","profiles":[{"corpId":"corp-public","status":"active"}]}' ;;
 *) exit 1 ;;
esac
`, calls)
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	a := New(map[string]any{"dws_bin": bin})
	tag, err := a.CanonicalProfileTag(context.Background(), "corp-public")
	if err != nil || tag != "" {
		t.Fatalf("primary tag = %q, %v", tag, err)
	}
	infos, err := a.ResolveSelfProfiles(context.Background(), map[string]*SelfInfo{"": {OpenID: "public-open", Source: "manual"}})
	if err != nil || !infos[tag].HasIdentity() {
		t.Fatalf("cache resolution = %#v, %v", infos, err)
	}
	out, _ := os.ReadFile(calls)
	if strings.Contains(string(out), "get-self") {
		t.Fatalf("cached identity called get-self: %s", out)
	}
}
