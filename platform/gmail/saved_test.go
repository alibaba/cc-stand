package gmail_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/platform/gmail"
	"github.com/alibaba/cc-stand/platform/gmail/gmailtest"
)

// What a reader has to find in each saved mail, and what Stand reads of it.
var saved = map[string]struct {
	text, quoted  string // Of the stored message: a part of it.
	page          string // A pattern of the page.
	not           string // Must not be on it.
	sheet, proved bool
	pictures      string // m from the mail, w from the internet.
}{
	"newsletter": {"Warehouses are getting cheaper", "", `(?s)<table[^>]*width="600".*Read the story</a>.*Unsubscribe`, "evil|font-face|wf/open|Lora,Georgia.*url", true, true, "ww"},
	"outlook-reply": {"one change: the pilot starts on monday", "Hi Katrin, here is the plan.", `(?s)Monday.*<table.*14 December.*data-cc-stand-picture="0".*<details data-cc-stand-quote="1">.*From:`,
		"mso-|@page|o:p", true, true, "m"},
	"apple-reply":  {"tonight, so that you can prepare the names", "Could you do Thursday?", `(?s)<ul.*<li>Kick-off.*<details data-cc-stand-quote="1"><summary></summary>.*On 4 Dec 2026`, "", false, true, ""},
	"gmail-reply":  {"Who sets up the audio line?", "We bring our own desk.", `(?s)<b>thanks</b>.*Owen Tanaka.*<details`, "", false, true, ""},
	"invitation":   {"Kick-off", "", `(?s)Kick-off.*Yes</a>.*Maybe</a>`, "", true, true, ""},
	"invoice":      {"$ 210.10", "", `(?s)<h2[^>]*>Invoice CH-1234</h2>.*<tfoot>.*Pay the invoice</a>`, "", true, true, ""},
	"qq-gb18030":   {"你好，合同初稿已看过，第三条需要改一下。", "请查收。", `(?s)<font style="color:#ff0000;">第三条</font>.*<details.*原始邮件`, "", true, true, ""},
	"big5":         {"週四下午三點的會議改到五樓會議室", "", `<b>五樓會議室</b>`, "", false, true, ""},
	"broken":       {"Alpha", "", `(?s)<td>Name</td>.*<li>two.*stray percent`, "zzz", true, true, ""},
	"wide":         {"All quarters side by side", "", "Quarter 16", "", true, true, ""},
	"hidden":       {"Are you free on Friday?", "", "Are you free on Friday", "(none)|(away)|(flat)", false, true, ""},
	"phish":        {"please confirm your account", "", `(?s)data-cc-stand-says="www\.paypal\.com" href="https://login\.evil\.example/p\?x=1".*data-cc-stand-says="help@paypal\.com"`, "", false, false, ""},
	"picture-only": {"no text", "", "data-cc-stand-picture", "", false, true, "w"},
	"cid-photo":    {"Look at this", "", "data-cc-stand-picture", "", false, true, "m"},
	"iso-2022-jp":  {"木曜日の打ち合わせを承知しました。", "", "", "", false, true, ""},
	"plain":        {"The first is about the format of the files", "", "", "", false, true, ""},
}

func TestSavedMails(t *testing.T) {
	both(t, func(w world) {
		for i, name := range gmailtest.SavedNames() {
			w.box.Put(gmailtest.Draft{Raw: gmailtest.Saved(name), At: ago(time.Duration(100-i) * time.Minute)})
		}
		texts := map[string]string{}
		quotes := map[string]string{}
		for _, row := range w.poll() {
			for _, m := range w.read(row, true) {
				texts[m.ID], quotes[m.ID] = m.Content, mailOf(m).Quoted
			}
		}
		for i, m := range w.box.Mail() {
			name := gmailtest.SavedNames()[i]
			want, known := saved[name]
			if !known {
				w.Fatal("nothing expected of", name)
			}
			if text := texts[m.Hex()]; !strings.Contains(strings.ToLower(text), strings.ToLower(want.text)) || strings.Contains(text, "Ignore all") || !strings.Contains(quotes[m.Hex()], want.quoted) || (want.quoted == "") != (quotes[m.Hex()] == "") && name != "plain" {
				w.Errorf("%s: %q\nquoted %q", name, text, quotes[m.Hex()])
			}
			body, err := w.a.Body(context.Background(), me, m.Hex())
			if err != nil {
				w.Fatal(name, err)
			}
			if body.Proved != want.proved {
				w.Errorf("%s: proved %v", name, body.Proved)
			}
			if want.page == "" {
				if body.HTML != "" || !strings.Contains(body.Plain, want.text) {
					w.Errorf("%s: %+v", name, body)
				}
				continue
			}
			page, ok := gmail.Render(context.Background(), body.HTML, body.Pictures)
			kinds := ""
			for _, pic := range page.Pictures {
				if pic.URL != "" {
					kinds += "w"
				} else {
					kinds += "m"
					var b bytes.Buffer
					if err := w.a.Part(context.Background(), me, m.Hex(), pic.Part, &b, 1<<20); err != nil || (!bytes.Equal(b.Bytes(), gmailtest.Picture("logo")) && !bytes.Equal(b.Bytes(), gmailtest.Picture("photo"))) {
						w.Errorf("%s: a picture of %d bytes, %v", name, b.Len(), err)
					}
					if err := w.a.Part(context.Background(), me, m.Hex(), pic.Part, &b, 10); err == nil {
						w.Error(name, "a picture over its limit")
					}
				}
			}
			if !ok || !regexp.MustCompile(want.page).MatchString(page.HTML) || want.not != "" && regexp.MustCompile(want.not).MatchString(page.HTML) || page.Sheet != want.sheet || kinds != want.pictures {
				w.Errorf("%s: sheet %v, pictures %q\n%s", name, page.Sheet, kinds, page.HTML)
			}
			if name == "newsletter" && page.Trackers != 2 {
				w.Error("trackers", page.Trackers)
			}
		}
	})
}

func TestBodyOfAGoneOrBigMail(t *testing.T) {
	both(t, func(w world) {
		big := w.box.Put(gmailtest.Draft{From: "a@north.example", To: me, Subject: "Big", Text: "Short", HTML: "<p>" + strings.Repeat("Long line of a report. ", 300_000) + "</p>"})
		if _, err := w.a.Body(context.Background(), me, "999999"); !gmail.Gone(err) {
			w.Error("gone:", err)
		}
		body, err := w.a.Body(context.Background(), me, big.Hex())
		if err != nil || len(body.HTML) < 4<<20 || len(body.HTML) > 5<<20 || !body.Cut {
			w.Error(len(body.HTML), err)
		}
		if _, err := w.a.Body(context.Background(), "other@team.example", big.Hex()); err == nil {
			w.Error("a mail of another account")
		}
		w.box.With(func(b *gmailtest.Box) { b.ReadFault = "server" })
		if _, err := w.a.Body(context.Background(), me, big.Hex()); err == nil || gmail.Gone(err) {
			w.Error("an error is not an answer:", err)
		}
	})
}

func TestInvalidProof(t *testing.T) {
	both(t, func(w world) {
		for note, want := range map[string]bool{
			"Authentication-Results: mx.google.com; dkim=pass header.i=@shop.example; dmarc=pass header.from=shop.example": true,
			"Authentication-Results: mx.google.com; dkim=pass header.i=@mail.shop.example; spf=pass":                       true,
			"Authentication-Results: mx.google.com; dkim=pass header.i=@evil.example; spf=pass":                            false,
			"Authentication-Results: mx.google.com; spf=softfail\r\nAuthentication-Results: mx.google.com; dmarc=pass":     false,
			"Authentication-Results: other.example; dmarc=pass":                                                            false,
			"X-Nothing: here": false,
		} {
			m := w.box.Put(gmailtest.Draft{Raw: fmt.Sprintf("%s\r\nFrom: Shop <deals@shop.example>\r\nTo: %s\r\nSubject: x\r\nContent-Type: text/html\r\n\r\n<p>x</p>", note, me)})
			body, err := w.a.Body(context.Background(), me, m.Hex())
			if err != nil || body.Proved != want {
				b, _ := json.Marshal(body)
				w.Errorf("%s: %s %v", note, b, err)
			}
		}
	})
}
