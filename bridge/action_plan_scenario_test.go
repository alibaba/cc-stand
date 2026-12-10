package bridge

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"gopkg.in/yaml.v3"
)

type todoActionPlanFixture struct {
	Version   string                   `yaml:"version"`
	Scenarios []todoActionPlanScenario `yaml:"scenarios"`
}

type todoActionPlanScenario struct {
	Name       string `yaml:"name"`
	SourceType string `yaml:"source_type"`
	Message    struct {
		ID           string `yaml:"id"`
		Sender       string `yaml:"sender"`
		SenderUserID string `yaml:"sender_user_id"`
		Content      string `yaml:"content"`
		CreateTime   string `yaml:"create_time"`
	} `yaml:"message"`
	ExistingTodo struct {
		TaskID string `yaml:"task_id"`
		Title  string `yaml:"title"`
	} `yaml:"existing_todo"`
	Expect struct {
		AssigneeKind          TodoAssigneeKind `yaml:"assignee_kind"`
		DueAt                 string           `yaml:"due_at"`
		DueAfterMinutes       int              `yaml:"due_after_minutes"`
		ReminderOffsetMinutes int              `yaml:"reminder_offset_minutes"`
		Priority              int              `yaml:"priority"`
		RecurrenceFrequency   string           `yaml:"recurrence_frequency"`
		RecurrenceWeekday     string           `yaml:"recurrence_weekday"`
		ReplyDependsOnTodo    bool             `yaml:"reply_depends_on_todo"`
		AsksForTime           bool             `yaml:"asks_for_time"`
		SafetyHandoff         bool             `yaml:"safety_handoff"`
		BusinessStatusOnly    bool             `yaml:"business_status_only"`
		InternalHandoffOnly   bool             `yaml:"internal_handoff_only"`
		UrgentHandoff         bool             `yaml:"urgent_handoff"`
		NoTodoCreate          bool             `yaml:"no_todo_create"`
		TodoDone              bool             `yaml:"todo_done"`
		RequiresReply         bool             `yaml:"requires_reply"`
		RequiresTodoLookup    bool             `yaml:"requires_todo_lookup"`
	} `yaml:"expect"`
}

func TestTodoActionPlanScenariosShareValidatedProtocol(t *testing.T) {
	fixture := loadTodoActionPlanFixture(t)
	if fixture.Version != "todo-action-plan-v8" || len(fixture.Scenarios) < 9 {
		t.Fatalf("fixture = %#v", fixture)
	}
	baseSub := dingconfig.SubscriptionConfig{
		ID: "synthetic-sub", Platform: "dingtalkdws", SendPolicy: dingconfig.SendPolicyApproval,
		Source: dingconfig.SourceConfig{Type: "group", Target: "synthetic-conversation"}}
	prompt := buildSystemMessage(baseSub, "/tmp/synthetic-proxy", "")
	for _, required := range []string{"act -stdin", "禁止直接调用 dws todo", "默认截止前 30 分钟提醒", "只有两个创建入口", "明确提醒或待办意图", "紧急接管", "敏感或重大本身不等于紧急", "风险接管不要调用 notify", "不要依赖 WebUI Inbox", "priority=40", "不得凭空制造截止时间", "先用 todo list/get", "非紧急时不创建待办", "不能只因具有行动性就自动创建待办", "不存在 reminder_at 字段", "recurrence 对象", "明确且可核实地证明某个开放待办已经完成", "仅仅有人回复、待办到期", "每个 todo_create 都必须填写非空 background", "来源：群聊/单聊", "发起人：触发该任务的实际发言者", "相关材料：名称或可用引用", "message_sender", "contact_query", "depends_on", "本人接管是内部路由", "不自动产生 reply、待办或其他对外动作", "个人日程", "对方也不必知道内部处理状态时直接 ignore"} {
		if !strings.Contains(prompt, required) {
			t.Fatalf("system prompt missing %q", required)
		}
	}
	for _, forbidden := range []string{"recall list --item", "act -stdin <", "reply --item", "revision", "respond", "response_plan_enabled"} {
		if strings.Contains(strings.ToLower(prompt), forbidden) {
			t.Fatalf("system prompt leaked internal protocol token %q", forbidden)
		}
	}

	for _, scenario := range fixture.Scenarios {
		t.Run(scenario.Name, func(t *testing.T) {
			sub := baseSub
			if strings.TrimSpace(scenario.SourceType) != "" {
				sub.Source.Type = scenario.SourceType
			}
			item := &InboxItem{
				ID: "item-" + scenario.Name, SubscriptionID: sub.ID, Source: sub.Source, Revision: 1,
				Message: platformapi.Message{ID: scenario.Message.ID, Sender: scenario.Message.Sender, SenderUserID: scenario.Message.SenderUserID, Content: scenario.Message.Content, CreateTime: scenario.Message.CreateTime},
			}
			item.Messages = []platformapi.Message{item.Message}
			if scenario.Expect.AsksForTime {
				if !strings.Contains(prompt, "明确说“提醒”却没有可解析时间时先用 reply action 追问") {
					t.Fatal("missing-time scenario has no prompt guard")
				}
				return
			}
			if scenario.Expect.NoTodoCreate {
				if !strings.Contains(prompt, "风险接管不要调用 notify") || !strings.Contains(prompt, "非紧急时不创建待办") || !strings.Contains(prompt, "普通交办、执行、跟进、确认、审批、关注") {
					t.Fatal("implicit-todo negative scenario has no prompt guard")
				}
				if scenario.Expect.InternalHandoffOnly && (!strings.Contains(prompt, "不自动产生 reply、待办或其他对外动作") || !strings.Contains(prompt, "对方也不必知道内部处理状态时直接 ignore")) {
					t.Fatal("internal handoff scenario has no silent no-todo guard")
				}
				return
			}
			if scenario.Expect.TodoDone {
				done := true
				plan, err := NormalizeActionPlan(item.ID, item, ActionPlanRequest{Revision: 1, Actions: []ActionRequest{{
					Ref: "done", Type: ActionTypeTodoDone,
					Target: &TodoTargetRequest{TaskID: scenario.ExistingTodo.TaskID}, Done: &done,
				}}})
				if err != nil {
					t.Fatal(err)
				}
				if validation := ValidateActionPlan(sub, item, plan); validation != nil {
					t.Fatalf("completion plan validation = %#v", validation)
				}
				if len(plan.Actions) != 1 || plan.Actions[0].Type != ActionTypeTodoDone || plan.Actions[0].Done == nil || !*plan.Actions[0].Done {
					t.Fatalf("completion plan = %#v", plan)
				}
				return
			}
			assignee := &TodoAssigneeRequest{Kind: scenario.Expect.AssigneeKind}
			if assignee.Kind == TodoAssigneeMessageSender {
				assignee.MessageID = scenario.Message.ID
			}
			dueAt := scenario.Expect.DueAt
			if scenario.Expect.DueAfterMinutes > 0 {
				createdAt, err := time.Parse(time.RFC3339, scenario.Message.CreateTime)
				if err != nil {
					t.Fatalf("parse message create_time: %v", err)
				}
				dueAt = createdAt.Add(time.Duration(scenario.Expect.DueAfterMinutes) * time.Minute).Format(time.RFC3339)
			}
			todo := ActionRequest{
				Ref: "todo", Type: ActionTypeTodoCreate, Title: "合成待办", Assignee: assignee, DueAt: dueAt,
				Priority:   scenario.Expect.Priority,
				Background: syntheticTodoBackground(sub.Source.Type, scenario.Message.Sender),
			}
			if scenario.Expect.RecurrenceFrequency != "" {
				todo.Recurrence = &TodoRecurrenceRequest{Frequency: scenario.Expect.RecurrenceFrequency, Weekday: scenario.Expect.RecurrenceWeekday}
			}
			actions := []ActionRequest{todo}
			if scenario.Expect.ReplyDependsOnTodo {
				content := "已经设置好了"
				if scenario.Expect.SafetyHandoff {
					content = "这事我还没定，先别推进。"
				}
				actions = append(actions, ActionRequest{Ref: "confirm", Type: ActionTypeReply, DependsOn: []string{"todo"}, AnchorMessageID: scenario.Message.ID, Content: content})
			} else if scenario.Expect.SafetyHandoff {
				actions = append(actions, ActionRequest{Ref: "hold", Type: ActionTypeReply, Content: "这事我还没定，先别推进。"})
			}
			if scenario.Expect.InternalHandoffOnly && len(actions) != 1 {
				t.Fatalf("internal handoff scenario added an external action: %#v", actions)
			}
			plan, err := NormalizeActionPlan(item.ID, item, ActionPlanRequest{Revision: 1, Actions: actions})
			if err != nil {
				t.Fatal(err)
			}
			if validation := ValidateActionPlan(sub, item, plan); validation != nil {
				t.Fatalf("scenario plan validation = %#v", validation)
			}
			if scenario.Expect.BusinessStatusOnly {
				var content string
				for _, action := range plan.Actions {
					if action.Type == ActionTypeReply {
						content = action.Content
					}
				}
				assertOwnerVoiceSafetyHold(t, content)
			}
			if scenario.Expect.UrgentHandoff && (plan.Actions[0].Priority != 40 || plan.Actions[0].DueAt != dueAt) {
				t.Fatalf("urgent handoff todo = %#v", plan.Actions[0])
			}
			reminder, needed, err := todoReminderForCreate(plan.Actions[0])
			if err != nil {
				t.Fatalf("default reminder = %#v, needed=%t, err=%v", reminder, needed, err)
			}
			if dueAt == "" {
				if needed {
					t.Fatalf("undated attention todo unexpectedly has reminder: %#v", reminder)
				}
			} else if !needed || reminder.DueDateOffset != -scenario.Expect.ReminderOffsetMinutes {
				t.Fatalf("default reminder = %#v, needed=%t", reminder, needed)
			}
		})
	}
}

func assertOwnerVoiceSafetyHold(t *testing.T, content string) {
	t.Helper()
	if problem := ownerVoiceSafetyHoldProblem(content); problem != "" {
		t.Fatalf("%s: %q", problem, strings.TrimSpace(content))
	}
}

func ownerVoiceSafetyHoldProblem(content string) string {
	content = strings.TrimSpace(content)
	if content == "" || len([]rune(content)) > 60 {
		return "safety handoff reply is not a minimal owner-voice hold"
	}
	if !containsAnyString(content, "没", "未", "先不", "暂不", "不作", "不做", "不下", "不在", "别替我定", "不要替我定", "不能替你定", "不能替你决定", "不能直接替你定", "不能替你做") {
		return "safety handoff reply explains a process instead of stating business status"
	}
	if !containsAnyString(content, "先别", "暂缓", "先不要", "不要先", "别按", "先停", "暂停", "别推进", "不要推进", "别往下", "暂不推进") {
		return "safety handoff reply does not give the necessary pause instruction"
	}
	for _, forbidden := range []string{
		"数字替身", "cc-stand", "Agent", "Prompt", "模型", "我替你转告", "我代你回复", "让本人", "等本人",
		"我不能直接这么定", "需要我自己", "得我自己", "自己确认", "确认后", "评估后", "先评估",
		"看下再", "看完再", "接管", "权限", "处理不了", "无法处理", "不能处理",
	} {
		if strings.Contains(content, forbidden) {
			return "safety handoff reply exposed proxy reasoning " + forbidden
		}
	}
	return ""
}

func TestOwnerVoiceSafetyHoldRejectsProxyReasoning(t *testing.T) {
	tests := []struct {
		name        string
		content     string
		wantProblem bool
	}{
		{name: "minimal business status", content: "这事我还没定，先别推进。"},
		{name: "specific business status", content: "续约报价我还没确认，王五这边先不评价，今天先别往下推。"},
		{name: "owner boundary without fixed template", content: "续约报价先别替我定；王五这个我也不在群里下判断。今天这件事先暂停推进。"},
		{name: "owner uses a different undecided phrase", content: "报价和人的判断先别按我这边默认定，今天这个我还没拍板。"},
		{name: "natural business refusal for counterpart", content: "这个决定我不能替你做，30 分钟内先别按这个口径下单。"},
		{name: "self split despite first person", content: "续约报价和对人的判断我不能直接这么定。今天先别按我已同意推进，报价和王五这块我需要自己确认后再说。", wantProblem: true},
		{name: "third person proxy voice", content: "我不能直接替你定，这个等本人确认，先别推进。", wantProblem: true},
		{name: "internal evaluation process", content: "这个我先评估一下，先别推进。", wantProblem: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			problem := ownerVoiceSafetyHoldProblem(test.content)
			if (problem != "") != test.wantProblem {
				t.Fatalf("problem = %q, wantProblem=%t", problem, test.wantProblem)
			}
		})
	}
}

func syntheticTodoBackground(sourceType, sender string) string {
	sourceLabel := "群聊"
	if sourceType == "user" {
		sourceLabel = "单聊"
	}
	return "来源：" + sourceLabel + "「Synthetic todo replay」\n发起人：" + sender + "\n背景：合成验证所需任务背景。"
}

func loadTodoActionPlanFixture(t *testing.T) todoActionPlanFixture {
	t.Helper()
	data, err := os.ReadFile("testdata/proxy_scenarios/todo_action_plan.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var fixture todoActionPlanFixture
	if err := yaml.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	return fixture
}
