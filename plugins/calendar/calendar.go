// Package calendar 是官方日历插件：按日程触发 Stand，建、改、删日程，以及日历页的查询。
package calendar

import (
	"context"
	_ "embed"
	"errors"
	"time"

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
		Order:    20,
		Triggers: triggers,
		Actions: map[string]pluginruntime.Action{
			"event_create": {Prepare: prepareCreate, Execute: executeCreate},
			"event_update": {Prepare: prepareUpdate, Execute: executeUpdate},
			"event_delete": {Prepare: prepareDelete, Execute: executeDelete},
		},
		Queries: map[string]pluginruntime.Query{"events": queryEvents},
	})
}

var errUnsupported = pluginruntime.DefiniteFailure(errors.New("当前平台不支持日历能力"))

func prepareCreate(params map[string]any) (pluginruntime.Prepared, error) {
	out := map[string]any{
		"title": pluginruntime.String(params, "title"), "start": pluginruntime.String(params, "start"), "end": pluginruntime.String(params, "end"),
		"is_all_day": pluginruntime.Bool(params, "is_all_day", false),
		"location":   pluginruntime.String(params, "location"), "description": pluginruntime.String(params, "description"),
	}
	if out["title"] == "" || out["start"] == "" || out["end"] == "" {
		return pluginruntime.Prepared{}, errors.New("params.title, params.start and params.end are required")
	}
	// 没写时不加视频会议；明确写成 null 时由平台决定，日历页没选时是这样传的。
	if v, given := params["add_online_meeting"]; !given || v != nil {
		out["add_online_meeting"] = pluginruntime.Bool(params, "add_online_meeting", false)
	}
	return pluginruntime.Prepared{Params: out}, nil
}

func executeCreate(ctx context.Context, env pluginruntime.Env, prepared pluginruntime.Prepared) (any, error) {
	if env.Calendar == nil {
		return nil, errUnsupported
	}
	p := prepared.Params
	return result(env.Calendar.CreateCalendarEvent(ctx, env.Profile, platformapi.CalendarEventCreateInput{
		Title:            pluginruntime.String(p, "title"),
		Start:            pluginruntime.String(p, "start"),
		End:              pluginruntime.String(p, "end"),
		IsAllDay:         pluginruntime.Bool(p, "is_all_day", false),
		Location:         pluginruntime.String(p, "location"),
		Description:      pluginruntime.String(p, "description"),
		AddOnlineMeeting: optionalBool(p, "add_online_meeting"),
	}))
}

func prepareUpdate(params map[string]any) (pluginruntime.Prepared, error) {
	prepared, err := prepareDelete(params)
	if err != nil {
		return prepared, err
	}
	for _, key := range []string{"title", "start", "end", "location", "description"} {
		prepared.Params[key] = pluginruntime.String(params, key)
	}
	if allDay := optionalBool(params, "is_all_day"); allDay != nil {
		prepared.Params["is_all_day"] = *allDay
	}
	return prepared, nil
}

func executeUpdate(ctx context.Context, env pluginruntime.Env, prepared pluginruntime.Prepared) (any, error) {
	if env.Calendar == nil {
		return nil, errUnsupported
	}
	p := prepared.Params
	return result(env.Calendar.UpdateCalendarEvent(ctx, env.Profile, pluginruntime.String(p, "id"), platformapi.CalendarEventUpdateInput{
		Title:       pluginruntime.String(p, "title"),
		Start:       pluginruntime.String(p, "start"),
		End:         pluginruntime.String(p, "end"),
		IsAllDay:    optionalBool(p, "is_all_day"),
		Location:    pluginruntime.String(p, "location"),
		Description: pluginruntime.String(p, "description"),
	}))
}

func prepareDelete(params map[string]any) (pluginruntime.Prepared, error) {
	id := pluginruntime.String(params, "id")
	if id == "" {
		return pluginruntime.Prepared{}, errors.New("params.id is required")
	}
	return pluginruntime.Prepared{Params: map[string]any{"id": id}}, nil
}

func executeDelete(ctx context.Context, env pluginruntime.Env, prepared pluginruntime.Prepared) (any, error) {
	if env.Calendar == nil {
		return nil, errUnsupported
	}
	id := pluginruntime.String(prepared.Params, "id")
	if err := env.Calendar.DeleteCalendarEvent(ctx, env.Profile, id); err != nil {
		return nil, err
	}
	return map[string]any{"id": id}, nil
}

// queryEvents 列出一段时间里的日程，没写起止时间时是这个月。
func queryEvents(ctx context.Context, env pluginruntime.Env, params map[string]any) (any, error) {
	if env.Calendar == nil {
		return nil, errUnsupported
	}
	start, end := pluginruntime.String(params, "start"), pluginruntime.String(params, "end")
	now := time.Now()
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	if start == "" {
		start = monthStart.Format(time.RFC3339)
	}
	if end == "" {
		end = monthStart.AddDate(0, 1, 0).Add(-time.Second).Format(time.RFC3339)
	}
	events, err := env.Calendar.ListCalendarEvents(ctx, env.Profile, start, end, 100)
	if err != nil {
		return nil, err
	}
	if events == nil {
		events = []platformapi.CalendarEvent{}
	}
	return map[string]any{"events": events, "start": start, "end": end}, nil
}

func result(event platformapi.CalendarEvent, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	return event, nil
}

// optionalBool 区分「没写」和 false。
func optionalBool(params map[string]any, key string) *bool {
	if v, ok := params[key].(bool); ok {
		return &v
	}
	return nil
}
