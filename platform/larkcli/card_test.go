package larkcli

import (
	"encoding/json"
	p "github.com/alibaba/cc-stand/platform"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInteractiveCards(t *testing.T) {
	for _, tc := range []struct {
		name, raw, kind string
		want            []string
	}{
		{"history", `{"title":null,"elements":[[{"tag":"img","image_key":"img_x"},{"tag":"at","user_id":"ou_1","user_name":"Taylor"},{"tag":"text","text":"Today"},{"tag":"a","text":"News","href":"https://example.org"}],[{"tag":"button","type":"primary","text":"Confirm"},{"tag":"emotion","type":"OK"}]]}`, "line", []string{"[图片]", "@Taylor", "Today", "News", "Confirm", "OK"}},
		{"v1", `{"header":{"title":{"tag":"plain_text","content":"Travel"},"subtitle":{"content":"New"},"template":"green"},"elements":[{"tag":"div","text":{"tag":"lark_md","content":"**Train**"},"fields":[{"is_short":true,"text":{"tag":"plain_text","content":"Price"}},{"is_short":true,"text":{"tag":"lark_md","content":"10 CNY"}}]},{"tag":"hr"},{"tag":"note","elements":[{"tag":"plain_text","content":"Note"}]},{"tag":"action","actions":[{"tag":"button","text":{"content":"Details"},"multi_url":{"url":"https://example.org"},"value":{"token":"no"}}]}]}`, "div", []string{"Travel", "New", "Train", "Price", "10 CNY", "Note", "Details"}},
		{"v2", `{"schema":"2.0","header":{"title":{"content":"Report"}},"body":{"elements":[{"tag":"column_set","columns":[{"tag":"column","elements":[{"tag":"markdown","content":"**Sales**"}]},{"tag":"column","elements":[{"tag":"person","name":"Lee"}]}]},{"tag":"table","columns":[{"name":"region","display_name":"Region"},{"name":"value","display_name":"Amount"}],"rows":[{"value":12,"region":"EU"}]},{"tag":"collapsible_panel","header":{"title":{"content":"Team"}},"elements":[{"tag":"person_list","persons":[{"name":"Alex"}]}]},{"tag":"button","text":{"content":"Go"},"behaviors":[{"type":"open_url","default_url":"https://example.org"}]}]}}`, "column_set", []string{"Report", "Sales", "@Lee", "Region | Amount", "EU | 12", "Team", "@Alex", "Go"}},
		{"template", `{"type":"template","data":{"template_id":"opaque","template_variable":{"nested":{"title":"Audit","content":"Update","value":"Ready","text":"Review","label":"Status","secret":"forbidden"}}}}`, "text", []string{"Audit", "Update", "Ready", "Review", "Status"}},
		{"custom", `{"elements":[{"tag":"future","nested":["{\"content\":\"future text\"}"]},{"tag":"button","url":"javascript:alert(1)","text":"bad"},{"tag":"a","href":"data:text/html,evil","text":"unsafe"}]}`, "text", []string{"future text", "bad", "unsafe"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var x feishuMessage
			x.MsgType = "interactive"
			x.Body.Content = tc.raw
			x.Sender.SenderType = "app"
			x.Sender.ID = "cli_app"
			m := New("p").convert(x, p.Source{Profile: "p"}, "ou_me", "")
			if m.Card == nil || len(m.Card.Blocks) == 0 || m.Card.Blocks[0].Kind != tc.kind || !m.IsBot || m.System || m.IsSelf {
				t.Fatal(m)
			}
			for _, part := range tc.want {
				if !strings.Contains(m.Content, part) {
					t.Fatalf("%s missing in %s", part, m.Content)
				}
			}
			b, _ := json.Marshal(m.Card)
			for _, part := range []string{"javascript:", "data:", "forbidden", "opaque", "callback", "token"} {
				if strings.Contains(string(b), part) {
					t.Fatal(string(b))
				}
			}
			if tc.name == "v1" && (m.Card.Theme != "green" || m.Card.Blocks[0].Children[1].Kind != "fields" || m.Card.Blocks[3].Children[0].URL != "https://example.org") {
				t.Fatal(string(b))
			}
			if tc.name == "v2" && (m.Card.Blocks[1].Rows[0][1] != "12" || m.Card.Blocks[3].URL != "https://example.org") {
				t.Fatal(string(b))
			}
			x.MessageType = x.MsgType
			x.MsgType = ""
			x.Content = x.Body.Content
			x.Body.Content = ""
			thread := New("p").convert(x, p.Source{Profile: "p"}, "ou_me", "om_root")
			if thread.Card == nil || thread.Content != m.Content {
				t.Fatal(thread)
			}
			x.Deleted = true
			deleted := New("p").convert(x, p.Source{Profile: "p"}, "ou_me", "")
			if !deleted.System || deleted.Card != nil {
				t.Fatal(deleted)
			}
		})
	}
}

func TestCardThreadWithoutReactionsPermission(t *testing.T) {
	dir := t.TempDir()
	bin, _ := filepath.Abs("testdata/lark.py")
	t.Setenv("CC_STAND_LARK_CLI_BIN", bin)
	t.Setenv("CC_STAND_FIXTURE", dir)
	if err := os.WriteFile(filepath.Join(dir, "no-reactions-scope"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	a := New("test")
	req := p.ReadRequest{Source: p.Source{Type: "group", Profile: "test", ConversationID: "oc_group"}, Threads: []string{"omt_thread"}, ThreadRoots: map[string]string{"omt_thread": "om_parent"}, From: time.Unix(0, 0), Through: time.Now()}
	var msgs []p.Message
	result, err := a.Read(t.Context(), req, func(page p.ReadPage) error { msgs = append(msgs, page.Messages...); return nil })
	if err != nil || !result.Complete || len(msgs) != 1 || msgs[0].Sender != "Metrics" || msgs[0].Card == nil || msgs[0].Card.Title != "Thread card" || msgs[0].ThreadRootID != "om_parent" {
		t.Fatal(err, result, msgs)
	}
	req.Threads = []string{"om_parent"}
	msgs = nil
	result, err = a.Read(t.Context(), req, func(page p.ReadPage) error { msgs = append(msgs, page.Messages...); return nil })
	if err != nil || !result.Complete || len(msgs) != 1 || msgs[0].ThreadID != "omt_thread" || msgs[0].ThreadRootID != "om_parent" {
		t.Fatal(err, result, msgs)
	}
}

func TestListOnlyThreadFallback(t *testing.T) {
	dir := t.TempDir()
	bin, _ := filepath.Abs("testdata/lark.py")
	t.Setenv("CC_STAND_LARK_CLI_BIN", bin)
	t.Setenv("CC_STAND_FIXTURE", dir)
	a := New("test")
	for _, flag := range []string{"no-reactions-scope", "list-only", "deny-root"} {
		if err := os.WriteFile(filepath.Join(dir, flag), nil, 0600); err != nil {
			t.Fatal(err)
		}
		if flag == "no-reactions-scope" {
			continue
		}
		var covered bool
		req := p.ReadRequest{Source: p.Source{Type: "group", Profile: "test", ConversationID: "oc_group"}, Threads: []string{"om_parent"}, From: time.Unix(0, 0), Through: time.Now()}
		result, err := a.Read(t.Context(), req, func(page p.ReadPage) error { covered = covered || !page.CoveredThrough.IsZero(); return nil })
		if flag == "deny-root" {
			if err != ErrThreadUnavailable || result.Complete || covered {
				t.Fatal(err, result)
			}
		} else if err != nil || !result.Complete || !covered {
			t.Fatal(err, result)
		}
	}
}

func TestCardLocalization(t *testing.T) {
	raw := `{
		"header":{"title":{"tag":"plain_text","i18n":{"zh_cn":"系统告警","zh_hk":"hidden","en_us":"hidden"}}},
		"elements":[
			{"tag":"div","text":{"tag":"lark_md","i18n":{"zh_cn":"  ","zh_hk":"**CPU 超过 95%**","zh_tw":"hidden"}}},
			{"tag":"text","i18n":{"zh_tw":"溫度","en_us":"hidden"}},
			{"tag":"button","text":{"i18n":{"ja_jp":"hidden","en_us":"Investigate"}},"multi_url":{"url":"lark://report","pc_url":"https://example.org/pc"}},
			{"tag":"plain_text","i18n":{"zh_cn":null,"aa":"","fr_fr":"hidden","de_de":"Bericht"}}
		]}`
	card, summary := parseCard(raw)
	if summary != "系统告警\nCPU 超过 95%\n溫度\nInvestigate\nBericht" || len(card.Blocks) != 4 || card.Blocks[0].Children[0].Kind != "markdown" || card.Blocks[2].URL != "https://example.org/pc" {
		t.Fatal(card, summary)
	}
	for _, elements := range []string{`"i18n_elements":%s`, `"schema":"2.0","body":{"i18n_elements":%s}`} {
		dict := `{"zh_cn":[],"en_us":[{"tag":"text","text":"hidden"}],"zh_tw":[
			{"tag":"table","columns":[{"name":"a","display_name":{"i18n":{"zh_cn":"指标"}}}],"rows":[{"a":"42"}]},
			{"tag":"button","text":{"tag":"plain_text","i18n":{"zh_cn":"查看"}},"behaviors":[{"type":"open_url","default_url":"http://invalid","pc_url":"https://example.org/detail","url":"https://example.org/fallback"}]}
		]}`
		raw := `{"header":{"template":"green"},"i18n_header":{"zh_cn":{},"en_us":{"title":"hidden"},"zh_hk":{"title":{"i18n":{"zh_cn":"日报"}},"subtitle":"汇总"}},` + strings.Replace(elements, "%s", dict, 1) + "}"
		card, text := parseCard(raw)
		if text != "日报\n汇总\n指标\n42\n查看" || card.Theme != "green" || len(card.Blocks) != 2 || card.Blocks[0].Kind != "table" || card.Blocks[1].URL != "https://example.org/detail" {
			t.Fatal(card, text)
		}
	}
}

func TestControlPayloadsAndDesktopLinks(t *testing.T) {
	card, summary := parseCard(`{"elements":[
		{"tag":"select_static","placeholder":{"i18n":{"zh_cn":"处理方式","en_us":"hidden"}},"value":{"action":"private"},"options":[{"text":"通过","value":"internal"}]},
		{"tag":"checker","label":"复核","value":"opaque"},
		{"tag":"button","text":"官网","multi_url":{"url":"https://example.org","pc_url":"https://example.org/pc"}},
		{"tag":"button","text":"拒绝","behaviors":[{"type":"open_url","pc_url":"https://user@example.org"}]},
		{"tag":"a","text":"详情","multi_url":{"pc_url":"javascript:alert(1)"}}
	]}`)
	if strings.Contains(summary, "private") || strings.Contains(summary, "internal") || strings.Contains(summary, "opaque") || strings.Contains(summary, "hidden") || !strings.Contains(summary, "通过") || !strings.Contains(summary, "处理方式") || !strings.Contains(summary, "复核") {
		t.Fatal(summary)
	}
	if len(card.Blocks) != 5 || card.Blocks[2].URL != "https://example.org" || card.Blocks[3].URL != "" || card.Blocks[4].URL != "" {
		t.Fatal(card)
	}
	_, summary = parseCard(`{"type":"template","data":{"template_variable":{"value":"public","label":{"i18n":{"de":"Wert","fr":"hidden"}}}}}`)
	if summary != "Wert · public" {
		t.Fatal(summary)
	}
}
