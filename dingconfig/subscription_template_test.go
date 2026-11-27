package dingconfig

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func templateFixtureSubscription() SubscriptionConfig {
	enabled := true
	allowSend := true
	return SubscriptionConfig{
		ID:   "sub_source",
		Name: "Code助手",
		Source: SourceConfig{
			Type:           "user",
			Target:         "122003",
			TargetOpenID:   "open-source",
			ConversationID: "cid-source",
			Profile:        "ding-source",
		},
		Mode:               "translate_private",
		SendPolicy:         "always",
		ExecutionPolicy:    "auto",
		Enabled:            &enabled,
		AllowExtendedSend:  allowSend,
		Rules:              "只交接仓库 {{repo}} 的 CR；评审人判据 {{reviewer}}。",
		ExecutionRules:     "受理命令用 {{peer_cli}} work-item admit；仓库 {{repo}}。",
		ReplyRules:         "回执点名 {{tracker}}，不承诺状态消息。",
		TriggerKeywords:    []string{"新建CR", "{{reviewer}} 邀请您评审"},
		ReactionScope:      "triggered",
		DreamEnabled:       true,
		SkipIfOwnerReplied: boolPtr(true),
		PromptProfile: PromptProfileConfig{
			Role:   "handoff",
			Risk:   "balanced",
			Source: "## 工作角色 · 需求交接\n\n- 只交接 {{repo}} 的需求，跟踪入口 {{tracker}}。",
		},
	}
}

func boolPtr(value bool) *bool { return &value }

// A template is a rules-surface artifact. If it ever carried send authority or
// routing identity, importing one would silently hand somebody else's
// subscription auto-send or rebind it to the exporter's chat.
func TestSubscriptionRulesTemplateCarriesRulesSurfaceOnly(t *testing.T) {
	template, err := NewSubscriptionRulesTemplate(templateFixtureSubscription(), SubscriptionRulesTemplateOrigin{
		SubscriptionID: "sub_source", Name: "Code助手", CCStandVersion: "v2.6.5",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := template.Validate(); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := EncodeSubscriptionRulesTemplate(&buf, template); err != nil {
		t.Fatal(err)
	}
	encoded := buf.String()
	for _, forbidden := range []string{
		"send_policy", "allow_extended_send", "execution_policy", `"enabled"`,
		"target_open_id", "conversation_id", `"target"`, `"profile"`, "reaction_scope",
		"dream_enabled", "skip_if_owner_replied", "proxy_agent", "work_dir",
	} {
		if strings.Contains(encoded, forbidden) {
			t.Errorf("template carries %s, which must not travel:\n%s", forbidden, encoded)
		}
	}
	for _, want := range []string{`"rules"`, `"execution_rules"`, `"reply_rules"`, `"trigger_keywords"`, `"prompt_profile"`, `"suggested_name"`} {
		if !strings.Contains(encoded, want) {
			t.Errorf("template lost %s:\n%s", want, encoded)
		}
	}
}

func TestSubscriptionRulesTemplateDeclaresPlaceholdersOnceInOrder(t *testing.T) {
	sub := templateFixtureSubscription()
	sub.Rules = "{{repo}} 与 {{reviewer}}，再重复一次 {{repo}}"
	sub.ExecutionRules = ""
	sub.ReplyRules = ""
	sub.TriggerKeywords = nil
	sub.PromptProfile = PromptProfileConfig{}
	template, err := NewSubscriptionRulesTemplate(sub, SubscriptionRulesTemplateOrigin{SubscriptionID: sub.ID})
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(template.Params))
	for _, param := range template.Params {
		got = append(got, param.Name)
	}
	if strings.Join(got, ",") != "repo,reviewer" {
		t.Fatalf("params = %v, want [repo reviewer]", got)
	}
}

// Only `{{ … }}` spans are judged. A stray `}}` stays literal text on purpose:
// prompt rules legitimately quote JSON, and policing closing braces would refuse
// them for no safety gain.
func TestSubscriptionRulesTemplateRejectsMalformedPlaceholder(t *testing.T) {
	for _, text := range []string{
		"仓库 {{Repo}}",      // 大写
		"仓库 {{}}",          // 空名
		"仓库 {{repo-name}}", // 非法字符
		"仓库 {{repo",        // 未闭合
		"仓库 {{1repo}}",     // 数字开头
	} {
		sub := templateFixtureSubscription()
		sub.Rules = text
		if _, err := NewSubscriptionRulesTemplate(sub, SubscriptionRulesTemplateOrigin{SubscriptionID: sub.ID}); err == nil {
			t.Errorf("placeholder %q was accepted", text)
		}
	}
}

func TestSubscriptionRulesTemplateValidateRejectsInconsistentParams(t *testing.T) {
	newTemplate := func(mutate func(*SubscriptionRulesTemplate)) SubscriptionRulesTemplate {
		template, err := NewSubscriptionRulesTemplate(templateFixtureSubscription(), SubscriptionRulesTemplateOrigin{SubscriptionID: "sub_source"})
		if err != nil {
			t.Fatal(err)
		}
		mutate(&template)
		return template
	}
	cases := []struct {
		name    string
		mutate  func(*SubscriptionRulesTemplate)
		wantErr string
	}{
		{"declared but unused", func(t *SubscriptionRulesTemplate) {
			t.Params = append(t.Params, SubscriptionTemplateParam{Name: "unused"})
		}, "在正文里没有出现"},
		{"used but undeclared", func(t *SubscriptionRulesTemplate) {
			t.Params = t.Params[:0]
		}, "未声明的参数"},
		{"duplicate declaration", func(t *SubscriptionRulesTemplate) {
			t.Params = append(t.Params, SubscriptionTemplateParam{Name: "repo"})
		}, "重复声明"},
		{"illegal param name", func(t *SubscriptionRulesTemplate) {
			t.Params[0].Name = "Repo"
		}, "参数名"},
		{"placeholder in suggested name", func(t *SubscriptionRulesTemplate) {
			t.SuggestedName = "{{repo}} CR 评审"
		}, "suggested_name"},
		{"wrong kind", func(t *SubscriptionRulesTemplate) { t.Kind = "cc-stand.subscription/v2" }, "kind"},
		{"wrong version", func(t *SubscriptionRulesTemplate) { t.SchemaVersion = 99 }, "schema_version"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := newTemplate(tc.mutate).Validate()
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Validate() = %v, want error containing %q", err, tc.wantErr)
			}
		})
	}
}

// The exporter's own values are documentation. Auto-applying them would reproduce
// exactly the failure the template exists to prevent: the second operator
// inherits the first operator's repo name and nothing looks wrong.
func TestSubscriptionRulesTemplateResolveRefusesPartialAndInheritedValues(t *testing.T) {
	template, err := NewSubscriptionRulesTemplate(templateFixtureSubscription(), SubscriptionRulesTemplateOrigin{SubscriptionID: "sub_source"})
	if err != nil {
		t.Fatal(err)
	}
	for i := range template.Params {
		template.Params[i].Example = "exporter-value"
	}
	full := map[string]string{"repo": "apsaradb-fe/task-intake", "reviewer": "秦某", "peer_cli": "task-intake", "tracker": "work-item get"}

	cases := []struct {
		name    string
		params  map[string]string
		wantErr string
	}{
		{"no params at all", nil, "缺少参数"},
		{"one missing", map[string]string{"repo": "r", "reviewer": "v", "peer_cli": "c"}, "缺少参数"},
		{"unknown extra", func() map[string]string {
			values := map[string]string{"bogus": "x"}
			for k, v := range full {
				values[k] = v
			}
			return values
		}(), "未知参数"},
		{"empty value", func() map[string]string {
			values := map[string]string{}
			for k, v := range full {
				values[k] = v
			}
			values["repo"] = "   "
			return values
		}(), "为空"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := template.Resolve(tc.params)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Resolve() = %v, want error containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestSubscriptionRulesTemplateResolveSubstitutesEverySurface(t *testing.T) {
	template, err := NewSubscriptionRulesTemplate(templateFixtureSubscription(), SubscriptionRulesTemplateOrigin{SubscriptionID: "sub_source"})
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := template.Resolve(map[string]string{
		"repo":     "apsaradb-fe/task-intake",
		"reviewer": "秦某",
		"peer_cli": "task-intake",
		"tracker":  "work-item get",
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"rules":                 resolved.Fields.Rules,
		"execution_rules":       resolved.Fields.ExecutionRules,
		"reply_rules":           resolved.Fields.ReplyRules,
		"prompt_profile.source": resolved.Fields.PromptProfile.Source,
		"trigger_keywords[1]":   resolved.Fields.TriggerKeywords[1],
	} {
		if strings.Contains(text, "{{") {
			t.Errorf("%s still has a placeholder: %q", name, text)
		}
	}
	if !strings.Contains(resolved.Fields.Rules, "apsaradb-fe/task-intake") ||
		!strings.Contains(resolved.Fields.TriggerKeywords[1], "秦某 邀请您评审") ||
		!strings.Contains(resolved.Fields.PromptProfile.Source, "work-item get") {
		t.Fatalf("substitution did not reach every surface: %#v", resolved.Fields)
	}
	// Resolving must not mutate the source template: the operator still needs it
	// to import into the next subscription.
	if !strings.Contains(template.Fields.Rules, "{{repo}}") {
		t.Fatal("Resolve mutated the source template")
	}
}

func TestSubscriptionRulesTemplateApplyToLeavesSendAuthorityAlone(t *testing.T) {
	template, err := NewSubscriptionRulesTemplate(templateFixtureSubscription(), SubscriptionRulesTemplateOrigin{SubscriptionID: "sub_source"})
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := template.Resolve(map[string]string{"repo": "r", "reviewer": "v", "peer_cli": "c", "tracker": "t"})
	if err != nil {
		t.Fatal(err)
	}
	disabled := false
	target := SubscriptionConfig{
		ID:                "sub_target",
		Name:              "目标订阅",
		Source:            SourceConfig{Type: "group", Target: "cidTarget", Profile: "ding-target"},
		SendPolicy:        "approval",
		ExecutionPolicy:   "required",
		Enabled:           &disabled,
		AllowExtendedSend: false,
		Rules:             "旧规则",
		TriggerKeywords:   []string{"旧触发词"},
	}
	before := target
	resolved.ApplyTo(&target)

	if target.Rules != resolved.Fields.Rules || target.Rules == before.Rules {
		t.Fatalf("rules not replaced: %q", target.Rules)
	}
	if target.SendPolicy != "approval" || target.ExecutionPolicy != "required" ||
		target.AllowExtendedSend != false || target.Enabled == nil || *target.Enabled {
		t.Fatalf("send authority changed: %#v", target)
	}
	if target.Source != before.Source || target.ID != "sub_target" || target.Name != "目标订阅" {
		t.Fatalf("routing identity or name changed: %#v", target)
	}
	if strings.Join(target.TriggerKeywords, ",") != strings.Join(resolved.Fields.TriggerKeywords, ",") {
		t.Fatalf("trigger keywords = %v, want %v", target.TriggerKeywords, resolved.Fields.TriggerKeywords)
	}
	if target.PromptProfile.Source != resolved.Fields.PromptProfile.Source {
		t.Fatalf("prompt profile not replaced: %#v", target.PromptProfile)
	}
}

// An empty keyword list in a template means "this setup needs no keywords", and
// ApplyTo has to express that as a cleared list rather than a nil-vs-empty
// surprise that leaves the target's old keywords in place.
func TestSubscriptionRulesTemplateApplyToClearsEmptySurfaces(t *testing.T) {
	template := SubscriptionRulesTemplate{
		SchemaVersion: SubscriptionRulesTemplateVersion,
		Kind:          SubscriptionRulesTemplateKind,
		Fields:        SubscriptionRulesTemplateFields{TriggerKeywords: []string{}},
	}
	if err := template.Validate(); err != nil {
		t.Fatal(err)
	}
	target := SubscriptionConfig{ID: "sub_target", Rules: "旧规则", TriggerKeywords: []string{"旧触发词"}}
	template.ApplyTo(&target)
	if target.Rules != "" || target.TriggerKeywords != nil {
		t.Fatalf("empty template did not clear the surface: %#v", target)
	}
}

func TestSubscriptionRulesTemplateRoundTrip(t *testing.T) {
	template, err := NewSubscriptionRulesTemplate(templateFixtureSubscription(), SubscriptionRulesTemplateOrigin{SubscriptionID: "sub_source", Name: "Code助手"})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := EncodeSubscriptionRulesTemplate(&buf, template); err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeSubscriptionRulesTemplate(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Fields.Rules != template.Fields.Rules || decoded.Fields.PromptProfile.Source != template.Fields.PromptProfile.Source ||
		strings.Join(decoded.Fields.TriggerKeywords, "|") != strings.Join(template.Fields.TriggerKeywords, "|") {
		t.Fatalf("round trip lost fields: %#v", decoded.Fields)
	}
	if len(decoded.Params) != len(template.Params) {
		t.Fatalf("round trip lost params: %#v", decoded.Params)
	}
}

func TestSubscriptionRulesTemplateDecodeFailsClosed(t *testing.T) {
	t.Run("unknown key", func(t *testing.T) {
		_, err := DecodeSubscriptionRulesTemplate(strings.NewReader(`{"schema_version":1,"kind":"cc-stand.subscription-rules/v1","send_policy":"always","params":[],"fields":{}}`))
		if err == nil {
			t.Fatal("unknown key accepted")
		}
	})
	t.Run("trailing content", func(t *testing.T) {
		_, err := DecodeSubscriptionRulesTemplate(strings.NewReader(`{"schema_version":1,"kind":"cc-stand.subscription-rules/v1","params":[],"fields":{}} {"schema_version":1}`))
		if err == nil || !strings.Contains(err.Error(), "多余内容") {
			t.Fatalf("trailing content accepted: %v", err)
		}
	})
	t.Run("not json", func(t *testing.T) {
		if _, err := DecodeSubscriptionRulesTemplate(strings.NewReader("rules: {{repo}}")); err == nil {
			t.Fatal("non-JSON accepted")
		}
	})
}

// A subscription without a customized prompt profile exports role/risk only, so
// importing it cannot wipe a target's Markdown by accident.
func TestSubscriptionRulesTemplateKeepsBarePromptProfile(t *testing.T) {
	sub := templateFixtureSubscription()
	sub.PromptProfile = PromptProfileConfig{Role: "handoff", Risk: "balanced"}
	template, err := NewSubscriptionRulesTemplate(sub, SubscriptionRulesTemplateOrigin{SubscriptionID: sub.ID})
	if err != nil {
		t.Fatal(err)
	}
	if template.Fields.PromptProfile.Role != "handoff" || template.Fields.PromptProfile.Risk != "balanced" {
		t.Fatalf("role/risk lost: %#v", template.Fields.PromptProfile)
	}
	encoded, err := json.Marshal(template.Fields.PromptProfile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "source") {
		t.Fatalf("bare profile gained a source key: %s", encoded)
	}
}

// The structured filter is part of the same setup as the prompt rules: exporting
// one without the other hands the next operator a subscription that wakes the
// LLM on every card again. Placeholders inside the tree are ordinary template
// parameters, because that is exactly where a repo name or a reviewer id lives.
func TestSubscriptionRulesTemplateCarriesTriggerMatch(t *testing.T) {
	sub := templateFixtureSubscription()
	sub.TriggerMatch = &TriggerMatch{All: []TriggerMatch{
		{Contains: "新建CR"},
		{Contains: "仓库：{{repo}}"},
		{Any: []TriggerMatch{
			{Field: TriggerMatchFieldSenderUserID, In: []string{"{{reviewer_id}}"}},
			{Matches: `评审人：{{reviewer}}`},
		}},
	}}
	template, err := NewSubscriptionRulesTemplate(sub, SubscriptionRulesTemplateOrigin{SubscriptionID: sub.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := template.Validate(); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, param := range template.Params {
		names[param.Name] = true
	}
	for _, want := range []string{"repo", "reviewer_id", "reviewer"} {
		if !names[want] {
			t.Errorf("trigger_match placeholder %q was not declared: %v", want, template.Params)
		}
	}

	resolved, err := template.Resolve(map[string]string{
		"repo": "example-org/payments-service", "reviewer": "秦某", "reviewer_id": "u-123",
		"peer_cli": "task-intake", "tracker": "work-item get",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := resolved.Fields.TriggerMatch.All[1].Contains; got != "仓库：example-org/payments-service" {
		t.Errorf("contains not resolved: %q", got)
	}
	if got := resolved.Fields.TriggerMatch.All[2].Any[0].In[0]; got != "u-123" {
		t.Errorf("in[] not resolved: %q", got)
	}
	if got := resolved.Fields.TriggerMatch.All[2].Any[1].Matches; got != `评审人：秦某` {
		t.Errorf("matches not resolved: %q", got)
	}
	// Resolving works on a deep copy: the source template still has to be
	// importable into the next subscription.
	if template.Fields.TriggerMatch.All[1].Contains != "仓库：{{repo}}" {
		t.Errorf("Resolve mutated the source tree: %q", template.Fields.TriggerMatch.All[1].Contains)
	}
	if err := ValidateTriggerMatch(resolved.Fields.TriggerMatch); err != nil {
		t.Fatalf("resolved tree is not valid config: %v", err)
	}

	target := SubscriptionConfig{ID: "sub_target", TriggerMatch: &TriggerMatch{Contains: "旧条件"}}
	resolved.ApplyTo(&target)
	if target.TriggerMatch == nil || len(target.TriggerMatch.All) != 3 || target.TriggerMatch.All[1].Contains != "仓库：example-org/payments-service" {
		t.Fatalf("trigger_match not applied: %#v", target.TriggerMatch)
	}
	// The applied tree must be a copy: editing the target may not reach back into
	// the template the operator is still holding.
	target.TriggerMatch.All[0].Contains = "改过的"
	if resolved.Fields.TriggerMatch.All[0].Contains == "改过的" {
		t.Fatal("ApplyTo shared the tree with the template")
	}
}

func TestSubscriptionRulesTemplateWithoutTriggerMatchClearsTarget(t *testing.T) {
	sub := templateFixtureSubscription()
	sub.TriggerMatch = nil
	template, err := NewSubscriptionRulesTemplate(sub, SubscriptionRulesTemplateOrigin{SubscriptionID: sub.ID})
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := template.Resolve(map[string]string{"repo": "r", "reviewer": "v", "peer_cli": "c", "tracker": "t"})
	if err != nil {
		t.Fatal(err)
	}
	target := SubscriptionConfig{ID: "sub_target", TriggerMatch: &TriggerMatch{Contains: "旧条件"}}
	resolved.ApplyTo(&target)
	if target.TriggerMatch != nil {
		t.Fatalf("template without a tree left the target's condition in place: %#v", target.TriggerMatch)
	}
}

// A template is judged by the same rules as the config it will become: an
// invalid tree must be refused up front, not after the import summary printed.
func TestSubscriptionRulesTemplateRejectsInvalidTriggerMatch(t *testing.T) {
	cases := []struct {
		name string
		node *TriggerMatch
	}{
		{"empty group", &TriggerMatch{All: []TriggerMatch{}}},
		{"empty condition", &TriggerMatch{All: []TriggerMatch{{Contains: "x"}, {}}}},
		{"bad regex", &TriggerMatch{Matches: "("}},
		{"two operators", &TriggerMatch{Contains: "x", Matches: "y"}},
		{"unknown field", &TriggerMatch{Field: "sender_nick", Contains: "x"}},
		{"placeholder in field", &TriggerMatch{Field: "{{repo}}", Contains: "x"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			template := SubscriptionRulesTemplate{
				SchemaVersion: SubscriptionRulesTemplateVersion,
				Kind:          SubscriptionRulesTemplateKind,
				Fields:        SubscriptionRulesTemplateFields{TriggerMatch: tc.node},
			}
			if err := template.Validate(); err == nil {
				t.Fatalf("invalid trigger_match accepted: %#v", tc.node)
			}
		})
	}
}

func TestSubscriptionRulesTemplateRequiresVersionNegotiation(t *testing.T) {
	base := SubscriptionRulesTemplate{
		Kind:   SubscriptionRulesTemplateKind,
		Params: []SubscriptionTemplateParam{},
		Fields: SubscriptionRulesTemplateFields{Rules: "只交接开放评审"},
	}
	v1 := base
	v1.SchemaVersion = SubscriptionRulesTemplateVersion
	v1.Requires = &SubscriptionTemplateRequires{Peer: SubscriptionTemplatePeerHandoffTarget, Capabilities: []string{"mr_review_admit"}}
	if err := v1.Validate(); err == nil || !strings.Contains(err.Error(), "schema_version") {
		t.Fatalf("v1 with requires = %v", err)
	}

	v2 := base
	v2.SchemaVersion = SubscriptionRulesTemplateRequiresVersion
	if err := v2.Validate(); err == nil || !strings.Contains(err.Error(), "requires") {
		t.Fatalf("v2 without requires = %v", err)
	}
	v2.Requires = &SubscriptionTemplateRequires{Peer: "other", Capabilities: []string{"mr_review_admit"}}
	if err := v2.Validate(); err == nil || !strings.Contains(err.Error(), "task-intake") {
		t.Fatalf("bad peer = %v", err)
	}
	v2.Requires = &SubscriptionTemplateRequires{Peer: SubscriptionTemplatePeerHandoffTarget, Capabilities: []string{"mr_review_admit", "Bad-Name"}}
	if err := v2.Validate(); err == nil {
		t.Fatal("illegal capability name accepted")
	}
	v2.Requires = &SubscriptionTemplateRequires{Peer: SubscriptionTemplatePeerHandoffTarget, Capabilities: []string{"mr_review_admit", "mr_review_admit"}}
	if err := v2.Validate(); err == nil || !strings.Contains(err.Error(), "重复") {
		t.Fatalf("duplicate = %v", err)
	}
	v2.Requires = &SubscriptionTemplateRequires{Peer: SubscriptionTemplatePeerHandoffTarget, Capabilities: []string{SelfHandoffCapabilityStableKey, "mr_review_admit"}}
	if err := v2.Validate(); err == nil || !strings.Contains(err.Error(), "requires_self") {
		t.Fatalf("self capability in peer list = %v", err)
	}
	v2.Requires = &SubscriptionTemplateRequires{Peer: SubscriptionTemplatePeerHandoffTarget, Capabilities: []string{"mr_review_admit"}}
	v2.RequiresSelf = []string{SelfHandoffCapabilityStableKey}
	if err := v2.Validate(); err != nil {
		t.Fatal(err)
	}
	v2.RequiresSelf = []string{"mr_review_admit"}
	if err := v2.Validate(); err == nil || !strings.Contains(err.Error(), "不是本机能力") {
		t.Fatalf("peer capability in requires_self = %v", err)
	}
	v2.RequiresSelf = []string{SelfHandoffCapabilityStableKey}

	raw, err := json.Marshal(v2)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeSubscriptionRulesTemplate(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if decoded.SchemaVersion != SubscriptionRulesTemplateRequiresVersion || decoded.Requires == nil || decoded.Requires.Capabilities[0] != "mr_review_admit" || decoded.RequiresSelf[0] != SelfHandoffCapabilityStableKey {
		t.Fatalf("decoded = %#v", decoded)
	}
	if _, err := DecodeSubscriptionRulesTemplate(strings.NewReader(`{"schema_version":2,"kind":"cc-stand.subscription-rules/v1","requires":{"peer":"task-intake","capabilities":["mr_review_admit"]},"params":[],"fields":{},"send_policy":"always"}`)); err == nil {
		t.Fatal("unknown key accepted on schema 2")
	}
}

func TestSubscriptionRulesTemplateApplyToCopiesAndClearsRequires(t *testing.T) {
	requires := &SubscriptionTemplateRequires{Peer: SubscriptionTemplatePeerHandoffTarget, Capabilities: []string{"mr_review_admit"}}
	template := SubscriptionRulesTemplate{
		SchemaVersion: SubscriptionRulesTemplateRequiresVersion,
		Kind:          SubscriptionRulesTemplateKind,
		Requires:      requires,
		Fields:        SubscriptionRulesTemplateFields{},
	}
	target := SubscriptionConfig{ID: "sub_target", SendPolicy: "approval", HandoffRequires: &SubscriptionTemplateRequires{Peer: "task-intake", Capabilities: []string{"old"}}}
	template.ApplyTo(&target)
	target.HandoffRequires.Capabilities[0] = "changed"
	if requires.Capabilities[0] != "mr_review_admit" {
		t.Fatal("ApplyTo shared the capabilities slice")
	}
	if target.SendPolicy != "approval" {
		t.Fatalf("send policy changed: %s", target.SendPolicy)
	}

	clearing := SubscriptionRulesTemplate{SchemaVersion: SubscriptionRulesTemplateVersion, Kind: SubscriptionRulesTemplateKind}
	clearing.ApplyTo(&target)
	if target.HandoffRequires != nil {
		t.Fatalf("v1 import left the declaration: %#v", target.HandoffRequires)
	}
}

func TestNewSubscriptionRulesTemplateBumpsVersionWhenRequiresSet(t *testing.T) {
	sub := templateFixtureSubscription()
	plain, err := NewSubscriptionRulesTemplate(sub, SubscriptionRulesTemplateOrigin{})
	if err != nil {
		t.Fatal(err)
	}
	if plain.SchemaVersion != SubscriptionRulesTemplateVersion || plain.Requires != nil {
		t.Fatalf("plain export = %d %#v", plain.SchemaVersion, plain.Requires)
	}
	sub.HandoffRequires = &SubscriptionTemplateRequires{Peer: SubscriptionTemplatePeerHandoffTarget, Capabilities: []string{"mr_review_admit"}}
	sub.HandoffRequiresSelf = []string{SelfHandoffCapabilityStableKey}
	exported, err := NewSubscriptionRulesTemplate(sub, SubscriptionRulesTemplateOrigin{})
	if err != nil {
		t.Fatal(err)
	}
	if err := exported.Validate(); err != nil {
		t.Fatal(err)
	}
	if exported.SchemaVersion != SubscriptionRulesTemplateRequiresVersion || exported.Requires == nil {
		t.Fatalf("export = %d %#v", exported.SchemaVersion, exported.Requires)
	}
	sub.HandoffRequires.Capabilities[0] = "changed"
	if exported.Requires.Capabilities[0] != "mr_review_admit" {
		t.Fatal("export shared the capabilities slice")
	}
}

func TestReviewInviteHandoffExampleCarriesRequiresAndStableKey(t *testing.T) {
	raw, err := os.ReadFile("../docs/verification/review-invite-handoff-template.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "send_policy") || strings.Contains(string(raw), "execution_policy") {
		t.Fatal("example template carries send authority")
	}
	decoded, err := DecodeSubscriptionRulesTemplate(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatal(err)
	}
	resolved, err := decoded.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.SchemaVersion != SubscriptionRulesTemplateRequiresVersion || decoded.Requires == nil || decoded.Requires.Peer != SubscriptionTemplatePeerHandoffTarget {
		t.Fatalf("envelope = %d %#v", decoded.SchemaVersion, decoded.Requires)
	}
	if strings.Join(decoded.Requires.Capabilities, ",") != "mr_review_admit" || strings.Join(decoded.RequiresSelf, ",") != SelfHandoffCapabilityStableKey {
		t.Fatalf("capabilities = %#v self = %#v", decoded.Requires.Capabilities, decoded.RequiresSelf)
	}
	if !strings.Contains(resolved.Fields.Rules, "不要到对端能力面里找它") {
		t.Fatal("rules still ask the peer for the local stable-key capability")
	}
	for _, want := range []string{"--stable-key mr-<id>-<短sha>", "--dry-run", "capability_missing", "换 head 必须换键"} {
		if !strings.Contains(resolved.Fields.Rules, want) || !strings.Contains(resolved.Fields.ExecutionRules, want) {
			t.Fatalf("rules missing %q", want)
		}
	}
	if !strings.Contains(resolved.Fields.ReplyRules, "不得说已受理") {
		t.Fatal("reply rules lost the dry-run wording")
	}
	if len(resolved.Fields.TriggerKeywords) != 2 {
		t.Fatalf("keywords = %#v", resolved.Fields.TriggerKeywords)
	}
}

func TestReviewInviteHandoffExampleAcceptsHumanAccount(t *testing.T) {
	raw, err := os.ReadFile("../docs/verification/review-invite-handoff-template.example.json")
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeSubscriptionRulesTemplate(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := decoded.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []struct {
		name string
		text string
	}{
		{name: "rules", text: resolved.Fields.Rules},
		{name: "execution_rules", text: resolved.Fields.ExecutionRules},
	} {
		if !strings.Contains(field.text, "songyang.psy") || !strings.Contains(field.text, "29866582") {
			t.Fatalf("%s missing songyang.psy or 29866582", field.name)
		}
		if strings.Contains(field.text, "30304216") {
			t.Fatalf("%s still cites 30304216", field.name)
		}
	}
	if !strings.Contains(resolved.Fields.ReplyRules, "29866582") {
		t.Fatal("reply_rules missing 29866582")
	}
}

// TestReviewInviteHandoffExampleStepsAreOrdered pins the rule step numbering.
// The example shipped with 0..5, then "6.5", then 6, 7, 8: execution order was
// only recoverable from a sentence inside 6.5, and the "第 7 步" cross-reference
// in it pointed at a step that had already been renumbered in the reader's head.
// Both rules and execution_rules carry the same text, so both are checked.
func TestReviewInviteHandoffExampleStepsAreOrdered(t *testing.T) {
	raw, err := os.ReadFile("../docs/verification/review-invite-handoff-template.example.json")
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeSubscriptionRulesTemplate(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := decoded.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}

	// A step label is a leading number followed by ". " (normal) or a bare
	// space (the "6.5" half step this guard exists to reject), so the decimal
	// part has to be captured rather than skipped.
	stepStart := regexp.MustCompile(`(?m)^([0-9]+(?:\.[0-9]+)*)(?:\.|\s)`)
	crossRef := regexp.MustCompile(`第 ([0-9]+) 步`)

	for _, field := range []struct {
		name string
		text string
	}{
		{name: "rules", text: resolved.Fields.Rules},
		{name: "execution_rules", text: resolved.Fields.ExecutionRules},
	} {
		matches := stepStart.FindAllStringSubmatch(field.text, -1)
		if len(matches) < 2 {
			t.Fatalf("%s: found %d numbered steps, want a multi-step rule", field.name, len(matches))
		}
		steps := map[string]bool{}
		var order []float64
		for _, m := range matches {
			label := m[1]
			if strings.Contains(label, ".") {
				t.Fatalf("%s: step %q is fractional; renumber the sequence instead of inserting a half step", field.name, label)
			}
			if steps[label] {
				t.Fatalf("%s: step %s appears twice", field.name, label)
			}
			steps[label] = true
			value, convErr := strconv.ParseFloat(label, 64)
			if convErr != nil {
				t.Fatalf("%s: step %q is not a number: %v", field.name, label, convErr)
			}
			order = append(order, value)
		}
		if !sort.SliceIsSorted(order, func(i, j int) bool { return order[i] < order[j] }) {
			t.Fatalf("%s: step numbers are not ascending: %v", field.name, order)
		}
		for _, ref := range crossRef.FindAllStringSubmatch(field.text, -1) {
			if !steps[ref[1]] {
				t.Fatalf("%s: cross-reference 第 %s 步 points at a step that does not exist (have %v)", field.name, ref[1], order)
			}
		}
	}

	if resolved.Fields.Rules != resolved.Fields.ExecutionRules {
		t.Fatal("rules and execution_rules drifted apart; the example documents them as one text")
	}
}
