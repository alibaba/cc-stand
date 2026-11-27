package dingconfig

import (
	"encoding/json"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func decodeTriggerMatchYAML(t *testing.T, doc string) (*TriggerMatch, error) {
	t.Helper()
	var wrapper struct {
		TriggerMatch *TriggerMatch `yaml:"trigger_match"`
	}
	err := yaml.Unmarshal([]byte(doc), &wrapper)
	return wrapper.TriggerMatch, err
}

func decodeTriggerMatchJSON(t *testing.T, doc string) (*TriggerMatch, error) {
	t.Helper()
	var wrapper struct {
		TriggerMatch *TriggerMatch `json:"trigger_match"`
	}
	err := json.Unmarshal([]byte(doc), &wrapper)
	return wrapper.TriggerMatch, err
}

// The target shape from the work order: "正文含『新建CR』且 含『仓库：X』且
// 评审人含我" must be expressible in one config node.
func TestTriggerMatchParsesAndValidatesTargetShape(t *testing.T) {
	doc := `
trigger_match:
  all:
    - contains: "新建CR"
    - field: content
      contains: "仓库：example-org/example-repo"
    - contains: "{me}"
`
	for _, tc := range []struct {
		name   string
		decode func(*testing.T, string) (*TriggerMatch, error)
		doc    string
	}{
		{"yaml", decodeTriggerMatchYAML, doc},
		{"json", decodeTriggerMatchJSON, `{"trigger_match":{"all":[{"contains":"新建CR"},{"field":"content","contains":"仓库：example-org/example-repo"},{"contains":"{me}"}]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node, err := tc.decode(t, tc.doc)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if err := ValidateTriggerMatch(node); err != nil {
				t.Fatalf("validate: %v", err)
			}
			if node == nil || len(node.All) != 3 {
				t.Fatalf("parsed node = %#v, want three all-children", node)
			}
			sub := SubscriptionConfig{TriggerMatch: node}
			if !sub.HasTriggerMatch() || sub.TriggerMatchConditionCount() != 3 {
				t.Fatalf("condition count = %d, want 3", sub.TriggerMatchConditionCount())
			}
		})
	}
}

func TestTriggerMatchRejectsUnknownKeys(t *testing.T) {
	// A typo must not silently drop a condition: dropping one instrument from a
	// conjunction widens the trigger, which is the fail-open direction.
	if _, err := decodeTriggerMatchYAML(t, "trigger_match:\n  all:\n    - contians: \"新建CR\"\n"); err == nil {
		t.Fatal("yaml: misspelled condition key must not be accepted")
	}
	if _, err := decodeTriggerMatchJSON(t, `{"trigger_match":{"all":[{"contians":"新建CR"}]}}`); err == nil {
		t.Fatal("json: misspelled condition key must not be accepted")
	}
	if _, err := decodeTriggerMatchYAML(t, "trigger_match:\n  every:\n    - contains: \"x\"\n"); err == nil {
		t.Fatal("yaml: unknown group key must not be accepted")
	}
	if err := ValidateTriggerMatch(&TriggerMatch{Contains: "x", In: []string{"y"}}); err == nil {
		t.Fatal("a condition carrying two operators must be rejected")
	}
}

func TestTriggerMatchValidationRejectsInvalidShapes(t *testing.T) {
	cases := []struct {
		name string
		doc  string
		want string
	}{
		{
			name: "empty root object",
			doc:  `{"trigger_match":{}}`,
			want: "condition needs exactly one",
		},
		{
			name: "empty all group",
			doc:  `{"trigger_match":{"all":[]}}`,
			want: "group must not be empty",
		},
		{
			name: "all and any combined",
			doc:  `{"trigger_match":{"all":[{"contains":"x"}],"any":[{"contains":"y"}]}}`,
			want: "all and any cannot be combined",
		},
		{
			name: "group with condition fields",
			doc:  `{"trigger_match":{"all":[{"contains":"x"}],"field":"content"}}`,
			want: "a group cannot carry condition fields",
		},
		{
			name: "two operators on one condition",
			doc:  `{"trigger_match":{"all":[{"contains":"x","matches":"y"}]}}`,
			want: "exactly one of contains, matches, in, not_in",
		},
		{
			name: "blank contains",
			doc:  `{"trigger_match":{"contains":"   "}}`,
			want: "value must not be blank",
		},
		{
			name: "empty in list",
			doc:  `{"trigger_match":{"field":"sender","in":[]}}`,
			want: "value list must not be empty",
		},
		{
			name: "blank in value",
			doc:  `{"trigger_match":{"field":"sender","in":["  "]}}`,
			want: "value must not be blank",
		},
		{
			name: "unknown field",
			doc:  `{"trigger_match":{"field":"is_self","in":["true"]}}`,
			want: "unknown field",
		},
		{
			name: "invalid regex",
			doc:  `{"trigger_match":{"matches":"([unclosed"}}`,
			want: "invalid regular expression",
		},
		{
			name: "me token on a non-content field",
			doc:  `{"trigger_match":{"field":"sender","contains":"{me}"}}`,
			want: "only supported on the content field",
		},
		{
			name: "me token inside a regex",
			doc:  `{"trigger_match":{"matches":"评审人.*{me}"}}`,
			want: "only supported by contains",
		},
		{
			name: "escaped brace token in a regex",
			// `\{me\}` looks like the token but compiles to a literal that never
			// matches the expanded `@真名`; rejecting it keeps the silent
			// never-triggers failure mode out of the config surface.
			doc:  `{"trigger_match":{"matches":"评审人.*\\{me\\}"}}`,
			want: "only supported by contains",
		},
		{
			name: "me token inside a set value",
			doc:  `{"trigger_match":{"in":["{me}"]}}`,
			want: "only supported by contains",
		},
		{
			name: "three nested groups",
			doc:  `{"trigger_match":{"all":[{"any":[{"all":[{"contains":"x"}]}]}]}}`,
			want: "at most 2 levels deep",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node, err := decodeTriggerMatchJSON(t, tc.doc)
			if err != nil {
				// A strict-decode rejection is a valid failure for this shape too.
				if !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("decode error = %v, want one containing %q", err, tc.want)
				}
				return
			}
			err = ValidateTriggerMatch(node)
			if err == nil {
				t.Fatalf("shape %s was accepted, want error containing %q", tc.doc, tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

func TestTriggerMatchValidationAcceptsBoundedShapes(t *testing.T) {
	cases := []string{
		`{"trigger_match":{"contains":"x"}}`,
		`{"trigger_match":{"matches":"^\\[审批\\]\\s*CR"}}`,
		`{"trigger_match":{"field":"sender_user_id","in":["peer-uid"]}}`,
		`{"trigger_match":{"field":"sender_open_id","not_in":["open-bot"]}}`,
		`{"trigger_match":{"any":[{"contains":"A"},{"contains":"B"}]}}`,
		`{"trigger_match":{"all":[{"contains":"A"},{"any":[{"matches":"B"},{"contains":"C"}]}]}}`,
		`{"trigger_match":{"field":"content","contains":"评审人：{me}"}}`,
	}
	for _, doc := range cases {
		node, err := decodeTriggerMatchJSON(t, doc)
		if err != nil {
			t.Fatalf("%s: decode: %v", doc, err)
		}
		if err := ValidateTriggerMatch(node); err != nil {
			t.Fatalf("%s: validate: %v", doc, err)
		}
	}
}

func TestTriggerMatchBoundsAreEnforced(t *testing.T) {
	tooMany := make([]string, MaxTriggerMatchSetValues+1)
	for i := range tooMany {
		tooMany[i] = "v"
	}
	inNode := &TriggerMatch{Field: "sender", In: tooMany}
	if err := ValidateTriggerMatch(inNode); err == nil || !strings.Contains(err.Error(), "at most 32 values") {
		t.Fatalf("oversized in list error = %v", err)
	}

	children := make([]TriggerMatch, MaxTriggerMatchConditions+1)
	for i := range children {
		children[i] = TriggerMatch{Contains: "x"}
	}
	if err := ValidateTriggerMatch(&TriggerMatch{All: children}); err == nil || !strings.Contains(err.Error(), "at most 32 conditions") {
		t.Fatalf("oversized condition tree error = %v", err)
	}

	longPattern := strings.Repeat("a", MaxTriggerMatchPatternBytes+1)
	if err := ValidateTriggerMatch(&TriggerMatch{Matches: longPattern}); err == nil || !strings.Contains(err.Error(), "pattern exceeds") {
		t.Fatalf("oversized pattern error = %v", err)
	}

	longValue := strings.Repeat("x", MaxTriggerMatchValueBytes+1)
	if err := ValidateTriggerMatch(&TriggerMatch{Contains: longValue}); err == nil || !strings.Contains(err.Error(), "value exceeds") {
		t.Fatalf("oversized contains value error = %v", err)
	}
}

// TestConfigValidateRejectsInvalidTriggerMatch pins that the api/Load path rejects
// the same shapes Config.Validate runs on every save.
func TestConfigValidateRejectsInvalidTriggerMatch(t *testing.T) {
	cfg := func(node *TriggerMatch) *Config {
		c := &Config{Subscriptions: []SubscriptionConfig{{
			ID: "sub_x", Platform: "dingtalkdws", SendPolicy: SendPolicyApproval,
			Source:          SourceConfig{Type: "group", Target: "cid-x"},
			TriggerMatch:    node,
			ExecutionPolicy: ExecutionPolicyAuto,
		}}}
		c.ApplyDefaults()
		return c
	}
	if err := cfg(&TriggerMatch{Matches: "([unclosed"}).Validate(); err == nil {
		t.Fatal("Config.Validate must reject an uncompilable regex")
	} else if !strings.Contains(err.Error(), `subscription "sub_x"`) {
		t.Fatalf("error must name the subscription: %v", err)
	}
	if err := cfg(&TriggerMatch{All: []TriggerMatch{{Contains: "x"}}, Field: "content"}).Validate(); err == nil {
		t.Fatal("Config.Validate must reject a group carrying condition fields")
	}
	if err := cfg(nil).Validate(); err != nil {
		t.Fatalf("nil trigger_match must validate: %v", err)
	}
}

// TestSubscriptionTriggerMatchRoundTrip covers YAML/JSON round-trip and the
// Clone() snapshot detachment requirement.
func TestSubscriptionTriggerMatchRoundTrip(t *testing.T) {
	sub := SubscriptionConfig{
		ID: "sub_x", Platform: "dingtalkdws", SendPolicy: SendPolicyApproval,
		Source:          SourceConfig{Type: "group", Target: "cid-x"},
		TriggerKeywords: []string{"新建CR"},
		TriggerMatch: &TriggerMatch{
			All: []TriggerMatch{
				{Contains: "新建CR"},
				{Field: TriggerMatchFieldSenderUserID, NotIn: []string{"peer-uid"}},
			},
		},
	}
	data, err := yaml.Marshal(sub)
	if err != nil {
		t.Fatal(err)
	}
	var decoded SubscriptionConfig
	if err := yaml.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("yaml round-trip: %v", err)
	}
	if err := ValidateTriggerMatch(decoded.TriggerMatch); err != nil {
		t.Fatalf("round-tripped node must validate: %v", err)
	}
	if decoded.TriggerMatch.All[1].NotIn[0] != "peer-uid" {
		t.Fatalf("round-tripped node = %#v", decoded.TriggerMatch)
	}

	jsonData, err := json.Marshal(sub)
	if err != nil {
		t.Fatal(err)
	}
	var jsonDecoded SubscriptionConfig
	if err := json.Unmarshal(jsonData, &jsonDecoded); err != nil {
		t.Fatalf("json round-trip: %v", err)
	}
	if jsonDecoded.TriggerMatch == nil || len(jsonDecoded.TriggerMatch.All) != 2 {
		t.Fatalf("json round-tripped node = %#v", jsonDecoded.TriggerMatch)
	}

	out := &Config{Subscriptions: []SubscriptionConfig{sub}}
	out.ApplyDefaults()
	clone := out.Clone()
	if clone.Subscriptions[0].TriggerMatch == out.Subscriptions[0].TriggerMatch {
		t.Fatal("Clone must detach the trigger_match pointer")
	}
	clone.Subscriptions[0].TriggerMatch.All[1].NotIn[0] = "mutated"
	if out.Subscriptions[0].TriggerMatch.All[1].NotIn[0] != "peer-uid" {
		t.Fatal("Clone must deep-copy nested condition slices")
	}
}

// TestSubscriptionWithoutTriggerMatchKeepsLegacyShape pins the zero-perturbation
// requirement on the serialized form: an old subscription must not gain a
// trigger_match key.
func TestSubscriptionWithoutTriggerMatchKeepsLegacyShape(t *testing.T) {
	sub := SubscriptionConfig{
		ID: "sub_legacy", Platform: "dingtalkdws", SendPolicy: SendPolicyApproval,
		Source: SourceConfig{Type: "user", Target: "u1"}, TriggerKeywords: []string{"帮忙"},
	}
	data, err := json.Marshal(sub)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "trigger_match") {
		t.Fatalf("legacy subscription must not serialize trigger_match: %s", data)
	}
	data, err = yaml.Marshal(sub)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "trigger_match") {
		t.Fatalf("legacy subscription must not serialize trigger_match: %s", data)
	}
}

// A `{me}` buried in a longer string is honored as written, so it cannot be an
// error — a group message that literally spells 评审人：@真名 does match. What it
// never gets is the platform's authoritative mention verdict, and notification
// cards do not spell the account name, so the condition silently never fires.
// That is the "works but not how you meant it" class, which is what Lint is for.
func TestTriggerMatchMeWitnessWarnings(t *testing.T) {
	cases := []struct {
		name     string
		node     *TriggerMatch
		wantPath string
		wantWarn int
	}{
		{name: "no tree", node: nil, wantWarn: 0},
		{name: "bare token is the supported form", node: &TriggerMatch{Contains: TriggerMatchMeToken}, wantWarn: 0},
		{name: "token with padding is still the bare form", node: &TriggerMatch{Contains: "  {me}  "}, wantWarn: 0},
		{name: "no token at all", node: &TriggerMatch{Contains: "新建CR"}, wantWarn: 0},
		{
			name:     "compound condition warns",
			node:     &TriggerMatch{Contains: "评审人：{me}"},
			wantPath: "trigger_match.contains",
			wantWarn: 1,
		},
		{
			name: "nested path is reported",
			node: &TriggerMatch{All: []TriggerMatch{
				{Contains: "新建CR"},
				{Any: []TriggerMatch{{Contains: "x"}, {Contains: "评审人：{me}"}}},
			}},
			wantPath: "trigger_match.all[1].any[1].contains",
			wantWarn: 1,
		},
		{
			name:     "one warning per compound condition",
			node:     &TriggerMatch{All: []TriggerMatch{{Contains: "评审人：{me}"}, {Contains: "抄送：{me}"}, {Contains: "{me}"}}},
			wantPath: "trigger_match.all[0].contains",
			wantWarn: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			warnings := TriggerMatchMeWitnessWarnings("trigger_match", tc.node)
			if len(warnings) != tc.wantWarn {
				t.Fatalf("warnings = %+v, want %d", warnings, tc.wantWarn)
			}
			if tc.wantWarn == 0 {
				return
			}
			if warnings[0].Path != tc.wantPath {
				t.Errorf("path = %q, want %q", warnings[0].Path, tc.wantPath)
			}
			for _, want := range []string{"权威 @ 判定", "再用 all 叠加其他条件"} {
				if !strings.Contains(warnings[0].Message, want) {
					t.Errorf("message lacks %q: %s", want, warnings[0].Message)
				}
			}
		})
	}
}

// The warning has to reach the operator through the surfaces that already list
// config warnings (server start log and `cc-stand doctor`), not only through the
// flag that happened to set it.
func TestConfigLintSurfacesTriggerMatchMeWitnessWarning(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Subscriptions = []SubscriptionConfig{{
		ID:           "sub-warn",
		Name:         "Code助手",
		TriggerMatch: &TriggerMatch{All: []TriggerMatch{{Contains: "新建CR"}, {Contains: "评审人：{me}"}}},
	}}
	warnings := cfg.Lint()
	if len(warnings) != 1 {
		t.Fatalf("warnings = %+v, want exactly one", warnings)
	}
	if warnings[0].Path != "subscriptions[sub-warn].trigger_match.all[1].contains" {
		t.Fatalf("path = %q", warnings[0].Path)
	}
	// A subscription whose tree uses the supported form stays quiet, so the
	// warning keeps its meaning as a signal.
	cfg.Subscriptions[0].TriggerMatch = &TriggerMatch{All: []TriggerMatch{{Contains: "新建CR"}, {Contains: TriggerMatchMeToken}}}
	if got := cfg.Lint(); len(got) != 0 {
		t.Fatalf("supported form warned: %+v", got)
	}
}
