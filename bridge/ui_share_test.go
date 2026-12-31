package bridge

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
)

const uiTestShareRequest = `{"version":1,"public_paths":["/days","/fri","/info/name"]}`

func uiSharedForm(t *testing.T, f *standChatFixture) (string, string) {
	t.Helper()
	f.engine.skipProactiveProcessingForTest = true
	u := submitUI(t, f.server, "emit", UIEmitRequest{StandID: f.stand.ID, Summary: "排期", SubmitActions: []string{"confirm"}, Message: json.RawMessage(publicUIFixture)}, ownerOrigin, 200)
	return u.InstanceID, "/api/ui/share?instance_id=" + u.InstanceID
}

func testUIShareStart(t *testing.T, s *Server, publicURL string) {
	t.Helper()
	t.Setenv("CC_STAND_WEB_DIST", "")
	s.SetWebFS(fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("owner")}, "a2ui.html": &fstest.MapFile{Data: []byte("guest")}})
	if err := s.StartUIShare("127.0.0.1:0", publicURL); err != nil {
		t.Fatal(err)
	}
}

func TestUIShareDisabledAndIsolated(t *testing.T) {
	f := newStandChatFixture(t, false)
	_, path := uiSharedForm(t, f)
	owner := f.server.Handler()
	off := standAPIRequest(owner, "GET", path, "", ownerOrigin)
	requireStandAPIStatus(t, off, 200)
	if !strings.Contains(off.Body.String(), `"enabled":false`) {
		t.Fatal("未设置分享监听时应关闭")
	}
	draft := standAPIRequest(owner, "GET", path+"&draft=1", "", ownerOrigin)
	requireStandAPIStatus(t, draft, 200)
	if draft.Body.String() != off.Body.String() {
		t.Fatal("分享未开启时不应生成候选邀请")
	}
	requireStandAPIStatus(t, standAPIRequest(owner, "POST", path, uiTestShareRequest, ownerOrigin), 409)
	testUIShareStart(t, f.server, "https://forms.example.org")
	guest := f.server.uiShare.Handler
	for _, route := range []string{"/", "/index.html", "/api/config", "/api/status", "/api/ui/share", "/api/ui/action", "/assets/app.js"} {
		requireStandAPIStatus(t, standAPIRequest(guest, "GET", route, "", nil), 404)
	}
	page := standAPIRequest(guest, "GET", "/cc-stand/a2ui/", "", nil)
	requireStandAPIStatus(t, page, 200)
	if page.Body.String() != "guest" || page.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("引导页错误")
	}
	for _, headers := range []map[string]string{{"Origin": "https://other.example.org"}, {ProxyTurnCapabilityHeader: "stale"}} {
		requireStandAPIStatus(t, standAPIRequest(owner, http.MethodPost, path, uiTestShareRequest, headers), 403)
	}
}

type uiShareView struct {
	Enabled  bool      `json:"enabled"`
	URL      string    `json:"url"`
	DraftURL string    `json:"draft_url"`
	GuestID  string    `json:"guest_id"`
	Version  int       `json:"version"`
	Paths    []string  `json:"public_paths"`
	Preview  UISurface `json:"preview"`
}

func uiShareConfirm(t *testing.T, s *Server, path string) uiShareView {
	t.Helper()
	rec := standAPIRequest(s.Handler(), "POST", path, uiTestShareRequest, ownerOrigin)
	requireStandAPIStatus(t, rec, 200)
	view := decodeStandAPIResponse[uiShareView](t, rec)
	if !view.Enabled || view.GuestID == "" || !strings.HasPrefix(view.URL, s.uiShareURL+uiSharePath+"#") || len(strings.Split(view.URL, "#")[1]) != 32 || strings.Contains(rec.Body.String(), "private") {
		t.Fatal("分享预览、邀请或公开字段不符合约定")
	}
	return view
}

func (v uiShareView) guest(person string) map[string]string {
	_, token, _ := strings.Cut(v.URL, "#")
	return map[string]string{"Authorization": "Bearer " + token, "X-CC-Participant": person, "Origin": "http://127.0.0.1:12345"}
}

func TestUIShareDraftOnlyBecomesActiveAfterConfirmation(t *testing.T) {
	f := newStandChatFixture(t, false)
	_, path := uiSharedForm(t, f)
	testUIShareStart(t, f.server, "https://forms.example.org/")
	owner, guest := f.server.Handler(), f.server.uiShare.Handler
	preview := func(query string) uiShareView {
		t.Helper()
		rec := standAPIRequest(owner, "GET", path+query, "", ownerOrigin)
		requireStandAPIStatus(t, rec, 200)
		return decodeStandAPIResponse[uiShareView](t, rec)
	}
	draft := preview("&draft=1")
	prefix := "https://forms.example.org" + uiSharePath + "#"
	if !draft.Enabled || !strings.HasPrefix(draft.DraftURL, prefix) || len(draft.DraftURL) != len(prefix)+32 || draft.URL != "" || draft.GuestID != "" {
		t.Fatal("预览应仅返回完整的候选链接")
	}
	if preview("").DraftURL != "" || preview("&draft=1").DraftURL != draft.DraftURL {
		t.Fatal("常规读取暴露了候选链接或重复预览改变了链接")
	}
	headers := (uiShareView{URL: draft.DraftURL}).guest(strings.Repeat("a", 32))
	requireStandAPIStatus(t, standAPIRequest(guest, "GET", uiSharePath+"surface", "", headers), 410)
	requireStandAPIStatus(t, standAPIRequest(guest, "POST", uiSharePath+"action", uiGuestSubmit, headers), 410)
	requireStandAPIStatus(t, standAPIRequest(owner, "POST", path, `{"version":1,"public_paths":[]}`, ownerOrigin), 409)
	forged := strings.Replace(uiTestShareRequest, "{", `{"token":"custom",`, 1)
	requireStandAPIStatus(t, standAPIRequest(owner, "POST", path, forged, ownerOrigin), 400)
	var count int
	if err := f.store.db.db.QueryRow("SELECT count(*) FROM console_ui_invitations").Scan(&count); err != nil || count != 0 {
		t.Fatalf("确认前写入了邀请 %d %v", count, err)
	}
	issued := uiShareConfirm(t, f.server, path)
	if issued.URL != draft.DraftURL || issued.DraftURL != "" {
		t.Fatal("签发的邀请与预览不一致")
	}
	if active := preview("&draft=1"); active.URL != issued.URL || active.GuestID != issued.GuestID || active.DraftURL != "" {
		t.Fatal("已签发时没有复用原邀请")
	}
	requireStandAPIStatus(t, standAPIRequest(guest, "GET", uiSharePath+"surface", "", headers), 200)
	requireStandAPIStatus(t, standAPIRequest(owner, "DELETE", path, "", ownerOrigin), 200)
	requireStandAPIStatus(t, standAPIRequest(guest, "GET", uiSharePath+"surface", "", headers), 410)
	next := preview("&draft=1")
	if next.DraftURL == "" || next.DraftURL == draft.DraftURL {
		t.Fatal("重新预览沿用了已撤销的邀请")
	}
	requireStandAPIStatus(t, standAPIRequest(owner, "DELETE", path, "", ownerOrigin), 200)
	if preview("&draft=1").DraftURL == next.DraftURL {
		t.Fatal("撤销没有清理未确认的链接")
	}
}

const uiGuestSubmit = `{"operation_id":"same","version":1,"message":{"version":"1.0","action":{"name":"confirm","sourceComponentId":"ok","surfaceId":"schedule","context":{"private":"secret"}}},"data_model":{"days":["fri"],"info":{"name":"first-answer"}}}`

func TestUIShareParticipantAnswersAndOwnerIsolation(t *testing.T) {
	f := newStandChatFixture(t, false)
	id, path := uiSharedForm(t, f)
	testUIShareStart(t, f.server, "https://forms.example.org")
	owner, guest := f.server.Handler(), f.server.uiShare.Handler
	for _, body := range []string{`{"version":2,"public_paths":[]}`, `{"version":1,"public_paths":["/days"]}`, `{"version":1,"public_paths":["/info/name","/days","/fri","/internal"]}`} {
		requireStandAPIStatus(t, standAPIRequest(owner, "POST", path, body, ownerOrigin), 409)
	}
	invite := uiShareConfirm(t, f.server, path)
	if second := uiShareConfirm(t, f.server, path); second.URL != invite.URL || second.GuestID != invite.GuestID {
		t.Fatal("相同预览未复用邀请")
	}
	one, two := invite.guest(strings.Repeat("a", 32)), invite.guest(strings.Repeat("b", 32))
	get := func(headers map[string]string, query string) string {
		t.Helper()
		res := standAPIRequest(guest, "GET", uiSharePath+"surface"+query, "", headers)
		requireStandAPIStatus(t, res, 200)
		txt := res.Body.String()
		for _, forbidden := range []string{"private", "stand_id", "chat_session", "subscription_id", "cc_id", "item_id", "password", "pending_agent_calls", "context", "unused"} {
			if strings.Contains(txt, forbidden) {
				t.Fatalf("来客视图泄露 %s", forbidden)
			}
		}
		return txt
	}
	if text := get(invite.guest(""), ""); !strings.Contains(text, "周五") || !strings.Contains(text, invite.GuestID) {
		t.Fatal("首屏缺少题目或邀请标识")
	}
	for _, bad := range []map[string]string{nil, {"Authorization": "Bearer invalid"}} {
		requireStandAPIStatus(t, standAPIRequest(guest, "GET", uiSharePath+"surface", "", bad), 410)
	}
	post := func(headers map[string]string, body string, status int) {
		t.Helper()
		got := standAPIRequest(guest, "POST", uiSharePath+"action", body, headers)
		requireStandAPIStatus(t, got, status)
		if status == 200 && strings.TrimSpace(got.Body.String()) != `{"accepted":true}` {
			t.Fatal("来客回执带内部字段")
		}
	}
	post(invite.guest(""), uiGuestSubmit, 400)
	post(invite.guest("short"), uiGuestSubmit, 400)
	for _, invalid := range []string{
		strings.Replace(uiGuestSubmit, `"fri"`, `"sun"`, 1),
		strings.Replace(uiGuestSubmit, `"days":`, `"internal":42,"days":`, 1),
		strings.Replace(uiGuestSubmit, `"name":"confirm"`, `"name":"other"`, 1),
		strings.Replace(uiGuestSubmit, `"ok"`, `"label"`, 1),
		strings.Replace(uiGuestSubmit, `"operation_id"`, `"instance_id":"other","operation_id"`, 1),
		strings.Replace(uiGuestSubmit, `"operation_id"`, `"approved":true,"operation_id"`, 1),
		strings.Replace(uiGuestSubmit, `"action":`, `"error":`, 1),
	} {
		post(one, invalid, 400)
	}
	if len(f.store.ListInbox()) != 0 {
		t.Fatal("非法交互创建了轮次")
	}
	post(one, uiGuestSubmit, 200)
	post(one, uiGuestSubmit, 200)
	post(one, strings.Replace(uiGuestSubmit, `"same"`, `"second"`, 1), 409)
	if text := get(one, "?version=1"); !strings.Contains(text, "first-answer") || !strings.Contains(text, "submission") {
		t.Fatal("版本未变时遗漏来客自己的答卷")
	}
	if text := get(two, "?version=1"); strings.TrimSpace(text) != `{"unchanged":true}` {
		t.Fatal("另一名来客看到了答卷")
	}
	post(two, strings.NewReplacer("first-answer", "second-answer", "fri", "sat").Replace(uiGuestSubmit), 200)
	if text := get(two, ""); !strings.Contains(text, "second-answer") || strings.Contains(text, "first-answer") {
		t.Fatal("答卷串人")
	}
	local, err := f.engine.uiView(id, "owner")
	if err != nil || local.Submission != nil || local.Version != 1 || strings.Contains(string(local.Messages[0]), "answer") {
		t.Fatal("来客提交修改了本人的答卷或公共题面")
	}
	items := f.store.ListInbox()
	if len(items) != 2 {
		t.Fatalf("来客提交轮次 %d", len(items))
	}
	for _, i := range items {
		if i.UIActor != "guest:"+invite.GuestID || i.UIInstanceID != id || !i.ControlOnly || i.ConsoleOrigin || i.Instructions[0].OwnerAuthored ||
			strings.Contains(i.Instructions[0].Content, "secret") || strings.Contains(i.Instructions[0].Content, one["X-CC-Participant"]) {
			t.Fatal("来客输入未限制到当前邀请和实例")
		}
	}
	update := UIEmitRequest{InstanceID: id, Version: 1, Summary: "改期", Message: json.RawMessage(`{"version":"1.0","updateComponents":{"components":[{"id":"name","component":"TextField","value":{"@path":"/internal"}}]}}`)}
	submitUI(t, f.server, "emit", update, ownerOrigin, 409)
	update.Message = json.RawMessage(`{"version":"1.0","updateDataModel":{"path":"/fri","value":"周五晚间"}}`)
	submitUI(t, f.server, "emit", update, ownerOrigin, 200)
	if text := get(one, "?version=2"); !strings.Contains(text, "周五晚间") || !strings.Contains(text, `"label":"周五"`) || !strings.Contains(text, "first-answer") {
		t.Fatal("新题面覆盖了旧答卷")
	}
	post(one, uiGuestSubmit, 200)
	post(invite.guest(strings.Repeat("c", 32)), uiGuestSubmit, 409)
	if len(f.store.ListInbox()) != 2 {
		t.Fatal("改题后旧提交重复派发")
	}
}

func TestUIShareRestartRevokeAndReissue(t *testing.T) {
	f := newStandChatFixture(t, false)
	id, path := uiSharedForm(t, f)
	testUIShareStart(t, f.server, "https://forms.example.org/")
	first := uiShareConfirm(t, f.server, path)
	actor := first.guest(strings.Repeat("a", 32))
	got := standAPIRequest(f.server.uiShare.Handler, "POST", uiSharePath+"action", uiGuestSubmit, actor)
	requireStandAPIStatus(t, got, 200)
	f.restart(t, false)
	testUIShareStart(t, f.server, "https://new.example.org")
	reopened := uiShareConfirm(t, f.server, path)
	if reopened.GuestID != first.GuestID || reopened.URL != strings.Replace(first.URL, "forms.example.org", "new.example.org", 1) {
		t.Fatal("换网关后持久邀请丢失")
	}
	rec := standAPIRequest(f.server.uiShare.Handler, "GET", uiSharePath+"surface?version=1", "", actor)
	requireStandAPIStatus(t, rec, 200)
	if !strings.Contains(rec.Body.String(), "first-answer") {
		t.Fatal("重启后遗漏答卷")
	}
	f.restart(t, false)
	disabled := standAPIRequest(f.server.Handler(), "GET", path, "", ownerOrigin)
	requireStandAPIStatus(t, disabled, 200)
	view := decodeStandAPIResponse[uiShareView](t, disabled)
	if view.Enabled || view.URL != "" || view.GuestID != first.GuestID {
		t.Fatal("关闭分享服务后无法撤销旧邀请")
	}
	requireStandAPIStatus(t, standAPIRequest(f.server.Handler(), "DELETE", path, "", ownerOrigin), 200)
	testUIShareStart(t, f.server, "")
	next := uiShareConfirm(t, f.server, path)
	if next.GuestID == first.GuestID || next.URL == first.URL {
		t.Fatal("换发邀请后仍使用原标识")
	}
	guest := f.server.uiShare.Handler
	requireStandAPIStatus(t, standAPIRequest(guest, "GET", uiSharePath+"surface", "", actor), 410)
	requireStandAPIStatus(t, standAPIRequest(guest, "POST", uiSharePath+"action", uiGuestSubmit, actor), 410)
	newActor := next.guest(strings.Repeat("a", 32))
	if rec := standAPIRequest(guest, "GET", uiSharePath+"surface", "", newActor); rec.Code != 200 || strings.Contains(rec.Body.String(), "first-answer") {
		t.Fatal("新邀请继承了旧答卷")
	}
	submitUI(t, f.server, "emit", UIEmitRequest{InstanceID: id, Version: 1, Message: json.RawMessage(`{"version":"1.0","deleteSurface":{}}`)}, ownerOrigin, 200)
	requireStandAPIStatus(t, standAPIRequest(guest, "GET", uiSharePath+"surface", "", newActor), 410)
	var count int
	if err := f.store.db.db.QueryRow("SELECT (SELECT count(*) FROM console_ui_invitations)+(SELECT count(*) FROM console_ui_submissions)").Scan(&count); err != nil || count != 0 {
		t.Fatalf("删除实例未清理邀请和答卷 %d %v", count, err)
	}
}

func TestUIShareGateway(t *testing.T) {
	f := newStandChatFixture(t, false)
	_, path := uiSharedForm(t, f)
	// 用本机临时 TLS 反向代理保留原始路径、查询和请求头。
	gateway := httptest.NewUnstartedServer(nil)
	gatewayURL := "https://" + gateway.Listener.Addr().String()
	testUIShareStart(t, f.server, gatewayURL)
	target, err := url.Parse("http://" + f.server.uiShare.Addr)
	if err != nil {
		t.Fatal(err)
	}
	gateway.Config.Handler = httputil.NewSingleHostReverseProxy(target)
	gateway.StartTLS()
	defer gateway.Close()
	invite := uiShareConfirm(t, f.server, path)
	if !strings.HasPrefix(invite.URL, gateway.URL+uiSharePath+"#") {
		t.Fatal("邀请未使用指定网关")
	}
	headers := invite.guest(strings.Repeat("d", 32))
	check := func(method, route, body string, status int) string {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), method, gateway.URL+route, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		resp, err := gateway.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status {
			t.Fatalf("%s %s got %d %v", method, route, resp.StatusCode, err)
		}
		if method == "OPTIONS" && (resp.Header.Get("Access-Control-Allow-Origin") != headers["Origin"] || resp.Header.Get("Access-Control-Allow-Credentials") != "" || resp.Header.Get("Access-Control-Allow-Methods") != "POST" || !strings.Contains(resp.Header.Get("Access-Control-Allow-Headers"), "X-CC-Participant")) {
			t.Fatal("跨域预检不完整")
		}
		return string(raw)
	}
	if check("GET", uiSharePath, "", 200) != "guest" {
		t.Fatal("引导页不可达")
	}
	check("GET", "/api/status", "", 404)
	headers["Access-Control-Request-Method"] = "POST"
	check("OPTIONS", uiSharePath+"action", "", 204)
	delete(headers, "Access-Control-Request-Method")
	if body := check("GET", uiSharePath+"surface?version=1", "", 200); !strings.Contains(body, "unchanged") {
		t.Fatal("网关丢失了版本参数")
	}
	for _, origin := range []string{"null", "https://other.example.org", "https://example.org@localhost", "http://localhost.example.org"} {
		headers["Origin"] = origin
		check("GET", uiSharePath+"surface", "", 403)
	}
	headers["Origin"] = "http://localhost:12345"
	check("POST", uiSharePath+"action", uiGuestSubmit, 200)
	if body := check("GET", uiSharePath+"surface?version=1", "", 200); !strings.Contains(body, "first-answer") {
		t.Fatal("网关未返回当前来客答卷")
	}
}

func TestUIShareAddress(t *testing.T) {
	addr := &net.TCPAddr{IP: net.ParseIP("192.168.1.20"), Port: 8431}
	if base, err := uiShareBaseURL(addr, ""); err != nil || base != "http://192.168.1.20:8431" {
		t.Fatal("直连地址错误")
	}
	if _, err := uiShareBaseURL(&net.TCPAddr{IP: net.IPv4zero, Port: 8431}, ""); err == nil {
		t.Fatal("不得自动猜测访问地址")
	}
	for _, raw := range []string{"file:///tmp/site", "https://user@forms.example.org", "https://forms.example.org/a", "http://host?x", "http://host#fragment"} {
		if _, err := uiShareBaseURL(addr, raw); err == nil {
			t.Errorf("接受了非源地址 %q", raw)
		}
	}
}

type uiRequestBody struct {
	io.Reader
	onRead func()
}

func (r *uiRequestBody) Read(p []byte) (int, error) {
	if r.onRead != nil {
		r.onRead()
		r.onRead = nil
	}
	return r.Reader.Read(p)
}

func TestUIShareRevokeDuringRequest(t *testing.T) {
	f := newStandChatFixture(t, false)
	_, path := uiSharedForm(t, f)
	testUIShareStart(t, f.server, "")
	guest := f.server.uiShare.Handler
	for _, retry := range []bool{false, true} {
		invite := uiShareConfirm(t, f.server, path)
		headers := invite.guest(strings.Repeat("a", 32))
		if retry {
			requireStandAPIStatus(t, standAPIRequest(guest, "POST", uiSharePath+"action", uiGuestSubmit, headers), 200)
		}
		input := &uiRequestBody{Reader: strings.NewReader(uiGuestSubmit), onRead: func() {
			requireStandAPIStatus(t, standAPIRequest(f.server.Handler(), "DELETE", path, "", ownerOrigin), 200)
		}}
		r := httptest.NewRequest("POST", uiSharePath+"action", input)
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		guest.ServeHTTP(rec, r)
		requireStandAPIStatus(t, rec, 410)
	}
	if len(f.store.ListInbox()) != 1 {
		t.Fatal("撤销后仍然受理了新操作")
	}
}

func TestUIShareOrdinaryClickPreservesPrivateModel(t *testing.T) {
	f := newStandChatFixture(t, false)
	f.engine.skipProactiveProcessingForTest = true
	u := submitUI(t, f.server, "emit", UIEmitRequest{StandID: f.stand.ID, Summary: "排期", Message: json.RawMessage(publicUIFixture)}, ownerOrigin, 200)
	testUIShareStart(t, f.server, "")
	invite := uiShareConfirm(t, f.server, "/api/ui/share?instance_id="+u.InstanceID)
	h := invite.guest("")
	for range 2 {
		requireStandAPIStatus(t, standAPIRequest(f.server.uiShare.Handler, "POST", uiSharePath+"action", uiGuestSubmit, h), 200)
	}
	local, err := f.engine.uiInstance(u.InstanceID)
	if err != nil || local.Version != 2 || !strings.Contains(string(local.Messages[0]), "private") || strings.Contains(string(local.Messages[0]), "first-answer") {
		t.Fatal("来客点击改写了本机数据")
	}
	items := f.store.ListInbox()
	if len(items) != 1 || !items[0].ControlOnly || !strings.Contains(items[0].Instructions[0].Content, "first-answer") {
		t.Fatal("来客点击没有恰好派发一次")
	}
}
