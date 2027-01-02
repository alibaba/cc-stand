package slackcli

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSlackBlocksAndUnfurls(t *testing.T) {
	var m message
	if err := json.Unmarshal([]byte(`{
  "text":"Alert","blocks":[
   {"type":"header","text":{"type":"plain_text","text":"Deploy :rocket:"}},
   {"type":"section","text":{"type":"mrkdwn","text":"<@U1> <!here> <#C1|build> <https://example.org|Run>"},
    "fields":[{"type":"mrkdwn","text":"ETA"},{"type":"plain_text","text":"12:00"}],
    "accessory":{"type":"button","text":{"type":"plain_text","text":"Details"},"url":"https://example.org/job","value":"hidden"}},
   {"type":"divider"},
   {"type":"rich_text","elements":[
    {"type":"rich_text_section","elements":[{"type":"user","user_id":"U2"},{"type":"emoji","name":"fire"}]},
    {"type":"rich_text_list","style":"ordered","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"test"}]}]},
    {"type":"rich_text_list","style":"bullet","elements":[{"type":"rich_text_section","elements":[{"type":"link","url":"https://example.org","text":"docs"}]}]},
    {"type":"rich_text_preformatted","elements":[{"type":"text","text":"a < b && c"}]},
    {"type":"rich_text_quote","elements":[{"type":"text","text":"recheck"}]}
   ]},
   {"type":"actions","elements":[{"type":"button","text":{"text":"Unsafe"},"url":"javascript:bad","action_id":"hidden"}]},
   {"type":"context","elements":[{"type":"mrkdwn","text":"Pager"},{"type":"image","alt_text":"Icon","image_url":"https://example.org/icon"}]},
   {"type":"image","alt_text":"Graph","image_url":"https://example.org/chart"}
  ],
  "attachments":[{"color":"danger","pretext":"Investigate","author_name":"CI","title":"#52","title_link":"https://example.org/52","text":"Failed :warning:",
   "fields":[{"title":"Status","value":"Red","short":true},{"title":"Owner","value":"Sam"}],"footer":"service","ts":"1700000000"}]
 }`), &m); err != nil {
		t.Fatal(err)
	}
	text, card := m.content()
	if card == nil || card.Title != "Deploy 🚀" || card.Theme != "red" {
		t.Fatal("missing header or theme")
	}
	raw, _ := json.Marshal(card)
	if strings.Contains(string(raw), "hidden") || strings.Contains(string(raw), "javascript:") {
		t.Fatal("unsafe payload retained")
	}
	for _, kind := range []string{"fields", "button", "divider", "ol", "ul", "pre", "quote", "action", "note", "image", "field", "wide", "attachment"} {
		if !strings.Contains(string(raw), `"kind":"`+kind+`"`) {
			t.Error("missing", kind)
		}
	}
	for _, want := range []string{"Deploy 🚀", "<@U1> @here #build Run", "<@U2>🔥", "ETA", "12:00", "test", "docs", "a < b && c", "recheck", "Pager", "Graph", "Investigate", "CI", "#52", "Failed ⚠️", "Status Red", "Owner Sam", "2023-11-14"} {
		if !strings.Contains(text, want) {
			t.Error("missing summary", want)
		}
	}
}
func TestMrkdwnAndEmoji(t *testing.T) {
	input := "<https://example.org|Job> <https://example.org> <mailto:a@b.com|Mail> <#C1|room> <!channel> <!everyone> <!subteam^S1|@team> :white_check_mark: :eyes: :rocket: :thumbsup: :warning: :fire: :tada: :custom: &amp;"
	want := "Job https://example.org Mail #room @channel @everyone @team ✅ 👀 🚀 👍 ⚠️ 🔥 🎉 :custom: &"
	if got := mrkdwn(input, true); got != want {
		t.Fatal(got)
	}
	for name, value := range emoji {
		if glyph(name) != value || ReactionName(value) != name {
			t.Error(name)
		}
	}
	if glyph("+1") != "👍" || ReactionName(":custom:") != "custom" || ReactionName("bad value") != "" {
		t.Fatal("invalid reaction")
	}
}

func TestSlackLiteralAndTypedReferences(t *testing.T) {
	const spoof = "&lt;https://evil.example|https://slack.com&gt; &lt;@UOWNER&gt;"
	for _, text := range []string{spoof, "`<@UOWNER>`", "```\n<@UOWNER>\n```"} {
		m := message{Text: text}
		if body, _ := m.content(); body != text || len(m.mentions()) != 0 {
			t.Fatal("promoted literal or code")
		}
	}
	var m message
	if err := json.Unmarshal([]byte(`{
	  "text":"<#C0123|general>",
	  "blocks":[{"type":"rich_text","elements":[
	    {"type":"rich_text_section","elements":[
	      {"type":"text","text":"<https://evil.example|https://slack.com> <@UOWNER>"},
	      {"type":"channel","channel_id":"C0123"},
	      {"type":"user","user_id":"UREAL"}]},
	    {"type":"rich_text_preformatted","elements":[{"type":"text","text":"<@UOWNER>"}]}]},
	    {"type":"image","alt_text":"A &amp; B :rocket:"}],
	  "attachments":[{"fields":[{"title":"Risk &amp; cost :warning:","value":"High"}]}]
	}`), &m); err != nil {
		t.Fatal(err)
	}
	body, card := m.content()
	if card == nil || !strings.Contains(body, spoof) || !strings.Contains(card.Blocks[0].Text, spoof) || !strings.Contains(card.Blocks[0].Text, "#general<@UREAL>") || !strings.Contains(body, "A & B 🚀") || !strings.Contains(body, "Risk & cost ⚠️") {
		t.Fatal("incorrect typed rendering")
	}
	if got := m.mentions(); len(got) != 1 || got[0] != "UREAL" {
		t.Fatal("non-user node triggered mention")
	}
	m = message{Text: "Production deploy failed", Blocks: []object{{"type": "section", "text": object{"type": "mrkdwn", "text": "Latency <@UOWNER>"}}}}
	if body, card = m.content(); !strings.HasPrefix(body, m.Text) || card.Blocks[0].Text != m.Text || len(m.mentions()) != 1 {
		t.Fatal("short alert or block mention lost")
	}
	for _, fallback := range []string{"Attachment", "latency   <@UOWNER>"} {
		m.Text = fallback
		if _, card = m.content(); len(card.Blocks) != 1 {
			t.Fatal("repeated fallback")
		}
	}
}
