package dingtalkdws

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
)

type CalendarEventCreateInput = platformapi.CalendarEventCreateInput
type CalendarEventUpdateInput = platformapi.CalendarEventUpdateInput
type CalendarEvent = platformapi.CalendarEvent

var _ platformapi.Calendar = (*Adapter)(nil)

func (a *Adapter) ListCalendarEvents(ctx context.Context, profile, start, end string, limit int) ([]CalendarEvent, error) {
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	args := []string{"calendar", "event", "list", "--limit", strconv.Itoa(limit)}
	if s := strings.TrimSpace(start); s != "" {
		args = append(args, "--start", s)
	}
	if e := strings.TrimSpace(end); e != "" {
		args = append(args, "--end", e)
	}
	args = append(args, "--format", "json")
	out, err := a.withProfile(profile).run(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("dingtalkdws: list calendar events: %w", redactTodoError(err, profile, start, end))
	}
	events, err := parseCalendarEventListEnvelope(out, profile)
	if err != nil {
		return nil, fmt.Errorf("dingtalkdws: list calendar events: %w", err)
	}
	return events, nil
}

func (a *Adapter) CreateCalendarEvent(ctx context.Context, profile string, in CalendarEventCreateInput) (CalendarEvent, error) {
	title := strings.TrimSpace(in.Title)
	start := strings.TrimSpace(in.Start)
	end := strings.TrimSpace(in.End)
	if title == "" {
		return CalendarEvent{}, definiteTodoWriteError(fmt.Errorf("dingtalkdws: create calendar event: title is required"))
	}
	if start == "" || end == "" {
		return CalendarEvent{}, definiteTodoWriteError(fmt.Errorf("dingtalkdws: create calendar event: start and end are required"))
	}
	if in.IsAllDay {
		if _, err := time.Parse("2006-01-02", start); err != nil {
			return CalendarEvent{}, definiteTodoWriteError(fmt.Errorf("dingtalkdws: create calendar event: all-day start must be yyyy-MM-dd"))
		}
		if _, err := time.Parse("2006-01-02", end); err != nil {
			return CalendarEvent{}, definiteTodoWriteError(fmt.Errorf("dingtalkdws: create calendar event: all-day end must be yyyy-MM-dd"))
		}
	} else {
		if _, err := time.Parse(time.RFC3339, start); err != nil {
			return CalendarEvent{}, definiteTodoWriteError(fmt.Errorf("dingtalkdws: create calendar event: start must be RFC3339"))
		}
		if _, err := time.Parse(time.RFC3339, end); err != nil {
			return CalendarEvent{}, definiteTodoWriteError(fmt.Errorf("dingtalkdws: create calendar event: end must be RFC3339"))
		}
	}
	args := []string{
		"calendar", "event", "create",
		"--title", title,
		"--start", start,
		"--end", end,
	}
	if in.IsAllDay {
		args = append(args, "--is-all-day")
	}
	if loc := strings.TrimSpace(in.Location); loc != "" {
		args = append(args, "--location", loc)
	}
	if desc := strings.TrimSpace(in.Description); desc != "" {
		args = append(args, "--description", desc)
	}
	if in.AddOnlineMeeting != nil && !*in.AddOnlineMeeting {
		args = append(args, "--add-online-meeting=false")
	}
	args = append(args, "--format", "json")
	out, err := a.withProfile(profile).runWriteCommand(ctx, args...)
	if err != nil {
		return CalendarEvent{}, fmt.Errorf("dingtalkdws: create calendar event: %w", classifyTodoWriteError(ctx, err, title, start, end, in.Location, in.Description))
	}
	event, err := parseCalendarEventEnvelope(out, profile)
	if err != nil {
		return CalendarEvent{}, fmt.Errorf("dingtalkdws: create calendar event: %w", err)
	}
	if event.Title == "" {
		event.Title = title
	}
	if event.Start == "" {
		event.Start = start
	}
	if event.End == "" {
		event.End = end
	}
	return event, nil
}

func (a *Adapter) UpdateCalendarEvent(ctx context.Context, profile, eventID string, in CalendarEventUpdateInput) (CalendarEvent, error) {
	id := strings.TrimSpace(eventID)
	if id == "" {
		return CalendarEvent{}, definiteTodoWriteError(fmt.Errorf("dingtalkdws: update calendar event: event id is required"))
	}
	args := []string{"calendar", "event", "update", "--id", id}
	title := strings.TrimSpace(in.Title)
	start := strings.TrimSpace(in.Start)
	end := strings.TrimSpace(in.End)
	if title != "" {
		args = append(args, "--title", title)
	}
	if in.IsAllDay != nil {
		if start == "" || end == "" {
			return CalendarEvent{}, definiteTodoWriteError(fmt.Errorf("dingtalkdws: update calendar event: start and end are required when is_all_day is set"))
		}
		if *in.IsAllDay {
			if _, err := time.Parse("2006-01-02", start); err != nil {
				return CalendarEvent{}, definiteTodoWriteError(fmt.Errorf("dingtalkdws: update calendar event: all-day start must be yyyy-MM-dd"))
			}
			if _, err := time.Parse("2006-01-02", end); err != nil {
				return CalendarEvent{}, definiteTodoWriteError(fmt.Errorf("dingtalkdws: update calendar event: all-day end must be yyyy-MM-dd"))
			}
			args = append(args, "--is-all-day")
		} else {
			if _, err := time.Parse(time.RFC3339, start); err != nil {
				return CalendarEvent{}, definiteTodoWriteError(fmt.Errorf("dingtalkdws: update calendar event: start must be RFC3339"))
			}
			if _, err := time.Parse(time.RFC3339, end); err != nil {
				return CalendarEvent{}, definiteTodoWriteError(fmt.Errorf("dingtalkdws: update calendar event: end must be RFC3339"))
			}
			args = append(args, "--is-all-day=false")
		}
		args = append(args, "--start", start, "--end", end)
	} else {
		if start != "" {
			if _, err := time.Parse(time.RFC3339, start); err != nil {
				return CalendarEvent{}, definiteTodoWriteError(fmt.Errorf("dingtalkdws: update calendar event: start must be RFC3339"))
			}
			args = append(args, "--start", start)
		}
		if end != "" {
			if _, err := time.Parse(time.RFC3339, end); err != nil {
				return CalendarEvent{}, definiteTodoWriteError(fmt.Errorf("dingtalkdws: update calendar event: end must be RFC3339"))
			}
			args = append(args, "--end", end)
		}
	}
	if loc := strings.TrimSpace(in.Location); loc != "" {
		args = append(args, "--location", loc)
	}
	if desc := strings.TrimSpace(in.Description); desc != "" {
		args = append(args, "--desc", desc)
	}
	args = append(args, "--format", "json")
	out, err := a.withProfile(profile).runWriteCommand(ctx, args...)
	if err != nil {
		return CalendarEvent{}, fmt.Errorf("dingtalkdws: update calendar event: %w", classifyTodoWriteError(ctx, err, id, title, start, end, in.Location, in.Description))
	}
	event, err := parseCalendarEventEnvelope(out, profile)
	if err != nil {
		return CalendarEvent{}, fmt.Errorf("dingtalkdws: update calendar event: %w", err)
	}
	if event.ID == "" {
		event.ID = id
	}
	if event.Title == "" && title != "" {
		event.Title = title
	}
	if event.Start == "" && start != "" {
		event.Start = start
	}
	if event.End == "" && end != "" {
		event.End = end
	}
	return event, nil
}

func (a *Adapter) DeleteCalendarEvent(ctx context.Context, profile, eventID string) error {
	id := strings.TrimSpace(eventID)
	if id == "" {
		return definiteTodoWriteError(fmt.Errorf("dingtalkdws: delete calendar event: event id is required"))
	}
	_, err := a.withProfile(profile).runWriteCommand(ctx,
		"calendar", "event", "delete",
		"--id", id,
		"--format", "json",
	)
	if err != nil {
		return fmt.Errorf("dingtalkdws: delete calendar event: %w", classifyTodoWriteError(ctx, err, profile, id))
	}
	return nil
}

func parseCalendarEventListEnvelope(data []byte, profile string) ([]CalendarEvent, error) {
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("decode JSON response: %w", err)
	}
	container := firstAny(root, "result", "data")
	var rawList []any
	switch v := container.(type) {
	case []any:
		rawList = v
	case map[string]any:
		if items, ok := firstAny(v, "events", "items", "list").([]any); ok {
			rawList = items
		}
	default:
		if items, ok := firstAny(root, "events", "items").([]any); ok {
			rawList = items
		}
	}
	events := make([]CalendarEvent, 0, len(rawList))
	for _, raw := range rawList {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		ev := calendarEventFromMap(m, profile)
		if ev.ID != "" || ev.Title != "" {
			events = append(events, ev)
		}
	}
	return events, nil
}

func parseCalendarEventEnvelope(data []byte, profile string) (CalendarEvent, error) {
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return CalendarEvent{}, fmt.Errorf("decode JSON response: %w", err)
	}
	value := firstAny(root, "result", "data", "event")
	if value == nil {
		value = root
	}
	if envelope, ok := value.(map[string]any); ok {
		if nested := firstAny(envelope, "event", "detail"); nested != nil {
			value = nested
		}
	}
	m, ok := value.(map[string]any)
	if !ok {
		return CalendarEvent{}, fmt.Errorf("unexpected calendar event payload")
	}
	return calendarEventFromMap(m, profile), nil
}

func calendarEventFromMap(m map[string]any, profile string) CalendarEvent {
	ev := CalendarEvent{
		ID:          strings.TrimSpace(firstStringField(m, "id", "eventId")),
		Title:       strings.TrimSpace(firstStringField(m, "summary", "title")),
		Description: strings.TrimSpace(firstStringField(m, "description")),
		Status:      strings.TrimSpace(firstStringField(m, "status")),
		Profile:     strings.TrimSpace(profile),
	}
	if allDay, ok := m["isAllDay"].(bool); ok {
		ev.IsAllDay = allDay
	}
	ev.Start = parseCalendarTimeField(m["start"])
	ev.End = parseCalendarTimeField(m["end"])
	switch loc := m["location"].(type) {
	case string:
		ev.Location = strings.TrimSpace(loc)
	case map[string]any:
		ev.Location = strings.TrimSpace(firstStringField(loc, "displayName", "name", "address"))
	}
	if meeting, ok := m["onlineMeetingInfo"].(map[string]any); ok {
		ev.OnlineMeetingURL = strings.TrimSpace(firstStringField(meeting, "url"))
	}
	if org, ok := m["organizer"].(map[string]any); ok {
		ev.Organizer = strings.TrimSpace(firstStringField(org, "displayName", "name"))
	}
	if attendees, ok := m["attendees"].([]any); ok {
		ev.AttendeeCount = len(attendees)
	}
	return ev
}

func parseCalendarTimeField(raw any) string {
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		if dt := strings.TrimSpace(firstStringField(v, "dateTime", "date")); dt != "" {
			return dt
		}
	}
	return ""
}

func firstStringField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
