package dingtalkdws

import (
	"testing"
)

func TestParseCalendarEventListEnvelope(t *testing.T) {
	raw := []byte(`{
		"success": true,
		"result": {
			"events": [
				{
					"id": "evt_1",
					"summary": "北极星对焦会",
					"start": {"dateTime": "2026-12-18T17:30:00+08:00", "timeZone": "Asia/Shanghai"},
					"end": {"dateTime": "2026-12-18T18:30:00+08:00", "timeZone": "Asia/Shanghai"},
					"isAllDay": false,
					"location": "会议室A",
					"status": "confirmed",
					"onlineMeetingInfo": {"url": "https://meeting.example/123"},
					"organizer": {"displayName": "世纪"},
					"attendees": [{"id": "u1"}, {"id": "u2"}]
				}
			],
			"hasMore": false
		}
	}`)
	events, err := parseCalendarEventListEnvelope(raw, "primary")
	if err != nil {
		t.Fatalf("parseCalendarEventListEnvelope error: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("len(events) = %d, want 1", len(events))
	}
	ev := events[0]
	if ev.ID != "evt_1" || ev.Title != "北极星对焦会" || ev.Start != "2026-12-18T17:30:00+08:00" || ev.Location != "会议室A" || ev.OnlineMeetingURL != "https://meeting.example/123" || ev.Organizer != "世纪" || ev.AttendeeCount != 2 {
		t.Fatalf("unexpected parsed event: %+v", ev)
	}
}

func TestParseTodoListEnvelopeTodoCards(t *testing.T) {
	raw := []byte(`{
		"result": {
			"todoCards": [
				{"taskId": "t1", "subject": "未完成待办", "priority": 20, "finalStatusStage": 0, "dueTime": 1797600000000},
				{"taskId": "t2", "subject": "已完成待办", "priority": 30, "finalStatusStage": 2, "dueTime": null}
			]
		}
	}`)
	tasks, err := parseTodoListEnvelope(raw, "")
	if err != nil {
		t.Fatalf("parseTodoListEnvelope error: %v", err)
	}
	if len(tasks) != 2 {
		t.Fatalf("len(tasks) = %d, want 2", len(tasks))
	}
	if tasks[0].ID != "t1" || tasks[0].Done || tasks[0].Priority != 20 || tasks[0].DueAt == "" {
		t.Fatalf("unexpected first task: %+v", tasks[0])
	}
	if tasks[1].ID != "t2" || !tasks[1].Done || tasks[1].Priority != 30 {
		t.Fatalf("unexpected second task: %+v", tasks[1])
	}
}
