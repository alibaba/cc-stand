package calendar

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/plugins/runtime"
)

func TestSourceAnswersAllWatchesWithOneQuery(t *testing.T) {
	now := time.Date(2026, 12, 18, 17, 10, 0, 0, time.FixedZone("CST", 8*3600))
	event := func(id, title string, start, end time.Duration) platformapi.CalendarEvent {
		return platformapi.CalendarEvent{ID: id, Title: title, Start: now.Add(start).Format(time.RFC3339), End: now.Add(end).Format(time.RFC3339)}
	}
	queries := 0
	source := &triggerSource{list: func(_ context.Context, start, _ string) ([]platformapi.CalendarEvent, error) {
		queries++
		// 「结束后 240 分钟」加上补触发时间和日程时长都要查得到。
		if from, err := time.Parse(time.RFC3339, start); err != nil || now.Sub(from) < 10*time.Hour {
			t.Errorf("query starts at %s, too late for the longest delay", start)
		}
		allDay := event("all-day", "评审日", 10*time.Minute, time.Hour)
		allDay.IsAllDay = true
		return []platformapi.CalendarEvent{
			event("soon", "产品评审", 20*time.Minute, time.Hour),
			event("later", "技术评审", 50*time.Minute, 2*time.Hour),
			event("coffee", "咖啡", 10*time.Minute, time.Hour),
			event("started", "进行中的评审", -time.Minute, time.Hour),
			event("ended", "上午评审", -2*time.Hour, -10*time.Minute),
			event("ended-long-ago", "昨天的评审", -8*time.Hour, -6*time.Hour),
			allDay,
		}, nil
	}}
	old := now.Add(-48 * time.Hour)
	hits, err := source.Check(context.Background(), now, []pluginruntime.TriggerWatch{
		{CCID: "before", TriggerID: "before_event", CreatedAt: old, Params: map[string]any{"lead_minutes": 30, "title_keywords": []any{"评审"}}},
		{CCID: "new", TriggerID: "before_event", CreatedAt: now, Params: map[string]any{"lead_minutes": float64(60)}},
		{CCID: "after", TriggerID: "after_event", CreatedAt: old},
		{CCID: "after-new", TriggerID: "after_event", CreatedAt: now.Add(-time.Minute)}, // CC 建立前就结束的不算
		{CCID: "after-late", TriggerID: "after_event", CreatedAt: old, Params: map[string]any{"delay_minutes": 240}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range hits {
		got = append(got, h.CCID+"/"+h.EntityID)
		if _, err := time.Parse(time.RFC3339, h.Occurrence); err != nil || !strings.Contains(h.Context, h.Title) {
			t.Fatalf("hit = %+v", h)
		}
	}
	slices.Sort(got)
	want := []string{"after-late/ended-long-ago", "after/ended", "before/soon", "new/coffee", "new/later", "new/soon"}
	if !slices.Equal(got, want) {
		t.Fatalf("hits = %v, want %v", got, want)
	}
	if queries != 1 {
		t.Fatalf("queried the calendar %d times, want 1", queries)
	}
}

// 平台配置会热更新：来源每次检查都要取当前的平台，不能一直用启动时那个。
func TestSourceFollowsThePlatform(t *testing.T) {
	var env pluginruntime.Env
	source := triggers(func(context.Context) pluginruntime.Env { return env })["before_event"]
	if _, err := source.Check(context.Background(), time.Now(), nil); err == nil {
		t.Fatal("checked without a calendar")
	}
	calls := 0
	env.Calendar = countingCalendar{calls: &calls}
	if _, err := source.Check(context.Background(), time.Now(), nil); err != nil || calls != 1 {
		t.Fatalf("err = %v, calls = %d", err, calls)
	}
}

type countingCalendar struct {
	platformapi.Calendar
	calls *int
}

func (c countingCalendar) ListCalendarEvents(context.Context, string, string, string, int) ([]platformapi.CalendarEvent, error) {
	*c.calls++
	return nil, nil
}

type recordingCalendar struct {
	platformapi.Calendar
	created platformapi.CalendarEventCreateInput
	updated platformapi.CalendarEventUpdateInput
}

func (c *recordingCalendar) CreateCalendarEvent(_ context.Context, _ string, in platformapi.CalendarEventCreateInput) (platformapi.CalendarEvent, error) {
	c.created = in
	return platformapi.CalendarEvent{}, nil
}

func (c *recordingCalendar) UpdateCalendarEvent(_ context.Context, _, _ string, in platformapi.CalendarEventUpdateInput) (platformapi.CalendarEvent, error) {
	c.updated = in
	return platformapi.CalendarEvent{}, nil
}

// Prepare 的结果存成 JSON 再读回来，执行的内容不变；没写和写成 false 也要分得开。
func TestPreparedSurvivesJSON(t *testing.T) {
	roundTrip := func(p pluginruntime.Prepared, err error) pluginruntime.Prepared {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		var out pluginruntime.Prepared
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	calendar := &recordingCalendar{}
	env := pluginruntime.Env{Calendar: calendar}
	base := func(extra map[string]any) map[string]any {
		params := map[string]any{"id": "ev-1", "title": "评审会", "start": "2026-12-30", "end": "2026-12-31"}
		for k, v := range extra {
			params[k] = v
		}
		return params
	}
	yes, no := true, false
	for name, tc := range map[string]struct {
		extra  map[string]any
		online *bool // 建日程时的视频会议
		allDay *bool // 改日程时的全天
	}{
		"nothing given":        {nil, &no, nil},
		"platform decides":     {map[string]any{"add_online_meeting": nil}, nil, nil},
		"online and all day":   {map[string]any{"add_online_meeting": true, "is_all_day": true}, &yes, &yes},
		"offline, not all day": {map[string]any{"add_online_meeting": false, "is_all_day": false}, &no, &no},
	} {
		if _, err := executeCreate(context.Background(), env, roundTrip(prepareCreate(base(tc.extra)))); err != nil {
			t.Fatal(err)
		}
		if _, err := executeUpdate(context.Background(), env, roundTrip(prepareUpdate(base(tc.extra)))); err != nil {
			t.Fatal(err)
		}
		if got := calendar.created; !sameBool(got.AddOnlineMeeting, tc.online) || got.Title != "评审会" || got.IsAllDay != (tc.allDay != nil && *tc.allDay) {
			t.Errorf("%s: created %+v", name, got)
		}
		if got := calendar.updated; !sameBool(got.IsAllDay, tc.allDay) || got.Start != "2026-12-30" {
			t.Errorf("%s: updated %+v", name, got)
		}
	}
}

func sameBool(a, b *bool) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}
