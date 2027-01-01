// Package todos 是官方待办插件：按截止时间触发 Stand，建待办、改完成状态，以及待办页的查询。
//
// 钉钉对话里的旧待办（bridge/action_plan_todo.go）是另一套实现，还没有并进来。
package todos

import (
	"context"
	_ "embed"
	"errors"
	"strconv"
	"strings"

	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/plugins/runtime"
)

//go:embed plugin.yaml
var manifest []byte

//go:embed RECIPE.md
var recipe string

func init() {
	pluginruntime.MustRegister(pluginruntime.Definition{
		Manifest: manifest,
		Recipe:   recipe,
		Order:    10,
		Triggers: triggers,
		Actions: map[string]pluginruntime.Action{
			"todo_create": {Prepare: prepareCreate, Execute: executeCreate},
			"todo_done":   {Prepare: prepareDone, Execute: executeDone},
		},
		Queries: map[string]pluginruntime.Query{"tasks": queryTasks},
	})
}

var errUnsupported = pluginruntime.DefiniteFailure(errors.New("当前平台不支持待办能力"))

func prepareCreate(params map[string]any) (pluginruntime.Prepared, error) {
	title := pluginruntime.String(params, "title")
	if title == "" {
		return pluginruntime.Prepared{}, errors.New("params.title is required")
	}
	return pluginruntime.Prepared{Params: map[string]any{
		"title": title, "due_at": pluginruntime.String(params, "due_at"), "priority": pluginruntime.Int(params, "priority", 0),
	}}, nil
}

// executeCreate 建一条分给本人的待办。
func executeCreate(ctx context.Context, env pluginruntime.Env, prepared pluginruntime.Prepared) (any, error) {
	if env.Tasks == nil {
		return nil, errUnsupported
	}
	self := env.SelfUserID
	if self == "" {
		if info, err := env.Tasks.GetSelfProfile(ctx, env.Profile); err == nil && info != nil {
			self = info.ComparableUserID()
		}
	}
	if self == "" {
		return nil, pluginruntime.DefiniteFailure(errors.New("无法解析当前钉钉账号的 userId，请先确认 DWS 登录态"))
	}
	task, err := env.Tasks.CreateTodo(ctx, env.Profile, platformapi.TodoCreateInput{
		Title:           pluginruntime.String(prepared.Params, "title"),
		ExecutorUserIDs: []string{self},
		DueAt:           pluginruntime.String(prepared.Params, "due_at"),
		Priority:        pluginruntime.Int(prepared.Params, "priority", 0),
	})
	if err != nil {
		return nil, err
	}
	return task, nil
}

func prepareDone(params map[string]any) (pluginruntime.Prepared, error) {
	id := pluginruntime.String(params, "id")
	if id == "" {
		return pluginruntime.Prepared{}, errors.New("params.id is required")
	}
	return pluginruntime.Prepared{Params: map[string]any{"id": id, "done": pluginruntime.Bool(params, "done", true)}}, nil
}

func executeDone(ctx context.Context, env pluginruntime.Env, prepared pluginruntime.Prepared) (any, error) {
	if env.Tasks == nil {
		return nil, errUnsupported
	}
	id, done := pluginruntime.String(prepared.Params, "id"), pluginruntime.Bool(prepared.Params, "done", true)
	if err := env.Tasks.SetTodoDone(ctx, env.Profile, id, done); err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "done": done}, nil
}

// queryTasks 列出待办。done 是 true 或 false 时只查那一种，空或 all 时两种各查一次再合并。
func queryTasks(ctx context.Context, env pluginruntime.Env, params map[string]any) (any, error) {
	if env.Tasks == nil {
		return nil, errUnsupported
	}
	size := 50
	if n, err := strconv.Atoi(pluginruntime.String(params, "size")); err == nil && n > 0 && n <= 100 {
		size = n
	}
	isTrue, isFalse := true, false
	tasks := []platformapi.TodoTask{}
	switch strings.ToLower(pluginruntime.String(params, "done")) {
	case "", "all":
		seen := map[string]bool{}
		for _, done := range []*bool{&isFalse, &isTrue} {
			page, err := env.Tasks.ListTodos(ctx, env.Profile, done, 1, size)
			if err != nil {
				return nil, err
			}
			for _, task := range page {
				if !seen[task.ID] {
					seen[task.ID] = true
					task.Done = *done
					tasks = append(tasks, task)
				}
			}
		}
	default:
		var done *bool
		switch strings.ToLower(pluginruntime.String(params, "done")) {
		case "true":
			done = &isTrue
		case "false":
			done = &isFalse
		}
		page, err := env.Tasks.ListTodos(ctx, env.Profile, done, 1, size)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, page...)
	}
	return map[string]any{"tasks": tasks}, nil
}
