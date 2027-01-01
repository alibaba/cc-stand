package larkcli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	p "github.com/alibaba/cc-stand/platform"
)

func TestStrictMoney(t *testing.T) {
	for _, tc := range []struct {
		form string
		want int64
	}{
		{`[{"name":"金额","value":"1,280.00 RMB"}]`, 128000},
		{`[{"type":"amount","value":1280,"ext":{"currency":"CNY"}}]`, 128000},
		{`[{"name":"款项","value":"1,280.09","option":{"currency":"RMB"}}]`, 128009},
		{`[{"name":"金额","value":"200 CNY","ext":{"currency":"USD"}}]`, 0},
		{`[{"type":"amount","value":200,"ext":{"currency":"CNY","hidden":8200}}]`, 0},
		{`[{"type":"amount","value":"200 CNY"},{"name":"明细","option":{"cost":8200}}]`, 0},
		{`[{"type":"amount","value":200,"option":"{\"currency\":\"CNY\",\"extra\":[8200]}"}]`, 0},
		{`[{"type":"amount","value":200,"option":"{\"currency\":\"CNY\"}"}]`, 20000},
		{`[{"type":"amount","value":"1,23.00 RMB"}]`, 0},
		{`[{"name":"金额","value":"0 CNY"}]`, 0},
		{`[{"name":"金额","value":"200"}]`, 0},
		{`[{"type":"formula","value":"8200 CNY"},{"type":"amount","value":"200 CNY"}]`, 0},
		{`[{"children":[{"value":"10000 CNY"}]},{"type":"amount","value":"1 RMB"}]`, 0},
		{`[{"type":"fieldList","value":"x"},{"type":"amount","value":"200 CNY"}]`, 0},
		{`[{"name":"明细","value":[8000]},{"type":"amount","value":"200 CNY"}]`, 0},
		{`[{"name":"说明","value":{"x":1}},{"type":"amount","value":"200 CNY"}]`, 0},
	} {
		var a p.Approval
		readForm(&a, json.RawMessage(tc.form))
		if a.Cents != tc.want {
			t.Errorf("%s: %d", tc.form, a.Cents)
		}
	}
	for _, label := range strings.Split("金额|合计|总计|总额|汇总|款项|费用|实报|税额|借款|amount|total|sum|fee|cost", "|") {
		var a p.Approval
		readForm(&a, json.RawMessage(`[{"name":"`+label+`","value":"?"},{"type":"amount","value":"200 CNY"}]`))
		if a.Cents != 0 {
			t.Fatal(label)
		}
	}
}
func TestActorsAndThreadRoots(t *testing.T) {
	dir := t.TempDir()
	bin, _ := filepath.Abs("testdata/lark.py")
	t.Setenv("CC_STAND_FIXTURE", dir)
	t.Setenv("CC_STAND_LARK_CLI_BIN", bin)
	if err := os.WriteFile(filepath.Join(dir, "events"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	a := New("test")
	list, e := a.Conversations(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	var msgs []p.Message
	read := func(i int, from time.Time) {
		_, err := a.Read(t.Context(), p.ReadRequest{Source: list[i].Source, From: from, ThreadFrom: map[string]time.Time{"omt_thread": from}, Through: time.Unix(1700003600, 0)}, func(page p.ReadPage) error { msgs = append(msgs, page.Messages...); return nil })
		if err != nil {
			t.Fatal(err)
		}
	}
	read(0, time.Unix(0, 0))
	if len(msgs) != 4 || !msgs[1].System || msgs[1].SenderOpenID != "" || msgs[2].System || !msgs[2].IsBot || msgs[2].SenderUserID != "app:cli_app" || msgs[2].SenderOpenID != "" {
		t.Fatal(msgs)
	}
	msgs = nil
	read(1, time.Unix(0, 0))
	read(1, time.Unix(0, 0))
	if len(msgs) != 2 || msgs[0].Avatar != "https://example.org/taylor" || msgs[0].Sender != "Taylor" || msgs[0].Content != "<@ou_mention>" || msgs[0].MentionNames["ou_mention"] != "Pat" {
		t.Fatal(msgs)
	}
	msgs = nil
	read(0, time.Unix(1700003500, 0))
	log, _ := os.ReadFile(filepath.Join(dir, "lark.log"))
	if strings.Count(string(log), "+chat-members-list") != 1 || !strings.Contains(string(log), "1699917200") || len(msgs) != 1 || msgs[0].ThreadID != "omt_thread" {
		t.Fatal(string(log), msgs)
	}
}
