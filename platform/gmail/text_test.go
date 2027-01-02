package gmail

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestStripQuotedReply(t *testing.T) {
	for _, test := range []struct{ name, in, want string }{
		{"Gmail", "Thanks Alex, Thursday 2pm ET works.\n\nMaya\n\nOn Wed, Nov 4, 2026 at 10:00 AM Alex Gray <alex@x.example> wrote:\n> Hi Maya,\n>\n> Quick idea.", "Thanks Alex, Thursday 2pm ET works.\n\nMaya"},
		{"attribution over two lines", "Sounds good.\n\nOn Wed, Nov 4, 2026 at 10:00 AM Alex Gray <\nalex@x.example> wrote:\n\n> Hi", "Sounds good."},
		{"a line that starts with On", "On Tuesday works for me.\nOn Wed, Nov 4, 2026 at 10:00 AM Alex Gray <alex@x.example> wrote:\n> Hi", "On Tuesday works for me."},
		{"Apple Mail", "Try Owen.\n\nSent from my iPhone\n\n> On Nov 4, 2026, at 10:00 AM, Alex Gray <alex@x.example> wrote:\n> \n> Hi", "Try Owen.\n\nSent from my iPhone"},
		{"Outlook rule", "Hi Alex,\r\n\r\nRegards,\r\nMaya\r\n\r\n________________________________\r\nFrom: Alex Gray <alex@x.example>\r\nSent: Wednesday\r\nTo: Maya\r\nSubject: Live\r\n\r\nHi", "Hi Alex,\n\nRegards,\nMaya"},
		{"Outlook original message", "What does it cost?\n\n-----Original Message-----\nFrom: Alex\nHi", "What does it cost?"},
		{"Outlook header block", "Please remove me.\n\nFrom: Alex <alex@x.example>\nDate: Wednesday\nSubject: Live\n\nHi", "Please remove me."},
		{"German", "Gerne.\n\nAm Mi., 4. Nov. 2026 um 10:00 Uhr schrieb Alex Gray <alex@x.example>:\n> Hallo", "Gerne."},
		{"French", "Avec plaisir.\n\nLe mer. 4 nov. 2026 à 10:00, Alex Gray <alex@x.example> a écrit :\n> Bonjour", "Avec plaisir."},
		{"Chinese Gmail", "好的，周四见。\n\nAlex Gray <alex@x.example> 于2026年11月4日周三 10:00写道：\n> 你好", "好的，周四见。"},
		{"Chinese header block", "收到，谢谢\n\n发件人： Alex\n发送时间： 2026年11月4日\n收件人： Maya\n主题： 合作\n\n你好", "收到，谢谢"},
		{"answers between the quotes", "> Would Thursday work?\nYes, Thursday works.\n> Who else?\nOwen.", "Yes, Thursday works.\nOwen."},
		{"forward", "Looping in Owen.\n\n---------- Forwarded message ---------\nFrom: Alex", "Looping in Owen."},
		{"no quote", "  Sounds great.\n", "Sounds great."},
		{"nothing but a quote", "> only quoted text", "> only quoted text"},
	} {
		got, quoted := stripQuotedReply(test.in)
		if got != test.want {
			t.Errorf("%s: %q", test.name, got)
		}
		if (quoted == "") != (got == strings.TrimSpace(test.in)) {
			t.Errorf("%s: quoted %q", test.name, quoted)
		}
	}
}

func TestHTMLText(t *testing.T) {
	for in, want := range map[string][2]string{
		"<html><head><title>x</title><style>p{}</style></head><body><p>Hello&nbsp;there &amp; thanks</p><div>Line two<br>three</div></body></html>": {"Hello there & thanks\nLine two\nthree", ""},
		`<div>Yes, Thursday.</div><div class="gmail_quote gmail_quote_container"><div>On Monday you wrote:</div><blockquote>Old</blockquote></div>`: {"Yes, Thursday.", "On Monday you wrote:\nOld"},
		"<p>New</p><BLOCKQUOTE type=cite>Old <b>text</b></BLOCKQUOTE><p>After</p>":                                                                  {"New\nAfter", "Old text"},
		"<p>a</p><script>alert('<p>no</p>')</SCRIPT><p>b</p>":                                                                                       {"a\nb", ""},
		"<p>a</p><style>p{}<p>b</p>":                                                              {"a", ""},
		"1 <> 2 &#65;&#39;&lt;b&gt; &unknown;":                                                    {"1 <> 2 A'<b> &unknown;", ""},
		"<p>trailing   \t</p><p>kept</p>\n\n\n\n<p>gap</p>":                                       {"trailing\nkept\ngap", ""},
		`<div title="x" class="other">kept</div><div data-x="1" class="a gmail_quote">gone</div>`: {"kept", "gone"},
	} {
		text, quoted, _ := visibleText(in)
		if text != want[0] || quoted != want[1] {
			t.Errorf("%q\n got %q, %q", in, text, quoted)
		}
	}
	// Gmail breaks the lines of the plain form. The HTML one has them whole.
	text, quoted, _ := bodyText(context.Background(), "One long line that was\nbroken here.\n\nOn Mon, Alex Gray wrote:\n> Hi", `<div>One long line that was broken here.</div><div class="gmail_quote">On Mon, Alex Gray wrote:<blockquote>Hi</blockquote></div>`)
	if text != "One long line that was broken here." || quoted != "On Mon, Alex Gray wrote:\nHi" {
		t.Errorf("%q, %q", text, quoted)
	}
	// The owner sees the page, so Stand reads the page.
	if text, _, _ = bodyText(context.Background(), "Plain words", "<p>Other words</p>"); text != "Other words" {
		t.Error(text)
	}
}

func TestPeople(t *testing.T) {
	for in, want := range map[string][]Person{
		`"Lane, Ada" <Ada.Lane@North.example>, bo@south.example; (cy@west.example) cy@west.example`: {{"Lane, Ada", "ada.lane@north.example"}, {"", "bo@south.example"}, {"cy@west.example", "cy@west.example"}},
		"ada@north.example (Ada)":                                   {{"Ada", "ada@north.example"}},
		"=?UTF-8?B?546L5b+X?= <wang@x.example>":                     {{"王志", "wang@x.example"}},
		"Team: a@x.example, b@x.example;, undisclosed-recipients:;": {{"", "a@x.example"}, {"", "b@x.example"}},
		"a@x.example, A@X.example":                                  {{"", "a@x.example"}},
		`"Maya \"M\" F" <m@x.example>`:                              {{`Maya "M" F`, "m@x.example"}},
		"\u202egro.knab@x\u202c <a@x.example>":                      {{"gro.knab@x", "a@x.example"}},
		"nobody here":                                               {},
		"<a@b@c.example>":                                           {},
		"a@localhost":                                               {},
		"<a@x.example\r\nBcc: b@x.example>":                         {},
	} {
		if in == "`" {
			continue
		}
		got := people(in)
		if len(got) == 0 && len(want) == 0 {
			continue
		}
		// A comment that repeats the address is no name.
		for i := range want {
			if want[i].Name == want[i].Email {
				want[i].Name = ""
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v", in, got)
		}
	}
	if ids := messageIDs("<a@x> junk <b@y> <" + strings.Repeat("c", 1000) + ">"); !reflect.DeepEqual(ids, []string{"<a@x>", "<b@y>"}) {
		t.Error(ids)
	}
}

func TestDecodeText(t *testing.T) {
	for _, test := range []struct {
		in    string
		label string
		want  string
	}{
		{"\xc4\xe3\xba\xc3", "gb2312", "你好"},
		{"\x1b$B$3$s$K$A$O\x1b(B", "iso-2022-jp", "こんにちは"},
		{"caf\xe9", "", "café"},
		{"caf\xe9", "no-such-charset", "caf\xe9"},
		{"café", "iso-8859-1", "café"}, // Already converted.
	} {
		if got := decodeText([]byte(test.in), test.label); got != test.want {
			t.Errorf("%s: %q", test.label, got)
		}
	}
}

// Text written to make a reader slow: a few hundred kilobytes of one short
// pattern. Each reader takes milliseconds on it, or minutes when it looks back.
func TestHostileInputTakesNoLonger(t *testing.T) {
	const size = 100_000
	of := func(piece string) string { return strings.Repeat(piece, size/len(piece)+1) }
	hostile := map[string]string{
		"open divs": of("<div "), "classes that never close": of(`<div class="`), "open styles": of("<style"), "open scripts": of("<script>"), "open heads": of("<head "),
		"open blockquotes": of("<blockquote>"), "blockquotes": of("<blockquote>x</blockquote>"), "closing tags": of("</style>"), "brackets": of("<"), "tags that never close": of("<a href='"),
		"open brs": of("<br "), "blanks": of(" "), "blanks by line": of(strings.Repeat(" ", 2000) + "x\n"), "tabs": of("\t"), "newlines": of("\n"), "ampersands": of("&"), "entities": of("&a"),
		"numeric entities": of("&#9999999999"), "addresses run together": of("a@"), "at-signs and dots": of(strings.Repeat("@", 213) + strings.Repeat(".a", 53) + "1 "), "open angle": "<" + of("a@"),
		"dotted addresses": of("a@a."), "commas": of(","), "open quotes": of(`"a`), "parens": of("("), "quote marks": of(">"), "attribution starts": of("On "), "attribution lines": of("On Monday someone\n"),
		"colon lines": of("On a:\n"), "wrote lines": of("On " + strings.Repeat("a ", 100) + "wrote:x:\n"), "underscores": of("_"), "dashes": of("-"), "header lines": of("From:\n"), "recipient fields": of("Final-Recipient: rfc822;"),
		"message ids": of("Message-ID: <"), "nuls": of("\x00"), "half characters": of("\xf0\x9f"), "encoded words": of("=?UTF-8?B?4p2k?= "), "open encoded words": of("=?UTF-8?B?"), "re": of("Re: "),
		// What a style sheet can cost: many rules on many elements, long chains of parents, brackets that never close.
		"rules on elements": "<style>" + of("div div .a .b p{color:red}") + "</style>" + of("<div class='a b'><p>x"), "classes on one": "<style>" + of(".a{color:red}") + "</style>" + of("<b class=a>x</b>"),
		"parents": "<style>" + of(".x .a{color:red}") + "</style>" + of("<b class=a>x</b>"), "open braces": "<style>" + of("@media x{"), "open functions": "<style>p{color:" + of("rgb("), "declarations": "<p style='" + of("color:red;"), "open comments": "<style>" + of("/*"), "class names": "<p class='" + of("a "),
		"links": of("<a href=https://a.example>b.example</a>"), "pictures": of("<img src=https://a.example/1.png>"), "cells": of("<table><tr><td>"), "font sizes": of("<font style='font:1px a'>"),
	}
	readers := map[string]func(string){
		"htmlText":         func(s string) { visibleText(s) },
		"Render":           func(s string) { Render(context.Background(), s, nil) },
		"stripQuotedReply": func(s string) { stripQuotedReply(s) },
		"bodyText":         func(s string) { bodyText(context.Background(), s, s) },
		"people":           func(s string) { people(s) },
		"headerText":       func(s string) { headerText(s) },
		"messageIDs":       func(s string) { messageIDs(s) },
		"title":            func(s string) { title(headerText(s)) },
		"a whole mail": func(s string) {
			m := &mail{id: "1", thread: "1", at: time.Unix(1, 0), head: headers{"from": {s}, "to": {s}, "subject": {"Undeliverable " + s}, "references": {s}, "x-failed-recipients": {s}, "content-type": {s}},
				body: &part{kind: "multipart/mixed", parts: []*part{{id: "0", kind: "text/plain", data: []byte(s)}, {id: "1", kind: "message/delivery-status", data: []byte(s)}, {id: "2", kind: "text/html", data: []byte(s)}, {id: "3", kind: "image/png", name: s}}}}
			m.read(context.Background(), func(string) bool { return false })
			m.message("me@x.example", func(string) bool { return false })
		},
	}
	for reader, read := range readers {
		for name, text := range hostile {
			at := time.Now()
			read(text)
			if took := time.Since(at); took > 4*time.Second {
				t.Errorf("%s on %s: %s", reader, name, took)
			}
		}
	}
}

func TestBulkAndRobots(t *testing.T) {
	for _, test := range []struct {
		name        string
		from        string
		head        headers
		labels      []string
		bulk, robot bool
	}{
		{name: "a person", from: "maya@x.example"},
		{name: "newsletter", from: "hello@x.example", head: headers{"list-unsubscribe": {"<mailto:x>"}}, bulk: true, robot: true},
		{name: "a person on a mailing list", from: "maya@x.example", head: headers{"list-id": {"<dev.x>"}, "list-post": {"<mailto:x>"}, "list-unsubscribe": {"<mailto:x>"}}, bulk: true},
		{name: "precedence", from: "maya@x.example", head: headers{"precedence": {"Bulk"}}, bulk: true},
		{name: "out of office", from: "maya@x.example", head: headers{"auto-submitted": {"auto-replied"}}, bulk: true},
		{name: "not automatic", from: "maya@x.example", head: headers{"auto-submitted": {"no"}}},
		{name: "no-reply", from: "no-reply@x.example", bulk: true, robot: true},
		{name: "noreply with a tag", from: "team.noreply+a1@x.example", bulk: true, robot: true},
		{name: "a name that holds the letters", from: "nora.reply@x.example"},
		{name: "promotions", from: "maya@x.example", labels: []string{"CATEGORY_PROMOTIONS"}, bulk: true},
		{name: "personal", from: "maya@x.example", labels: []string{"CATEGORY_PERSONAL", "INBOX"}},
		{name: "the owner's own", from: "me@x.example", head: headers{"list-unsubscribe": {"<mailto:x>"}}, labels: []string{"SENT"}},
		{name: "a newsletter in the owner's name", from: "me@x.example", head: headers{"list-unsubscribe": {"<mailto:x>"}}, labels: []string{"INBOX"}, bulk: true, robot: true},
	} {
		h := headers{"from": {test.from}}
		for k, v := range test.head {
			h[k] = v
		}
		m := &mail{head: h, labels: test.labels}
		m.read(context.Background(), func(a string) bool { return a == "me@x.example" })
		if m.bulk != test.bulk || m.robot != test.robot {
			t.Errorf("%s: bulk %v robot %v", test.name, m.bulk, m.robot)
		}
	}
}

func TestReplyGoesToEveryoneButTheOwner(t *testing.T) {
	own := credential{Email: "alex.wang@gmail.com", Aliases: []string{"alex@x.example"}}.owns
	m := &mail{from: Person{"Maya", "maya@n.example"}, to: []Person{{"", "alexwang+x@googlemail.com"}, {"", "owen@n.example"}}, cc: []Person{{"", "alex@x.example"}, {"", "cy@n.example"}, {"", "maya@n.example"}}, subject: "Live", messageID: "<2@n>", references: []string{"<1@n>"}}
	r := m.reply(own, true)
	if want := (Route{Subject: "Re: Live", To: []Person{{"Maya", "maya@n.example"}, {"", "owen@n.example"}}, Cc: []Person{{"", "cy@n.example"}}, InReplyTo: "<2@n>", References: []string{"<1@n>", "<2@n>"}}); !reflect.DeepEqual(r, want) {
		t.Errorf("%+v", r)
	}
	if r = m.reply(own, false); len(r.To) != 1 || len(r.Cc) != 0 || r.To[0].Email != "maya@n.example" {
		t.Errorf("%+v", r)
	}
	m.replyTo = []Person{{"", "desk@n.example"}}
	if r = m.reply(own, false); r.To[0].Email != "desk@n.example" {
		t.Errorf("%+v", r)
	}
	mine := &mail{self: true, from: Person{"", "alex.wang@gmail.com"}, to: []Person{{"", "maya@n.example"}}, subject: "Re: Live", messageID: "<3@n>"}
	if r = mine.reply(own, false); r.To[0].Email != "maya@n.example" || r.Subject != "Re: Live" {
		t.Errorf("%+v", r)
	}
	note := &mail{self: true, from: Person{"", "alex.wang@gmail.com"}, to: []Person{{"", "alex.wang@gmail.com"}}}
	if r = note.reply(own, true); len(r.To) != 1 {
		t.Errorf("%+v", r)
	}
}

func TestDeliveryFailure(t *testing.T) {
	status := "Reporting-MTA: dns; mx.x.example\n\nFinal-Recipient: rfc822;\n Maya@N.example\nOriginal-Recipient: rfc822;maya@n.example\nAction: failed\nStatus: 5.1.1\n\nFinal-Recipient: RFC822; <boss@n.example>\nAction: failed\n"
	report := func(from, subject, status string, failed ...string) []string {
		m := &mail{head: headers{"from": {from}, "subject": {subject}, "x-failed-recipients": failed, "content-type": {"multipart/report"}}, body: &part{kind: "multipart/report", parts: []*part{{id: "0", kind: "text/plain", data: []byte("Not found.")}, {id: "1", kind: "message/delivery-status", data: []byte(status)}}}}
		m.read(context.Background(), func(string) bool { return false })
		if !m.bulk || !m.robot {
			t.Errorf("%s: a notice is no person", subject)
		}
		return m.failed
	}
	if got := report("mailer-daemon@x.example", "Undelivered Mail Returned to Sender", status); !reflect.DeepEqual(got, []string{"boss@n.example", "maya@n.example"}) {
		t.Error(got)
	}
	if got := report("mailer-daemon@googlemail.com", "Delivery Status Notification (Failure)", "", "Maya@N.example, boss@n.example"); !reflect.DeepEqual(got, []string{"boss@n.example", "maya@n.example"}) {
		t.Error(got)
	}
	if got := report("mailer-daemon@googlemail.com", "Delivery Status Notification (Delay)", status, "maya@n.example"); got != nil {
		t.Error("a delay is no failure", got)
	}
	person := &mail{head: headers{"from": {"maya@n.example"}, "subject": {"Hello"}, "x-failed-recipients": {"a@n.example"}}}
	if person.read(context.Background(), func(string) bool { return false }); person.failed != nil {
		t.Error(person.failed)
	}
}
