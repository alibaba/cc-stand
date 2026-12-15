package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

type actionDeliveryError struct {
	Status ActionDeliveryStatus
	Err    error
}

func (e *actionDeliveryError) Error() string { return e.Err.Error() }
func (e *actionDeliveryError) Unwrap() error { return e.Err }

func (e *Engine) sendTodoAction(ctx context.Context, sub dingconfig.SubscriptionConfig, item *InboxItem, action Action) error {
	switch action.Type {
	case ActionTypeTodoCreate:
		return e.sendTodoCreate(ctx, sub, item, action)
	case ActionTypeTodoUpdate:
		return e.sendTodoUpdate(ctx, sub, item, action)
	case ActionTypeTodoDone:
		return e.sendTodoDone(ctx, sub, item, action)
	default:
		return fmt.Errorf("unsupported todo action type %q", action.Type)
	}
}

func (e *Engine) sendTodoCreate(ctx context.Context, sub dingconfig.SubscriptionConfig, item *InboxItem, action Action) error {
	adapter := capabilityForContext[platformapi.Tasks](ctx, e, sub.Platform)
	if adapter == nil {
		return fmt.Errorf("platform %q not configured", sub.Platform)
	}
	profile := e.todoProfileFor(sub, item)
	executorID := strings.TrimSpace(action.ResolvedExecutorUserID)
	if executorID == "" {
		var err error
		executorID, err = e.resolveTodoAssignee(ctx, adapter, profile, item, action.Assignee, item.ActionPlan)
		if err != nil {
			return &actionDeliveryError{Status: ActionDeliveryFailed, Err: err}
		}
	}
	attempt := itemActionAttempt(item, action.ActionID)
	if attempt == nil || attempt.Todo == nil {
		return fmt.Errorf("todo action %q has no durable progress", action.ActionID)
	}
	taskID := attempt.ResourceID
	if taskID == "" {
		if err := e.setTodoSubstep(item.ID, action.ActionID, todoSubstepCreate, ActionSubstepSending, ""); err != nil {
			return err
		}
		priority := action.Priority
		if priority == 0 {
			priority = 20
		}
		task, createErr := adapter.CreateTodo(ctx, profile, platformapi.TodoCreateInput{
			Title:           strings.TrimSpace(action.Title),
			ExecutorUserIDs: []string{executorID},
			DueAt:           strings.TrimSpace(action.DueAt),
			Priority:        priority,
			Recurrence:      todoRecurrenceRule(action.DueAt, action.Recurrence),
		})
		if createErr != nil {
			_ = e.setTodoSubstep(item.ID, action.ActionID, todoSubstepCreate, ActionSubstepUnknown, createErr.Error())
			return createErr
		}
		taskID = task.ID
		if err := e.persistCreatedTodo(item.ID, action.ActionID, taskID); err != nil {
			return fmt.Errorf("persist created todo id: %w", err)
		}
	}

	latest := e.store.ItemSnapshot(item.ID)
	attempt = itemActionAttempt(latest, action.ActionID)
	if strings.TrimSpace(action.Background) == "" {
		if attempt.Todo.BackgroundComment.Status != ActionSubstepSent {
			if err := e.setTodoSubstep(item.ID, action.ActionID, todoSubstepBackground, ActionSubstepSkipped, ""); err != nil {
				return err
			}
		}
	} else if attempt.Todo.BackgroundComment.Status != ActionSubstepSent {
		if err := e.setTodoSubstep(item.ID, action.ActionID, todoSubstepBackground, ActionSubstepSending, ""); err != nil {
			return err
		}
		if err := adapter.AddTodoComment(ctx, profile, taskID, action.Background); err != nil {
			status, substep := todoFollowupFailureStatus(err)
			_ = e.setTodoSubstep(item.ID, action.ActionID, todoSubstepBackground, substep, err.Error())
			return &actionDeliveryError{Status: status, Err: err}
		}
		if err := e.setTodoSubstep(item.ID, action.ActionID, todoSubstepBackground, ActionSubstepSent, ""); err != nil {
			return err
		}
	}

	latest = e.store.ItemSnapshot(item.ID)
	attempt = itemActionAttempt(latest, action.ActionID)
	reminder, reminderNeeded, err := todoReminderForCreate(action)
	if err != nil {
		return &actionDeliveryError{Status: ActionDeliveryPartialFailed, Err: err}
	}
	if !reminderNeeded {
		if attempt.Todo.Reminder.Status != ActionSubstepSent {
			if err := e.setTodoSubstep(item.ID, action.ActionID, todoSubstepReminder, ActionSubstepSkipped, ""); err != nil {
				return err
			}
		}
	} else if attempt.Todo.Reminder.Status != ActionSubstepSent {
		if err := e.setTodoSubstep(item.ID, action.ActionID, todoSubstepReminder, ActionSubstepSending, ""); err != nil {
			return err
		}
		if err := adapter.SetTodoReminder(ctx, profile, taskID, reminder); err != nil {
			status, substep := todoFollowupFailureStatus(err)
			_ = e.setTodoSubstep(item.ID, action.ActionID, todoSubstepReminder, substep, err.Error())
			return &actionDeliveryError{Status: status, Err: err}
		}
		if err := e.setTodoSubstep(item.ID, action.ActionID, todoSubstepReminder, ActionSubstepSent, ""); err != nil {
			return err
		}
	}
	return nil
}

func todoFollowupFailureStatus(err error) (ActionDeliveryStatus, ActionSubstepStatus) {
	if platformapi.IsUnknownMutation(err) {
		return ActionDeliveryUnknown, ActionSubstepUnknown
	}
	return ActionDeliveryPartialFailed, ActionSubstepFailed
}

func (e *Engine) sendTodoUpdate(ctx context.Context, sub dingconfig.SubscriptionConfig, item *InboxItem, action Action) error {
	adapter := capabilityForContext[platformapi.Tasks](ctx, e, sub.Platform)
	if adapter == nil {
		return fmt.Errorf("platform %q not configured", sub.Platform)
	}
	profile := e.todoProfileFor(sub, item)
	taskID := strings.TrimSpace(action.ResolvedTodoTaskID)
	if taskID == "" {
		return &actionDeliveryError{Status: ActionDeliveryFailed, Err: fmt.Errorf("todo target was not resolved during plan preflight")}
	}
	patch := action.Patch
	if patch == nil {
		return &actionDeliveryError{Status: ActionDeliveryFailed, Err: fmt.Errorf("todo update patch is required")}
	}
	if patch.Title != nil || patch.DueAt != nil || patch.Priority != nil {
		if err := adapter.UpdateTodo(ctx, profile, taskID, platformapi.TodoPatch{Title: patch.Title, DueAt: patch.DueAt, Priority: patch.Priority}); err != nil {
			return err
		}
	}
	if patch.ClearReminder {
		if err := adapter.SetTodoReminder(ctx, profile, taskID, nil); err != nil {
			return err
		}
	} else if patch.Reminder != nil {
		reminder, err := todoReminderFromRequest(*patch.Reminder)
		if err != nil {
			return &actionDeliveryError{Status: ActionDeliveryFailed, Err: err}
		}
		if err := adapter.SetTodoReminder(ctx, profile, taskID, reminder); err != nil {
			return err
		}
	}
	return e.persistTodoResourceID(item.ID, action.ActionID, taskID)
}

func (e *Engine) sendTodoDone(ctx context.Context, sub dingconfig.SubscriptionConfig, item *InboxItem, action Action) error {
	adapter := capabilityForContext[platformapi.Tasks](ctx, e, sub.Platform)
	if adapter == nil {
		return fmt.Errorf("platform %q not configured", sub.Platform)
	}
	profile := e.todoProfileFor(sub, item)
	taskID := strings.TrimSpace(action.ResolvedTodoTaskID)
	if taskID == "" {
		return &actionDeliveryError{Status: ActionDeliveryFailed, Err: fmt.Errorf("todo target was not resolved during plan preflight")}
	}
	if action.Done == nil {
		return &actionDeliveryError{Status: ActionDeliveryFailed, Err: fmt.Errorf("todo done status is required")}
	}
	if err := adapter.SetTodoDone(ctx, profile, taskID, *action.Done); err != nil {
		return err
	}
	return e.persistTodoResourceID(item.ID, action.ActionID, taskID)
}

func actionPlanHasTodoCreate(plan *ActionPlan) bool {
	if plan == nil {
		return false
	}
	for _, action := range plan.Actions {
		if action.Type == ActionTypeTodoCreate {
			return true
		}
	}
	return false
}

func (e *Engine) prepareTodoActions(ctx context.Context, sub dingconfig.SubscriptionConfig, item *InboxItem, plan *ActionPlan) []ActionPlanProblem {
	if plan == nil {
		return nil
	}
	adapter := capabilityForContext[platformapi.Tasks](ctx, e, sub.Platform)
	var problems []ActionPlanProblem
	planIntents := make(map[string]string)
	for index := range plan.Actions {
		action := &plan.Actions[index]
		if action.Type != ActionTypeTodoCreate && action.Type != ActionTypeTodoUpdate && action.Type != ActionTypeTodoDone {
			continue
		}
		base := fmt.Sprintf("actions[%d]", index)
		if adapter == nil {
			problems = append(problems, ActionPlanProblem{Path: base, Reason: "platform_not_configured"})
			continue
		}
		if action.Type == ActionTypeTodoUpdate || action.Type == ActionTypeTodoDone {
			taskID, err := resolveTodoTarget(ctx, adapter, e.todoProfileFor(sub, item), action.Target)
			if err != nil {
				problems = append(problems, ActionPlanProblem{Path: base + ".target", Reason: "unresolved"})
				continue
			}
			action.ResolvedTodoTaskID = taskID
			continue
		}
		if action.Type != ActionTypeTodoCreate {
			continue
		}
		executorID, err := e.resolveTodoAssignee(ctx, adapter, e.todoProfileFor(sub, item), item, action.Assignee, plan)
		if err != nil {
			problems = append(problems, ActionPlanProblem{Path: base + ".assignee", Reason: "unresolved"})
			continue
		}
		action.ResolvedExecutorUserID = executorID
		sourceMessageID := strings.TrimSpace(action.AnchorMessageID)
		if action.Assignee != nil && action.Assignee.Kind == TodoAssigneeMessageSender {
			sourceMessageID = strings.TrimSpace(action.Assignee.MessageID)
		}
		if sourceMessageID == "" && item != nil {
			sourceMessageID = strings.TrimSpace(item.Message.ID)
		}
		action.TodoIntentKey = todoIntentKey(item.SubscriptionID, sourceMessageID, executorID, action.Title)
		payloadHash := todoPayloadHash(*action)
		if previousHash, exists := planIntents[action.TodoIntentKey]; exists {
			reason := "todo_intent_conflict"
			if previousHash == payloadHash {
				reason = "duplicate_todo_intent"
			}
			problems = append(problems, ActionPlanProblem{Path: base, Reason: reason})
			continue
		}
		planIntents[action.TodoIntentKey] = payloadHash
		// The durable intent index covers the full archived history; the
		// resident scan it replaced could miss archived rounds (L2, R4).
		// Index errors fail closed into a conflict: a duplicate DWS todo is
		// worse than a rejected plan.
		entries, err := e.store.TodoIntentEntries(action.TodoIntentKey)
		if err != nil {
			problems = append(problems, ActionPlanProblem{Path: base, Reason: "todo_intent_conflict"})
			continue
		}
		reuseTaskID, conflict := resolveTodoIntentReuse(entries, item.ID, payloadHash)
		if conflict {
			problems = append(problems, ActionPlanProblem{Path: base, Reason: "todo_intent_conflict"})
			continue
		}
		action.ReuseTodoTaskID = reuseTaskID
	}
	return problems
}

// resolveTodoIntentReuse decides how a new TodoCreate action relates to the
// durable intent history. Reuse and conflict are separate decisions: a
// reusable entry (identical payload already sent with a task id) wins
// outright and suppresses conflict reporting, so unrelated or unsettled
// entries sharing the intent key cannot block an exact reuse. Without a
// reusable entry, any foreign entry is a conflict. Entries belonging to the
// validating round itself are ignored (in-plan dedup already handled them).
func resolveTodoIntentReuse(entries []TodoIntentIndexEntry, selfItemID, payloadHash string) (string, bool) {
	hasForeign := false
	for _, entry := range entries {
		if entry.ItemID == selfItemID {
			continue
		}
		if entry.PayloadHash == payloadHash && entry.Status == ActionDeliverySent && entry.ResourceID != "" {
			return entry.ResourceID, false
		}
		hasForeign = true
	}
	return "", hasForeign
}

func todoIntentKey(subscriptionID, sourceMessageID, executorID, title string) string {
	canonicalTitle := strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(title))), " ")
	payload := strings.Join([]string{
		strings.TrimSpace(subscriptionID), strings.TrimSpace(sourceMessageID), strings.TrimSpace(executorID), canonicalTitle,
	}, "\x00")
	digest := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(digest[:])
}

func todoPayloadHash(action Action) string {
	priority := action.Priority
	if priority == 0 {
		priority = 20
	}
	var reminder *TodoReminderRequest
	if action.Reminder != nil {
		copy := *action.Reminder
		copy.At = canonicalRFC3339(copy.At)
		if copy.OffsetMinutes < 0 {
			copy.OffsetMinutes = -copy.OffsetMinutes
		}
		reminder = &copy
	} else if strings.TrimSpace(action.DueAt) != "" {
		reminder = &TodoReminderRequest{Kind: TodoReminderBeforeDue, OffsetMinutes: 30}
	}
	var recurrence *TodoRecurrenceRequest
	if action.Recurrence != nil {
		copy := *action.Recurrence
		copy.Frequency = strings.ToLower(strings.TrimSpace(copy.Frequency))
		copy.Weekday = strings.ToUpper(strings.TrimSpace(copy.Weekday))
		if copy.Interval == 0 {
			copy.Interval = 1
		}
		recurrence = &copy
	}
	payload := struct {
		ExecutorID string
		Title      string
		Background string
		DueAt      string
		Reminder   *TodoReminderRequest
		Recurrence *TodoRecurrenceRequest
		Priority   int
	}{
		ExecutorID: strings.TrimSpace(action.ResolvedExecutorUserID),
		Title:      strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(action.Title))), " "),
		Background: strings.TrimSpace(action.Background),
		DueAt:      canonicalRFC3339(action.DueAt),
		Reminder:   reminder,
		Recurrence: recurrence,
		Priority:   priority,
	}
	encoded, _ := json.Marshal(payload)
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func (e *Engine) resolveTodoAssignee(ctx context.Context, adapter platformapi.Tasks, profile string, item *InboxItem, assignee *TodoAssigneeRequest, plan *ActionPlan) (string, error) {
	if assignee == nil {
		return "", fmt.Errorf("todo assignee is required")
	}
	switch assignee.Kind {
	case TodoAssigneeSelf:
		info := e.selfInfoForProfile(profile)
		if info == nil || strings.TrimSpace(info.UserID) == "" {
			return "", fmt.Errorf("current DWS profile has no stable self user id")
		}
		return strings.TrimSpace(info.UserID), nil
	case TodoAssigneeMessageSender:
		if message, exists := actionPlanMessages(item, plan)[strings.TrimSpace(assignee.MessageID)]; exists {
			if strings.TrimSpace(message.SenderUserID) == "" {
				return "", fmt.Errorf("message %q has no stable sender user id", assignee.MessageID)
			}
			return strings.TrimSpace(message.SenderUserID), nil
		}
		return "", fmt.Errorf("message_id %q not found in action plan", assignee.MessageID)
	case TodoAssigneeContactQuery:
		query := strings.TrimSpace(assignee.Query)
		if query == "" {
			return "", fmt.Errorf("contact query is required")
		}
		contacts, err := adapter.SearchPeopleProfile(ctx, profile, query, 3)
		if err != nil {
			return "", fmt.Errorf("search todo assignee: %w", err)
		}
		matches := make([]platformapi.Contact, 0, len(contacts))
		for _, contact := range contacts {
			if strings.TrimSpace(contact.UserID) != "" {
				matches = append(matches, contact)
			}
		}
		if len(matches) != 1 {
			return "", fmt.Errorf("contact query %q matched %d users; require exactly one", query, len(matches))
		}
		return strings.TrimSpace(matches[0].UserID), nil
	default:
		return "", fmt.Errorf("unsupported todo assignee kind %q", assignee.Kind)
	}
}

func resolveTodoTarget(ctx context.Context, adapter platformapi.Tasks, profile string, target *TodoTargetRequest) (string, error) {
	if target == nil {
		return "", fmt.Errorf("todo target is required")
	}
	if taskID := strings.TrimSpace(target.TaskID); taskID != "" {
		if _, err := adapter.GetTodo(ctx, profile, taskID); err != nil {
			return "", fmt.Errorf("todo target is not visible: %w", err)
		}
		return taskID, nil
	}
	query := strings.TrimSpace(target.TitleQuery)
	if query == "" {
		return "", fmt.Errorf("todo target requires task_id or title_query")
	}
	open := false
	tasks, err := adapter.ListTodos(ctx, profile, &open, 1, 100)
	if err != nil {
		return "", err
	}
	var exactMatches []platformapi.TodoTask
	for _, task := range tasks {
		if strings.EqualFold(strings.TrimSpace(task.Title), query) {
			exactMatches = append(exactMatches, task)
		}
	}
	if len(exactMatches) == 1 {
		return exactMatches[0].ID, nil
	}
	if len(exactMatches) > 1 {
		return "", fmt.Errorf("todo title %q matched %d visible tasks; require exactly one", query, len(exactMatches))
	}
	canonicalQuery := normalizedTodoTitle(query)
	var normalizedMatches []platformapi.TodoTask
	for _, task := range tasks {
		if normalizedTodoTitle(task.Title) == canonicalQuery {
			normalizedMatches = append(normalizedMatches, task)
		}
	}
	if len(normalizedMatches) != 1 {
		return "", fmt.Errorf("todo title %q matched %d visible tasks after normalization; require exactly one", query, len(normalizedMatches))
	}
	return normalizedMatches[0].ID, nil
}

func normalizedTodoTitle(title string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(title))), " ")
}

func (e *Engine) ListTodos(ctx context.Context, profile string, done *bool, page, size int) ([]platformapi.TodoTask, error) {
	adapter := capabilityForContext[platformapi.Tasks](ctx, e, "dingtalkdws")
	if adapter == nil {
		return nil, fmt.Errorf("platform %q not configured", "dingtalkdws")
	}
	return adapter.ListTodos(ctx, strings.TrimSpace(profile), done, page, size)
}

func (e *Engine) GetTodo(ctx context.Context, profile, taskID string) (platformapi.TodoTask, error) {
	adapter := capabilityForContext[platformapi.Tasks](ctx, e, "dingtalkdws")
	if adapter == nil {
		return platformapi.TodoTask{}, fmt.Errorf("platform %q not configured", "dingtalkdws")
	}
	return adapter.GetTodo(ctx, strings.TrimSpace(profile), strings.TrimSpace(taskID))
}

func (e *Engine) ListTodosForItem(ctx context.Context, itemID string, done *bool, page, size int) ([]platformapi.TodoTask, error) {
	item := e.store.ItemSnapshot(strings.TrimSpace(itemID))
	if item == nil {
		return nil, fmt.Errorf("inbox item %q not found", itemID)
	}
	sub, ok := e.subscription(item.SubscriptionID)
	if !ok {
		return nil, fmt.Errorf("subscription %q not found", item.SubscriptionID)
	}
	adapter := capabilityFor[platformapi.Tasks](e, sub.Platform)
	if adapter == nil {
		return nil, platformapi.ErrUnsupported
	}
	return adapter.ListTodos(ctx, e.todoProfileFor(sub, item), done, page, size)
}

func (e *Engine) GetTodoForItem(ctx context.Context, itemID, taskID string) (platformapi.TodoTask, error) {
	item := e.store.ItemSnapshot(strings.TrimSpace(itemID))
	if item == nil {
		return platformapi.TodoTask{}, fmt.Errorf("inbox item %q not found", itemID)
	}
	sub, ok := e.subscription(item.SubscriptionID)
	if !ok {
		return platformapi.TodoTask{}, fmt.Errorf("subscription %q not found", item.SubscriptionID)
	}
	adapter := capabilityFor[platformapi.Tasks](e, sub.Platform)
	if adapter == nil {
		return platformapi.TodoTask{}, platformapi.ErrUnsupported
	}
	return adapter.GetTodo(ctx, e.todoProfileFor(sub, item), taskID)
}

func todoProfile(item *InboxItem) string {
	if item == nil {
		return ""
	}
	if profile := strings.TrimSpace(item.Message.Profile); profile != "" {
		return profile
	}
	return strings.TrimSpace(item.Source.Profile)
}

func todoReminderForCreate(action Action) (*platformapi.TodoReminder, bool, error) {
	if action.Reminder != nil {
		reminder, err := todoReminderFromRequest(*action.Reminder)
		return reminder, err == nil, err
	}
	if strings.TrimSpace(action.DueAt) == "" {
		return nil, false, nil
	}
	return &platformapi.TodoReminder{BaseTime: "dueTime", DueDateOffset: -30}, true, nil
}

func todoReminderFromRequest(request TodoReminderRequest) (*platformapi.TodoReminder, error) {
	switch request.Kind {
	case TodoReminderBeforeDue:
		offset := request.OffsetMinutes
		if offset > 0 {
			offset = -offset
		}
		return &platformapi.TodoReminder{BaseTime: "dueTime", DueDateOffset: offset}, nil
	case TodoReminderAtTime:
		if _, err := time.Parse(time.RFC3339, strings.TrimSpace(request.At)); err != nil {
			return nil, fmt.Errorf("todo reminder at must be RFC3339: %w", err)
		}
		return &platformapi.TodoReminder{BaseTime: "customTime", ReminderTimeStamp: strings.TrimSpace(request.At)}, nil
	default:
		return nil, fmt.Errorf("unsupported todo reminder kind %q", request.Kind)
	}
}

func todoRecurrenceRule(dueAt string, recurrence *TodoRecurrenceRequest) string {
	if recurrence == nil {
		return ""
	}
	due, err := time.Parse(time.RFC3339, strings.TrimSpace(dueAt))
	if err != nil {
		return ""
	}
	interval := recurrence.Interval
	if interval <= 0 {
		interval = 1
	}
	parts := []string{"FREQ=" + strings.ToUpper(strings.TrimSpace(recurrence.Frequency)), fmt.Sprintf("INTERVAL=%d", interval)}
	if weekday := strings.ToUpper(strings.TrimSpace(recurrence.Weekday)); weekday != "" {
		parts = append(parts, "BYDAY="+weekday)
	}
	if recurrence.MonthDay > 0 {
		parts = append(parts, fmt.Sprintf("BYMONTHDAY=%d", recurrence.MonthDay))
	}
	return "DTSTART:" + due.UTC().Format("20060102T150405Z") + "\nRRULE:" + strings.Join(parts, ";")
}

type todoSubstep int

const (
	todoSubstepCreate todoSubstep = iota
	todoSubstepBackground
	todoSubstepReminder
)

func (e *Engine) setTodoSubstep(itemID, actionID string, substep todoSubstep, status ActionSubstepStatus, message string) error {
	_, err := e.store.MutateItem(itemID, func(item *InboxItem) {
		attempt := itemActionAttempt(item, actionID)
		if attempt == nil || attempt.Todo == nil {
			return
		}
		target := &attempt.Todo.Create
		switch substep {
		case todoSubstepBackground:
			target = &attempt.Todo.BackgroundComment
		case todoSubstepReminder:
			target = &attempt.Todo.Reminder
		}
		target.Status = status
		target.Error = strings.TrimSpace(message)
		item.UpdatedAt = time.Now()
	})
	return err
}

func (e *Engine) persistCreatedTodo(itemID, actionID, taskID string) error {
	_, err := e.store.MutateItem(itemID, func(item *InboxItem) {
		attempt := itemActionAttempt(item, actionID)
		if attempt == nil || attempt.Todo == nil {
			return
		}
		attempt.ResourceID = strings.TrimSpace(taskID)
		attempt.Todo.Create.Status = ActionSubstepSent
		attempt.Todo.Create.Error = ""
		item.UpdatedAt = time.Now()
	})
	return err
}

func (e *Engine) persistTodoResourceID(itemID, actionID, taskID string) error {
	_, err := e.store.MutateItem(itemID, func(item *InboxItem) {
		if attempt := itemActionAttempt(item, actionID); attempt != nil {
			attempt.ResourceID = strings.TrimSpace(taskID)
			item.UpdatedAt = time.Now()
		}
	})
	return err
}

func itemActionAttempt(item *InboxItem, actionID string) *ActionAttempt {
	if item == nil {
		return nil
	}
	for index := range item.ActionAttempts {
		if item.ActionAttempts[index].ActionID == actionID {
			return &item.ActionAttempts[index]
		}
	}
	return nil
}

func resetFailedTodoSubstep(substep *TodoActionSubstep) {
	if substep != nil && substep.Status == ActionSubstepFailed {
		substep.Status = ActionSubstepPending
		substep.Error = ""
	}
}

func (e *Engine) todoProfileFor(sub dingconfig.SubscriptionConfig, item *InboxItem) string {
	if e.dwsAdapterFor(sub.Platform) != nil {
		return todoProfile(item)
	}
	return sub.Source.Profile
}
