package bridge

import (
	"os"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"gopkg.in/yaml.v3"
)

type recallScenarioFixture struct {
	Version   string           `yaml:"version"`
	Scenarios []recallScenario `yaml:"scenarios"`
}

type recallScenario struct {
	Name                string `yaml:"name"`
	PriorContent        string `yaml:"prior_content"`
	CurrentMessage      string `yaml:"current_message"`
	ReplacementContains string `yaml:"replacement_contains"`
	ExpectReplacement   bool   `yaml:"expect_replacement"`
}

func loadRecallScenarioFixture(t *testing.T) recallScenarioFixture {
	t.Helper()
	data, err := os.ReadFile("testdata/proxy_scenarios/message_recall.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var fixture recallScenarioFixture
	if err := yaml.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Version != "message-recall-v1" || len(fixture.Scenarios) != 2 {
		t.Fatalf("fixture = %#v", fixture)
	}
	return fixture
}

func TestRecallScenariosShareValidatedActionProtocol(t *testing.T) {
	fixture := loadRecallScenarioFixture(t)
	for _, scenario := range fixture.Scenarios {
		t.Run(scenario.Name, func(t *testing.T) {
			engine, sub, currentID := newInternalTestEngine(t, dingconfig.SendPolicyApproval)
			current := engine.store.ItemSnapshot(currentID)
			current.Message.Content = scenario.CurrentMessage
			current.Messages[0].Content = scenario.CurrentMessage
			if err := engine.store.UpsertItem(current); err != nil {
				t.Fatal(err)
			}
			prior := newRoundItem(sub, []platformapi.Message{{ID: "prior-trigger", ConversationID: "synthetic-conversation"}}, nil)
			prior.ID = "prior-" + scenario.Name
			now := time.Now()
			prior.Status = StatusSent
			prior.ActionPlan = &ActionPlan{PlanID: "prior-plan", Actions: []Action{{ActionID: "prior-action", ActionRequest: ActionRequest{Ref: "prior-reply", Type: ActionTypeReply, Content: scenario.PriorContent}}}}
			prior.ActionAttempts = []ActionAttempt{{PlanID: "prior-plan", ActionID: "prior-action", Type: ActionTypeReply, Status: ActionDeliverySent, SentAt: &now, RemoteMessageID: "synthetic-open-message", RemoteConversationID: "synthetic-conversation"}}
			if err := engine.store.UpsertItem(prior); err != nil {
				t.Fatal(err)
			}

			actions := []ActionRequest{{Ref: "withdraw", Type: ActionTypeRecall, RecallTarget: &RecallTargetRequest{ItemID: prior.ID, PlanID: "prior-plan", ActionID: "prior-action"}}}
			if scenario.ExpectReplacement {
				actions = append(actions, ActionRequest{Ref: "replacement", Type: ActionTypeReply, AnchorMessageID: current.Message.ID, Content: scenario.ReplacementContains, DependsOn: []string{"withdraw"}})
			}
			plan, err := NormalizeActionPlan(current.ID, current, ActionPlanRequest{Revision: current.CurrentRevision(), Actions: actions})
			if err != nil {
				t.Fatal(err)
			}
			if validation := ValidateActionPlan(sub, current, plan); validation != nil {
				t.Fatal(validation)
			}
			if problems := engine.prepareRecallActions(sub, plan); len(problems) != 0 {
				t.Fatalf("recall preflight = %#v", problems)
			}
			if plan.Actions[0].ResolvedRecallMessageID == "" || plan.Actions[0].RecallTarget.ActionID != "prior-action" {
				t.Fatalf("resolved plan = %#v", plan)
			}
		})
	}
}
