package dingconfig

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
)

// Subscription rules templates: the portable form of one subscription's rules
// surface, so a second operator can adopt a working setup without retyping a
// few thousand characters of natural-language prompt (design note: see docs/subscription-rule-template-design.md).
//
// Two boundaries are deliberate:
//
//   - A template carries the *rules surface only* — proxy/execution/reply rules,
//     trigger keywords, the prompt profile, and an optional peer capability
//     declaration (`requires`). Routing identity (source, target, conversation,
//     DWS profile) never travels, and neither does send authority
//     (`send_policy`, `allow_extended_send`, `execution_policy`, `enabled`):
//     importing those would silently hand a stranger's subscription auto-send.
//     Creating the subscription stays with `subs add`, which keeps the explicit
//     organization gate. `requires` is not send authority; import copies it onto
//     `handoff_requires` so doctor can see what the rules asked for.
//   - Declared parameter examples are documentation, never substitutions. Resolve
//     refuses an undeclared, unprovided or empty parameter instead of inheriting
//     the exporter's value, because a silently inherited repo name is exactly the
//     "改漏一处就静默失效" failure this format exists to prevent.
const (
	SubscriptionRulesTemplateKind    = "cc-stand.subscription-rules/v1"
	SubscriptionRulesTemplateVersion = 1
	// SubscriptionRulesTemplateRequiresVersion is the same envelope plus the
	// optional peer capability declaration. Version 1 stays byte-compatible:
	// a requires block on version 1 is rejected, and version 2 without one is
	// rejected. Older importers still fail closed on either the unknown field
	// or the version they do not know.
	SubscriptionRulesTemplateRequiresVersion = 2

	subscriptionTemplateParamMax      = 64
	subscriptionTemplateParamNameMax  = 64
	subscriptionTemplateCapabilityMax = 32

	// SubscriptionTemplatePeerHandoffTarget is the only peer a requires block may name.
	SubscriptionTemplatePeerHandoffTarget = "task-intake"
)

// subscriptionTemplateCapabilityRE matches one peer intent name. The grammar is
// the same as a template parameter so a typo cannot look like a sentence.
var subscriptionTemplateCapabilityRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// subscriptionTemplatePlaceholderRE matches a well-formed placeholder. Malformed
// braces are rejected separately so a typo cannot ride along as literal text.
var subscriptionTemplatePlaceholderRE = regexp.MustCompile(`\{\{([a-z][a-z0-9_]{0,63})\}\}`)

// SubscriptionTemplateParam declares one placeholder in the template text.
type SubscriptionTemplateParam struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Example documents what the exporter used. It is never applied automatically.
	Example string `json:"example,omitempty"`
}

// SubscriptionRulesTemplateFields is the whole rules surface a template replaces.
// Every key is always emitted by export; a missing key decodes as the zero value
// and therefore clears that field on import, which the CLI summary reports.
type SubscriptionRulesTemplateFields struct {
	Rules           string   `json:"rules"`
	ExecutionRules  string   `json:"execution_rules"`
	ReplyRules      string   `json:"reply_rules"`
	TriggerKeywords []string `json:"trigger_keywords"`
	// TriggerMatch travels with the rules because the structured filter is part
	// of the same setup: exporting the prompt rules without it would hand the
	// next operator a subscription that wakes the LLM on every card again. It is
	// a trigger condition, not send authority, so it belongs here.
	TriggerMatch  *TriggerMatch       `json:"trigger_match"`
	PromptProfile PromptProfileConfig `json:"prompt_profile"`
}

// SubscriptionRulesTemplateOrigin records where a template came from. It is
// provenance for the next operator, not a binding: nothing here is applied.
type SubscriptionRulesTemplateOrigin struct {
	SubscriptionID string `json:"subscription_id"`
	Name           string `json:"name,omitempty"`
	CCStandVersion string `json:"cc_stand_version,omitempty"`
	ExportedAt     string `json:"exported_at,omitempty"`
}

type SubscriptionRulesTemplate struct {
	SchemaVersion int                             `json:"schema_version"`
	Kind          string                          `json:"kind"`
	ExportedFrom  SubscriptionRulesTemplateOrigin `json:"exported_from"`
	// SuggestedName is inert on purpose: import never renames the target.
	SuggestedName string `json:"suggested_name,omitempty"`
	// Requires declares peer capabilities the rules need. It is absent on a
	// version 1 template. Import prechecks it when the local peer answers, and
	// keeps the declaration for doctor when the peer cannot be read.
	// Self capabilities such as mr_review_stable_key do not belong here: the
	// peer envelope will never advertise them, so listing them would block
	// forever.
	Requires *SubscriptionTemplateRequires `json:"requires,omitempty"`
	// RequiresSelf names capabilities of this cc-stand build. Doctor checks
	// them against the local command surface, not the peer envelope.
	RequiresSelf []string                        `json:"requires_self,omitempty"`
	Params       []SubscriptionTemplateParam     `json:"params"`
	Fields       SubscriptionRulesTemplateFields `json:"fields"`
}

// SelfHandoffCapabilityStableKey is provided by this cc-stand build's
// `handoff-id --stable-key`. It is not a task-intake intent.
const SelfHandoffCapabilityStableKey = "mr_review_stable_key"

// IsSelfHandoffCapability reports a capability this build must answer itself.
// Those names are rejected in requires.capabilities.
func IsSelfHandoffCapability(name string) bool {
	return name == SelfHandoffCapabilityStableKey
}

// SubscriptionTemplateRequires is the peer capability declaration shared by a
// rules template and the subscription it was imported onto.
type SubscriptionTemplateRequires struct {
	Peer         string   `json:"peer" yaml:"peer"`
	Capabilities []string `json:"capabilities" yaml:"capabilities"`
}

// NewSubscriptionRulesTemplate snapshots one subscription's rules surface and
// declares every placeholder it finds, in first-appearance order.
func NewSubscriptionRulesTemplate(sub SubscriptionConfig, origin SubscriptionRulesTemplateOrigin) (SubscriptionRulesTemplate, error) {
	template := SubscriptionRulesTemplate{
		SchemaVersion: SubscriptionRulesTemplateVersion,
		Kind:          SubscriptionRulesTemplateKind,
		ExportedFrom:  origin,
		SuggestedName: strings.TrimSpace(sub.Name),
		Requires:      cloneSubscriptionTemplateRequires(sub.HandoffRequires),
		RequiresSelf:  append([]string(nil), sub.HandoffRequiresSelf...),
		Fields: SubscriptionRulesTemplateFields{
			Rules:           sub.Rules,
			ExecutionRules:  sub.ExecutionRules,
			ReplyRules:      sub.ReplyRules,
			TriggerKeywords: append([]string(nil), sub.TriggerKeywords...),
			TriggerMatch:    cloneTriggerMatch(sub.TriggerMatch),
			PromptProfile:   sub.PromptProfile,
		},
	}
	if template.Fields.PromptProfile.Source == "" && template.Fields.PromptProfile.RoleInstructions == "" &&
		template.Fields.PromptProfile.RiskInstructions == "" {
		template.Fields.PromptProfile = PromptProfileConfig{
			Role: template.Fields.PromptProfile.Role,
			Risk: template.Fields.PromptProfile.Risk,
		}
	}
	if len(template.RequiresSelf) == 0 {
		template.RequiresSelf = nil
	}
	if template.Requires != nil || len(template.RequiresSelf) > 0 {
		template.SchemaVersion = SubscriptionRulesTemplateRequiresVersion
	}
	placeholders, err := template.Placeholders()
	if err != nil {
		return SubscriptionRulesTemplate{}, err
	}
	template.Params = make([]SubscriptionTemplateParam, 0, len(placeholders))
	for _, name := range placeholders {
		template.Params = append(template.Params, SubscriptionTemplateParam{Name: name})
	}
	return template, nil
}

// textPointers walks every template string that participates in placeholder
// discovery and substitution, in a stable order, and returns pointers so Resolve
// can rewrite one deep copy in place. TriggerMatch.Field is deliberately absent:
// it is an enum name, not operator prose, and Validate rejects a placeholder in
// it rather than inventing substitution semantics for an enum.
func (t *SubscriptionRulesTemplate) textPointers() []subscriptionTemplateText {
	surfaces := []subscriptionTemplateText{
		{name: "rules", value: &t.Fields.Rules},
		{name: "execution_rules", value: &t.Fields.ExecutionRules},
		{name: "reply_rules", value: &t.Fields.ReplyRules},
		{name: "prompt_profile.source", value: &t.Fields.PromptProfile.Source},
		{name: "prompt_profile.role_instructions", value: &t.Fields.PromptProfile.RoleInstructions},
		{name: "prompt_profile.risk_instructions", value: &t.Fields.PromptProfile.RiskInstructions},
	}
	for i := range t.Fields.TriggerKeywords {
		surfaces = append(surfaces, subscriptionTemplateText{
			name:  fmt.Sprintf("trigger_keywords[%d]", i),
			value: &t.Fields.TriggerKeywords[i],
		})
	}
	return append(surfaces, triggerMatchTextPointers("trigger_match", t.Fields.TriggerMatch)...)
}

// textSurfaces is the read-only view used for discovery and limit checks. It
// walks a copy, so callers can never write through it by accident.
func (t SubscriptionRulesTemplate) textSurfaces() []subscriptionTemplateSurface {
	clone := t
	pointers := clone.textPointers()
	surfaces := make([]subscriptionTemplateSurface, 0, len(pointers))
	for _, text := range pointers {
		surfaces = append(surfaces, subscriptionTemplateSurface{name: text.name, value: *text.value})
	}
	return surfaces
}

func triggerMatchTextPointers(path string, node *TriggerMatch) []subscriptionTemplateText {
	if node == nil {
		return nil
	}
	var out []subscriptionTemplateText
	if node.Contains != "" {
		out = append(out, subscriptionTemplateText{name: path + ".contains", value: &node.Contains})
	}
	if node.Matches != "" {
		out = append(out, subscriptionTemplateText{name: path + ".matches", value: &node.Matches})
	}
	for i := range node.In {
		out = append(out, subscriptionTemplateText{name: fmt.Sprintf("%s.in[%d]", path, i), value: &node.In[i]})
	}
	for i := range node.NotIn {
		out = append(out, subscriptionTemplateText{name: fmt.Sprintf("%s.not_in[%d]", path, i), value: &node.NotIn[i]})
	}
	for i := range node.All {
		out = append(out, triggerMatchTextPointers(fmt.Sprintf("%s.all[%d]", path, i), &node.All[i])...)
	}
	for i := range node.Any {
		out = append(out, triggerMatchTextPointers(fmt.Sprintf("%s.any[%d]", path, i), &node.Any[i])...)
	}
	return out
}

type subscriptionTemplateText struct {
	name  string
	value *string
}

type subscriptionTemplateSurface struct {
	name  string
	value string
}

// Placeholders returns the declared placeholder names in first-appearance order
// and rejects malformed brace syntax instead of treating it as literal text.
func (t SubscriptionRulesTemplate) Placeholders() ([]string, error) {
	var ordered []string
	seen := map[string]bool{}
	for _, surface := range t.textSurfaces() {
		text := surface.value
		for _, name := range subscriptionTemplatePlaceholderRE.FindAllStringSubmatch(text, -1) {
			if !seen[name[1]] {
				seen[name[1]] = true
				ordered = append(ordered, name[1])
			}
		}
		if err := checkMalformedPlaceholder(surface.name, text); err != nil {
			return nil, err
		}
	}
	return ordered, nil
}

// checkMalformedPlaceholder fails closed on brace syntax that is not a usable
// placeholder: an operator typo must not survive as literal prompt text.
func checkMalformedPlaceholder(surface, text string) error {
	for _, index := range bracePairs(text) {
		if subscriptionTemplatePlaceholderRE.MatchString(text[index.start:index.end]) {
			continue
		}
		return fmt.Errorf("subscription template: %s 含无法解析的占位符 %q；写法是 {{name}}，name 只能用小写字母、数字和下划线且以字母开头", surface, text[index.start:index.end])
	}
	return nil
}

type braceSpan struct{ start, end int }

// bracePairs locates every `{{ … }}` span, including malformed ones.
func bracePairs(text string) []braceSpan {
	var spans []braceSpan
	for start := strings.Index(text, "{{"); start >= 0; {
		end := strings.Index(text[start+2:], "}}")
		if end < 0 {
			spans = append(spans, braceSpan{start: start, end: len(text)})
			break
		}
		end += start + 4
		spans = append(spans, braceSpan{start: start, end: end})
		rest := strings.Index(text[end:], "{{")
		if rest < 0 {
			break
		}
		start = end + rest
	}
	return spans
}

// Validate checks the envelope, the declared parameters and the placeholder
// inventory. Export and import both run it, so a hand-edited file is judged by
// the same rules as a generated one.
func (t SubscriptionRulesTemplate) Validate() error {
	if strings.TrimSpace(t.Kind) != SubscriptionRulesTemplateKind {
		return fmt.Errorf("subscription template: kind 必须是 %q，实际是 %q", SubscriptionRulesTemplateKind, t.Kind)
	}
	switch t.SchemaVersion {
	case SubscriptionRulesTemplateVersion:
		if t.Requires != nil || len(t.RequiresSelf) > 0 {
			return fmt.Errorf("subscription template: schema_version %d 不能带 requires 或 requires_self；声明能力时用 schema_version %d", SubscriptionRulesTemplateVersion, SubscriptionRulesTemplateRequiresVersion)
		}
	case SubscriptionRulesTemplateRequiresVersion:
		if t.Requires == nil && len(t.RequiresSelf) == 0 {
			return fmt.Errorf("subscription template: schema_version %d 必须带 requires 或 requires_self", SubscriptionRulesTemplateRequiresVersion)
		}
		if t.Requires != nil {
			if err := t.Requires.Validate(); err != nil {
				return err
			}
		}
		if err := ValidateHandoffRequiresSelf(t.RequiresSelf); err != nil {
			return err
		}
	default:
		return fmt.Errorf("subscription template: schema_version 必须是 %d 或 %d，实际是 %d", SubscriptionRulesTemplateVersion, SubscriptionRulesTemplateRequiresVersion, t.SchemaVersion)
	}
	if len(t.Params) > subscriptionTemplateParamMax {
		return fmt.Errorf("subscription template: 参数最多 %d 个，实际 %d 个", subscriptionTemplateParamMax, len(t.Params))
	}
	declared := make(map[string]bool, len(t.Params))
	for _, param := range t.Params {
		name := strings.TrimSpace(param.Name)
		if !subscriptionTemplatePlaceholderRE.MatchString("{{" + name + "}}") {
			return fmt.Errorf("subscription template: 参数名 %q 非法；只能用小写字母、数字和下划线且以字母开头，最长 %d 字符", param.Name, subscriptionTemplateParamNameMax)
		}
		if declared[name] {
			return fmt.Errorf("subscription template: 参数 %q 重复声明", name)
		}
		declared[name] = true
	}
	found, err := t.Placeholders()
	if err != nil {
		return err
	}
	var missing, undeclared []string
	for _, name := range found {
		if !declared[name] {
			undeclared = append(undeclared, name)
		}
	}
	for name := range declared {
		used := false
		for _, candidate := range found {
			if candidate == name {
				used = true
				break
			}
		}
		if !used {
			missing = append(missing, name)
		}
	}
	if len(undeclared) > 0 {
		sort.Strings(undeclared)
		return fmt.Errorf("subscription template: 正文使用了未声明的参数 %s", strings.Join(undeclared, ", "))
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("subscription template: 声明的参数 %s 在正文里没有出现；删掉声明或补上占位符", strings.Join(missing, ", "))
	}
	if strings.Contains(t.SuggestedName, "{{") {
		return fmt.Errorf("subscription template: suggested_name 只是说明，不能带占位符")
	}
	// The tree is judged here too, not only by the server on write: an import
	// that would be refused after the summary prints is a worse failure than one
	// refused up front.
	if err := ValidateTriggerMatch(t.Fields.TriggerMatch); err != nil {
		return fmt.Errorf("subscription template: %w", err)
	}
	if err := rejectTriggerMatchFieldPlaceholder("trigger_match", t.Fields.TriggerMatch); err != nil {
		return err
	}
	for _, surface := range t.textSurfaces() {
		if len(surface.value) > PromptSourceMaxBytes {
			return fmt.Errorf("subscription template: %s 超过 %d 字节上限", surface.name, PromptSourceMaxBytes)
		}
	}
	return nil
}

// Resolve substitutes every declared parameter. It refuses unknown, missing and
// empty values instead of falling back to the exporter's example, and returns a
// copy so the caller can still print the unresolved template.
func (t SubscriptionRulesTemplate) Resolve(params map[string]string) (SubscriptionRulesTemplate, error) {
	if err := t.Validate(); err != nil {
		return SubscriptionRulesTemplate{}, err
	}
	declared := make(map[string]bool, len(t.Params))
	for _, param := range t.Params {
		declared[param.Name] = true
	}
	var unknown, missing, empty []string
	for name, value := range params {
		if !declared[name] {
			unknown = append(unknown, name)
			continue
		}
		if strings.TrimSpace(value) == "" {
			empty = append(empty, name)
		}
	}
	for _, param := range t.Params {
		if _, ok := params[param.Name]; !ok {
			missing = append(missing, param.Name)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return SubscriptionRulesTemplate{}, fmt.Errorf("subscription template: 未知参数 %s；模板声明的是 %s", strings.Join(unknown, ", "), t.declaredNames())
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return SubscriptionRulesTemplate{}, fmt.Errorf("subscription template: 缺少参数 %s；未替换的占位符不得导入", strings.Join(missing, ", "))
	}
	if len(empty) > 0 {
		sort.Strings(empty)
		return SubscriptionRulesTemplate{}, fmt.Errorf("subscription template: 参数 %s 为空；填一个真实值再导入", strings.Join(empty, ", "))
	}

	resolved := t
	resolved.Requires = cloneSubscriptionTemplateRequires(t.Requires)
	resolved.RequiresSelf = append([]string(nil), t.RequiresSelf...)
	resolved.Fields.TriggerKeywords = append([]string(nil), t.Fields.TriggerKeywords...)
	resolved.Fields.TriggerMatch = cloneTriggerMatch(t.Fields.TriggerMatch)
	for _, text := range resolved.textPointers() {
		*text.value = subscriptionTemplateReplace(*text.value, params)
	}
	if left, err := resolved.Placeholders(); err != nil {
		return SubscriptionRulesTemplate{}, err
	} else if len(left) > 0 {
		return SubscriptionRulesTemplate{}, fmt.Errorf("subscription template: 替换后仍有未解析占位符 %s", strings.Join(left, ", "))
	}
	return resolved, nil
}

func (t SubscriptionRulesTemplate) declaredNames() string {
	names := make([]string, 0, len(t.Params))
	for _, param := range t.Params {
		names = append(names, param.Name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "（无）"
	}
	return strings.Join(names, ", ")
}

func subscriptionTemplateReplace(text string, params map[string]string) string {
	return subscriptionTemplatePlaceholderRE.ReplaceAllStringFunc(text, func(match string) string {
		name := match[2 : len(match)-2]
		if value, ok := params[name]; ok {
			return value
		}
		return match
	})
}

// ApplyTo replaces the target subscription's whole rules surface. Send policy,
// extended send, execution policy, enabled state and routing identity are left
// exactly as the target subscription has them.
func (t SubscriptionRulesTemplate) ApplyTo(sub *SubscriptionConfig) {
	sub.Rules = t.Fields.Rules
	sub.ExecutionRules = t.Fields.ExecutionRules
	sub.ReplyRules = t.Fields.ReplyRules
	sub.TriggerKeywords = append([]string(nil), t.Fields.TriggerKeywords...)
	if len(sub.TriggerKeywords) == 0 {
		sub.TriggerKeywords = nil
	}
	sub.TriggerMatch = cloneTriggerMatch(t.Fields.TriggerMatch)
	sub.PromptProfile = t.Fields.PromptProfile
	sub.HandoffRequires = cloneSubscriptionTemplateRequires(t.Requires)
	sub.HandoffRequiresSelf = append([]string(nil), t.RequiresSelf...)
	if len(sub.HandoffRequiresSelf) == 0 {
		sub.HandoffRequiresSelf = nil
	}
}

// Validate checks a peer capability declaration. A nil receiver is invalid:
// schema 2 must carry the block, and a stored declaration must be readable.
func (r *SubscriptionTemplateRequires) Validate() error {
	if r == nil {
		return fmt.Errorf("subscription template: schema_version %d 必须带 requires", SubscriptionRulesTemplateRequiresVersion)
	}
	if r.Peer != SubscriptionTemplatePeerHandoffTarget {
		return fmt.Errorf("subscription template: requires.peer 必须是 %q，实际是 %q", SubscriptionTemplatePeerHandoffTarget, r.Peer)
	}
	if len(r.Capabilities) == 0 {
		return fmt.Errorf("subscription template: requires.capabilities 不能为空")
	}
	if len(r.Capabilities) > subscriptionTemplateCapabilityMax {
		return fmt.Errorf("subscription template: requires.capabilities 最多 %d 个，实际 %d 个", subscriptionTemplateCapabilityMax, len(r.Capabilities))
	}
	seen := make(map[string]bool, len(r.Capabilities))
	for _, name := range r.Capabilities {
		if !subscriptionTemplateCapabilityRE.MatchString(name) {
			return fmt.Errorf("subscription template: 能力名 %q 非法；只能用小写字母、数字和下划线且以字母开头", name)
		}
		if seen[name] {
			return fmt.Errorf("subscription template: 能力 %q 重复声明", name)
		}
		if IsSelfHandoffCapability(name) {
			return fmt.Errorf("subscription template: 能力 %q 是本机能力（handoff-id --stable-key），不能写进 requires.capabilities；放到 requires_self", name)
		}
		seen[name] = true
	}
	return nil
}

// ValidateHandoffRequiresSelf checks names this cc-stand build can answer.
// An empty list means the template declares no local capability.
func ValidateHandoffRequiresSelf(names []string) error {
	if len(names) > subscriptionTemplateCapabilityMax {
		return fmt.Errorf("subscription template: requires_self 最多 %d 个，实际 %d 个", subscriptionTemplateCapabilityMax, len(names))
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if !subscriptionTemplateCapabilityRE.MatchString(name) {
			return fmt.Errorf("subscription template: 本机能力名 %q 非法；只能用小写字母、数字和下划线且以字母开头", name)
		}
		if seen[name] {
			return fmt.Errorf("subscription template: 本机能力 %q 重复声明", name)
		}
		if !IsSelfHandoffCapability(name) {
			return fmt.Errorf("subscription template: requires_self 能力 %q 不是本机能力；对端能力写在 requires.capabilities", name)
		}
		seen[name] = true
	}
	return nil
}

func cloneSubscriptionTemplateRequires(in *SubscriptionTemplateRequires) *SubscriptionTemplateRequires {
	if in == nil {
		return nil
	}
	out := *in
	out.Capabilities = append([]string(nil), in.Capabilities...)
	return &out
}

// rejectTriggerMatchFieldPlaceholder keeps `field` an enum: a placeholder there
// would resolve to a field name chosen by whoever imports the template, which is
// a routing decision disguised as text substitution.
func rejectTriggerMatchFieldPlaceholder(path string, node *TriggerMatch) error {
	if node == nil {
		return nil
	}
	if strings.Contains(node.Field, "{{") {
		return fmt.Errorf("subscription template: %s.field 只能是固定字段名，不能带占位符", path)
	}
	for i := range node.All {
		if err := rejectTriggerMatchFieldPlaceholder(fmt.Sprintf("%s.all[%d]", path, i), &node.All[i]); err != nil {
			return err
		}
	}
	for i := range node.Any {
		if err := rejectTriggerMatchFieldPlaceholder(fmt.Sprintf("%s.any[%d]", path, i), &node.Any[i]); err != nil {
			return err
		}
	}
	return nil
}

// EncodeSubscriptionRulesTemplate writes the indented JSON form. Templates are
// meant to be read and hand-edited by operators, so the encoding is stable.
func EncodeSubscriptionRulesTemplate(w io.Writer, template SubscriptionRulesTemplate) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(template)
}

// DecodeSubscriptionRulesTemplate refuses unknown keys: a template written for a
// newer cc-stand, or one with a typo'd field name, must not import half-applied.
func DecodeSubscriptionRulesTemplate(r io.Reader) (SubscriptionRulesTemplate, error) {
	var template SubscriptionRulesTemplate
	decoder := json.NewDecoder(r)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&template); err != nil {
		return SubscriptionRulesTemplate{}, fmt.Errorf("subscription template: 解析失败: %w", err)
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return SubscriptionRulesTemplate{}, fmt.Errorf("subscription template: 文件里有多余内容，只允许一个 JSON 对象")
	}
	return template, nil
}
