package bridge

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const mcpAppTest = `{"id":"app","component":"McpApp","@catalogId":"` + uiMCPCatalog + `","title":"报名","htmlContent":"<button>选日期</button>","data":{"paths":{"name":"/info/name"}}}`

func mcpTestForm(app string) json.RawMessage {
	s := strings.Replace(publicUIFixture, `"children":["day"`, `"children":["app","day"`, 1)
	return json.RawMessage(strings.Replace(s, `"components":[`, `"components":[`+app+",", 1))
}

func TestUIMCPShare(t *testing.T) {
	f := newStandChatFixture(t, false)
	f.engine.skipProactiveProcessingForTest = true
	testUIShareStart(t, f.server, "https://forms.example.org")
	u := submitUI(t, f.server, "emit", UIEmitRequest{StandID: f.stand.ID, Summary: "报名", SubmitActions: []string{"confirm"}, Message: mcpTestForm(mcpAppTest)}, ownerOrigin, 200)
	path := "/api/ui/share?instance_id=" + u.InstanceID
	invite := uiShareConfirm(t, f.server, path)
	if !slices.Equal(invite.Paths, []string{"/days", "/fri", "/info/name"}) {
		t.Fatal("应用不能扩大发布范围")
	}
	guest := f.server.uiShare.Handler
	headers := invite.guest(strings.Repeat("a", 32))
	rec := standAPIRequest(guest, "GET", uiSharePath+"surface", "", headers)
	requireStandAPIStatus(t, rec, 200)
	view := decodeStandAPIResponse[UISurface](t, rec)
	body, err := view.createBody()
	if err != nil {
		t.Fatal(err)
	}
	app := body["components"].([]any)[1].(uiObject)
	if app["@catalogId"] != uiMCPCatalog || app["htmlContent"] != "<button>选日期</button>" || strings.Contains(rec.Body.String(), "private") {
		t.Fatal("公开视图应保留应用内容和目录，仅带已确认字段")
	}
	for _, bad := range []string{
		strings.Replace(uiGuestSubmit, `"ok"`, `"app"`, 1),
		strings.Replace(uiGuestSubmit, `"info":{`, `"info":{"note":"private",`, 1),
	} {
		requireStandAPIStatus(t, standAPIRequest(guest, "POST", uiSharePath+"action", bad, headers), 400)
	}
	requireStandAPIStatus(t, standAPIRequest(guest, "POST", uiSharePath+"action", uiGuestSubmit, headers), 200)
	rec = standAPIRequest(guest, "GET", uiSharePath+"surface", "", headers)
	requireStandAPIStatus(t, rec, 200)
	answer := decodeStandAPIResponse[UISurface](t, rec).Submission
	if answer == nil || !strings.Contains(string(answer.Messages[0]), "first-answer") || strings.Contains(rec.Body.String(), "private") {
		t.Fatal("应用表单应按提交时的公开题面和本人答案回显")
	}
	update := func(component string, version, status int) {
		t.Helper()
		submitUI(t, f.server, "emit", UIEmitRequest{InstanceID: u.InstanceID, Version: version, Message: json.RawMessage(`{"version":"1.0","updateComponents":{"components":[` + component + `]}}`)}, ownerOrigin, status)
	}
	replace := strings.Replace(mcpAppTest, "选日期", "新页面", 1)
	update(replace, 1, 409)
	update(`{"id":"app","component":"Text","text":"移除应用"}`, 1, 409)
	update(`{"id":"label","component":"Text","text":"提交报名"}`, 1, 200)
	submitUI(t, f.server, "emit", UIEmitRequest{InstanceID: u.InstanceID, Version: 2, Message: json.RawMessage(`{"version":"1.0","updateDataModel":{"path":"/info/name","value":"王"}}`)}, ownerOrigin, 200)
	requireStandAPIStatus(t, standAPIRequest(f.server.Handler(), "DELETE", path, "", ownerOrigin), 200)
	update(replace, 3, 200)
	requireStandAPIStatus(t, standAPIRequest(f.server.uiShare.Handler, "GET", uiSharePath+"surface", "", invite.guest("")), 410)
}

func TestUIMCPPublicPaths(t *testing.T) {
	for _, path := range []string{"/internal", "/password", "/fri", "/info", "/info/note", "/missing"} {
		app := strings.Replace(mcpAppTest, "/info/name", path, 1)
		if _, _, err := publicUI(&UISurface{Messages: []json.RawMessage{mcpTestForm(app)}}); err == nil {
			t.Errorf("不能绑定未公开或只读的 %s", path)
		}
	}
}

func TestUIMCPRejectInvalidPublication(t *testing.T) {
	f := newStandChatFixture(t, false)
	for _, extra := range []string{
		`"allowedTools":["hidden"]`, `"allowedFunctions":{"openUrl":{}}`, `"permissions":{"camera":true}`,
		`"csp":{"connectDomains":["https://*.example.com"]}`, `"csp":{"resourceDomains":["https://demo.example.org/asset"]}`,
		`"csp":{"connectDomains":["http://localhost:14321"],"resourceDomains":["https://other.example"]}`,
		`"csp":{"frameDomains":["https://demo.example.org"]}`, `"csp":{"connectDomains":["https://user:pwd@demo.example.org"]}`,
		`"data":{"paths":{"name":"/"}}`, `"data":{"paths":{"modelContext":"/info/name"}}`, `"data":{"paths":{"x":"/info/name","y":"/info/name"}}`,
	} {
		t.Run(extra, func(t *testing.T) {
			app := strings.Replace(mcpAppTest, `"data":{"paths":{"name":"/info/name"}}`, extra, 1)
			submitUI(t, f.server, "emit", UIEmitRequest{StandID: f.stand.ID, Summary: "应用", Message: mcpTestForm(app)}, ownerOrigin, 400)
		})
	}
	for _, app := range []string{strings.Replace(mcpAppTest, uiMCPCatalog, "cc-stand", 1), strings.Replace(mcpAppTest, `"<button>选日期</button>"`, `{"@path":"/internal"}`, 1)} {
		submitUI(t, f.server, "emit", UIEmitRequest{StandID: f.stand.ID, Summary: "应用", Message: mcpTestForm(app)}, ownerOrigin, 400)
	}
}

func TestUIMCPLocalOrigin(t *testing.T) {
	f := newStandChatFixture(t, false)
	testUIShareStart(t, f.server, "https://forms.example.org")
	raw := json.RawMessage(`{"version":"1.0","createSurface":{"catalogId":"` + uiMCPCatalog + `","surfaceId":"app","components":[{"id":"root","component":"McpApp","htmlContent":"` + strings.Repeat("x", 300<<10) + `","csp":{"connectDomains":["http://127.0.0.1:14321"],"resourceDomains":["http://127.0.0.1:14321"]}}]}}`)
	u := submitUI(t, f.server, "emit", UIEmitRequest{StandID: f.stand.ID, Summary: "本机应用", Message: raw}, ownerOrigin, 200)
	path := "/api/ui/share?instance_id=" + u.InstanceID
	requireStandAPIStatus(t, standAPIRequest(f.server.Handler(), "GET", path, "", ownerOrigin), 400)
	requireStandAPIStatus(t, standAPIRequest(f.server.Handler(), "POST", path, `{"version":1,"public_paths":[]}`, ownerOrigin), 400)
	update := json.RawMessage(`{"version":"1.0","updateComponents":{"components":[{"id":"second","component":"McpApp","htmlContent":"app","csp":{"connectDomains":["https://other.example"]}}]}}`)
	submitUI(t, f.server, "emit", UIEmitRequest{InstanceID: u.InstanceID, Version: 1, Message: update}, ownerOrigin, 400)
}
