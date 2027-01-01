package wechatcli

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	p "github.com/alibaba/cc-stand/platform"
)

func TestWeChatQuoteHistoryIDs(t *testing.T) {
	dir := t.TempDir()
	row := func(key, fields string) string {
		return fmt.Sprintf(`{"id":"wechatwtapi:app:%s","platform":"wechatwtapi","profile":"owner","conversation_id":"peer","sender_open_id":"peer","content":"hello","create_time_unix_milli":%d%s}`, key, time.Now().UnixMilli(), fields)
	}
	data := `{"messages":[` + row("local1", `,"newMsgId":18446744073709551614`) + "," +
		row("local2", `,"svrid":"18446744073709551613"`) + "," +
		row("local3", "") + "," + row("local4", `,"newMsgId":"broken"`) + "," +
		row("123", `,"open_message_id":"123"`) + "," +
		row("124", "") + "," + row("125", `,"svrid":"broken"`) + "," +
		row("126", `,"open_message_id":"126","raw":{"wechatQuote":"unavailable"}`) + "]}"
	if err := os.WriteFile(filepath.Join(dir, "history.json"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	var cursor localCursor
	var got []p.Message
	err := cursor.scan(t.Context(), dir, Status{AppID: "app", SelfWxid: "owner", Account: "account"}, func(rows []p.Message, initial bool) error {
		if !initial {
			t.Error("unexpected live batch")
		}
		got = append(got, rows...)
		return nil
	})
	if err != nil || len(got) != 8 || got[0].OpenMessageID != "18446744073709551614" || got[1].OpenMessageID != "18446744073709551613" ||
		got[2].Raw["wechatQuote"] != "legacy" || got[3].Raw["wechatQuote"] != "unavailable" || got[4].OpenMessageID != "123" ||
		got[4].Raw["wechatQuote"] != nil || got[5].Raw["wechatQuote"] != "legacy" ||
		got[6].Raw["wechatQuote"] != "unavailable" || got[7].Raw["wechatQuote"] != "unavailable" {
		t.Error("history lost or misclassified server IDs")
	}
}

func TestWeChatQuotePrepare(t *testing.T) {
	a := New("default")
	if !a.DeliveryFeatures().Quotes {
		t.Fatal("missing quote capability")
	}
	m := p.Message{ID: "local", OpenMessageID: "42", ConversationID: "peer", Profile: "account", SenderOpenID: "peer", Sender: "小夏", Content: "原文"}
	o := p.Outbound{Source: p.Source{ConversationID: "peer", Profile: "account"}, Quote: true, Original: m, Text: "[AI] 回复", AITag: true, DisclosureText: "[AI] ", OperationID: "op"}
	if prepared, err := a.Prepare(t.Context(), o); err != nil || prepared.Text != o.Text {
		t.Fatal("approved text changed")
	}
	for _, mutate := range []func(*p.Outbound){
		func(o *p.Outbound) { o.Text = "missing disclosure" },
		func(o *p.Outbound) { o.Original.Profile = "other" },
		func(o *p.Outbound) { o.Original.ConversationID = "other" },
		func(o *p.Outbound) { o.Original.OpenMessageID = "" },
		func(o *p.Outbound) { o.Original.OpenMessageID = "invalid" },
		func(o *p.Outbound) { o.MediaType = "image" },
		func(o *p.Outbound) { o.Thread = true },
	} {
		bad := o
		mutate(&bad)
		if _, err := a.Prepare(t.Context(), bad); err == nil {
			t.Error("unbound quote passed validation")
		}
	}
}
