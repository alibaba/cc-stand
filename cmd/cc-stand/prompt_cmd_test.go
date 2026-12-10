package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
)

func TestPromptCommandReadsAndWritesSharedGlobalAndSubscriptionSources(t *testing.T) {
	global := dingconfig.PromptProfileConfig{Role: dingconfig.PromptRoleGeneral, Risk: dingconfig.PromptRiskBalanced}
	subscription := dingconfig.PromptProfileConfig{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/settings" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(promptGlobalSettings{PromptProfile: global})
		case r.URL.Path == "/api/v1/settings" && r.Method == http.MethodPatch:
			var body struct {
				PromptProfile dingconfig.PromptProfileConfig `json:"prompt_profile"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			global = body.PromptProfile
			_ = json.NewEncoder(w).Encode(promptGlobalSettings{PromptProfile: global})
		case r.URL.Path == "/api/subscriptions/sub-1/prompt-profile" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(subscription)
		case r.URL.Path == "/api/subscriptions/sub-1/prompt-profile" && r.Method == http.MethodPatch:
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if value, ok := body["role"]; ok {
				subscription.Role = value
			}
			if value, ok := body["risk"]; ok {
				subscription.Risk = value
			}
			if value, ok := body["source"]; ok {
				subscription.Source = value
			}
			if value, ok := body["role_instructions"]; ok {
				subscription.RoleInstructions = value
			}
			if value, ok := body["risk_instructions"]; ok {
				subscription.RiskInstructions = value
			}
			_ = json.NewEncoder(w).Encode(subscription)
		case r.URL.Path == "/api/prompt-preview" && r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"profile": map[string]any{"sources": []map[string]string{{"scope": "global", "content": global.Source}}},
				"reply":   map[string]string{"system_prompt": "# 最终全局 Prompt\n\n" + global.Source},
			})
		case r.URL.Path == "/api/subscriptions/sub-1/prompt-preview" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"profile": map[string]any{"sources": []map[string]string{
					{"scope": "global", "content": global.Source},
					{"scope": "subscription", "content": "## 旧配置物化\n\n订阅兼容内容"},
				}},
				"reply": map[string]string{"system_prompt": "# 最终订阅 Prompt\n\n" + global.Source + "\n\n" + subscription.Source},
			})
		default:
			http.Error(w, `{"error":"unexpected request"}`, http.StatusNotFound)
		}
	}))
	defer server.Close()

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.ServerAddr = server.URL
	configPath := t.TempDir() + "/config.yaml"
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}

	var output bytes.Buffer
	if err := runPromptCommand([]string{"preset", "--config", configPath, "--role", "engineering", "--risk", "conservative"}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	if global.Role != dingconfig.PromptRoleEngineering || global.Risk != dingconfig.PromptRiskConservative || !strings.Contains(global.Source, "工作角色 · 研发") {
		t.Fatalf("global preset = %#v", global)
	}

	output.Reset()
	if err := runPromptCommand([]string{"set", "--config", configPath, "--stdin"}, strings.NewReader("## 全局直接编辑\n\n保持简洁"), &output); err != nil {
		t.Fatal(err)
	}
	if global.Source != "## 全局直接编辑\n\n保持简洁" {
		t.Fatalf("global source = %q", global.Source)
	}

	output.Reset()
	if err := runPromptCommand([]string{"subscription", "set", "sub-1", "--config", configPath, "--stdin"}, strings.NewReader("## 订阅补充\n\n当前订阅优先"), &output); err != nil {
		t.Fatal(err)
	}
	if subscription.Source != "## 订阅补充\n\n当前订阅优先" {
		t.Fatalf("subscription source = %q", subscription.Source)
	}

	output.Reset()
	if err := runPromptCommand([]string{"subscription", "show", "sub-1", "--config", configPath}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	if output.String() != subscription.Source+"\n" {
		t.Fatalf("subscription show = %q", output.String())
	}

	output.Reset()
	if err := runPromptCommand([]string{"show", "--config", configPath}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	if output.String() != global.Source+"\n" {
		t.Fatalf("global show = %q", output.String())
	}

	output.Reset()
	if err := runPromptCommand([]string{"show", "--config", configPath, "--json"}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), `"source": "## 全局直接编辑`) {
		t.Fatalf("global JSON show = %q", output.String())
	}

	output.Reset()
	if err := runPromptCommand([]string{"subscription", "show", "sub-1", "--config", configPath, "--json"}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), `"source": "## 订阅补充`) {
		t.Fatalf("subscription JSON show = %q", output.String())
	}

	for _, args := range [][]string{
		{"preview", "--config", configPath},
		{"preview", "--config", configPath, "--json"},
		{"preview", "--config", configPath, "--subscription", "sub-1"},
		{"preview", "--config", configPath, "--subscription", "sub-1", "--json"},
	} {
		output.Reset()
		if err := runPromptCommand(args, strings.NewReader(""), &output); err != nil {
			t.Fatalf("runPromptCommand(%v): %v", args, err)
		}
		if !strings.Contains(output.String(), "最终") {
			t.Fatalf("preview %v = %q", args, output.String())
		}
	}

	fileSource := filepath.Join(t.TempDir(), "prompt.md")
	if err := os.WriteFile(fileSource, []byte("## 文件输入\n\n从文件读取"), 0o600); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := runPromptCommand([]string{"set", "--config", configPath, "--file", fileSource}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	if global.Source != "## 文件输入\n\n从文件读取" {
		t.Fatalf("file source = %q", global.Source)
	}
	output.Reset()
	if err := runPromptCommand([]string{"set", "--config", configPath, "--file", "-"}, strings.NewReader("## 标准输入别名"), &output); err != nil {
		t.Fatal(err)
	}
	if global.Source != "## 标准输入别名" {
		t.Fatalf("stdin alias source = %q", global.Source)
	}

	output.Reset()
	if err := runPromptCommand([]string{"subscription", "preset", "sub-1", "--config", configPath, "--role", "operations", "--risk", "permissive"}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	if subscription.Role != dingconfig.PromptRoleOperations || subscription.Risk != dingconfig.PromptRiskPermissive || !strings.Contains(subscription.Source, "工作角色 · 运营") {
		t.Fatalf("subscription preset = %#v", subscription)
	}
	output.Reset()
	if err := runPromptCommand([]string{"subscription", "reset", "sub-1", "--config", configPath}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	if subscription != (dingconfig.PromptProfileConfig{}) {
		t.Fatalf("subscription reset = %#v", subscription)
	}

	subscription.Role = dingconfig.PromptRoleEngineering
	output.Reset()
	if err := runPromptCommand([]string{"sub", "show", "sub-1", "--config", configPath}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "旧配置物化") {
		t.Fatalf("legacy subscription show = %q", output.String())
	}

	editor := filepath.Join(t.TempDir(), "editor.sh")
	if err := os.WriteFile(editor, []byte("#!/bin/sh\nprintf '## 编辑器修改\\n\\n已保存' > \"$1\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VISUAL", editor)
	output.Reset()
	if err := runPromptCommand([]string{"edit", "--config", configPath}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	if global.Source != "## 编辑器修改\n\n已保存" {
		t.Fatalf("edited global source = %q", global.Source)
	}
	output.Reset()
	if err := runPromptCommand([]string{"subscription", "edit", "sub-1", "--config", configPath}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	if subscription.Source != "## 编辑器修改\n\n已保存" {
		t.Fatalf("edited subscription source = %q", subscription.Source)
	}

	t.Setenv("VISUAL", "true")
	output.Reset()
	if err := runPromptCommand([]string{"edit", "--config", configPath}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Prompt 未修改") {
		t.Fatalf("unchanged edit output = %q", output.String())
	}

	output.Reset()
	if err := runPromptCommand([]string{"reset", "--config", configPath}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	if global.Role != dingconfig.PromptRoleGeneral || global.Risk != dingconfig.PromptRiskBalanced || global.Source != "" {
		t.Fatalf("global reset = %#v", global)
	}
	output.Reset()
	if err := runPromptCommand([]string{"show", "--config", configPath}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "工作角色 · 通用") || !strings.Contains(output.String(), "风险偏好 · 适当") {
		t.Fatalf("default global show = %q", output.String())
	}

	output.Reset()
	if err := runPromptCommand([]string{"help"}, strings.NewReader(""), &output); err != nil || !strings.Contains(output.String(), "usage: cc-stand prompt") {
		t.Fatalf("help output = %q, err = %v", output.String(), err)
	}

	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{name: "missing command", want: "usage:"},
		{name: "unknown command", args: []string{"unknown"}, want: "未知 prompt 命令"},
		{name: "missing subscription verb", args: []string{"subscription"}, want: "usage:"},
		{name: "unknown subscription verb", args: []string{"subscription", "unknown"}, want: "未知订阅 Prompt 命令"},
		{name: "missing subscription id", args: []string{"subscription", "show", "--json"}, want: "<subscription_id>"},
		{name: "missing set input", args: []string{"set", "--config", configPath}, want: "必须且只能指定"},
		{name: "duplicate set input", args: []string{"set", "--config", configPath, "--stdin", "--file", fileSource}, want: "必须且只能指定"},
		{name: "missing preset risk", args: []string{"preset", "--config", configPath, "--role", "hr"}, want: "同时指定"},
		{name: "unknown preset role", args: []string{"preset", "--config", configPath, "--role", "sales", "--risk", "balanced"}, want: "unknown prompt role"},
		{name: "bad flag", args: []string{"show", "--not-a-flag"}, want: "flag provided"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := runPromptCommand(test.args, strings.NewReader(""), &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("runPromptCommand(%v) error = %v, want %q", test.args, err, test.want)
			}
		})
	}
}

func TestPromptPresetLoadsHandoffRole(t *testing.T) {
	global := dingconfig.PromptProfileConfig{Role: dingconfig.PromptRoleGeneral, Risk: dingconfig.PromptRiskBalanced}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/settings" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(promptGlobalSettings{PromptProfile: global})
		case r.URL.Path == "/api/v1/settings" && r.Method == http.MethodPatch:
			var body struct {
				PromptProfile dingconfig.PromptProfileConfig `json:"prompt_profile"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			global = body.PromptProfile
			_ = json.NewEncoder(w).Encode(promptGlobalSettings{PromptProfile: global})
		default:
			http.Error(w, `{"error":"unexpected request"}`, http.StatusNotFound)
		}
	}))
	defer server.Close()

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.ServerAddr = server.URL
	configPath := t.TempDir() + "/config.yaml"
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	if err := runPromptCommand([]string{"preset", "--config", configPath, "--role", "handoff", "--risk", "balanced"}, strings.NewReader(""), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if global.Role != dingconfig.PromptRoleHandoff || !strings.Contains(global.Source, "工作角色 · 需求交接") {
		t.Fatalf("handoff preset = %#v", global)
	}
	if !strings.Contains(global.Source, "cc-stand handoff-id") || !strings.Contains(global.Source, "task-intake work-item admit") {
		t.Fatalf("handoff preset redlines = %q", global.Source)
	}
}

func TestLegacyHandoffTemplateWarning(t *testing.T) {
	// A completed registration is retired text as well: the direct-CLI scheme has
	// no peer_id at all, so the hint must not depend on the operator having left
	// the placeholder unfilled.
	got := legacyHandoffTemplateWarning("peer_id: real-peer\n跟踪入口: 需求台面板")
	if !strings.Contains(got, "外部执行体登记行") || !strings.Contains(got, "旧版交接规则") {
		t.Fatalf("filled registration did not warn: %q", got)
	}
	got = legacyHandoffTemplateWarning("peer_id: <peer_id>；跟踪入口: <跟踪入口>")
	if !strings.Contains(got, "<peer_id>") || !strings.Contains(got, "<跟踪入口>") || !strings.Contains(got, "旧版交接规则") {
		t.Fatalf("placeholder warning = %q", got)
	}
	if got := legacyHandoffTemplateWarning("--source-tenant <subscription_id> --request-id <request_id>"); got != "" {
		t.Fatalf("CLI placeholders warned: %q", got)
	}
	if got := legacyHandoffTemplateWarning("读取 CC_STAND_EXEC_HANDOFF_IDENTITY 再提交"); !strings.Contains(got, "Proxy 直接调用 CLI") {
		t.Fatalf("missing migration guidance: %q", got)
	}

	// The retired relay directive with every placeholder already filled in: this
	// is what a half-migrated subscription prompt keeps, and it used to be silent
	// because the marker set only knew placeholder shapes and the env var.
	for _, stale := range []string{
		"用 execute --detach 委派；任务正文必须逐字包含语义信封五项",
		"任务正文含 handoff_kind=direct 时才交接",
		"peer_id: task-intake；适用订阅: sub_example",
	} {
		if got := legacyHandoffTemplateWarning(stale); got == "" {
			t.Errorf("retired directive not flagged: %q", stale)
		}
	}

	// Migrated text keeps the peer name and the tracking entry, and the builtin
	// preset negates the retired mechanism in prose; neither may warn.
	for _, migrated := range []string{
		"先调用 cc-stand handoff-id --title <标题> --description <内容> --json，再调用 task-intake work-item admit。",
		"提交任务不启动另一个 Agent，不通过 execute --detach 中转，不需要 handoff_kind 或 peer_id。",
		"跟踪入口: 命令行 task-intake work-item get <work_item_id>；对端是 task-intake。",
		"Execution 派发上下文里的 CC_STAND_EXEC_SUBSCRIPTION_ID 只用于工程任务。",
	} {
		if got := legacyHandoffTemplateWarning(migrated); got != "" {
			t.Errorf("migrated text warned: %q (%q)", migrated, got)
		}
	}
}

// Reloading a builtin preset is the documented remedy, so a marker that matches
// the preset itself would make the remedy warn about itself.
func TestLegacyHandoffWarningStaysQuietOnBuiltinPresets(t *testing.T) {
	roles := []string{dingconfig.PromptRoleGeneral, dingconfig.PromptRoleOperations, dingconfig.PromptRoleHR, dingconfig.PromptRoleEngineering, dingconfig.PromptRoleHandoff}
	risks := []string{dingconfig.PromptRiskPermissive, dingconfig.PromptRiskBalanced, dingconfig.PromptRiskConservative}
	for _, role := range roles {
		for _, risk := range risks {
			source, err := bridge.PromptProfilePresetSource(role, risk)
			if err != nil {
				t.Fatalf("%s/%s preset: %v", role, risk, err)
			}
			if !strings.Contains(source, "工作角色") {
				t.Fatalf("%s/%s preset is empty", role, risk)
			}
			if got := legacyHandoffTemplateWarning(source); got != "" {
				t.Errorf("%s/%s preset warned: %q", role, risk, got)
			}
		}
	}
}

// promptStubConfigPath points the CLI at a stub control-plane server so the
// warning surface can be asserted through the real command path.
func promptStubConfigPath(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.ServerAddr = server.URL
	configPath := t.TempDir() + "/config.yaml"
	if err := dingconfig.Save(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	return configPath
}

func runPromptCommandCaptureStderr(t *testing.T, args []string) (stdout, stderr string, err error) {
	t.Helper()
	var out bytes.Buffer
	original := os.Stderr
	reader, writer, pipeErr := os.Pipe()
	if pipeErr != nil {
		t.Fatal(pipeErr)
	}
	os.Stderr = writer
	captured := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(reader)
		captured <- buf.String()
	}()
	err = runPromptCommand(args, strings.NewReader(""), &out)
	_ = writer.Close()
	os.Stderr = original
	return out.String(), <-captured, err
}

func assertStandaloneJSON(t *testing.T, stdout string) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal([]byte(stdout), &decoded); err != nil {
		t.Fatalf("--json stdout is not standalone JSON: %v\nstdout=%q", err, stdout)
	}
	return decoded
}

func globalSettingsStub(profile dingconfig.PromptProfileConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/settings" || r.Method != http.MethodGet {
			http.Error(w, `{"error":"unexpected request"}`, http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(promptGlobalSettings{PromptProfile: profile})
	}
}

// The current builtin uses runtime values in CLI examples; these are not
// registration blanks and must not produce obsolete setup warnings.
func TestPromptShowJSONAcceptsDirectHandoffPreset(t *testing.T) {
	configPath := promptStubConfigPath(t, globalSettingsStub(dingconfig.PromptProfileConfig{
		Role: dingconfig.PromptRoleHandoff,
		Risk: dingconfig.PromptRiskBalanced,
	}))

	stdout, jsonStderr, err := runPromptCommandCaptureStderr(t, []string{"show", "--config", configPath, "--json"})
	if err != nil {
		t.Fatal(err)
	}
	if decoded := assertStandaloneJSON(t, stdout); decoded["role"] != dingconfig.PromptRoleHandoff {
		t.Fatalf("json payload = %#v", decoded)
	}
	if jsonStderr != "" {
		t.Fatalf("current handoff preset produced a legacy warning: %q", jsonStderr)
	}

	_, textStderr, err := runPromptCommandCaptureStderr(t, []string{"show", "--config", configPath})
	if err != nil {
		t.Fatal(err)
	}
	if textStderr != jsonStderr {
		t.Fatalf("json and text mode warn on different evidence:\njson=%q\ntext=%q", jsonStderr, textStderr)
	}
}

// The warning must stay a signal: prompt text that carries no retired marker
// warns in neither mode.
func TestPromptShowJSONStaysSilentOnMigratedPrompt(t *testing.T) {
	configPath := promptStubConfigPath(t, globalSettingsStub(dingconfig.PromptProfileConfig{
		Role:   dingconfig.PromptRoleHandoff,
		Risk:   dingconfig.PromptRiskBalanced,
		Source: "工作角色 · 需求交接\n\n对端: task-intake；适用订阅: sub-1；跟踪入口: 需求台面板；运维前置: 路由已确认\n\n由我本人先调用 cc-stand handoff-id 取得标识，再直接提交，不经 Execution 中转。",
	}))

	for _, args := range [][]string{
		{"show", "--config", configPath, "--json"},
		{"show", "--config", configPath},
	} {
		stdout, stderr, err := runPromptCommandCaptureStderr(t, args)
		if err != nil {
			t.Fatalf("runPromptCommand(%v): %v", args, err)
		}
		if stderr != "" {
			t.Fatalf("runPromptCommand(%v) warned on migrated prompt text: %q", args, stderr)
		}
		if strings.Contains(args[len(args)-1], "--json") {
			assertStandaloneJSON(t, stdout)
		}
	}
}

// A completed registry is not a migrated prompt: the direct-CLI scheme has no
// peer_id at all, so the operator who filled the blank in still has to move, and
// both modes have to say so.
func TestPromptShowWarnsOnFilledLegacyRegistry(t *testing.T) {
	configPath := promptStubConfigPath(t, globalSettingsStub(dingconfig.PromptProfileConfig{
		Role:   dingconfig.PromptRoleHandoff,
		Risk:   dingconfig.PromptRiskBalanced,
		Source: "工作角色 · 需求交接\n\npeer_id: task-intake；适用订阅: sub-1；跟踪入口: 需求台面板；运维前置: 路由已确认",
	}))

	for _, args := range [][]string{
		{"show", "--config", configPath, "--json"},
		{"show", "--config", configPath},
	} {
		stdout, stderr, err := runPromptCommandCaptureStderr(t, args)
		if err != nil {
			t.Fatalf("runPromptCommand(%v): %v", args, err)
		}
		if !strings.Contains(stderr, "外部执行体登记行") || !strings.Contains(stderr, "docs/user-guide/peer-handoff.md") {
			t.Fatalf("runPromptCommand(%v) did not name the filled registry: %q", args, stderr)
		}
		if strings.Contains(args[len(args)-1], "--json") {
			assertStandaloneJSON(t, stdout)
		}
	}
}

// --json must never fail because the warning subject cannot be materialized;
// it falls back to the stored source instead.
func TestPromptShowJSONStillEmitsProfileWhenRoleCannotMaterialize(t *testing.T) {
	configPath := promptStubConfigPath(t, globalSettingsStub(dingconfig.PromptProfileConfig{
		Role:   "role-written-by-newer-binary",
		Risk:   dingconfig.PromptRiskBalanced,
		Source: "peer_id: <peer_id>",
	}))

	stdout, stderr, err := runPromptCommandCaptureStderr(t, []string{"show", "--config", configPath, "--json"})
	if err != nil {
		t.Fatalf("json mode failed on an unknown role: %v", err)
	}
	if decoded := assertStandaloneJSON(t, stdout); decoded["role"] != "role-written-by-newer-binary" {
		t.Fatalf("json payload = %#v", decoded)
	}
	if !strings.Contains(stderr, "<peer_id>") {
		t.Fatalf("expected fallback to the stored source, stderr = %q", stderr)
	}
}

// Legacy subscription profiles carry only role/risk overrides, so text mode
// reads the compiled subscription layer. --json must read the same layer.
func TestSubscriptionPromptShowJSONWarnsOnLegacySubscriptionLayer(t *testing.T) {
	profile := dingconfig.PromptProfileConfig{Role: dingconfig.PromptRoleHandoff, Risk: dingconfig.PromptRiskBalanced}
	configPath := promptStubConfigPath(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/subscriptions/sub-1/prompt-profile" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(profile)
		case r.URL.Path == "/api/subscriptions/sub-1/prompt-preview" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"profile": map[string]any{"sources": []map[string]string{
					{"scope": "global", "content": "# 全局 Prompt"},
					{"scope": "subscription", "content": "peer_id: <peer_id>；跟踪入口: <跟踪入口>"},
				}},
				"reply": map[string]string{"system_prompt": "# 最终订阅 Prompt"},
			})
		default:
			http.Error(w, `{"error":"unexpected request"}`, http.StatusNotFound)
		}
	})

	stdout, jsonStderr, err := runPromptCommandCaptureStderr(t, []string{"subscription", "show", "sub-1", "--config", configPath, "--json"})
	if err != nil {
		t.Fatal(err)
	}
	if decoded := assertStandaloneJSON(t, stdout); decoded["role"] != dingconfig.PromptRoleHandoff {
		t.Fatalf("json payload = %#v", decoded)
	}
	if !strings.Contains(jsonStderr, "<peer_id>") || !strings.Contains(jsonStderr, "<跟踪入口>") {
		t.Fatalf("json mode missed the legacy subscription layer, stderr = %q", jsonStderr)
	}

	_, textStderr, err := runPromptCommandCaptureStderr(t, []string{"subscription", "show", "sub-1", "--config", configPath})
	if err != nil {
		t.Fatal(err)
	}
	if textStderr != jsonStderr {
		t.Fatalf("json and text mode warn on different evidence:\njson=%q\ntext=%q", jsonStderr, textStderr)
	}
}

// promptPreviewStub serves the global prompt preview with the given editable
// layers and compiled system prompt.
func promptPreviewStub(layers []map[string]string, systemPrompt string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/prompt-preview" || r.Method != http.MethodPost {
			http.Error(w, `{"error":"unexpected request"}`, http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"profile": map[string]any{"sources": layers},
			"reply":   map[string]string{"system_prompt": systemPrompt},
		})
	}
}

// The compiled system prompt always embeds CLI usage examples such as
// `history <subscription_id>`. That is documentation for the model, not an
// unreplaced handoff registry blank, so preview must stay silent once the
// editable layers are migrated -- otherwise every preview of every profile cries
// "视同未登记，不得交接" and the warning stops being a signal.
func TestPromptPreviewWarningIgnoresCompiledCLIUsagePlaceholders(t *testing.T) {
	configPath := promptStubConfigPath(t, promptPreviewStub(
		[]map[string]string{{
			"scope":   "global",
			"content": "对端: task-intake；适用订阅: sub-1；跟踪入口: 需求台面板；运维前置: 路由已确认",
		}},
		"# 最终 Prompt\n\n对端: task-intake；适用订阅: sub-1；跟踪入口: 需求台面板；运维前置: 路由已确认\n\n- 历史：`cc-stand history <subscription_id> --limit N`\n- 跨订阅：`cc-stand subs message --to <subscription_id> --mission <mission_id> --stdin`\n",
	))

	for _, args := range [][]string{
		{"preview", "--config", configPath},
		{"preview", "--config", configPath, "--json"},
	} {
		stdout, stderr, err := runPromptCommandCaptureStderr(t, args)
		if err != nil {
			t.Fatalf("runPromptCommand(%v): %v", args, err)
		}
		if stderr != "" {
			t.Fatalf("runPromptCommand(%v) warned on CLI usage placeholders: %q", args, stderr)
		}
		if args[len(args)-1] == "--json" {
			assertStandaloneJSON(t, stdout)
			continue
		}
		if !strings.Contains(stdout, "<subscription_id>") {
			t.Fatalf("text mode must still print the compiled prompt verbatim: %q", stdout)
		}
	}
}

// An unreplaced registry blank in an editable layer still warns, in both modes,
// and the warning names only registry placeholders.
func TestPromptPreviewWarnsOnEditableLayerPlaceholders(t *testing.T) {
	configPath := promptStubConfigPath(t, promptPreviewStub(
		[]map[string]string{
			{"scope": "global", "content": "# 全局 Prompt\n\npeer_id: <peer_id>；跟踪入口: <跟踪入口>"},
			{"scope": "subscription", "content": "运维前置: <运维前置>"},
		},
		"# 最终 Prompt\n\n# 全局 Prompt\n\npeer_id: <peer_id>；跟踪入口: <跟踪入口>\n\n运维前置: <运维前置>\n\n- 历史：`cc-stand history <subscription_id> --limit N`\n",
	))

	var previous string
	for _, args := range [][]string{
		{"preview", "--config", configPath},
		{"preview", "--config", configPath, "--json"},
	} {
		stdout, stderr, err := runPromptCommandCaptureStderr(t, args)
		if err != nil {
			t.Fatalf("runPromptCommand(%v): %v", args, err)
		}
		for _, want := range []string{"<peer_id>", "<跟踪入口>", "<运维前置>", "旧版交接规则"} {
			if !strings.Contains(stderr, want) {
				t.Fatalf("runPromptCommand(%v) warning missing %q: %q", args, want, stderr)
			}
		}
		if strings.Contains(stderr, "<subscription_id>") {
			t.Fatalf("runPromptCommand(%v) reported a CLI usage placeholder as a registry blank: %q", args, stderr)
		}
		if args[len(args)-1] == "--json" {
			assertStandaloneJSON(t, stdout)
		}
		if previous != "" && previous != stderr {
			t.Fatalf("json and text mode warn on different evidence:\nfirst=%q\nsecond=%q", previous, stderr)
		}
		previous = stderr
	}
}

func TestPromptTopLevelHelpUsesTheSameTokens(t *testing.T) {
	for _, arg := range []string{"help", "-h", "--h", "-help", "--help"} {
		var stdout, stderr bytes.Buffer
		err := runPromptCommand([]string{arg}, strings.NewReader(""), &stdout)
		if err != nil {
			t.Fatalf("%s: %v\nstderr=%s", arg, err, stderr.String())
		}
		if !strings.Contains(stdout.String(), "usage: cc-stand prompt") {
			t.Fatalf("%s stdout = %q", arg, stdout.String())
		}
	}
}

func TestPromptSubscriptionHelpSwallowedByConfigStaysLocal(t *testing.T) {
	hits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.NotFound(w, r)
	}))
	defer server.Close()
	t.Setenv(serverAddrEnv, server.URL)

	for _, verb := range []string{"show", "edit", "set", "preset", "reset"} {
		err := runPromptCommand([]string{"subscription", verb, "--config", "--help"}, strings.NewReader(""), io.Discard)
		want := "usage: cc-stand prompt subscription " + verb + " <subscription_id> [options]"
		if err == nil || err.Error() != want {
			t.Fatalf("%s: err = %v", verb, err)
		}
		if hits != 0 {
			t.Fatalf("%s reached the server %d times", verb, hits)
		}
	}

	err := runPromptCommand([]string{"subscription", "show", "--help"}, strings.NewReader(""), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if hits != 0 {
		t.Fatalf("genuine --help reached the server %d times", hits)
	}
}
