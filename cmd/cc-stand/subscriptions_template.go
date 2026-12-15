package main

import (
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

// `subs export` / `subs import` move one subscription's rules surface between
// machines and operators. Both verbs return an exit code and write to the
// callers' writers so the failure paths are testable in-process: an unresolved
// placeholder has to refuse loudly, not import half-applied.

func subsExport(args []string) {
	os.Exit(runSubsExport(args, os.Stdout, os.Stderr))
}

func subsImport(args []string) {
	os.Exit(runSubsImport(args, os.Stdout, os.Stderr))
}

// runSubsExport writes one subscription's rules surface as a parameterized
// template. Routing identity and send authority are deliberately absent: see
// dingconfig.SubscriptionRulesTemplate.
func runSubsExport(args []string, stdout, stderr io.Writer) int {
	id := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("subs export", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	out := fs.String("out", "", "write the template to this file instead of stdout")
	var examples templateParamFlag
	fs.Var(&examples, "example", "record an example value for a declared parameter: name=value; repeatable")
	if err := fs.Parse(args); err != nil {
		return templateUsageExit(stderr, err)
	}
	if id == "" {
		id = firstPositional(fs.Args())
	}
	if id == "" {
		fmt.Fprintln(stderr, "usage: cc-stand subs export <id> [--out <file>] [--example name=value]")
		return 2
	}

	sub, err := fetchSubscriptionForTemplate(*configPath, id)
	if err != nil {
		return templateErrorExit(stderr, err)
	}
	stamp := buildStamp{Version: version, Commit: commit}
	cliVersion := ""
	if stamp.stamped() {
		cliVersion = stamp.Version
	}
	template, err := dingconfig.NewSubscriptionRulesTemplate(sub, dingconfig.SubscriptionRulesTemplateOrigin{
		SubscriptionID: sub.ID,
		Name:           sub.Name,
		CCStandVersion: cliVersion,
		ExportedAt:     time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return templateErrorExit(stderr, err)
	}
	exampleValues, err := examples.parse()
	if err != nil {
		return templateErrorExit(stderr, err)
	}
	if err := applyTemplateExamples(&template, exampleValues); err != nil {
		return templateErrorExit(stderr, err)
	}
	if err := template.Validate(); err != nil {
		return templateErrorExit(stderr, err)
	}

	var buf strings.Builder
	if err := dingconfig.EncodeSubscriptionRulesTemplate(&buf, template); err != nil {
		return templateErrorExit(stderr, err)
	}
	if strings.TrimSpace(*out) == "" {
		fmt.Fprint(stdout, buf.String())
		return 0
	}
	if err := os.WriteFile(*out, []byte(buf.String()), 0o600); err != nil {
		return templateErrorExit(stderr, fmt.Errorf("写入模板失败: %w", err))
	}
	fmt.Fprintf(stdout, "%s: 已导出规则模板到 %s（参数 %d 个：%s）\n", id, *out, len(template.Params), templateParamNames(template))
	return 0
}

// runSubsImport applies a rules template to an existing subscription. Creating
// the subscription stays with `subs add`, so the explicit organization gate and
// the routing identity never come from a file.
func runSubsImport(args []string, stdout, stderr io.Writer) int {
	id := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("subs import", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	file := fs.String("file", "", "template file written by cc-stand subs export")
	dryRun := fs.Bool("dry-run", false, "validate and resolve without writing")
	peerHandoffBin := fs.String("task-intake", "", "task-intake binary for the requires precheck (default: $CC_STAND_PEER_HANDOFF_BIN or task-intake)")
	var params templateParamFlag
	fs.Var(&params, "param", "parameter value: name=value; repeatable, every declared parameter is required")
	if err := fs.Parse(args); err != nil {
		return templateUsageExit(stderr, err)
	}
	if id == "" {
		id = firstPositional(fs.Args())
	}
	if id == "" || strings.TrimSpace(*file) == "" {
		fmt.Fprintln(stderr, "usage: cc-stand subs import <id> --file <path> [--param name=value]... [--dry-run] [--task-intake <path>]")
		return 2
	}

	raw, err := os.ReadFile(*file)
	if err != nil {
		return templateErrorExit(stderr, fmt.Errorf("读取模板失败: %w", err))
	}
	template, err := dingconfig.DecodeSubscriptionRulesTemplate(strings.NewReader(string(raw)))
	if err != nil {
		return templateErrorExit(stderr, err)
	}
	values, err := params.parse()
	if err != nil {
		return templateErrorExit(stderr, err)
	}
	resolved, err := template.Resolve(values)
	if err != nil {
		return templateErrorExit(stderr, err)
	}
	if err := precheckImportSelf(resolved.RequiresSelf); err != nil {
		return templateErrorExit(stderr, err)
	}
	note, err := precheckImportHandoff(resolved.Requires, resolvePeerHandoffBin(*peerHandoffBin))
	if err != nil {
		return templateErrorExit(stderr, err)
	}
	if note != "" {
		fmt.Fprintln(stdout, note)
	}

	sub, err := fetchSubscriptionForTemplate(*configPath, id)
	if err != nil {
		return templateErrorExit(stderr, err)
	}
	before := sub
	resolved.ApplyTo(&sub)
	printTemplateImportSummary(stdout, before, sub, resolved)
	if *dryRun {
		fmt.Fprintln(stdout, "dry-run：未写入任何配置")
		return 0
	}
	var saved dingconfig.SubscriptionConfig
	if err := apiRequest(*configPath, http.MethodPut, "/api/subscriptions/"+url.PathEscape(id), sub, &saved); err != nil {
		return templateErrorExit(stderr, err)
	}
	if err := handoffRequiresPersisted(sub.HandoffRequires, saved.HandoffRequires); err != nil {
		return templateErrorExit(stderr, err)
	}
	if err := handoffSelfPersisted(sub.HandoffRequiresSelf, saved.HandoffRequiresSelf); err != nil {
		return templateErrorExit(stderr, err)
	}
	fmt.Fprintf(stdout, "%s: 已导入规则模板 %s\n", id, *file)
	return 0
}

// printTemplateImportSummary reports the whole rules surface being replaced and
// names what a template never touches, so the operator sees the blast radius
// before the write happens.
func printTemplateImportSummary(stdout io.Writer, before, after dingconfig.SubscriptionConfig, resolved dingconfig.SubscriptionRulesTemplate) {
	fmt.Fprintf(stdout, "目标订阅 %s（%s）\n", after.ID, after.Name)
	if name := strings.TrimSpace(resolved.SuggestedName); name != "" && name != after.Name {
		fmt.Fprintf(stdout, "  模板建议名称：%s（不会自动改名）\n", name)
	}
	fmt.Fprintf(stdout, "  规则面字节：rules %d -> %d；execution_rules %d -> %d；reply_rules %d -> %d；prompt_profile.source %d -> %d\n",
		len(before.Rules), len(after.Rules),
		len(before.ExecutionRules), len(after.ExecutionRules),
		len(before.ReplyRules), len(after.ReplyRules),
		len(before.PromptProfile.Source), len(after.PromptProfile.Source))
	fmt.Fprintf(stdout, "  trigger_keywords：%d -> %d 条\n", len(before.TriggerKeywords), len(after.TriggerKeywords))
	fmt.Fprintf(stdout, "  trigger_match：%d -> %d 个条件\n", before.TriggerMatchConditionCount(), after.TriggerMatchConditionCount())
	if before.HandoffRequires != nil || after.HandoffRequires != nil {
		fmt.Fprintf(stdout, "  交接能力声明：%s -> %s\n", formatHandoffRequires(before.HandoffRequires), formatHandoffRequires(after.HandoffRequires))
	}
	if len(before.HandoffRequiresSelf) > 0 || len(after.HandoffRequiresSelf) > 0 {
		fmt.Fprintf(stdout, "  本机能力声明：%s -> %s\n", formatSelfCapabilities(before.HandoffRequiresSelf), formatSelfCapabilities(after.HandoffRequiresSelf))
	}
	if names := templateParamNames(resolved); names != "" {
		fmt.Fprintf(stdout, "  已替换参数：%s\n", names)
	}
	fmt.Fprintln(stdout, "  未改动：send_policy / allow_extended_send / execution_policy / enabled / 订阅路由身份")
}

func fetchSubscriptionForTemplate(configPath, id string) (dingconfig.SubscriptionConfig, error) {
	var sub dingconfig.SubscriptionConfig
	if err := apiGet(configPath, "/api/subscriptions/"+url.PathEscape(id), &sub); err != nil {
		return dingconfig.SubscriptionConfig{}, err
	}
	if strings.TrimSpace(sub.ID) == "" {
		return dingconfig.SubscriptionConfig{}, fmt.Errorf("订阅 %q 不存在或未保存在存储中", id)
	}
	return sub, nil
}

func applyTemplateExamples(template *dingconfig.SubscriptionRulesTemplate, examples map[string]string) error {
	if len(examples) == 0 {
		return nil
	}
	declared := make(map[string]int, len(template.Params))
	for i, param := range template.Params {
		declared[param.Name] = i
	}
	var unknown, names []string
	for name := range declared {
		names = append(names, name)
	}
	sort.Strings(names)
	for name := range examples {
		if _, ok := declared[name]; !ok {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		if len(names) == 0 {
			return fmt.Errorf("未知示例参数 %s；模板没有声明任何参数", strings.Join(unknown, ", "))
		}
		return fmt.Errorf("未知示例参数 %s；模板声明的是 %s", strings.Join(unknown, ", "), strings.Join(names, ", "))
	}
	for name, value := range examples {
		template.Params[declared[name]].Example = value
	}
	return nil
}

func formatSelfCapabilities(names []string) string {
	if len(names) == 0 {
		return "（无）"
	}
	return strings.Join(names, ", ")
}

func formatHandoffRequires(req *dingconfig.SubscriptionTemplateRequires) string {
	if req == nil || len(req.Capabilities) == 0 {
		return "（无）"
	}
	return req.Peer + ": " + strings.Join(req.Capabilities, ", ")
}

func templateParamNames(template dingconfig.SubscriptionRulesTemplate) string {
	names := make([]string, 0, len(template.Params))
	for _, param := range template.Params {
		names = append(names, param.Name)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func templateErrorExit(stderr io.Writer, err error) int {
	fmt.Fprintln(stderr, "error:", err)
	return 1
}

func templateUsageExit(stderr io.Writer, err error) int {
	if err == flag.ErrHelp {
		return 0
	}
	return templateErrorExit(stderr, err)
}

// templateParamFlag collects repeatable name=value pairs and refuses duplicates:
// a silent last-wins value is how a template ends up parameterized wrong.
type templateParamFlag struct {
	values map[string]string
	order  []string
	dupes  []string
}

func (f *templateParamFlag) String() string {
	if f == nil || len(f.order) == 0 {
		return ""
	}
	parts := make([]string, 0, len(f.order))
	for _, name := range f.order {
		parts = append(parts, name+"="+f.values[name])
	}
	return strings.Join(parts, ",")
}

func (f *templateParamFlag) Set(raw string) error {
	name, value, ok := strings.Cut(raw, "=")
	name = strings.TrimSpace(name)
	if !ok || name == "" {
		return fmt.Errorf("参数写法是 name=value，收到 %q", raw)
	}
	if f.values == nil {
		f.values = map[string]string{}
	}
	if _, exists := f.values[name]; exists {
		f.dupes = append(f.dupes, name)
		return nil
	}
	f.values[name] = value
	f.order = append(f.order, name)
	return nil
}

func (f *templateParamFlag) parse() (map[string]string, error) {
	if len(f.dupes) > 0 {
		dupes := append([]string(nil), f.dupes...)
		sort.Strings(dupes)
		return nil, fmt.Errorf("参数 %s 重复给出；一个参数只写一次", strings.Join(dupes, ", "))
	}
	return f.values, nil
}
