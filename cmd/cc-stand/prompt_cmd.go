package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
)

const promptUsage = `usage: cc-stand prompt <command>

  show [--json]                         查看设置页中的全局 Prompt 源
  edit                                  在 $EDITOR 中编辑全局 Prompt 源
  set (--file <path>|--stdin)           写入全局 Prompt 源
  preset --role <role> --risk <risk>    应用角色 + 风险预设
  reset                                 恢复通用 + 适当官方预设
  preview [--subscription <id>] [--json]
                                         查看最终编译 Prompt

  subscription show <id> [--json]       查看订阅 Prompt 源
  subscription edit <id>                编辑订阅 Prompt 源
  subscription set <id> (--file <path>|--stdin)
  subscription preset <id> --role <role> --risk <risk>
  subscription reset <id>               清空订阅层并继承全局`

type promptGlobalSettings struct {
	PromptProfile dingconfig.PromptProfileConfig `json:"prompt_profile"`
}

type promptPreviewCLI struct {
	Profile struct {
		Sources []struct {
			Scope   string `json:"scope"`
			Content string `json:"content"`
		} `json:"sources"`
	} `json:"profile"`
	Reply struct {
		SystemPrompt string `json:"system_prompt"`
	} `json:"reply"`
}

func runPrompt(args []string) {
	if err := runPromptCommand(args, os.Stdin, os.Stdout); err != nil {
		fatalErr(err)
	}
}

func runPromptCommand(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New(promptUsage)
	}
	if args[0] == "subscription" || args[0] == "sub" {
		return runSubscriptionPromptCommand(args[1:], stdin, stdout)
	}
	if args[0] == "help" || cliHelpToken(args[0]) {
		fmt.Fprintln(stdout, promptUsage)
		return nil
	}
	switch args[0] {
	case "show":
		return promptShow(args[1:], stdout)
	case "edit":
		return promptEdit(args[1:], false, "", stdout)
	case "set":
		return promptSet(args[1:], false, "", stdin, stdout)
	case "preset":
		return promptPreset(args[1:], false, "", stdout)
	case "reset":
		return promptReset(args[1:], false, "", stdout)
	case "preview":
		return promptPreview(args[1:], stdout)
	default:
		return fmt.Errorf("未知 prompt 命令 %q\n%s", args[0], promptUsage)
	}
}

func runSubscriptionPromptCommand(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New(promptUsage)
	}
	verb := args[0]
	if cliHelpToken(verb) {
		fmt.Fprintln(os.Stderr, promptUsage)
		return nil
	}
	rest := args[1:]
	switch verb {
	case "show", "edit", "set", "preset", "reset":
	default:
		return fmt.Errorf("未知订阅 Prompt 命令 %q\n%s", verb, promptUsage)
	}
	id := ""
	if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
		if !argsRequestHelp(rest) {
			return fmt.Errorf("usage: cc-stand prompt subscription %s <subscription_id> [options]", verb)
		}
	} else {
		id = strings.TrimSpace(rest[0])
		rest = rest[1:]
	}
	switch verb {
	case "show":
		return subscriptionPromptShow(rest, id, stdout)
	case "edit":
		return promptEdit(rest, true, id, stdout)
	case "set":
		return promptSet(rest, true, id, stdin, stdout)
	case "preset":
		return promptPreset(rest, true, id, stdout)
	case "reset":
		return promptReset(rest, true, id, stdout)
	default:
		return nil
	}
}

// subscriptionPromptRequiresID rejects a subscription verb that parsed flags
// but still has no id. A help token consumed as a flag value (for example
// `--config --help`) is not a help request; returning here keeps that case a
// local usage error instead of a server lookup with an empty id.
func subscriptionPromptRequiresID(verb, id string) error {
	if strings.TrimSpace(id) != "" {
		return nil
	}
	return fmt.Errorf("usage: cc-stand prompt subscription %s <subscription_id> [options]", verb)
}

func promptFlagSet(name string) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	return fs, configPath
}

func fetchGlobalPromptProfile(configPath string) (dingconfig.PromptProfileConfig, error) {
	var settings promptGlobalSettings
	if err := apiGet(configPath, "/api/v1/settings", &settings); err != nil {
		return dingconfig.PromptProfileConfig{}, err
	}
	return settings.PromptProfile, nil
}

func fetchSubscriptionPromptProfile(configPath, id string) (dingconfig.PromptProfileConfig, error) {
	var profile dingconfig.PromptProfileConfig
	if err := apiGet(configPath, "/api/subscriptions/"+url.PathEscape(id)+"/prompt-profile", &profile); err != nil {
		return dingconfig.PromptProfileConfig{}, err
	}
	return profile, nil
}

func promptProfileSource(profile dingconfig.PromptProfileConfig) (string, error) {
	return bridge.PromptProfileEditableSource(profile)
}

// promptProfileWarningSubject uses the same editable source for text and JSON
// diagnostics. Unknown roles still fall back to their stored Markdown.
func promptProfileWarningSubject(profile dingconfig.PromptProfileConfig) string {
	if source, err := promptProfileSource(profile); err == nil && strings.TrimSpace(source) != "" {
		return source
	}
	return profile.Source
}

func promptShow(args []string, stdout io.Writer) error {
	fs, configPath := promptFlagSet("prompt show")
	asJSON := fs.Bool("json", false, "emit profile JSON")
	if helped, err := parseContinue(fs, args); helped || err != nil {
		return err
	}
	profile, err := fetchGlobalPromptProfile(*configPath)
	if err != nil {
		return err
	}
	if *asJSON {
		warnLegacyHandoffTemplate(promptProfileWarningSubject(profile))
		return writeJSON(stdout, profile)
	}
	source, err := promptProfileSource(profile)
	if err != nil {
		return err
	}
	writePromptText(stdout, source)
	warnLegacyHandoffTemplate(source)
	return nil
}

// subscriptionPromptShowSource resolves the editable source `prompt subscription
// show` prints: the stored source, or for legacy profiles that only carry
// role/risk overrides, the subscription layer of the compiled preview.
func subscriptionPromptShowSource(configPath, id string, profile dingconfig.PromptProfileConfig) (string, error) {
	if source := strings.TrimSpace(profile.Source); source != "" {
		return profile.Source, nil
	}
	if !hasLegacyPromptProfile(profile) {
		return "", nil
	}
	var preview promptPreviewCLI
	if err := apiGet(configPath, "/api/subscriptions/"+url.PathEscape(id)+"/prompt-preview", &preview); err != nil {
		return "", err
	}
	for _, layer := range preview.Profile.Sources {
		if layer.Scope == "subscription" {
			return layer.Content, nil
		}
	}
	return "", nil
}

// subscriptionPromptWarningSubject keeps `--json` on the same evidence as text
// mode without turning a preview lookup failure into a command failure.
func subscriptionPromptWarningSubject(configPath, id string, profile dingconfig.PromptProfileConfig) string {
	if source, err := subscriptionPromptShowSource(configPath, id, profile); err == nil {
		return source
	}
	return profile.Source
}

func subscriptionPromptShow(args []string, id string, stdout io.Writer) error {
	fs, configPath := promptFlagSet("prompt subscription show")
	asJSON := fs.Bool("json", false, "emit profile JSON")
	if helped, err := parseContinue(fs, args); helped || err != nil {
		return err
	}
	if err := subscriptionPromptRequiresID("show", id); err != nil {
		return err
	}
	profile, err := fetchSubscriptionPromptProfile(*configPath, id)
	if err != nil {
		return err
	}
	if *asJSON {
		warnLegacyHandoffTemplate(subscriptionPromptWarningSubject(*configPath, id, profile))
		return writeJSON(stdout, profile)
	}
	source, err := subscriptionPromptShowSource(*configPath, id, profile)
	if err != nil {
		return err
	}
	writePromptText(stdout, source)
	warnLegacyHandoffTemplate(source)
	return nil
}

func hasLegacyPromptProfile(profile dingconfig.PromptProfileConfig) bool {
	return strings.TrimSpace(profile.Role) != "" || strings.TrimSpace(profile.Risk) != "" ||
		strings.TrimSpace(profile.RoleInstructions) != "" || strings.TrimSpace(profile.RiskInstructions) != ""
}

func promptEdit(args []string, subscription bool, id string, stdout io.Writer) error {
	name := "prompt edit"
	if subscription {
		name = "prompt subscription edit"
	}
	fs, configPath := promptFlagSet(name)
	if helped, err := parseContinue(fs, args); helped || err != nil {
		return err
	}
	if subscription {
		if err := subscriptionPromptRequiresID("edit", id); err != nil {
			return err
		}
	}
	var profile dingconfig.PromptProfileConfig
	var err error
	if subscription {
		profile, err = fetchSubscriptionPromptProfile(*configPath, id)
	} else {
		profile, err = fetchGlobalPromptProfile(*configPath)
	}
	if err != nil {
		return err
	}
	initial := profile.Source
	if strings.TrimSpace(initial) == "" {
		initial = ""
		if subscription {
			if hasLegacyPromptProfile(profile) {
				var preview promptPreviewCLI
				if err := apiGet(*configPath, "/api/subscriptions/"+url.PathEscape(id)+"/prompt-preview", &preview); err != nil {
					return err
				}
				for _, layer := range preview.Profile.Sources {
					if layer.Scope == "subscription" {
						initial = layer.Content
						break
					}
				}
			}
		} else {
			initial, err = promptProfileSource(profile)
			if err != nil {
				return err
			}
		}
	}
	edited, changed, err := editPromptText(initial)
	if err != nil {
		return err
	}
	if !changed {
		fmt.Fprintln(stdout, "Prompt 未修改")
		return nil
	}
	if subscription {
		if err := patchSubscriptionPromptSource(*configPath, id, edited); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s: 订阅 Prompt 已更新\n", id)
		return nil
	}
	profile.Source = edited
	profile.RoleInstructions = ""
	profile.RiskInstructions = ""
	if err := patchGlobalPromptProfile(*configPath, profile); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "全局 Prompt 已更新")
	return nil
}

func editPromptText(initial string) (string, bool, error) {
	tmp, err := os.CreateTemp("", "cc-stand-prompt-*.md")
	if err != nil {
		return "", false, err
	}
	path := tmp.Name()
	defer os.Remove(path)
	if _, err := tmp.WriteString(initial); err != nil {
		_ = tmp.Close()
		return "", false, err
	}
	if err := tmp.Close(); err != nil {
		return "", false, err
	}
	if err := openInEditor(path); err != nil {
		return "", false, err
	}
	edited, err := os.ReadFile(path)
	if err != nil {
		return "", false, err
	}
	next := string(edited)
	return next, next != initial, nil
}

func promptSet(args []string, subscription bool, id string, stdin io.Reader, stdout io.Writer) error {
	name := "prompt set"
	if subscription {
		name = "prompt subscription set"
	}
	fs, configPath := promptFlagSet(name)
	file := fs.String("file", "", "read Markdown from file; use - for stdin")
	fromStdin := fs.Bool("stdin", false, "read Markdown from stdin")
	if helped, err := parseContinue(fs, args); helped || err != nil {
		return err
	}
	if subscription {
		if err := subscriptionPromptRequiresID("set", id); err != nil {
			return err
		}
	}
	if (*file == "") == !*fromStdin {
		return errors.New("必须且只能指定 --file <path> 或 --stdin")
	}
	var data []byte
	var err error
	if *fromStdin || *file == "-" {
		data, err = io.ReadAll(stdin)
	} else {
		data, err = os.ReadFile(filepath.Clean(*file))
	}
	if err != nil {
		return fmt.Errorf("读取 Prompt: %w", err)
	}
	source := string(data)
	if subscription {
		if err := patchSubscriptionPromptSource(*configPath, id, source); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s: 订阅 Prompt 已更新\n", id)
		return nil
	}
	profile, err := fetchGlobalPromptProfile(*configPath)
	if err != nil {
		return err
	}
	profile.Source = source
	profile.RoleInstructions = ""
	profile.RiskInstructions = ""
	if err := patchGlobalPromptProfile(*configPath, profile); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "全局 Prompt 已更新")
	return nil
}

func promptPreset(args []string, subscription bool, id string, stdout io.Writer) error {
	name := "prompt preset"
	if subscription {
		name = "prompt subscription preset"
	}
	fs, configPath := promptFlagSet(name)
	role := fs.String("role", "", "general, operations, hr, engineering, or handoff")
	risk := fs.String("risk", "", "permissive, balanced, or conservative")
	if helped, err := parseContinue(fs, args); helped || err != nil {
		return err
	}
	if subscription {
		if err := subscriptionPromptRequiresID("preset", id); err != nil {
			return err
		}
	}
	if strings.TrimSpace(*role) == "" || strings.TrimSpace(*risk) == "" {
		return errors.New("preset 需要同时指定 --role 和 --risk")
	}
	source, err := bridge.PromptProfilePresetSource(*role, *risk)
	if err != nil {
		return err
	}
	if subscription {
		body := map[string]string{"role": strings.TrimSpace(*role), "risk": strings.TrimSpace(*risk), "source": source}
		if err := apiRequest(*configPath, http.MethodPatch, "/api/subscriptions/"+url.PathEscape(id)+"/prompt-profile", body, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s: 已应用 %s + %s Prompt 预设\n", id, *role, *risk)
		return nil
	}
	profile := dingconfig.PromptProfileConfig{Role: strings.TrimSpace(*role), Risk: strings.TrimSpace(*risk), Source: source}
	if err := patchGlobalPromptProfile(*configPath, profile); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "已应用 %s + %s 全局 Prompt 预设\n", *role, *risk)
	return nil
}

func promptReset(args []string, subscription bool, id string, stdout io.Writer) error {
	name := "prompt reset"
	if subscription {
		name = "prompt subscription reset"
	}
	fs, configPath := promptFlagSet(name)
	if helped, err := parseContinue(fs, args); helped || err != nil {
		return err
	}
	if subscription {
		if err := subscriptionPromptRequiresID("reset", id); err != nil {
			return err
		}
	}
	if subscription {
		empty := ""
		body := promptProfilePatchCLI{Role: &empty, Risk: &empty, Source: &empty, RoleInstructions: &empty, RiskInstructions: &empty}
		if err := apiRequest(*configPath, http.MethodPatch, "/api/subscriptions/"+url.PathEscape(id)+"/prompt-profile", body, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s: 已清空订阅 Prompt，继续继承全局\n", id)
		return nil
	}
	profile := dingconfig.PromptProfileConfig{Role: dingconfig.PromptRoleGeneral, Risk: dingconfig.PromptRiskBalanced}
	if err := patchGlobalPromptProfile(*configPath, profile); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "全局 Prompt 已恢复为通用 + 适当官方预设")
	return nil
}

type promptProfilePatchCLI struct {
	Role             *string `json:"role,omitempty"`
	Risk             *string `json:"risk,omitempty"`
	Source           *string `json:"source,omitempty"`
	RoleInstructions *string `json:"role_instructions,omitempty"`
	RiskInstructions *string `json:"risk_instructions,omitempty"`
}

func patchGlobalPromptProfile(configPath string, profile dingconfig.PromptProfileConfig) error {
	body := map[string]any{"prompt_profile": profile}
	return apiRequest(configPath, http.MethodPatch, "/api/v1/settings", body, nil)
}

func patchSubscriptionPromptSource(configPath, id, source string) error {
	body := map[string]string{"source": source}
	return apiRequest(configPath, http.MethodPatch, "/api/subscriptions/"+url.PathEscape(id)+"/prompt-profile", body, nil)
}

func promptPreview(args []string, stdout io.Writer) error {
	fs, configPath := promptFlagSet("prompt preview")
	subscriptionID := fs.String("subscription", "", "subscription id")
	asJSON := fs.Bool("json", false, "emit full preview JSON")
	if helped, err := parseContinue(fs, args); helped || err != nil {
		return err
	}
	var raw json.RawMessage
	if strings.TrimSpace(*subscriptionID) == "" {
		if err := apiPost(*configPath, "/api/prompt-preview", map[string]any{}, &raw); err != nil {
			return err
		}
	} else if err := apiGet(*configPath, "/api/subscriptions/"+url.PathEscape(*subscriptionID)+"/prompt-preview", &raw); err != nil {
		return err
	}
	if *asJSON {
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			return fmt.Errorf("decode prompt preview: %w", err)
		}
		var preview promptPreviewCLI
		_ = json.Unmarshal(raw, &preview)
		warnLegacyHandoffTemplate(previewEditableLayers(preview))
		return writeJSON(stdout, value)
	}
	var preview promptPreviewCLI
	if err := json.Unmarshal(raw, &preview); err != nil {
		return fmt.Errorf("decode prompt preview: %w", err)
	}
	writePromptText(stdout, preview.Reply.SystemPrompt)
	warnLegacyHandoffTemplate(previewEditableLayers(preview))
	return nil
}

// previewEditableLayers restricts migration hints to user-editable rules rather
// than interpreting the compiled system prompt's CLI usage examples as config.
func previewEditableLayers(preview promptPreviewCLI) string {
	layers := make([]string, 0, len(preview.Profile.Sources))
	for _, layer := range preview.Profile.Sources {
		layers = append(layers, layer.Content)
	}
	return strings.Join(layers, "\n")
}

func writePromptText(stdout io.Writer, value string) {
	if value == "" {
		return
	}
	fmt.Fprint(stdout, value)
	if !strings.HasSuffix(value, "\n") {
		fmt.Fprintln(stdout)
	}
}

// legacyHandoffMarkers names the retired Execution-relay handoff scheme. Each
// token is a field name, a registration line or a directive shape that only the
// retired scheme uses: the current builtin preset mentions `execute --detach`,
// `handoff_kind` and `peer_id` inside negations ("不通过 execute --detach 中转，
// 不需要 handoff_kind 或 peer_id"), so bare word matches would flag a correctly
// migrated prompt. TestLegacyHandoffWarningStaysQuietOnBuiltinPresets pins that.
// Placeholders are listed separately from filled-in registrations: an operator
// who completed the old registration has no `<peer_id>` left, yet still carries
// a retired scheme.
var legacyHandoffMarkers = []struct{ token, label string }{
	{"<peer_id>", "未填写的 <peer_id> 占位符"},
	{"<跟踪入口>", "未填写的 <跟踪入口> 占位符"},
	{"<运维前置>", "未填写的 <运维前置> 占位符"},
	{"peer_id:", "外部执行体登记行（peer_id:）"},
	{"handoff_kind=", "语义信封字段赋值（handoff_kind=）"},
	{"语义信封五项", "语义信封五项要求"},
	{"execute --detach 委派", "execute --detach 中转委派"},
	{"CC_STAND_EXEC_HANDOFF_IDENTITY", "Execution 交接标识变量（CC_STAND_EXEC_HANDOFF_IDENTITY）"},
}

func legacyHandoffTemplateWarning(text string) string {
	var found []string
	for _, marker := range legacyHandoffMarkers {
		if strings.Contains(text, marker.token) {
			found = append(found, marker.label)
		}
	}
	if len(found) == 0 {
		return ""
	}
	return "cc-stand: Prompt 仍含旧版交接规则 " + strings.Join(found, "、") + "；请重新载入“需求交接”预设，或按 docs/user-guide/peer-handoff.md 更新为 Proxy 直接调用 CLI。\n"
}

func warnLegacyHandoffTemplate(text string) {
	if msg := legacyHandoffTemplateWarning(text); msg != "" {
		fmt.Fprint(os.Stderr, msg)
	}
}

func writeJSON(stdout io.Writer, value any) error {
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}
