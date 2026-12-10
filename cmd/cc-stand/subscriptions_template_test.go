package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/dingconfig"
)

// subscriptionTemplateStub serves one subscription and records every write, so
// the refusal paths can be proven to refuse instead of half-applying.
func subscriptionTemplateStub(t *testing.T, sub dingconfig.SubscriptionConfig) (configPath string, writes *[]dingconfig.SubscriptionConfig) {
	t.Helper()
	recorded := &[]dingconfig.SubscriptionConfig{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/subscriptions/"):
			_ = json.NewEncoder(w).Encode(sub)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/subscriptions/"):
			var incoming dingconfig.SubscriptionConfig
			if err := json.NewDecoder(r.Body).Decode(&incoming); err != nil {
				http.Error(w, `{"error":"bad body"}`, http.StatusBadRequest)
				return
			}
			*recorded = append(*recorded, incoming)
			_ = json.NewEncoder(w).Encode(incoming)
		default:
			http.Error(w, `{"error":"unexpected request"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.ServerAddr = server.URL
	configPath = filepath.Join(t.TempDir(), "config.yaml")
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	return configPath, recorded
}

func templateFixtureSource() dingconfig.SubscriptionConfig {
	return dingconfig.SubscriptionConfig{
		ID:                "sub_source",
		Name:              "Code助手",
		Source:            dingconfig.SourceConfig{Type: "user", Target: "122003", TargetOpenID: "open-source", Profile: "ding-source"},
		Mode:              "translate_private",
		SendPolicy:        "always",
		ExecutionPolicy:   "auto",
		AllowExtendedSend: true,
		Rules:             "只交接仓库 {{repo}} 的 CR，评审人判据 {{reviewer}}。",
		ExecutionRules:    "受理用 {{peer_cli}} work-item admit。",
		ReplyRules:        "回执点名 {{tracker}}。",
		TriggerKeywords:   []string{"新建CR", "{{reviewer}} 邀请您评审"},
		TriggerMatch: &dingconfig.TriggerMatch{All: []dingconfig.TriggerMatch{
			{Contains: "新建CR"},
			{Contains: "仓库：{{repo}}"},
			{Field: dingconfig.TriggerMatchFieldSenderUserID, NotIn: []string{"{{reviewer}}-bot"}},
		}},
		PromptProfile: dingconfig.PromptProfileConfig{Role: "handoff", Risk: "balanced", Source: "只交接 {{repo}} 的需求。"},
	}
}

func writeTemplateFile(t *testing.T, template dingconfig.SubscriptionRulesTemplate) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "template.json")
	var buf bytes.Buffer
	if err := dingconfig.EncodeSubscriptionRulesTemplate(&buf, template); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func exportFixtureTemplate(t *testing.T) dingconfig.SubscriptionRulesTemplate {
	t.Helper()
	template, err := dingconfig.NewSubscriptionRulesTemplate(templateFixtureSource(), dingconfig.SubscriptionRulesTemplateOrigin{SubscriptionID: "sub_source", Name: "Code助手"})
	if err != nil {
		t.Fatal(err)
	}
	if err := template.Validate(); err != nil {
		t.Fatal(err)
	}
	return template
}

var fixtureParams = []string{
	"--param", "repo=example-group/example-project",
	"--param", "reviewer=秦某",
	"--param", "peer_cli=task-intake",
	"--param", "tracker=work-item get",
}

func TestSubsExportEmitsParameterizedTemplate(t *testing.T) {
	configPath, writes := subscriptionTemplateStub(t, templateFixtureSource())
	var stdout, stderr bytes.Buffer
	code := runSubsExport([]string{"sub_source", "--config", configPath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("export exit = %d, stderr = %s", code, stderr.String())
	}
	var template dingconfig.SubscriptionRulesTemplate
	if err := json.Unmarshal(stdout.Bytes(), &template); err != nil {
		t.Fatalf("stdout is not a template: %v\n%s", err, stdout.String())
	}
	if template.Kind != dingconfig.SubscriptionRulesTemplateKind || template.SchemaVersion != dingconfig.SubscriptionRulesTemplateVersion {
		t.Fatalf("envelope = %s/%d", template.Kind, template.SchemaVersion)
	}
	if names := templateParamNames(template); names != "peer_cli, repo, reviewer, tracker" {
		t.Fatalf("params = %s", names)
	}
	if !strings.Contains(stdout.String(), `"trigger_match"`) {
		t.Error("export dropped the structured trigger condition")
	}
	for _, forbidden := range []string{"send_policy", "allow_extended_send", "execution_policy", "target_open_id", "conversation_id"} {
		if strings.Contains(stdout.String(), forbidden) {
			t.Errorf("export leaked %s into the template", forbidden)
		}
	}
	if len(*writes) != 0 {
		t.Errorf("export wrote %d times", len(*writes))
	}
}

func TestSubsExportToFileRecordsExamples(t *testing.T) {
	configPath, _ := subscriptionTemplateStub(t, templateFixtureSource())
	out := filepath.Join(t.TempDir(), "rules.json")
	var stdout, stderr bytes.Buffer
	code := runSubsExport([]string{"sub_source", "--config", configPath, "--out", out, "--example", "repo=example-group/example-project"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("export exit = %d, stderr = %s", code, stderr.String())
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var template dingconfig.SubscriptionRulesTemplate
	if err := json.Unmarshal(raw, &template); err != nil {
		t.Fatalf("template file: %v", err)
	}
	var example string
	for _, param := range template.Params {
		if param.Name == "repo" {
			example = param.Example
		}
	}
	if example != "example-group/example-project" {
		t.Fatalf("repo example = %q", example)
	}
	if !strings.Contains(stdout.String(), "已导出规则模板") || strings.Contains(stdout.String(), `"schema_version"`) {
		t.Fatalf("file mode must print a summary instead of the document: %q", stdout.String())
	}
}

func TestSubsExportRejectsUnknownExample(t *testing.T) {
	configPath, _ := subscriptionTemplateStub(t, templateFixtureSource())
	var stdout, stderr bytes.Buffer
	code := runSubsExport([]string{"sub_source", "--config", configPath, "--example", "bogus=1"}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "未知示例参数") {
		t.Fatalf("exit = %d, stderr = %q", code, stderr.String())
	}
}

func TestSubsImportAppliesResolvedRulesAndKeepsSendAuthority(t *testing.T) {
	target := dingconfig.SubscriptionConfig{
		ID:                "sub_target",
		Name:              "目标订阅",
		Source:            dingconfig.SourceConfig{Type: "group", Target: "cidTarget", Profile: "ding-target"},
		SendPolicy:        "approval",
		ExecutionPolicy:   "required",
		AllowExtendedSend: false,
		Rules:             "旧规则",
		TriggerKeywords:   []string{"旧触发词"},
	}
	configPath, writes := subscriptionTemplateStub(t, target)
	path := writeTemplateFile(t, exportFixtureTemplate(t))

	var stdout, stderr bytes.Buffer
	args := append([]string{"sub_target", "--config", configPath, "--file", path}, fixtureParams...)
	if code := runSubsImport(args, &stdout, &stderr); code != 0 {
		t.Fatalf("import exit = %d, stderr = %s", code, stderr.String())
	}
	if len(*writes) != 1 {
		t.Fatalf("writes = %d, want 1", len(*writes))
	}
	written := (*writes)[0]
	if !strings.Contains(written.Rules, "example-group/example-project") || strings.Contains(written.Rules, "{{") {
		t.Fatalf("rules not resolved: %q", written.Rules)
	}
	if strings.Join(written.TriggerKeywords, "|") != "新建CR|秦某 邀请您评审" {
		t.Fatalf("trigger keywords = %v", written.TriggerKeywords)
	}
	if written.TriggerMatch == nil || len(written.TriggerMatch.All) != 3 ||
		written.TriggerMatch.All[1].Contains != "仓库：example-group/example-project" ||
		written.TriggerMatch.All[2].NotIn[0] != "秦某-bot" {
		t.Fatalf("trigger_match not resolved into the write: %#v", written.TriggerMatch)
	}
	if written.SendPolicy != "approval" || written.ExecutionPolicy != "required" || written.AllowExtendedSend {
		t.Fatalf("send authority changed: %#v", written)
	}
	if written.Source != target.Source || written.Name != "目标订阅" || written.ID != "sub_target" {
		t.Fatalf("routing identity changed: %#v", written)
	}
	if written.PromptProfile.Source != "只交接 example-group/example-project 的需求。" || written.PromptProfile.Role != "handoff" {
		t.Fatalf("prompt profile = %#v", written.PromptProfile)
	}
	for _, want := range []string{"未改动：send_policy", "已替换参数", "模板建议名称：Code助手", "trigger_match：0 -> 3 个条件"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("summary missing %q:\n%s", want, stdout.String())
		}
	}
}

func TestSubsImportRefusesUnresolvedPlaceholderWithoutWriting(t *testing.T) {
	configPath, writes := subscriptionTemplateStub(t, templateFixtureSource())
	path := writeTemplateFile(t, exportFixtureTemplate(t))

	var stdout, stderr bytes.Buffer
	code := runSubsImport([]string{"sub_source", "--config", configPath, "--file", path, "--param", "repo=r"}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit = %d, stderr = %q", code, stderr.String())
	}
	for _, want := range []string{"缺少参数", "reviewer"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr missing %q: %s", want, stderr.String())
		}
	}
	if len(*writes) != 0 {
		t.Errorf("refused import still wrote %d times", len(*writes))
	}
}

func TestSubsImportRefusesUnknownAndDuplicateParams(t *testing.T) {
	configPath, writes := subscriptionTemplateStub(t, templateFixtureSource())
	path := writeTemplateFile(t, exportFixtureTemplate(t))
	base := []string{"--param", "reviewer=秦某", "--param", "peer_cli=task-intake", "--param", "tracker=work-item get"}
	for _, tc := range []struct {
		name   string
		params []string
		want   string
	}{
		{"unknown", append(append([]string{}, base...), "--param", "repo=r", "--param", "bogus=1"), "未知参数"},
		{"duplicate", append(append([]string{}, base...), "--param", "repo=a", "--param", "repo=b"), "重复给出"},
		{"empty", append(append([]string{}, base...), "--param", "repo=  "), "为空"},
		{"missing", base, "缺少参数"},
		{"malformed", append(append([]string{}, base...), "--param", "repo"), "name=value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"sub_source", "--config", configPath, "--file", path}, tc.params...)
			var stdout, stderr bytes.Buffer
			if code := runSubsImport(args, &stdout, &stderr); code != 1 {
				t.Fatalf("exit = %d, stderr = %q", code, stderr.String())
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("stderr missing %q: %s", tc.want, stderr.String())
			}
		})
	}
	if len(*writes) != 0 {
		t.Errorf("refused imports wrote %d times", len(*writes))
	}
}

func TestSubsImportDryRunWritesNothing(t *testing.T) {
	configPath, writes := subscriptionTemplateStub(t, templateFixtureSource())
	path := writeTemplateFile(t, exportFixtureTemplate(t))
	var stdout, stderr bytes.Buffer
	args := append([]string{"sub_source", "--config", configPath, "--file", path, "--dry-run"}, fixtureParams...)
	if code := runSubsImport(args, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "dry-run：未写入任何配置") {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if len(*writes) != 0 {
		t.Errorf("dry-run wrote %d times", len(*writes))
	}
}

// A template written for a newer cc-stand, or one smuggling a send-policy key,
// must not import half-applied.
func TestSubsImportRejectsForeignTemplate(t *testing.T) {
	configPath, writes := subscriptionTemplateStub(t, templateFixtureSource())
	path := filepath.Join(t.TempDir(), "foreign.json")
	body := `{"schema_version":1,"kind":"cc-stand.subscription-rules/v1","send_policy":"always","params":[],"fields":{}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := runSubsImport([]string{"sub_source", "--config", configPath, "--file", path}, &stdout, &stderr); code != 1 {
		t.Fatalf("exit = %d, stderr = %q", code, stderr.String())
	}
	if len(*writes) != 0 {
		t.Errorf("foreign template wrote %d times", len(*writes))
	}
}

func TestSubsTemplateUsageExits(t *testing.T) {
	configPath, _ := subscriptionTemplateStub(t, templateFixtureSource())
	for _, tc := range []struct {
		name string
		run  func([]string, io.Writer, io.Writer) int
		args []string
	}{
		{"export without id", runSubsExport, []string{"--config", configPath}},
		{"import without id", runSubsImport, []string{"--config", configPath, "--file", "x.json"}},
		{"import without file", runSubsImport, []string{"sub_source", "--config", configPath}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := tc.run(tc.args, &stdout, &stderr); code != 2 {
				t.Fatalf("exit = %d, want 2 (stderr %q)", code, stderr.String())
			}
			if !strings.Contains(stderr.String(), "usage:") {
				t.Fatalf("stderr = %q", stderr.String())
			}
		})
	}
}

func requiresTemplate(t *testing.T) dingconfig.SubscriptionRulesTemplate {
	t.Helper()
	template := dingconfig.SubscriptionRulesTemplate{
		SchemaVersion: dingconfig.SubscriptionRulesTemplateRequiresVersion,
		Kind:          dingconfig.SubscriptionRulesTemplateKind,
		Requires: &dingconfig.SubscriptionTemplateRequires{
			Peer:         dingconfig.SubscriptionTemplatePeerHandoffTarget,
			Capabilities: []string{"mr_review_admit"},
		},
		RequiresSelf: []string{dingconfig.SelfHandoffCapabilityStableKey},
		Fields:       dingconfig.SubscriptionRulesTemplateFields{Rules: "只交接开放评审"},
	}
	if err := template.Validate(); err != nil {
		t.Fatal(err)
	}
	return template
}

func TestSubsImportWithoutRequiresDoesNotProbePeer(t *testing.T) {
	stubPeerProber(t, func(context.Context, string) (peerHandoffCaps, error) {
		t.Fatal("v1 import probed task-intake")
		return peerHandoffCaps{}, nil
	})
	configPath, writes := subscriptionTemplateStub(t, dingconfig.SubscriptionConfig{
		ID: "sub_target", Name: "目标订阅", SendPolicy: "approval",
	})
	path := writeTemplateFile(t, exportFixtureTemplate(t))
	var stdout, stderr bytes.Buffer
	code := runSubsImport(append([]string{"sub_target", "--config", configPath, "--file", path}, fixtureParams...), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	if len(*writes) != 1 || (*writes)[0].HandoffRequires != nil {
		t.Fatalf("writes = %#v", *writes)
	}
}

func TestSubsImportRequiresPrecheck(t *testing.T) {
	templatePath := writeTemplateFile(t, requiresTemplate(t))
	target := dingconfig.SubscriptionConfig{ID: "sub_target", Name: "目标订阅", SendPolicy: "approval"}

	t.Run("missing refuses with zero writes", func(t *testing.T) {
		stubPeerProber(t, func(context.Context, string) (peerHandoffCaps, error) {
			return peerHandoffCaps{
				SchemaVersion: handoffCapabilitiesSchema,
				Intents:       map[string]peerHandoffIntent{"mr_review_admit": {Available: false, Reason: peerReason("未发布")}},
			}, nil
		})
		configPath, writes := subscriptionTemplateStub(t, target)
		var stdout, stderr bytes.Buffer
		args := []string{"sub_target", "--config", configPath, "--file", templatePath, "--dry-run"}
		code := runSubsImport(args, &stdout, &stderr)
		if code != 1 || !strings.Contains(stderr.String(), "交接能力预检未通过") || !strings.Contains(stderr.String(), "mr_review_admit") {
			t.Fatalf("exit = %d, stderr = %q", code, stderr.String())
		}
		if len(*writes) != 0 {
			t.Fatalf("dry-run refusal wrote %d times", len(*writes))
		}
	})

	t.Run("unreachable records the declaration", func(t *testing.T) {
		stubPeerProber(t, func(context.Context, string) (peerHandoffCaps, error) {
			return peerHandoffCaps{}, os.ErrNotExist
		})
		configPath, writes := subscriptionTemplateStub(t, target)
		var stdout, stderr bytes.Buffer
		code := runSubsImport([]string{"sub_target", "--config", configPath, "--file", templatePath}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
		}
		if !strings.Contains(stdout.String(), "对端不可达") || !strings.Contains(stdout.String(), "交接能力声明") {
			t.Fatalf("stdout = %q", stdout.String())
		}
		if len(*writes) != 1 || (*writes)[0].SendPolicy != "approval" || (*writes)[0].HandoffRequires == nil {
			t.Fatalf("writes = %#v", *writes)
		}
		if got := strings.Join((*writes)[0].HandoffRequires.Capabilities, ","); got != "mr_review_admit" {
			t.Fatalf("capabilities = %s", got)
		}
	})

	t.Run("available imports", func(t *testing.T) {
		stubPeerProber(t, func(context.Context, string) (peerHandoffCaps, error) {
			return peerHandoffCaps{
				SchemaVersion: handoffCapabilitiesSchema,
				Intents: map[string]peerHandoffIntent{
					"mr_review_admit":      {Available: true},
					"mr_review_stable_key": {Available: true}, // 对端多广告的本机能力名被忽略
				},
			}, nil
		})
		configPath, writes := subscriptionTemplateStub(t, target)
		var stdout, stderr bytes.Buffer
		code := runSubsImport([]string{"sub_target", "--config", configPath, "--file", templatePath}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
		}
		if len(*writes) != 1 || (*writes)[0].Rules != "只交接开放评审" || (*writes)[0].SendPolicy != "approval" {
			t.Fatalf("writes = %#v", *writes)
		}
	})
}

func TestSubsExportEmitsRequiresWhenDeclared(t *testing.T) {
	source := templateFixtureSource()
	source.HandoffRequires = &dingconfig.SubscriptionTemplateRequires{
		Peer:         dingconfig.SubscriptionTemplatePeerHandoffTarget,
		Capabilities: []string{"mr_review_admit"},
	}
	source.HandoffRequiresSelf = []string{dingconfig.SelfHandoffCapabilityStableKey}
	configPath, writes := subscriptionTemplateStub(t, source)
	var stdout, stderr bytes.Buffer
	code := runSubsExport([]string{"sub_source", "--config", configPath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("export exit = %d, stderr = %s", code, stderr.String())
	}
	var template dingconfig.SubscriptionRulesTemplate
	if err := json.Unmarshal(stdout.Bytes(), &template); err != nil {
		t.Fatal(err)
	}
	if template.SchemaVersion != dingconfig.SubscriptionRulesTemplateRequiresVersion || template.Requires == nil {
		t.Fatalf("envelope = %d %#v", template.SchemaVersion, template.Requires)
	}
	if strings.Join(template.Requires.Capabilities, ",") != "mr_review_admit" || strings.Join(template.RequiresSelf, ",") != dingconfig.SelfHandoffCapabilityStableKey {
		t.Fatalf("split = peer %#v self %#v", template.Requires.Capabilities, template.RequiresSelf)
	}
	if strings.Contains(stdout.String(), "send_policy") {
		t.Fatal("export leaked send_policy")
	}
	if len(*writes) != 0 {
		t.Fatalf("export wrote %d times", len(*writes))
	}
}

func TestSubsImportRejectsSelfCapabilityInPeerList(t *testing.T) {
	stubPeerProber(t, func(context.Context, string) (peerHandoffCaps, error) {
		t.Fatal("self capability in the peer list must be rejected before the peer is probed")
		return peerHandoffCaps{}, nil
	})
	template := dingconfig.SubscriptionRulesTemplate{
		SchemaVersion: dingconfig.SubscriptionRulesTemplateRequiresVersion,
		Kind:          dingconfig.SubscriptionRulesTemplateKind,
		Requires: &dingconfig.SubscriptionTemplateRequires{
			Peer:         dingconfig.SubscriptionTemplatePeerHandoffTarget,
			Capabilities: []string{dingconfig.SelfHandoffCapabilityStableKey},
		},
		Fields: dingconfig.SubscriptionRulesTemplateFields{Rules: "只交接开放评审"},
	}
	configPath, writes := subscriptionTemplateStub(t, dingconfig.SubscriptionConfig{
		ID: "sub_target", Name: "目标订阅", SendPolicy: "approval",
	})
	var stdout, stderr bytes.Buffer
	code := runSubsImport([]string{"sub_target", "--config", configPath, "--file", writeTemplateFile(t, template), "--dry-run"}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "requires_self") || !strings.Contains(stderr.String(), dingconfig.SelfHandoffCapabilityStableKey) {
		t.Fatalf("exit = %d, stderr = %q", code, stderr.String())
	}
	if len(*writes) != 0 {
		t.Fatalf("refusal wrote %d times", len(*writes))
	}
}

func TestSubsImportMissingFileAndSubscription(t *testing.T) {
	configPath, _ := subscriptionTemplateStub(t, templateFixtureSource())
	var stdout, stderr bytes.Buffer
	code := runSubsImport([]string{"sub_source", "--config", configPath, "--file", filepath.Join(t.TempDir(), "absent.json")}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "读取模板失败") {
		t.Fatalf("missing file: exit = %d, stderr = %q", code, stderr.String())
	}
}
