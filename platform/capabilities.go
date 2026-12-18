package platform

import "context"

type Tasks interface {
	SearchPeopleProfile(ctx context.Context, profile, query string, limit int) ([]Contact, error)
	GetSelfProfile(ctx context.Context, profileTag string) (*SelfInfo, error)
	CreateTodo(ctx context.Context, profile string, in TodoCreateInput) (TodoTask, error)
	AddTodoComment(ctx context.Context, profile, taskID, content string) error
	SetTodoReminder(ctx context.Context, profile, taskID string, reminder *TodoReminder) error
	UpdateTodo(ctx context.Context, profile, taskID string, patch TodoPatch) error
	SetTodoDone(ctx context.Context, profile, taskID string, done bool) error
	GetTodo(ctx context.Context, profile, taskID string) (TodoTask, error)
	ListTodos(ctx context.Context, profile string, done *bool, page, size int) ([]TodoTask, error)
}

type Resources interface {
	ReadRichForSource(ctx context.Context, source Source, ref RichRef, full bool, maxChars int) (RichContent, error)
}

type ResourceSearch interface {
	SearchRichForSource(ctx context.Context, source Source, kind, query string, limit int) ([]RichSearchResult, error)
}

type Directory interface {
	SearchPeople(ctx context.Context, keyword string, limit int) ([]Contact, error)
	SearchGroups(ctx context.Context, keyword string, limit int) ([]Group, error)
	TopConversations(ctx context.Context, limit int, excludeMuted bool) ([]ActiveConversation, error)
}

type Calendar interface {
	ListCalendarEvents(ctx context.Context, profile, start, end string, limit int) ([]CalendarEvent, error)
	CreateCalendarEvent(ctx context.Context, profile string, in CalendarEventCreateInput) (CalendarEvent, error)
	UpdateCalendarEvent(ctx context.Context, profile, eventID string, in CalendarEventUpdateInput) (CalendarEvent, error)
	DeleteCalendarEvent(ctx context.Context, profile, eventID string) error
}
