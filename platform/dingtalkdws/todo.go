package dingtalkdws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
)

type TodoCreateInput = platformapi.TodoCreateInput

type TodoTask = platformapi.TodoTask

type TodoReminder = platformapi.TodoReminder

type TodoPatch = platformapi.TodoPatch

// TodoWriteError distinguishes a confirmed command rejection from a transport
// outcome that may have reached DWS. Callers may safely retry only definite
// failures (Ambiguous=false).
type TodoWriteError struct {
	Ambiguous bool
	Err       error
}

func (e *TodoWriteError) Error() string        { return e.Err.Error() }
func (e *TodoWriteError) Unwrap() error        { return e.Err }
func (e *TodoWriteError) OutcomeUnknown() bool { return e.Ambiguous }

func IsAmbiguousTodoWriteError(err error) bool {
	var writeErr *TodoWriteError
	return errors.As(err, &writeErr) && writeErr.Ambiguous
}

// SearchPeopleProfile resolves contacts inside exactly one organization. Todo
// assignment must never fan out a name query across profiles because the
// returned userId is only meaningful in the selected organization.
func (a *Adapter) SearchPeopleProfile(ctx context.Context, profile, query string, limit int) ([]Contact, error) {
	contacts, err := a.withProfile(profile).searchPeopleSingle(ctx, query, limit)
	if err != nil {
		return nil, err
	}
	for index := range contacts {
		contacts[index].Profile = strings.TrimSpace(profile)
	}
	return contacts, nil
}

func (a *Adapter) CreateTodo(ctx context.Context, profile string, in TodoCreateInput) (TodoTask, error) {
	if err := validateTodoCreate(in); err != nil {
		return TodoTask{}, definiteTodoWriteError(err)
	}
	args := []string{
		"todo", "task", "create",
		"--title", strings.TrimSpace(in.Title),
		"--executors", strings.Join(trimNonEmpty(in.ExecutorUserIDs), ","),
	}
	if due := strings.TrimSpace(in.DueAt); due != "" {
		args = append(args, "--due", due)
	}
	if in.Priority != 0 {
		args = append(args, "--priority", strconv.Itoa(in.Priority))
	}
	if recurrence := strings.TrimSpace(in.Recurrence); recurrence != "" {
		args = append(args, "--recurrence", recurrence)
	}
	args = append(args, "--format", "json")
	out, err := a.withProfile(profile).runWriteCommand(ctx, args...)
	if err != nil {
		return TodoTask{}, fmt.Errorf("dingtalkdws: create todo: %w", classifyTodoWriteError(ctx, err, in.Title, strings.Join(in.ExecutorUserIDs, ","), in.DueAt, in.Recurrence))
	}
	task, err := parseTodoTaskEnvelope(out, profile)
	if err != nil {
		return TodoTask{}, fmt.Errorf("dingtalkdws: create todo: %w", err)
	}
	return task, nil
}

func (a *Adapter) AddTodoComment(ctx context.Context, profile, taskID, content string) error {
	if strings.TrimSpace(taskID) == "" || strings.TrimSpace(content) == "" {
		return fmt.Errorf("dingtalkdws: add todo comment: task id and content are required")
	}
	_, err := a.withProfile(profile).runWriteCommand(ctx,
		"todo", "comment", "add",
		"--task-id", strings.TrimSpace(taskID),
		"--content", strings.TrimSpace(content),
		"--format", "json",
	)
	if err != nil {
		return fmt.Errorf("dingtalkdws: add todo comment: %w", classifyTodoWriteError(ctx, err, taskID, content))
	}
	return nil
}

// SetTodoReminder replaces all reminder rules with one rule. A nil reminder
// clears all rules, matching DWS reset-reminder semantics.
func (a *Adapter) SetTodoReminder(ctx context.Context, profile, taskID string, reminder *TodoReminder) error {
	if strings.TrimSpace(taskID) == "" {
		return fmt.Errorf("dingtalkdws: set todo reminder: task id is required")
	}
	args := []string{"todo", "task", "reset-reminder", "--task-id", strings.TrimSpace(taskID)}
	sensitiveValues := []string{taskID}
	if reminder != nil {
		if err := validateTodoReminder(*reminder); err != nil {
			return err
		}
		rule := map[string]any{"baseTime": reminder.BaseTime}
		if reminder.BaseTime == "dueTime" {
			rule["dueDateOffset"] = reminder.DueDateOffset
		} else {
			rule["reminderTimeStamp"] = reminder.ReminderTimeStamp
		}
		rules, err := json.Marshal([]map[string]any{rule})
		if err != nil {
			return fmt.Errorf("dingtalkdws: set todo reminder: encode rules: %w", err)
		}
		args = append(args, "--reminder-rules", string(rules))
		sensitiveValues = append(sensitiveValues, string(rules), reminder.ReminderTimeStamp)
	}
	args = append(args, "--format", "json")
	if _, err := a.withProfile(profile).runWriteCommand(ctx, args...); err != nil {
		return fmt.Errorf("dingtalkdws: set todo reminder: %w", classifyTodoWriteError(ctx, err, sensitiveValues...))
	}
	return nil
}

func (a *Adapter) UpdateTodo(ctx context.Context, profile, taskID string, patch TodoPatch) error {
	if strings.TrimSpace(taskID) == "" {
		return fmt.Errorf("dingtalkdws: update todo: task id is required")
	}
	args := []string{"todo", "task", "update", "--task-id", strings.TrimSpace(taskID)}
	baseArgsLen := len(args)
	if patch.Title != nil {
		title := strings.TrimSpace(*patch.Title)
		if title == "" {
			return fmt.Errorf("dingtalkdws: update todo: title cannot be empty")
		}
		args = append(args, "--title", title)
	}
	if patch.DueAt != nil {
		due := strings.TrimSpace(*patch.DueAt)
		if err := validateTodoTime("due", due); err != nil {
			return err
		}
		args = append(args, "--due", due)
	}
	if patch.Priority != nil {
		if !validTodoPriority(*patch.Priority) {
			return fmt.Errorf("dingtalkdws: update todo: priority must be 10, 20, 30, or 40")
		}
		args = append(args, "--priority", strconv.Itoa(*patch.Priority))
	}
	if len(args) == baseArgsLen {
		return fmt.Errorf("dingtalkdws: update todo: patch is empty")
	}
	args = append(args, "--format", "json")
	if _, err := a.withProfile(profile).runWriteCommand(ctx, args...); err != nil {
		values := []string{taskID}
		if patch.Title != nil {
			values = append(values, *patch.Title)
		}
		if patch.DueAt != nil {
			values = append(values, *patch.DueAt)
		}
		return fmt.Errorf("dingtalkdws: update todo: %w", redactTodoError(err, values...))
	}
	return nil
}

func (a *Adapter) SetTodoDone(ctx context.Context, profile, taskID string, done bool) error {
	id := strings.TrimSpace(taskID)
	if id == "" {
		return definiteTodoWriteError(fmt.Errorf("dingtalkdws: set todo done: task id is required"))
	}
	out, err := a.withProfile(profile).runWriteCommand(ctx,
		"todo", "task", "done",
		"--task-id", id,
		"--status", strconv.FormatBool(done),
		"--format", "json",
	)
	if err != nil {
		return fmt.Errorf("dingtalkdws: set todo done: %w", classifyTodoWriteError(ctx, err, id))
	}
	if err := checkTodoDoneResponse(out); err != nil {
		return definiteTodoWriteError(err)
	}
	// 钉钉外部三方应用推送的待办（source=todo_open_*）有时会返回成功但实际未变更状态，
	// 读回核验一次，避免前端误报「已完成」。
	if task, getErr := a.GetTodo(ctx, profile, id); getErr == nil && task.ID != "" && task.Done != done {
		return definiteTodoWriteError(fmt.Errorf("该待办可能由外部业务系统创建，无法在此直接修改完成状态，请前往原应用处理"))
	}
	return nil
}

func checkTodoDoneResponse(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil
	}
	if ok, exists := root["success"].(bool); exists && !ok {
		return fmt.Errorf("钉钉拒绝修改该待办状态")
	}
	if res, exists := root["result"].(bool); exists && !res {
		return fmt.Errorf("钉钉未应用该待办状态变更（可能为外部应用待办）")
	}
	return nil
}

func (a *Adapter) ListTodos(ctx context.Context, profile string, done *bool, page, size int) ([]TodoTask, error) {
	if page <= 0 {
		page = 1
	}
	if size <= 0 {
		size = 20
	}
	args := []string{"todo", "task", "list", "--page", strconv.Itoa(page), "--size", strconv.Itoa(size)}
	if done != nil {
		args = append(args, "--status", strconv.FormatBool(*done))
	}
	args = append(args, "--format", "json")
	out, err := a.withProfile(profile).run(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("dingtalkdws: list todos: %w", redactTodoError(err, profile))
	}
	tasks, err := parseTodoListEnvelope(out, profile)
	if err != nil {
		return nil, fmt.Errorf("dingtalkdws: list todos: %w", err)
	}
	return tasks, nil
}

func (a *Adapter) GetTodo(ctx context.Context, profile, taskID string) (TodoTask, error) {
	if strings.TrimSpace(taskID) == "" {
		return TodoTask{}, fmt.Errorf("dingtalkdws: get todo: task id is required")
	}
	out, err := a.withProfile(profile).run(ctx,
		"todo", "task", "get", "--task-id", strings.TrimSpace(taskID), "--format", "json",
	)
	if err != nil {
		return TodoTask{}, fmt.Errorf("dingtalkdws: get todo: %w", redactTodoError(err, profile, taskID))
	}
	task, err := parseTodoTaskEnvelope(out, profile)
	if err != nil {
		return TodoTask{}, fmt.Errorf("dingtalkdws: get todo: %w", err)
	}
	return task, nil
}

func validateTodoCreate(in TodoCreateInput) error {
	if strings.TrimSpace(in.Title) == "" {
		return fmt.Errorf("dingtalkdws: create todo: title is required")
	}
	if len(trimNonEmpty(in.ExecutorUserIDs)) == 0 {
		return fmt.Errorf("dingtalkdws: create todo: at least one executor is required")
	}
	if in.DueAt != "" {
		if err := validateTodoTime("due", in.DueAt); err != nil {
			return err
		}
	}
	if in.Priority != 0 && !validTodoPriority(in.Priority) {
		return fmt.Errorf("dingtalkdws: create todo: priority must be 10, 20, 30, or 40")
	}
	if strings.TrimSpace(in.Recurrence) != "" && strings.TrimSpace(in.DueAt) == "" {
		return fmt.Errorf("dingtalkdws: create todo: recurrence requires due time")
	}
	return nil
}

func validateTodoReminder(reminder TodoReminder) error {
	switch reminder.BaseTime {
	case "dueTime":
		if reminder.ReminderTimeStamp != "" {
			return fmt.Errorf("dingtalkdws: set todo reminder: dueTime cannot include a custom timestamp")
		}
	case "customTime":
		if err := validateTodoTime("reminder timestamp", reminder.ReminderTimeStamp); err != nil {
			return err
		}
	default:
		return fmt.Errorf("dingtalkdws: set todo reminder: base time must be dueTime or customTime")
	}
	return nil
}

func validateTodoTime(field, value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("dingtalkdws: todo %s is required", field)
	}
	if _, err := time.Parse(time.RFC3339, strings.TrimSpace(value)); err != nil {
		return fmt.Errorf("dingtalkdws: todo %s must be RFC3339: %w", field, err)
	}
	return nil
}

func validTodoPriority(priority int) bool {
	return priority == 10 || priority == 20 || priority == 30 || priority == 40
}

func trimNonEmpty(values []string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			result = append(result, value)
		}
	}
	return result
}

func parseTodoTaskEnvelope(data []byte, profile string) (TodoTask, error) {
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return TodoTask{}, fmt.Errorf("decode JSON response: %w", err)
	}
	value := firstAny(root, "result", "data", "task")
	if value == nil {
		value = root
	}
	if envelope, ok := value.(map[string]any); ok {
		if nested := firstAny(envelope, "todoDetailModel", "todoTask", "task", "detail"); nested != nil {
			value = nested
		}
	}
	if items, ok := value.([]any); ok && len(items) > 0 {
		value = items[0]
	}
	taskMap, ok := value.(map[string]any)
	if !ok {
		return TodoTask{}, fmt.Errorf("response does not contain a todo task")
	}
	task := todoTaskFromMap(taskMap, profile)
	if task.ID == "" {
		return TodoTask{}, fmt.Errorf("response is missing todo task id")
	}
	return task, nil
}

func parseTodoListEnvelope(data []byte, profile string) ([]TodoTask, error) {
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("decode JSON response: %w", err)
	}
	value := firstAny(root, "result", "data", "todoCards", "items", "tasks", "list")
	if envelope, ok := value.(map[string]any); ok {
		if inner := firstAny(envelope, "todoCards", "items", "tasks", "list", "result", "data"); inner != nil {
			value = inner
		} else {
			// 空结果对象（例如 {"result": {}} 或 {"result": {"todoCards": null}}）
			if _, hasCards := envelope["todoCards"]; hasCards || len(envelope) == 0 {
				return []TodoTask{}, nil
			}
		}
	}
	if value == nil {
		return []TodoTask{}, nil
	}
	items, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("response does not contain a todo list")
	}
	tasks := make([]TodoTask, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		task := todoTaskFromMap(m, profile)
		if task.ID != "" {
			tasks = append(tasks, task)
		}
	}
	return tasks, nil
}

func todoTaskFromMap(m map[string]any, profile string) TodoTask {
	done, ok := firstBool(m, "done", "isDone", "completed", "status")
	if !ok {
		if stage, okStage := m["finalStatusStage"].(float64); okStage && stage >= 2 {
			done = true
		}
	}
	priority := 0
	if p, okP := m["priority"].(float64); okP {
		priority = int(p)
	} else {
		priority, _ = strconv.Atoi(firstString(m, "priority"))
	}
	dueAt := formatTodoDueTime(firstAny(m, "dueTime", "dueAt", "due", "due_time", "due_at"))
	return TodoTask{
		ID:       strings.TrimSpace(firstString(m, "todoTaskId", "taskId", "id", "task_id")),
		Title:    firstString(m, "title", "subject", "name"),
		Done:     done,
		DueAt:    dueAt,
		Priority: priority,
		Profile:  strings.TrimSpace(profile),
	}
}

func formatTodoDueTime(raw any) string {
	switch v := raw.(type) {
	case float64:
		if v <= 0 {
			return ""
		}
		n := int64(v)
		if n > 1e12 {
			return time.UnixMilli(n).Format(time.RFC3339)
		}
		return time.Unix(n, 0).Format(time.RFC3339)
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return ""
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
			if n > 1e12 {
				return time.UnixMilli(n).Format(time.RFC3339)
			}
			return time.Unix(n, 0).Format(time.RFC3339)
		}
		return s
	}
	return ""
}

func redactTodoError(err error, values ...string) error {
	if err == nil {
		return nil
	}
	message := err.Error()
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			message = strings.ReplaceAll(message, value, "[redacted]")
		}
	}
	return errors.New(message)
}

func definiteTodoWriteError(err error) error {
	if err == nil {
		return nil
	}
	return &TodoWriteError{Ambiguous: false, Err: err}
}

func classifyTodoWriteError(ctx context.Context, err error, values ...string) error {
	redacted := redactTodoError(err, values...)
	lower := strings.ToLower(err.Error())
	ambiguous := ctx.Err() != nil || strings.Contains(lower, "timeout") || strings.Contains(lower, "deadline") ||
		strings.Contains(lower, "connection reset") || strings.Contains(lower, "broken pipe") || strings.Contains(lower, "unexpected eof") ||
		strings.Contains(lower, "signal: killed") || strings.Contains(lower, "transport")
	return &TodoWriteError{Ambiguous: ambiguous, Err: redacted}
}
