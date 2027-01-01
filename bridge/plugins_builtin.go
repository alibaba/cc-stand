package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/plugins/runtime"
	"gopkg.in/yaml.v3"
)

// 编译进程序的插件（plugins/ 下的各个包）由入口导入后登记，这里按 id 查找和调用，不认识具体是哪个插件。
// 例外是文件末尾的页面路由表：日历页、待办页的接口地址早于这套契约。

// errPluginActionRejected 表示参数没通过插件自己的检查，动作没有执行。
type errPluginActionRejected struct{ error }

func (e errPluginActionRejected) Unwrap() error { return e.error }

// errPluginActionUnknown 表示写动作可能已到达外部平台但结果不明，调用方不得自动重试。
type errPluginActionUnknown struct{ error }

func (e errPluginActionUnknown) Unwrap() error { return e.error }

// errPluginActionUnsupported 表示程序里没有这个动作或查询的实现，例如第三方插件的动作。
var errPluginActionUnsupported = errors.New("plugin action has no executor")

// builtinPluginCatalog 按登记的先后返回内置插件的清单。
func builtinPluginCatalog() []PluginManifest {
	var out []PluginManifest
	for _, def := range pluginruntime.DefaultRegistry.List() {
		var manifest PluginManifest
		if err := yaml.Unmarshal(def.Manifest, &manifest); err != nil {
			panic(fmt.Sprintf("built-in plugin %q: %v", def.ID(), err)) // 清单随程序编译，写错了测试就会发现
		}
		out = append(out, manifest)
	}
	return out
}

func builtinPluginRecipe(id string) string {
	def, _ := pluginruntime.DefaultRegistry.Lookup(id)
	return def.Recipe
}

// pluginEnv 选定插件这一次用的平台和账号；留出 (platform, profile) 扩展点，未指定时默认 dingtalkdws 与默认账号（见 #94）。
func (e *Engine) pluginEnv(ctx context.Context, platformName, profile string) pluginruntime.Env {
	platformName = strings.TrimSpace(platformName)
	if platformName == "" {
		platformName = "dingtalkdws"
	}
	profile = strings.TrimSpace(profile)
	env := pluginruntime.Env{
		Profile:  profile,
		Tasks:    capabilityForContext[platformapi.Tasks](ctx, e, platformName),
		Calendar: capabilityForContext[platformapi.Calendar](ctx, e, platformName),
	}
	if self := e.selfInfoForProfile(env.Profile); self != nil {
		env.SelfUserID = self.ComparableUserID()
	}
	return env
}

// runPluginAction 执行内置插件的一个动作。授权、CC 边界和发送策略由调用方先查过。
func (e *Engine) runPluginAction(ctx context.Context, pluginID, actionID string, params map[string]any, declaredParams ...PluginActionParam) (any, error) {
	def, _ := pluginruntime.DefaultRegistry.Lookup(pluginID)
	action, ok := def.Actions[actionID]
	if !ok {
		return nil, errPluginActionUnsupported
	}
	if err := validatePluginActionParams(declaredParams, params); err != nil {
		return nil, errPluginActionRejected{err}
	}
	prepared, err := action.Prepare(params)
	if err != nil {
		return nil, errPluginActionRejected{err}
	}
	out, err := action.Execute(ctx, e.pluginEnv(ctx, "", ""), prepared)
	if err != nil {
		if platformapi.IsUnknownMutation(err) {
			return nil, errPluginActionUnknown{err}
		}
		return nil, err
	}
	return out, nil
}

// queryPlugin 执行内置插件的一个页面查询。
func (e *Engine) queryPlugin(ctx context.Context, pluginID, name string, params map[string]any) (any, error) {
	def, _ := pluginruntime.DefaultRegistry.Lookup(pluginID)
	query, ok := def.Queries[name]
	if !ok {
		return nil, errPluginActionUnsupported
	}
	return query(ctx, e.pluginEnv(ctx, "", ""), params)
}

// ───────────────────────────── 插件页面的接口 ─────────────────────────────

// pluginPageRoute 把页面接口的一个地址对应到插件的查询或动作。
type pluginPageRoute struct {
	method, path string // path 里的 {id} 匹配任意一段
	plugin       string
	permission   string
	query        string // 只读查询；和 action 二选一
	action       string // 写动作
	op           checkpoint.Operation
	failure      int // 失败时的状态码
	params       func(r *http.Request, id string) (map[string]any, error)
}

var pluginPageRoutes = []pluginPageRoute{
	{
		method: http.MethodGet, path: "todos", plugin: "todos", permission: "todo.read", query: "tasks", failure: http.StatusBadGateway,
		params: func(r *http.Request, _ string) (map[string]any, error) {
			q := r.URL.Query()
			return map[string]any{"done": q.Get("done"), "size": q.Get("size")}, nil
		},
	},
	{
		method: http.MethodPost, path: "todos", plugin: "todos", permission: "todo.write", action: "todo_create",
		op: checkpoint.OpPluginTodoWrite, failure: http.StatusBadRequest,
		params: func(r *http.Request, _ string) (map[string]any, error) {
			var in struct {
				Title    string `json:"title"`
				DueAt    string `json:"due_at"`
				Priority int    `json:"priority"`
			}
			err := json.NewDecoder(r.Body).Decode(&in)
			return map[string]any{"title": in.Title, "due_at": in.DueAt, "priority": in.Priority}, err
		},
	},
	{
		method: http.MethodPost, path: "todos/{id}/done", plugin: "todos", permission: "todo.write", action: "todo_done",
		op: checkpoint.OpPluginTodoWrite, failure: http.StatusBadGateway,
		params: func(r *http.Request, id string) (map[string]any, error) {
			var in struct {
				Done bool `json:"done"`
			}
			err := json.NewDecoder(r.Body).Decode(&in)
			return map[string]any{"id": id, "done": in.Done}, err
		},
	},
	{
		method: http.MethodGet, path: "calendar/events", plugin: "calendar", permission: "calendar.read", query: "events", failure: http.StatusBadGateway,
		params: func(r *http.Request, _ string) (map[string]any, error) {
			q := r.URL.Query()
			return map[string]any{"start": q.Get("start"), "end": q.Get("end")}, nil
		},
	},
	{
		method: http.MethodPost, path: "calendar/events", plugin: "calendar", permission: "calendar.write", action: "event_create",
		op: checkpoint.OpPluginCalendarWrite, failure: http.StatusBadRequest,
		params: func(r *http.Request, _ string) (map[string]any, error) {
			var in struct {
				Title            string `json:"title"`
				Start            string `json:"start"`
				End              string `json:"end"`
				IsAllDay         bool   `json:"is_all_day"`
				Location         string `json:"location"`
				Description      string `json:"description"`
				AddOnlineMeeting *bool  `json:"add_online_meeting"`
			}
			err := json.NewDecoder(r.Body).Decode(&in)
			params := map[string]any{
				"title": in.Title, "start": in.Start, "end": in.End, "is_all_day": in.IsAllDay,
				"location": in.Location, "description": in.Description, "add_online_meeting": nil, // 没选时由平台决定
			}
			if in.AddOnlineMeeting != nil {
				params["add_online_meeting"] = *in.AddOnlineMeeting
			}
			return params, err
		},
	},
	{method: http.MethodPatch, path: "calendar/events/{id}", plugin: "calendar", permission: "calendar.write", action: "event_update", op: checkpoint.OpPluginCalendarWrite, failure: http.StatusBadRequest, params: calendarUpdateParams},
	{method: http.MethodPut, path: "calendar/events/{id}", plugin: "calendar", permission: "calendar.write", action: "event_update", op: checkpoint.OpPluginCalendarWrite, failure: http.StatusBadRequest, params: calendarUpdateParams},
	{
		method: http.MethodDelete, path: "calendar/events/{id}", plugin: "calendar", permission: "calendar.write", action: "event_delete",
		op: checkpoint.OpPluginCalendarWrite, failure: http.StatusBadGateway,
		params: func(_ *http.Request, id string) (map[string]any, error) { return map[string]any{"id": id}, nil },
	},
}

func calendarUpdateParams(r *http.Request, id string) (map[string]any, error) {
	var in struct {
		Title       string `json:"title"`
		Start       string `json:"start"`
		End         string `json:"end"`
		IsAllDay    *bool  `json:"is_all_day"`
		Location    string `json:"location"`
		Description string `json:"description"`
	}
	err := json.NewDecoder(r.Body).Decode(&in)
	params := map[string]any{"id": id, "title": in.Title, "start": in.Start, "end": in.End, "location": in.Location, "description": in.Description}
	if in.IsAllDay != nil {
		params["is_all_day"] = *in.IsAllDay
	}
	return params, err
}

// matchPluginPage 找到页面接口对应的条目，并取出地址里的 {id}。
func matchPluginPage(method string, parts []string) (route pluginPageRoute, id string, ok bool) {
	for _, route := range pluginPageRoutes {
		id := ""
		same := slices.EqualFunc(strings.Split(route.path, "/"), parts, func(want, got string) bool {
			if want == "{id}" {
				id = got
				return true
			}
			return want == got
		})
		if same && route.method == method {
			return route, id, true
		}
	}
	return pluginPageRoute{}, "", false
}

func (s *Server) handlePluginPage(r *http.Request, route pluginPageRoute, id string) (any, error) {
	if err := s.requirePluginPermission(route.plugin, route.permission); err != nil {
		return nil, err
	}
	if route.action != "" {
		if err := s.checkManagement(r, route.op); err != nil {
			return nil, err
		}
	}
	params, err := route.params(r, id)
	if err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "invalid JSON body"}
	}
	var out any
	if route.query != "" {
		out, err = s.engine.queryPlugin(r.Context(), route.plugin, route.query, params)
	} else {
		out, err = s.engine.runPluginAction(r.Context(), route.plugin, route.action, params)
	}
	if errors.Is(err, errPluginActionUnsupported) {
		return nil, httpError{status: http.StatusNotImplemented, msg: fmt.Sprintf("当前程序没有内置「%s」插件", route.plugin)}
	}
	var unknown errPluginActionUnknown
	if errors.As(err, &unknown) {
		return nil, pluginActionUnknownError(route.plugin+":"+route.action, err)
	}
	if err != nil {
		return nil, httpError{status: route.failure, msg: err.Error()}
	}
	if fields, ok := out.(map[string]any); ok && route.action != "" {
		fields["ok"] = true
	}
	return out, nil
}
