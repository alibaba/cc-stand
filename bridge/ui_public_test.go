package bridge

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const publicUIFixture = `{"version":"1.0","metadata":{"debug":"private"},"createSurface":{
	"surfaceId":"schedule","catalogId":"cc-stand","sendDataModel":true,
	"dataModel":{"days":[],"info":{"name":"Alex","note":"private"},"internal":"private","fri":"周五","password":"private"},
	"components":[
		{"id":"root","component":"Column","children":["day","name","password","ok"]},
		{"id":"day","component":"ChoicePicker","label":"时间","variant":"mutuallyExclusive","value":{"@path":"/days"},
			"options":[{"label":{"@path":"/fri"},"value":"fri","extra":"private"},{"label":"周六","value":"sat"}]},
		{"id":"name","component":"TextField","label":"称呼","value":{"@path":"/info/name"}},
		{"id":"password","component":"TextField","variant":"obscured","value":{"@path":"/password"}},
		{"id":"ok","component":"Button","child":"label","action":{"event":{"name":"confirm","context":{"note":"private"}}}},
		{"id":"label","component":"Text","text":"报名"},
		{"id":"unused","component":"Text","text":"private"}
	]
}}`

func TestPublicUIPreview(t *testing.T) {
	local := &UISurface{InstanceID: "S1", SurfaceID: "schedule", Version: 2, Summary: "选日期",
		StandID: "private", CCID: "private", SubscriptionID: "private", ChatSession: "private", ItemID: "private",
		SubmitActions: []string{"confirm"}, Messages: []json.RawMessage{json.RawMessage(publicUIFixture), json.RawMessage(`{"callRendererFunction":"private"}`)}}
	shown, paths, err := publicUI(local)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(paths, []string{"/days", "/fri", "/info/name"}) || shown.InstanceID != "S1" || shown.Version != 2 || shown.Summary != "选日期" ||
		len(shown.Messages) != 1 || !slices.Equal(shown.SubmitActions, local.SubmitActions) {
		t.Fatalf("预览和题面不一致 %v %+v", paths, shown)
	}
	raw, err := json.Marshal(shown)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"private", "password", "context", "unused", "callRendererFunction"} {
		if strings.Contains(string(raw), private) {
			t.Fatalf("包含非公开信息 %s", private)
		}
	}
	body, _ := shown.createBody()
	if !hasUIAction(body, "ok", "confirm") || !strings.Contains(string(raw), "周五") ||
		!reflect.DeepEqual(body["dataModel"], uiObject{"days": []any{}, "info": uiObject{"name": "Alex"}}) {
		t.Fatalf("丢失公开题面或默认值 %s", raw)
	}
	for _, model := range []string{`{"days":["sat"],"info":{"name":"B"}}`, `{"days":[]}`} {
		if err := validatePublicUIInput(shown, json.RawMessage(model)); err != nil {
			t.Errorf("合法提交 %s: %v", model, err)
		}
	}
	for _, model := range []string{`{"days":["wed"]}`, `{"days":"fri"}`, `{"days":["fri","sat"]}`, `{"fri":"另一个日期"}`,
		`{"info":{"name":true}}`, `{"info":{"name":"A","note":"x"}}`, `{"password":"x"}`, `{"days":[{}]}`} {
		if validatePublicUIInput(shown, json.RawMessage(model)) == nil {
			t.Errorf("允许未公开字段或非法值 %s", model)
		}
	}
}

func TestPublicUIUnsupportedBindings(t *testing.T) {
	for _, replacement := range [][2]string{
		{`"/days"`, `"/"`}, {`"/info/name"`, `"/info"`}, {`"/info/name"`, `"/password"`},
		{`"text":"报名"`, `"text":{"@call":"askStand"}`}, {`"child":"label"`, `"child":"missing"`}, {`"child":"label"`, `"child":"root"`},
	} {
		message := strings.Replace(publicUIFixture, replacement[0], replacement[1], 1)
		if _, _, err := publicUI(&UISurface{Messages: []json.RawMessage{json.RawMessage(message)}}); err == nil {
			t.Errorf("不应发布 %v", replacement)
		}
	}
}

func TestPublicUIFieldTypes(t *testing.T) {
	raw := json.RawMessage(`{"version":"1.0","createSurface":{"catalogId":"cc-stand","surfaceId":"survey","sendDataModel":true,
		"components":[
			{"id":"root","component":"Tabs","tabs":[{"title":"选择","child":"group"}]},
			{"id":"group","component":"Column","children":["slot","meal","count","secret","progress"]},
			{"id":"slot","component":"DateTimeInput","enableDate":true,"value":{"path":"/slot"}},
			{"id":"meal","component":"CheckBox","label":"订餐","value":{"@path":"/meal"}},
			{"id":"count","component":"Slider","min":1,"max":5,"value":{"@path":"/count"}},
			{"id":"secret","component":"Text","@accessibility":{"hidden":true},"text":"private"},
			{"id":"progress","component":"Progress","label":"进度","value":{"@path":"/percent"}}
		],"dataModel":{"slot":"2027-01-01","meal":false,"count":3,"percent":50}}}`)
	shown, paths, err := publicUI(&UISurface{SurfaceID: "survey", Messages: []json.RawMessage{raw}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(shown.Messages[0]), "private") || !slices.Equal(paths, []string{"/count", "/meal", "/percent", "/slot"}) {
		t.Fatalf("来客可见字段错误 %v %s", paths, shown.Messages[0])
	}
	if err := validatePublicUIInput(shown, json.RawMessage(`{"count":4,"meal":true,"slot":"2027-01-02"}`)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`{"count":7}`, `{"meal":"true"}`, `{"percent":100}`} {
		if validatePublicUIInput(shown, json.RawMessage(bad)) == nil {
			t.Errorf("非法输入 %s", bad)
		}
	}
}
