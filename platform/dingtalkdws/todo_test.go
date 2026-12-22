package dingtalkdws

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	platformapi "github.com/alibaba/cc-stand/platform"
)

func TestClassifyTodoWriteErrorDistinguishesDefiniteAndAmbiguous(t *testing.T) {
	definite := classifyTodoWriteError(context.Background(), errors.New("permission rejected"), "secret")
	if IsAmbiguousTodoWriteError(definite) {
		t.Fatalf("permission rejection classified ambiguous: %v", definite)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ambiguous := classifyTodoWriteError(ctx, errors.New("signal: killed"), "secret")
	if !IsAmbiguousTodoWriteError(ambiguous) {
		t.Fatalf("cancelled write classified definite: %v", ambiguous)
	}
}

func TestCreateTodoUsesProfileAndParsesTaskID(t *testing.T) {
	adapter, calls := newTodoCommandAdapter(t, `{"result":{"todoTaskId":"task-123","title":"提交周报"}}`)
	got, err := adapter.CreateTodo(context.Background(), "corp-a", TodoCreateInput{
		Title: "提交周报", ExecutorUserIDs: []string{"u-1"},
		DueAt: "2026-07-24T17:00:00+08:00", Priority: 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "task-123" || got.Title != "提交周报" || got.Profile != "corp-a" {
		t.Fatalf("task = %#v", got)
	}
	assertTodoCall(t, calls, "todo task create", "--title 提交周报", "--executors u-1", "--due 2026-07-24T17:00:00+08:00", "--priority 20", "--format json", "--profile corp-a")
}

func TestCreateTodoRejectsResponseWithoutTaskID(t *testing.T) {
	adapter, _ := newTodoCommandAdapter(t, `{"result":{}}`)
	if _, err := adapter.CreateTodo(context.Background(), "", TodoCreateInput{Title: "x", ExecutorUserIDs: []string{"u"}}); err == nil {
		t.Fatal("expected missing task id error")
	}
}

func TestCreateTodoClassifiesCancelledWriteAsAmbiguous(t *testing.T) {
	adapter, _ := newTodoCommandAdapter(t, `{"result":{"todoTaskId":"task-123"}}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := adapter.CreateTodo(ctx, "", TodoCreateInput{Title: "提交周报", ExecutorUserIDs: []string{"u-1"}})
	if err == nil || !IsAmbiguousTodoWriteError(err) {
		t.Fatalf("CreateTodo() error = %v, want ambiguous TodoWriteError", err)
	}
}

func TestTodoValidationRejectsEmptyPatchAndInvalidReminder(t *testing.T) {
	adapter, _ := newTodoCommandAdapter(t, `{"result":{}}`)
	if err := adapter.UpdateTodo(context.Background(), "", "task-1", TodoPatch{}); err == nil {
		t.Fatal("expected empty patch error")
	}
	if err := adapter.SetTodoReminder(context.Background(), "", "task-1", &TodoReminder{BaseTime: "customTime"}); err == nil {
		t.Fatal("expected missing custom reminder time error")
	}
}

func TestTodoWriteErrorRedactsPrivateInput(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'backend rejected 超级秘密标题' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := New(map[string]any{"dws_bin": bin, "discover_profiles": false})
	_, err := adapter.CreateTodo(context.Background(), "", TodoCreateInput{Title: "超级秘密标题", ExecutorUserIDs: []string{"u-1"}})
	if err == nil {
		t.Fatal("expected create error")
	}
	if strings.Contains(err.Error(), "超级秘密标题") {
		t.Fatalf("error leaked todo title: %v", err)
	}
}

// 确认状态没有改成时按明确失败返回，不能让调用方当成结果不明去核对。
func TestSetTodoDoneReportsUnappliedChangeAsDefinite(t *testing.T) {
	for name, response := range map[string]string{
		"rejected":            `{"success":false}`,
		"not applied":         `{"result":false}`,
		"unchanged on reread": `{"result":{"taskId":"task-1","subject":"外部待办","isDone":false}}`,
	} {
		t.Run(name, func(t *testing.T) {
			adapter, _ := newTodoCommandAdapter(t, response)
			err := adapter.SetTodoDone(context.Background(), "", "task-1", true)
			if err == nil || platformapi.IsUnknownMutation(err) {
				t.Fatalf("SetTodoDone() = %v, want a definite failure", err)
			}
		})
	}
}

func TestTodoWriteCommandsUseDocumentedFlags(t *testing.T) {
	adapter, calls := newTodoCommandAdapter(t, `{"result":{"success":true}}`)
	title := "新标题"
	due := "2026-07-25T18:00:00+08:00"
	priority := 30
	if err := adapter.AddTodoComment(context.Background(), "corp-a", "task-1", "必要背景"); err != nil {
		t.Fatal(err)
	}
	if err := adapter.SetTodoReminder(context.Background(), "corp-a", "task-1", &TodoReminder{BaseTime: "dueTime", DueDateOffset: -30}); err != nil {
		t.Fatal(err)
	}
	if err := adapter.SetTodoReminder(context.Background(), "corp-a", "task-1", nil); err != nil {
		t.Fatal(err)
	}
	if err := adapter.UpdateTodo(context.Background(), "corp-a", "task-1", TodoPatch{Title: &title, DueAt: &due, Priority: &priority}); err != nil {
		t.Fatal(err)
	}
	if err := adapter.SetTodoDone(context.Background(), "corp-a", "task-1", true); err != nil {
		t.Fatal(err)
	}

	assertTodoCall(t, calls, "todo comment add", "--task-id task-1", "--content 必要背景")
	assertTodoCall(t, calls, "todo task reset-reminder", "--task-id task-1", `--reminder-rules [{"baseTime":"dueTime","dueDateOffset":-30}]`)
	assertTodoCall(t, calls, "todo task reset-reminder", "--task-id task-1")
	assertTodoCall(t, calls, "todo task update", "--task-id task-1", "--title 新标题", "--due 2026-07-25T18:00:00+08:00", "--priority 30")
	assertTodoCall(t, calls, "todo task done", "--task-id task-1", "--status true")
}

func TestListAndGetTodosParseCommonEnvelopes(t *testing.T) {
	adapter, calls := newTodoCommandAdapter(t, `{"result":{"items":[{"id":"task-1","title":"提交周报","done":false,"dueTime":"2026-07-24T17:00:00+08:00","priority":20}]}}`)
	done := false
	tasks, err := adapter.ListTodos(context.Background(), "corp-a", &done, 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].ID != "task-1" || tasks[0].Done {
		t.Fatalf("tasks = %#v", tasks)
	}

	adapter, getCalls := newTodoCommandAdapter(t, `{"result":{"taskId":"task-2","subject":"回报价","isDone":true}}`)
	task, err := adapter.GetTodo(context.Background(), "corp-b", "task-2")
	if err != nil {
		t.Fatal(err)
	}
	if task.ID != "task-2" || task.Title != "回报价" || !task.Done || task.Profile != "corp-b" {
		t.Fatalf("task = %#v", task)
	}
	assertTodoCall(t, calls, "todo task list", "--page 1", "--size 20", "--status false", "--profile corp-a")
	assertTodoCall(t, getCalls, "todo task get", "--task-id task-2", "--profile corp-b")
}

func TestGetTodoParsesRealDetailEnvelope(t *testing.T) {
	adapter, _ := newTodoCommandAdapter(t, `{"success":true,"result":{"todoDetailModel":{"taskId":"task-real-envelope","subject":"cc-stand L3 验证","isDone":1,"dueTime":1784700900000,"priority":20}}}`)
	task, err := adapter.GetTodo(context.Background(), "", "task-real-envelope")
	if err != nil {
		t.Fatal(err)
	}
	if task.ID != "task-real-envelope" || task.Title != "cc-stand L3 验证" || !task.Done || task.Priority != 20 {
		t.Fatalf("task = %#v", task)
	}
}

func TestFirstBoolAcceptsNumericJSONValues(t *testing.T) {
	for _, tc := range []struct {
		value float64
		want  bool
	}{
		{value: 1, want: true},
		{value: 0, want: false},
	} {
		got, ok := firstBool(map[string]any{"done": tc.value}, "done")
		if !ok || got != tc.want {
			t.Fatalf("firstBool(done=%v) = (%v, %v), want (%v, true)", tc.value, got, ok, tc.want)
		}
	}
}

func newTodoCommandAdapter(t *testing.T, response string) (*Adapter, string) {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls.log")
	bin := filepath.Join(dir, "dws")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + calls + "\nprintf '%s\\n' '" + response + "'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return New(map[string]any{"dws_bin": bin, "discover_profiles": false}), calls
}

func assertTodoCall(t *testing.T, callsPath string, fragments ...string) {
	t.Helper()
	data, err := os.ReadFile(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	calls := strings.Split(strings.TrimSpace(string(data)), "\n")
	for _, call := range calls {
		matched := true
		for _, fragment := range fragments {
			if !strings.Contains(call, fragment) {
				matched = false
				break
			}
		}
		if matched {
			return
		}
	}
	t.Fatalf("no call contains %q; calls:\n%s", fragments, data)
}
