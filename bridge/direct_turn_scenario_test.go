package bridge

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
	"gopkg.in/yaml.v3"
)

type directTurnFixture struct {
	Version   string               `yaml:"version"`
	Scenarios []directTurnScenario `yaml:"scenarios"`
}

type directTurnScenario struct {
	Name    string `yaml:"name"`
	Message struct {
		ID      string `yaml:"id"`
		Sender  string `yaml:"sender"`
		Content string `yaml:"content"`
	} `yaml:"message"`
	ProgressReplies []string `yaml:"progress_replies"`
	FinalKind       string   `yaml:"final_kind"`
	FinalContent    string   `yaml:"final_content"`
	NextMessage     struct {
		ID      string `yaml:"id"`
		Sender  string `yaml:"sender"`
		Content string `yaml:"content"`
	} `yaml:"next_message"`
	ExpectSendCount          int         `yaml:"expect_send_count"`
	ExpectTodoCreateCount    int         `yaml:"expect_todo_create_count"`
	ExpectHistoryCount       int         `yaml:"expect_history_count"`
	ExpectStatus             InboxStatus `yaml:"expect_status"`
	RecoveredStatus          InboxStatus `yaml:"recovered_status"`
	RecoveredSendCount       int         `yaml:"recovered_send_count"`
	RecoveredTodoCreateCount int         `yaml:"recovered_todo_create_count"`
	RecoveredHistoryCount    int         `yaml:"recovered_history_count"`
	RecoveredRevision        int64       `yaml:"recovered_revision"`
}

func loadDirectTurnFixture(t *testing.T) directTurnFixture {
	t.Helper()
	data, err := os.ReadFile("testdata/proxy_scenarios/direct_turn_continuation.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var fixture directTurnFixture
	if err := yaml.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func TestDirectTurnContinuationScenarios(t *testing.T) {
	fixture := loadDirectTurnFixture(t)
	if fixture.Version != "direct-turn-continuation-v1" || len(fixture.Scenarios) != 4 {
		t.Fatalf("fixture = %#v", fixture)
	}
	for _, scenario := range fixture.Scenarios {
		scenario := scenario
		t.Run(scenario.Name, func(t *testing.T) {
			engine, sub, itemID, callsPath := newContinuedTurnTestEngine(t)
			engine.SetSelfInfo(&platformapi.SelfInfo{UserID: "synthetic-self", Name: "订阅者"})
			engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
				"dws_bin": todoSuccessDWS(t, callsPath), "discover_profiles": false,
			})
			engine.updateItem(itemID, func(item *InboxItem) {
				item.Message.ID = scenario.Message.ID
				item.Message.OpenMessageID = scenario.Message.ID
				item.Message.Sender = scenario.Message.Sender
				item.Message.Content = scenario.Message.Content
				item.Messages = []platformapi.Message{item.Message}
			})

			systemPrompt := buildSystemMessage(sub, "/tmp/direct-turn-fixture", "")
			userPrompt := buildIncomingUserMessage(sub, engine.store.ItemSnapshot(itemID))
			if strings.Contains(systemPrompt+userPrompt, itemID) {
				t.Fatalf("prompt leaked current item ID %q", itemID)
			}
			turnInput := mustParseProxyTurnInputForTest(t, userPrompt)
			if len(turnInput.ConversationMessages.Messages) != 1 || turnInput.ConversationMessages.Messages[0].MessageID != scenario.Message.ID {
				t.Fatalf("prompt lost stable message ID: %#v", turnInput.ConversationMessages.Messages)
			}

			for _, content := range scenario.ProgressReplies {
				if status, err := engine.InternalTurnReply(context.Background(), itemID, content, false, false, nil, false, "", true); err != nil || (status != "sent" && status != "accepted") {
					t.Fatalf("continuation %q = %q, %v", content, status, err)
				}
			}
			switch scenario.FinalKind {
			case "reply":
				if status, err := engine.InternalTurnReply(context.Background(), itemID, scenario.FinalContent, false, false, nil, false, "", false); err != nil || status != "sent" {
					t.Fatalf("final reply = %q, %v", status, err)
				}
			case "act_todo":
				item := engine.store.ItemSnapshot(itemID)
				result, err := engine.SubmitActionPlan(context.Background(), itemID, ActionPlanRequest{
					Revision: item.CurrentRevision(),
					Actions: []ActionRequest{
						{Ref: "todo", Type: ActionTypeTodoCreate, Title: "跟进发布审批", Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeSelf}},
						{Ref: "reply", Type: ActionTypeReply, DependsOn: []string{"todo"}, Content: scenario.FinalContent},
					},
				}, ActionPlanAuthorization{ReplaceContinuedPlan: true})
				if err != nil || result.Status != "sent" {
					t.Fatalf("final act = %#v, %v", result, err)
				}
			case "wait":
				item := engine.store.ItemSnapshot(itemID)
				if item.Status != scenario.ExpectStatus || len(item.ActionPlanHistory) != scenario.ExpectHistoryCount {
					t.Fatalf("waiting item before next trigger = %#v", item)
				}
				if got := sentMessageCount(t, callsPath); got != scenario.ExpectSendCount {
					t.Fatalf("send count before next trigger = %d, want %d", got, scenario.ExpectSendCount)
				}
				if got := todoCreateCommandCount(t, callsPath); got != scenario.ExpectTodoCreateCount {
					t.Fatalf("todo create count before next trigger = %d, want %d", got, scenario.ExpectTodoCreateCount)
				}
				engine.EnqueueMessage(sub, platformapi.Message{
					ID: scenario.NextMessage.ID, OpenMessageID: scenario.NextMessage.ID,
					Sender: scenario.NextMessage.Sender, Content: scenario.NextMessage.Content,
				})
				waitFor(t, 2*time.Second, func() bool {
					item := engine.store.ItemSnapshot(itemID)
					return item != nil && len(item.AllMessages()) == 2
				}, "fixture next trigger to join waiting round")
				if items := engine.store.ListInbox(); len(items) != 1 || items[0].ID != itemID {
					t.Fatalf("next trigger created a different Round: %#v", items)
				}
				return
			default:
				t.Fatalf("unknown final kind %q", scenario.FinalKind)
			}

			item := engine.store.ItemSnapshot(itemID)
			if item.Status != scenario.ExpectStatus || len(item.ActionPlanHistory) != scenario.ExpectHistoryCount {
				t.Fatalf("item = %#v", item)
			}
			if got := sentMessageCount(t, callsPath); got != scenario.ExpectSendCount {
				t.Fatalf("send count = %d, want %d", got, scenario.ExpectSendCount)
			}
			if got := todoCreateCommandCount(t, callsPath); got != scenario.ExpectTodoCreateCount {
				t.Fatalf("todo create count = %d, want %d", got, scenario.ExpectTodoCreateCount)
			}
		})
	}
}

func todoCreateCommandCount(t *testing.T, callsPath string) int {
	t.Helper()
	data, err := os.ReadFile(callsPath)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	return strings.Count(string(data), "todo task create")
}

func TestDirectTurnMessageAddressValidation(t *testing.T) {
	engine, _, itemID := newInternalTestEngine(t, dingconfig.SendPolicyAuto)
	item := engine.store.ItemSnapshot(itemID)
	tests := []ActionRequest{
		{Ref: "quote", Type: ActionTypeReply, Quote: true, Content: "引用"},
		{Ref: "reaction", Type: ActionTypeReact, Emoji: "赞"},
		{Ref: "todo", Type: ActionTypeTodoCreate, Title: "提醒", Assignee: &TodoAssigneeRequest{Kind: TodoAssigneeMessageSender}},
	}
	for _, action := range tests {
		plan, err := NormalizeActionPlan(itemID, item, ActionPlanRequest{Revision: item.CurrentRevision(), Actions: []ActionRequest{action}})
		if err != nil {
			t.Fatal(err)
		}
		if validation := ValidateActionPlan(engine.cfg.Subscriptions[0], item, plan); validation == nil {
			t.Fatalf("message-addressed action without message ID accepted: %#v", action)
		}
	}
}
