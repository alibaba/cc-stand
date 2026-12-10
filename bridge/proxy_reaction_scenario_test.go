package bridge

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
	"gopkg.in/yaml.v3"
)

type proxyReactionFixture struct {
	Scenarios []proxyReactionScenario `yaml:"scenarios"`
}

type proxyReactionScenario struct {
	Name           string   `yaml:"name"`
	Content        string   `yaml:"content"`
	ReactionKind   string   `yaml:"reaction_kind"`
	Reaction       string   `yaml:"reaction"`
	ExpectedTool   string   `yaml:"expected_tool"`
	ForbiddenTools []string `yaml:"forbidden_tools"`
}

func loadProxyReactionScenarios(t *testing.T) []proxyReactionScenario {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "proxy_scenarios", "reaction_only.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture proxyReactionFixture
	if err := yaml.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Scenarios) == 0 {
		t.Fatal("reaction-only proxy scenario fixture is empty")
	}
	return fixture.Scenarios
}

func TestProxyReactionOnlyScenarios(t *testing.T) {
	for _, scenario := range loadProxyReactionScenarios(t) {
		scenario := scenario
		t.Run(scenario.Name, func(t *testing.T) {
			var engine *Engine
			lt := newLateT(t)
			agent := &stubAgent{behaviors: []stubBehavior{{respond: func(prompt string) string {
				itemID := extractTestItemID(prompt, engine)
				var err error
				switch scenario.ReactionKind {
				case "react":
					_, err = engine.InternalReact(context.Background(), itemID, scenario.Reaction, false)
				case "react-text":
					_, err = engine.InternalReactText(context.Background(), itemID, scenario.Reaction)
				default:
					lt.Fatalf("unknown reaction kind %q", scenario.ReactionKind)
				}
				if err != nil {
					lt.Errorf("reaction command failed: %v", err)
				}
				return ""
			}}}}
			var sub dingconfig.SubscriptionConfig
			engine, sub = newRoundTestEngine(t, agent)
			setReactionTestSendPolicy(engine, &sub, dingconfig.SendPolicyAuto)
			engine.platforms[sub.Platform] = dingtalkdws.New(map[string]any{
				"dws_bin": fakeTextEmotionDWS(t, filepath.Join(t.TempDir(), "dws-calls.log")),
			})
			engine.EnqueueMessage(sub, testMessage("fixture-"+scenario.Name, scenario.Content))
			waitForReactionRound(t, engine)

			item := soleOpenItem(engine)
			if item.Status != StatusSent || item.SentAt == nil || item.ReactionSentAt == nil {
				t.Fatalf("scenario item = %#v, want sent with reaction timestamp", item)
			}
			if item.ReplyDraft != "" || item.Decision != nil {
				t.Fatalf("reaction-only scenario fabricated another terminal action: %#v", item)
			}
		})
	}
}

func assertReactionReplayTools(t *testing.T, scenario proxyReactionScenario, events []EventRecord) {
	t.Helper()
	var successfulExpected bool
	var expectedToolPending bool
	for _, event := range events {
		input := " " + strings.ToLower(strings.TrimSpace(event.ToolInput)) + " "
		if event.Type == "tool_use" && strings.Contains(input, strings.ToLower(scenario.ExpectedTool)) {
			expectedToolPending = true
		}
		if event.Type == "tool_result" && expectedToolPending {
			result := strings.ToLower(event.ToolResult)
			if event.ToolStatus == "completed" && event.Error == "" &&
				(strings.Contains(result, `"status":"reacted"`) || strings.Contains(result, `"status":"text_reacted"`)) {
				successfulExpected = true
			}
			expectedToolPending = false
		}
		for _, forbidden := range scenario.ForbiddenTools {
			if event.Type == "tool_use" && strings.Contains(input, strings.ToLower(forbidden)) {
				t.Fatalf("model replay used forbidden terminal tool %q: %#v", forbidden, event)
			}
		}
	}
	if !successfulExpected {
		t.Fatalf("model replay did not record successful %s tool call: %#v", scenario.ReactionKind, events)
	}
}
