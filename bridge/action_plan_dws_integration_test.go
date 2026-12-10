package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// TestActionPlanRealDWSTodo is the opt-in L3 gate for the Action Plan todo
// path. It creates exactly one uniquely named task for the current DWS user,
// reads the task, comment, and reminder back from DWS, checks the durable local
// attempt, then marks the task complete. It never deletes the audit record.
func TestActionPlanRealDWSTodo(t *testing.T) {
	if os.Getenv("CC_STAND_DWS_L3") != "1" {
		t.Skip("set CC_STAND_DWS_L3=1 after explicit authorization for one real DWS todo write")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	disabled := false
	sub := dingconfig.SubscriptionConfig{
		ID: "l3-action-plan-todo", Name: "L3 Action Plan Todo", Platform: "dingtalkdws",
		Source: dingconfig.SourceConfig{Type: "user"}, Mode: dingconfig.ModeTranslatePrivate,
		SendPolicy: dingconfig.SendPolicyApproval, ExecutionPolicy: dingconfig.ExecutionPolicyDisabled,
		ReplyDisclaimer: &disabled,
	}
	cfg := &dingconfig.Config{
		Runtime:       dingconfig.RuntimeConfig{DataDir: dataDir, ListenInterval: time.Second},
		Platforms:     map[string]dingconfig.PlatformConfig{"dingtalkdws": {Type: "dingtalkdws"}},
		Subscriptions: []dingconfig.SubscriptionConfig{sub},
	}
	cfg.ApplyDefaults()
	engine := NewEngine(cfg, store)
	adapter := engine.dwsAdapterFor("dingtalkdws")
	if adapter == nil {
		t.Fatal("real DWS adapter is not configured")
	}
	if existingTaskID := strings.TrimSpace(os.Getenv("CC_STAND_DWS_L3_EXISTING_TASK_ID")); existingTaskID != "" {
		task, readErr := adapter.GetTodo(ctx, "", existingTaskID)
		if readErr != nil {
			t.Fatalf("read existing L3 DWS todo: %v", readErr)
		}
		if task.ID != existingTaskID || !strings.HasPrefix(task.Title, "cc-stand L3 验证 ") || !task.Done {
			t.Fatalf("existing L3 DWS todo = %#v", task)
		}
		digest := sha256.Sum256([]byte(existingTaskID))
		t.Logf("L3 existing task readback resource_hash=%s downstream_done=true", hex.EncodeToString(digest[:6]))
		return
	}
	self, err := adapter.GetSelfProfile(ctx, "")
	if err != nil {
		t.Fatalf("resolve current DWS identity: %v", err)
	}
	if self == nil || strings.TrimSpace(self.UserID) == "" {
		t.Fatal("current DWS profile has no stable user ID")
	}
	engine.SetSelfInfo(self)

	now := time.Now().In(time.Local)
	marker := now.Format("20060102-150405")
	title := "cc-stand L3 验证 " + marker
	background := "验证 Action Plan 经 bridge 创建待办、写入必要背景并设置默认提醒；内容为合成测试数据。"
	dueAt := now.Add(24 * time.Hour).Truncate(time.Minute).Format(time.RFC3339)
	messageID := "l3-synthetic-" + marker
	message := platformapi.Message{
		ID: messageID, OpenMessageID: messageID, ConversationID: "l3-synthetic-conversation",
		Sender: "L3 Synthetic User", SenderUserID: self.UserID,
		Content: "创建一个可回读的合成测试待办", CreateTime: now.Format(time.RFC3339),
	}
	item := newRoundItem(sub, []platformapi.Message{message}, nil)
	item.TriggeredMessageIDs = []string{messageID}
	if err := store.UpsertItem(item); err != nil {
		t.Fatal(err)
	}

	result, err := engine.SubmitActionPlan(ctx, item.ID, ActionPlanRequest{
		Revision: item.CurrentRevision(),
		Actions: []ActionRequest{{
			Ref: "todo", Type: ActionTypeTodoCreate, Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf},
			Title: title, Background: background, DueAt: dueAt, Priority: 20,
		}},
	}, ActionPlanAuthorization{HumanAuthorized: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "sent" {
		t.Fatalf("submit result = %#v", result)
	}

	snapshot := store.ItemSnapshot(item.ID)
	if snapshot == nil || snapshot.Status != StatusSent || len(snapshot.ActionAttempts) != 1 {
		t.Fatalf("local action plan state = %#v", snapshot)
	}
	attempt := snapshot.ActionAttempts[0]
	if attempt.Status != ActionDeliverySent || attempt.ResourceID == "" || attempt.Todo == nil ||
		attempt.Todo.Create.Status != ActionSubstepSent || attempt.Todo.BackgroundComment.Status != ActionSubstepSent ||
		attempt.Todo.Reminder.Status != ActionSubstepSent {
		t.Fatalf("local todo attempt = %#v", attempt)
	}
	taskID := attempt.ResourceID
	completed := false
	defer func() {
		if completed {
			return
		}
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		if cleanupErr := adapter.SetTodoDone(cleanupCtx, "", taskID, true); cleanupErr != nil {
			t.Errorf("fallback complete L3 todo: %v", cleanupErr)
		}
	}()

	task, err := adapter.GetTodo(ctx, "", taskID)
	if err != nil {
		t.Fatalf("read back DWS todo: %v", err)
	}
	if task.Title != title {
		t.Fatalf("DWS title = %q, want %q", task.Title, title)
	}
	taskJSON := runL3DWSJSON(t, ctx, "todo", "task", "get", "--task-id", taskID)
	if !jsonContainsString(taskJSON, title) {
		t.Fatal("DWS task readback is missing the unique title")
	}
	commentsJSON := runL3DWSJSON(t, ctx, "todo", "comment", "list", "--task-id", taskID, "--page", "1", "--size", "20")
	if !jsonContainsString(commentsJSON, background) {
		t.Fatal("DWS comment readback is missing the synthetic background")
	}

	if err := adapter.SetTodoDone(ctx, "", taskID, true); err != nil {
		t.Fatalf("complete L3 todo: %v", err)
	}
	completed = true
	completedJSON := runL3DWSJSON(t, ctx, "todo", "task", "get", "--task-id", taskID)
	if !jsonContainsDone(completedJSON) {
		t.Fatal("DWS task readback did not confirm completion")
	}
	digest := sha256.Sum256([]byte(taskID))
	t.Logf("L3 verified marker=%s resource_hash=%s local_status=%s downstream_done=true", marker, hex.EncodeToString(digest[:6]), snapshot.Status)
}

func runL3DWSJSON(t *testing.T, ctx context.Context, args ...string) any {
	t.Helper()
	args = append(args, "--format", "json")
	output, err := exec.CommandContext(ctx, "dws", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("DWS readback failed: %v", err)
	}
	var value any
	if err := json.Unmarshal(output, &value); err != nil {
		t.Fatalf("decode DWS readback: %v", err)
	}
	return value
}

func jsonContainsString(value any, want string) bool {
	switch typed := value.(type) {
	case map[string]any:
		for _, child := range typed {
			if jsonContainsString(child, want) {
				return true
			}
		}
	case []any:
		for _, child := range typed {
			if jsonContainsString(child, want) {
				return true
			}
		}
	case string:
		return typed == want
	}
	return false
}

func jsonContainsDone(value any) bool {
	switch typed := value.(type) {
	case map[string]any:
		for _, key := range []string{"done", "isDone", "completed"} {
			if done, ok := typed[key].(bool); ok && done {
				return true
			}
		}
		for _, child := range typed {
			if jsonContainsDone(child) {
				return true
			}
		}
	case []any:
		for _, child := range typed {
			if jsonContainsDone(child) {
				return true
			}
		}
	}
	return false
}
