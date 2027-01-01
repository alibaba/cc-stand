package bridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/platform/dingtalkdws"

	// 登记日历、待办与工作区，这个包里凡是用到它们的测试都靠这三行，不只是本文件。
	_ "github.com/alibaba/cc-stand/plugins/calendar"
	_ "github.com/alibaba/cc-stand/plugins/todos"
	_ "github.com/alibaba/cc-stand/plugins/workspace"
)

// fakePluginDWS 记下每次调用的参数（用 | 分隔），返回固定的日程和待办；参数里有 boom 时失败。
func fakePluginDWS(t *testing.T, calls string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dws")
	script := fmt.Sprintf(`#!/bin/sh
line=""
for arg in "$@"; do line="$line|$arg"; done
printf '%%s\n' "$line" >> %q
case "$*" in
*boom*) echo 'rejected by platform' >&2; exit 1;;
"calendar event list"*) echo '{"result":{"events":[{"id":"ev-1","summary":"评审会","start":{"dateTime":"2026-12-30T10:00:00+08:00"},"end":{"dateTime":"2026-12-30T11:00:00+08:00"}}]}}';;
"calendar event"*) echo '{"result":{"id":"ev-1"}}';;
"todo task list"*"--status true"*) echo '{"result":{"todoCards":[{"taskId":"t-2","subject":"已完成的"}]}}';;
"todo task list"*) echo '{"result":{"todoCards":[{"taskId":"t-1","subject":"未完成的"}]}}';;
"todo task create"*) echo '{"result":{"taskId":"t-1","subject":"写周报"}}';;
"todo task get"*) echo '{"result":{"taskId":"t-1","subject":"写周报","isDone":true}}';;
*) echo '{"success":true,"result":{}}';;
esac
`, calls)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// 日历和待办的动作、页面接口：状态码、返回内容和发给平台的参数，逐条和 testdata 里记的一致。
// 那份记录是在这两个插件移出 bridge 之前生成的。
func TestOfficialPluginRequests(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	f := newStandChatFixture(t, true)
	calls := filepath.Join(t.TempDir(), "calls.log")
	f.engine.platforms["dingtalkdws"] = dingtalkdws.New(map[string]any{"discover_profiles": false, "dws_bin": fakePluginDWS(t, calls)})
	f.engine.SetSelfInfo(&dingtalkdws.SelfInfo{Name: "我", UserID: "user-self"})
	pm := f.server.pluginManager()
	for id, permissions := range map[string][]string{"calendar": {"calendar.read", "calendar.write"}, "todos": {"todo.read", "todo.write"}} {
		if _, err := pm.Install(id, permissions, ""); err != nil {
			t.Fatal(err)
		}
	}

	const times = `"start":" 2026-12-30T10:00:00+08:00 ","end":"2026-12-30T11:00:00+08:00"`
	var got strings.Builder
	for _, tc := range []struct{ name, method, path, body string }{
		{"act create", "POST", "calendar/actions/event_create", `{"params":{"title":" 评审会 ",` + times + `,"location":"3 号","description":"带材料"}}`},
		{"act create online", "POST", "calendar/actions/event_create", `{"params":{"title":"评审会",` + times + `,"add_online_meeting":true}}`},
		{"act create all day", "POST", "calendar/actions/event_create", `{"params":{"title":"评审日","start":"2026-12-30","end":"2026-12-31","is_all_day":true}}`},
		{"act create without title", "POST", "calendar/actions/event_create", `{"params":{` + times + `}}`},
		{"act create bad time", "POST", "calendar/actions/event_create", `{"params":{"title":"评审会","start":"明天","end":"后天"}}`},
		{"act create fails", "POST", "calendar/actions/event_create", `{"params":{"title":"boom",` + times + `}}`},
		{"act update", "POST", "calendar/actions/event_update", `{"params":{"id":"ev-1",` + times + `}}`},
		{"act update without id", "POST", "calendar/actions/event_update", `{}`},
		{"act delete", "POST", "calendar/actions/event_delete", `{"params":{"id":"ev-1"}}`},
		{"act delete without id", "POST", "calendar/actions/event_delete", `{"params":{"id":3}}`},
		{"act unknown", "POST", "calendar/actions/event_copy", `{}`},
		{"act todo", "POST", "todos/actions/todo_create", `{"params":{"title":"写周报","due_at":"2026-12-30T10:00:00+08:00","priority":40}}`},
		{"act todo without title", "POST", "todos/actions/todo_create", `{"params":{"title":" "}}`},
		{"act done", "POST", "todos/actions/todo_done", `{"params":{"id":"t-1"}}`},
		{"act reopen", "POST", "todos/actions/todo_done", `{"params":{"id":"t-1","done":false}}`},
		{"act done without id", "POST", "todos/actions/todo_done", `{}`},

		{"page events", "GET", "calendar/events?start=2026-12-01T00:00:00Z&end=2026-12-31T00:00:00Z", ""},
		{"page events fail", "GET", "calendar/events?start=boom&end=2026-12-31T00:00:00Z", ""},
		{"page create", "POST", "calendar/events", `{"title":"评审会",` + times + `}`}, // 没选视频会议时由平台决定，和 act 不同
		{"page create offline", "POST", "calendar/events", `{"title":"评审会",` + times + `,"add_online_meeting":false}`},
		{"page create fails", "POST", "calendar/events", `{"title":"boom",` + times + `}`},
		{"page update", "PATCH", "calendar/events/ev-1", `{"title":"改名","location":"5 号"}`},
		{"page update all day", "PATCH", "calendar/events/ev-1", `{"start":"2026-12-30","end":"2026-12-31","is_all_day":true}`},
		{"page update timed", "PATCH", "calendar/events/ev-1", `{` + times + `,"is_all_day":false}`},
		{"page update fails", "PATCH", "calendar/events/boom", `{"title":"改名"}`},
		{"page delete", "DELETE", "calendar/events/ev-1", ""},
		{"page delete fails", "DELETE", "calendar/events/boom", ""},
		{"page todos", "GET", "todos?done=all&size=100", ""},
		{"page todos default", "GET", "todos", ""},
		{"page todos open", "GET", "todos?done=false&size=20", ""},
		{"page todos done", "GET", "todos?done=TRUE&size=500", ""},
		{"page todos other", "GET", "todos?done=x", ""},
		{"page todo", "POST", "todos", `{"title":" 写周报 ","priority":20}`},
		{"page todo fails", "POST", "todos", `{"title":"boom"}`},
		{"page done", "POST", "todos/t-1/done", `{"done":true}`},
		{"page reopen", "POST", "todos/t-1/done", `{}`},
		{"page done fails", "POST", "todos/boom/done", `{"done":true}`},
	} {
		_ = os.Remove(calls)
		req := httptest.NewRequest(tc.method, "/api/plugins/"+tc.path, strings.NewReader(tc.body))
		out, err := f.server.handlePluginRoute(httptest.NewRecorder(), req)
		status, text := http.StatusOK, ""
		var failed httpError
		if errors.As(err, &failed) {
			status, text = failed.status, failed.msg
		} else if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		} else {
			raw, _ := json.Marshal(out)
			text = string(raw)
		}
		log, _ := os.ReadFile(calls)
		fmt.Fprintf(&got, "### %s\n%d %s\n%s", tc.name, status, text, log)
	}

	want, err := os.ReadFile(filepath.Join("testdata", "official_plugin_requests.golden"))
	if err != nil {
		t.Fatal(err)
	}
	wantCases, gotCases := strings.Split(string(want), "### "), strings.Split(got.String(), "### ")
	if len(wantCases) != len(gotCases) {
		t.Fatalf("%d requests recorded, %d made", len(wantCases), len(gotCases))
	}
	for i := range wantCases {
		if gotCases[i] != wantCases[i] {
			t.Errorf("got  %s\nwant %s", gotCases[i], wantCases[i])
		}
	}
}

// 页面的写接口先查权限和检查点，再看请求体；没装插件时不碰平台。
func TestPluginPageChecksPermissionFirst(t *testing.T) {
	f := newStandChatFixture(t, true)
	for _, tc := range []struct{ method, path string }{
		{"GET", "todos"}, {"POST", "todos"}, {"POST", "todos/t-1/done"},
		{"GET", "calendar/events"}, {"POST", "calendar/events"}, {"PATCH", "calendar/events/ev-1"}, {"PUT", "calendar/events/ev-1"}, {"DELETE", "calendar/events/ev-1"},
	} {
		req := httptest.NewRequest(tc.method, "/api/plugins/"+tc.path, strings.NewReader("{broken"))
		_, err := f.server.handlePluginRoute(httptest.NewRecorder(), req)
		var denied httpError
		if !errors.As(err, &denied) || denied.status != http.StatusForbidden || !strings.Contains(denied.msg, "请先在插件页安装并启用") {
			t.Errorf("%s %s without the plugin: %v", tc.method, tc.path, err)
		}
	}
	if _, err := f.server.pluginManager().Install("todos", []string{"todo.read", "todo.write"}, ""); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/api/plugins/todos", strings.NewReader("{broken"))
	req.Header.Set(ProxyTurnCapabilityHeader, "turn") // Agent 不能走页面接口
	var denied httpError
	if _, err := f.server.handlePluginRoute(httptest.NewRecorder(), req); !errors.As(err, &denied) || denied.status != http.StatusForbidden {
		t.Errorf("an agent reached the page endpoint: %v", err)
	}
	req = httptest.NewRequest("POST", "/api/plugins/todos", strings.NewReader("{broken"))
	if _, err := f.server.handlePluginRoute(httptest.NewRecorder(), req); !errors.As(err, &denied) || denied.status != http.StatusBadRequest {
		t.Errorf("broken body: %v", err)
	}
}

// 插件装在磁盘上、但没有编译进程序时，页面接口要报错，不能崩溃。
func TestPluginPageWithoutImplementation(t *testing.T) {
	f := newStandChatFixture(t, true)
	if _, err := f.server.pluginManager().Install("todos", []string{"todo.read", "todo.write"}, ""); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"GET", "POST"} {
		route, id, ok := matchPluginPage(method, []string{"todos"})
		if !ok {
			t.Fatalf("%s todos has no route", method)
		}
		if route.query != "" {
			route.query = "missing"
		} else {
			route.action = "missing"
		}
		_, err := f.server.handlePluginPage(httptest.NewRequest(method, "/api/plugins/todos", strings.NewReader("{}")), route, id)
		var failed httpError
		if !errors.As(err, &failed) || failed.status != http.StatusNotImplemented {
			t.Errorf("%s: err = %v", method, err)
		}
	}
}
