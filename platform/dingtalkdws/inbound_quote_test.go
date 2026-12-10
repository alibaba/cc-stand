package dingtalkdws

import (
	"encoding/json"
	"reflect"
	"testing"

	platformapi "github.com/alibaba/cc-stand/platform"
)

func TestNormalizeMessageQuotedSnapshotAliases(t *testing.T) {
	for _, alias := range []string{"quotedMessage", "replyMessage", "quoted", "replyToMessage", "quoted_message"} {
		for _, tc := range []struct {
			name string
			json string
		}{
			{"raw", `{"openMessageId":"quoted-original","sender":"成员甲","content":"原始说明","createTime":"2026-10-01 10:00:00","senderUserId":"synthetic-private-user","senderOpenId":"synthetic-private-open","raw":{"secret":"synthetic-secret"},"attachments":[{"resourceId":"quoted-image"}],"resourceRefs":[{"nodeId":"quoted-doc"}]}`},
			{"dws projection", `{"messageId":"quoted-original","sender":"成员甲","text":"原始说明","createTime":"2026-10-01 10:00:00"}`},
			{"platform projection", `{"id":"quoted-original","sender":"成员甲","content":"原始说明","create_time":"2026-10-01 10:00:00"}`},
		} {
			t.Run(alias+"/"+tc.name, func(t *testing.T) {
				var quote map[string]any
				if err := json.Unmarshal([]byte(tc.json), &quote); err != nil {
					t.Fatal(err)
				}
				msg := normalizeMessage(map[string]any{
					"openMessageId": "current-message",
					"sender":        "成员乙",
					"content":       "理解一下这个",
					alias:           quote,
				})
				want := platformapi.QuotedMessage{
					ID:         "quoted-original",
					Sender:     "成员甲",
					Content:    "原始说明",
					CreateTime: "2026-10-01 10:00:00",
				}
				if msg.QuotedMessage == nil || *msg.QuotedMessage != want {
					t.Fatalf("QuotedMessage = %#v, want %#v", msg.QuotedMessage, want)
				}
				if msg.ID != "current-message" || msg.OpenMessageID != "current-message" || msg.Sender != "成员乙" || msg.Content != "理解一下这个" {
					t.Fatalf("current message changed: %#v", msg)
				}
				if len(msg.Attachments) != 0 || len(msg.RichRefs) != 0 {
					t.Fatalf("quoted resources became current resources: attachments=%#v refs=%#v", msg.Attachments, msg.RichRefs)
				}
				data, err := json.Marshal(msg.QuotedMessage)
				if err != nil {
					t.Fatal(err)
				}
				if string(data) != `{"id":"quoted-original","sender":"成员甲","content":"原始说明","create_time":"2026-10-01 10:00:00"}` {
					t.Fatalf("snapshot contains unexpected fields: %s", data)
				}
				quote["content"] = "changed after normalization"
				if *msg.QuotedMessage != want {
					t.Fatalf("snapshot retained mutable quote data: %#v", msg.QuotedMessage)
				}
			})
		}
	}
}

func TestNormalizeMessageQuotedMissingTextAndOneLevel(t *testing.T) {
	for _, tc := range []struct {
		name  string
		quote map[string]any
		want  platformapi.QuotedMessage
	}{
		{"empty object", map[string]any{}, platformapi.QuotedMessage{}},
		{"missing text", map[string]any{"openMessageId": "original", "sender": "成员甲"}, platformapi.QuotedMessage{ID: "original", Sender: "成员甲"}},
		{"empty text", map[string]any{"text": ""}, platformapi.QuotedMessage{}},
		{"whitespace text", map[string]any{"content": " \n\t "}, platformapi.QuotedMessage{}},
		{"image only", map[string]any{"content": "[图片消息](mediaId=quoted-image) 注意：如需下载使用dws chat message download-media命令下载"}, platformapi.QuotedMessage{}},
		{"text and image", map[string]any{"content": "原文 [图片消息](mediaId=quoted-image) 注意：如需下载使用dws chat message download-media命令下载"}, platformapi.QuotedMessage{Content: "原文"}},
		{"structured content", map[string]any{"content": map[string]any{"text": "原文"}}, platformapi.QuotedMessage{Content: "原文"}},
		{"structured body", map[string]any{"body": map[string]any{"content": "原文"}}, platformapi.QuotedMessage{Content: "原文"}},
		{"display names do not become identity", map[string]any{"senderName": "成员甲", "name": "成员甲", "senderUserId": "synthetic-user", "senderOpenId": "synthetic-open"}, platformapi.QuotedMessage{}},
		{"malformed fields", map[string]any{"openMessageId": []any{"original"}, "sender": map[string]any{"name": "成员甲"}, "content": false, "createTime": []any{"time"}}, platformapi.QuotedMessage{}},
		{"nested quote only", map[string]any{"quotedMessage": map[string]any{"openMessageId": "nested", "sender": "成员丙", "content": "不可提升"}}, platformapi.QuotedMessage{}},
		{"one level only", map[string]any{"openMessageId": "original", "sender": "成员甲", "content": "原文", "replyMessage": map[string]any{"openMessageId": "nested", "sender": "成员丙", "content": "不可提升"}}, platformapi.QuotedMessage{ID: "original", Sender: "成员甲", Content: "原文"}},
		{"nested content quote is not text", map[string]any{"content": map[string]any{"quotedMessage": map[string]any{"text": "不可提升"}}}, platformapi.QuotedMessage{}},
		{"json text remains literal", map[string]any{"content": `{"quotedMessage":{"text":"不解析"}}`}, platformapi.QuotedMessage{Content: `{"quotedMessage":{"text":"不解析"}}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := normalizeMessage(map[string]any{"openMessageId": "current", "content": "理解一下这个", "quotedMessage": tc.quote})
			if msg.QuotedMessage == nil || *msg.QuotedMessage != tc.want {
				t.Fatalf("QuotedMessage = %#v, want nonnil %#v", msg.QuotedMessage, tc.want)
			}
			if msg.Content != "理解一下这个" || len(msg.Attachments) != 0 || len(msg.RichRefs) != 0 {
				t.Fatalf("quote changed current body or resources: %#v", msg)
			}
		})
	}
}

func TestNormalizeMessageQuotedRejectsMalformedWrappers(t *testing.T) {
	for _, alias := range []string{"quotedMessage", "replyMessage", "quoted", "replyToMessage", "quoted_message"} {
		for _, tc := range []struct {
			name  string
			value any
		}{
			{"null", nil},
			{"nil map", map[string]any(nil)},
			{"string", "original"},
			{"json string", `{"openMessageId":"original","content":"不解析"}`},
			{"number", float64(42)},
			{"boolean", true},
			{"array", []any{map[string]any{"content": "不可提升"}}},
		} {
			t.Run(alias+"/"+tc.name, func(t *testing.T) {
				msg := normalizeMessage(map[string]any{"content": "理解一下这个", alias: tc.value})
				if msg.QuotedMessage != nil || msg.Content != "理解一下这个" {
					t.Fatalf("malformed quote was accepted or changed body: %#v", msg)
				}
			})
		}
	}
	for _, raw := range []map[string]any{
		{"content": "理解一下这个"},
		{"content": "理解一下这个", "quote": map[string]any{"content": "未知包装"}},
		{"content": "理解一下这个", "body": map[string]any{"quotedMessage": map[string]any{"content": "嵌套包装"}}},
	} {
		if msg := normalizeMessage(raw); msg.QuotedMessage != nil {
			t.Fatalf("absent, unknown or nested wrapper became a quote: %#v", msg.QuotedMessage)
		}
	}
}

func TestNormalizeMessageQuotedPreservesCurrentBody(t *testing.T) {
	for _, raw := range []map[string]any{
		{"content": "理解一下这个"},
		{"text": "理解一下这个"},
		{"body": map[string]any{"content": "理解一下这个"}},
		{"content": map[string]any{"text": "理解一下这个"}},
		{"content": "理解一下这个 [图片消息](mediaId=current-image)"},
		{},
	} {
		raw["openMessageId"] = "current"
		raw["sender"] = "成员乙"
		raw["senderUserId"] = "synthetic-current-user"
		raw["senderOpenId"] = "synthetic-current-open"
		raw["createTime"] = "2026-10-01 11:00:00"
		withoutQuote := normalizeMessage(raw)
		raw["quotedMessage"] = map[string]any{
			"openMessageId": "original",
			"sender":        "成员甲",
			"content":       "原文 [图片消息](mediaId=quoted-image)",
			"createTime":    "2026-10-01 10:00:00",
		}
		withQuote := normalizeMessage(raw)
		if withQuote.QuotedMessage == nil || withQuote.QuotedMessage.Content != "原文" {
			t.Fatalf("QuotedMessage = %#v", withQuote.QuotedMessage)
		}
		withQuote.QuotedMessage = nil
		withQuote.Raw, withoutQuote.Raw = nil, nil
		if !reflect.DeepEqual(withQuote, withoutQuote) {
			t.Fatalf("current fields changed: with=%#v without=%#v", withQuote, withoutQuote)
		}
	}
}

func TestExtractRichRefsExcludesQuotedSubtrees(t *testing.T) {
	for _, alias := range []string{"quotedMessage", "replyMessage", "quoted", "replyToMessage", "quoted_message"} {
		for _, tc := range []struct {
			name  string
			value any
		}{
			{"object", map[string]any{
				"content": "原文 https://alidocs.dingtalk.com/i/nodes/quoted-text-doc",
				"url":     "https://shanji.dingtalk.com/pages/quoted-url-minutes",
				"nodeId":  "quoted-node",
				"raw": map[string]any{
					"linkUrl": "https://alidocs.dingtalk.com/i/nodes/quoted-raw-doc",
				},
				"attachments":  []any{map[string]any{"nodeId": "quoted-attachment"}},
				"resourceRefs": []any{map[string]any{"taskUuid": "quoted-resource"}},
				"replyMessage": map[string]any{"content": "https://shanji.dingtalk.com/pages/nested-quote-minutes"},
			}},
			{"malformed array", []any{map[string]any{"nodeId": "quoted-array-doc", "content": "https://shanji.dingtalk.com/pages/quoted-array-minutes"}}},
			{"malformed string", `{"content":"https://alidocs.dingtalk.com/i/nodes/quoted-string-doc"}`},
		} {
			for _, nested := range []bool{false, true} {
				placement := "top level"
				if nested {
					placement = "nested card"
				}
				t.Run(alias+"/"+tc.name+"/"+placement, func(t *testing.T) {
					raw := map[string]any{"openMessageId": "current", "content": "理解一下这个"}
					if nested {
						raw["body"] = map[string]any{"cards": []any{map[string]any{alias: tc.value}}}
					} else {
						raw[alias] = tc.value
					}
					if msg := normalizeMessage(raw); len(msg.RichRefs) != 0 {
						t.Fatalf("quoted subtree became rich refs: %#v", msg.RichRefs)
					}
					raw["content"] = "理解一下这个 https://alidocs.dingtalk.com/i/nodes/current-content-doc"
					raw["cards"] = []any{
						map[string]any{"title": "当前文档", "nodeId": "current-card-doc"},
						map[string]any{"title": "当前听记", "taskUuid": "current-card-minutes"},
						map[string]any{"url": "https://shanji.dingtalk.com/pages/current-url-minutes"},
					}
					msg := normalizeMessage(raw)
					got := map[string]bool{}
					for _, ref := range msg.RichRefs {
						got[ref.Kind+":"+ref.NodeID+ref.MinutesID] = true
					}
					want := map[string]bool{
						"doc:current-content-doc":      true,
						"doc:current-card-doc":         true,
						"minutes:current-card-minutes": true,
						"minutes:current-url-minutes":  true,
					}
					if len(msg.RichRefs) != len(want) || !reflect.DeepEqual(got, want) {
						t.Fatalf("rich refs = %#v, want only current refs %#v", msg.RichRefs, want)
					}
				})
			}
		}
	}
}
