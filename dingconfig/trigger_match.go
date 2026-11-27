package dingconfig

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// trigger_match 是 trigger_keywords 之上的结构化触发条件：在 Proxy（LLM）之前
// 用已摄取消息的字段做廉价过滤，表达「含 X 且 含 Y」「含 X 或 含 Y」、正则、
// 发件人白名单/黑名单。设计与失败模式见 docs/trigger-matcher-design.md。
//
// 形状刻意保持小：一个节点要么是组（恰好 all 或 any 之一，非空），要么是一个
// 条件（恰好一个匹配操作）。组最多嵌套 MaxTriggerMatchDepth 层，不做通用表达式
// 引擎。
const (
	// MaxTriggerMatchDepth 是组的最大嵌套层数：根节点算第 1 层，所以
	// `all` 里可以再放一个 `any`/`all`，但不能再往下嵌套。
	MaxTriggerMatchDepth = 2
	// MaxTriggerMatchConditions 单个订阅的结构化条件总数上限（叶子节点数）。
	MaxTriggerMatchConditions = 32
	// MaxTriggerMatchSetValues 单个 in / not_in 的取值个数上限。
	MaxTriggerMatchSetValues = 32
	// MaxTriggerMatchPatternBytes matches 正则的最大字节数。
	MaxTriggerMatchPatternBytes = 512
	// MaxTriggerMatchValueBytes contains / in / not_in 单个字符串取值的最大字节数。
	MaxTriggerMatchValueBytes = 512
	// TriggerMatchMeToken 是身份展开 token，展开成 `@{当前 profile 真名}`，
	// 与 trigger_keywords 的 `{me}` 完全同义。只允许出现在 content 字段的
	// contains 上：其他字段/操作用它需要一套尚未定义的「发送人是不是我」语义，
	// 本轮不臆造（需要按发送人过滤时用 trigger_scope 或稳定 ID）。
	TriggerMatchMeToken = "{me}"
)

// 可匹配字段：只允许 platformapi.Message 上真实存在、且取值稳定的字符串字段。
const (
	TriggerMatchFieldContent        = "content"
	TriggerMatchFieldSender         = "sender"
	TriggerMatchFieldSenderUserID   = "sender_user_id"
	TriggerMatchFieldSenderOpenID   = "sender_open_id"
	TriggerMatchFieldConversationID = "conversation_id"
	TriggerMatchFieldOpenMessageID  = "open_message_id"
	TriggerMatchFieldPlatform       = "platform"
	TriggerMatchFieldProfile        = "profile"
)

// TriggerMatchFields 是 field 的全部合法取值，按文档顺序。
func TriggerMatchFields() []string {
	return []string{
		TriggerMatchFieldContent,
		TriggerMatchFieldSender,
		TriggerMatchFieldSenderUserID,
		TriggerMatchFieldSenderOpenID,
		TriggerMatchFieldConversationID,
		TriggerMatchFieldOpenMessageID,
		TriggerMatchFieldPlatform,
		TriggerMatchFieldProfile,
	}
}

// ValidTriggerMatchField 报告 field 是否合法。空字符串合法，表示 content。
func ValidTriggerMatchField(field string) bool {
	if field == "" {
		return true
	}
	for _, known := range TriggerMatchFields() {
		if field == known {
			return true
		}
	}
	return false
}

// TriggerMatch 是结构化触发条件树上的一个节点。零值不是合法配置：Validate
// 会拒绝空节点，避免「写错键名后条件静默消失、订阅被放宽」。
type TriggerMatch struct {
	// All / Any 二选一，非空。All 要求子节点全部命中，Any 要求任一命中。
	All []TriggerMatch `yaml:"all,omitempty" json:"all,omitempty"`
	Any []TriggerMatch `yaml:"any,omitempty" json:"any,omitempty"`
	// 条件字段。留空等价 content。
	Field string `yaml:"field,omitempty" json:"field,omitempty"`
	// 四个匹配操作二选一（条件节点）。
	// contains：不分大小写子串匹配，支持 {me}；
	// matches：RE2 正则，按原样编译（默认区分大小写，需要时自己写 (?i)）；
	// in / not_in：取值集合的精确匹配（trim + 不分大小写）。
	Contains string   `yaml:"contains,omitempty" json:"contains,omitempty"`
	Matches  string   `yaml:"matches,omitempty" json:"matches,omitempty"`
	In       []string `yaml:"in,omitempty" json:"in,omitempty"`
	NotIn    []string `yaml:"not_in,omitempty" json:"not_in,omitempty"`
}

var triggerMatchYAMLKeys = map[string]bool{
	"all": true, "any": true, "field": true,
	"contains": true, "matches": true, "in": true, "not_in": true,
}

// TriggerMatchKnownKeys 返回节点允许的 YAML/JSON 键名，用于错误提示。
func TriggerMatchKnownKeys() []string {
	return []string{"all", "any", "field", "contains", "matches", "in", "not_in"}
}

// UnmarshalYAML 严格解码：未知键直接报错。默认的宽松解码会把
// `conteins:` 这类拼写错误吞掉，让一个条件静默消失——那是放宽触发而不是
// 收窄触发，属于必须 fail-closed 的方向。
func (t *TriggerMatch) UnmarshalYAML(value *yaml.Node) error {
	if value == nil || value.Tag == "!!null" {
		*t = TriggerMatch{}
		return nil
	}
	if value.Kind != yaml.MappingNode {
		return fmt.Errorf("trigger_match must be a mapping (all/any group or one condition), got %s", yamlKindName(value.Kind))
	}
	var out TriggerMatch
	for i := 0; i+1 < len(value.Content); i += 2 {
		key := value.Content[i].Value
		val := value.Content[i+1]
		if !triggerMatchYAMLKeys[key] {
			return fmt.Errorf("trigger_match: unknown key %q (known keys: %s)", key, strings.Join(TriggerMatchKnownKeys(), ", "))
		}
		if err := decodeTriggerMatchKey(key, val.Decode, &out); err != nil {
			return err
		}
	}
	*t = out
	return nil
}

// UnmarshalJSON 与 UnmarshalYAML 同规则严格解码，供 /api/subscriptions 提交使用。
func (t *TriggerMatch) UnmarshalJSON(data []byte) error {
	if trimmed := bytes.TrimSpace(data); bytes.Equal(trimmed, []byte("null")) {
		*t = TriggerMatch{}
		return nil
	}
	var raw map[string]json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&raw); err != nil {
		return fmt.Errorf("trigger_match must be a JSON object (all/any group or one condition): %w", err)
	}
	var out TriggerMatch
	for key, value := range raw {
		if !triggerMatchYAMLKeys[key] {
			return fmt.Errorf("trigger_match: unknown key %q (known keys: %s)", key, strings.Join(TriggerMatchKnownKeys(), ", "))
		}
		rawValue := value
		if err := decodeTriggerMatchKey(key, func(target any) error { return json.Unmarshal(rawValue, target) }, &out); err != nil {
			return err
		}
	}
	*t = out
	return nil
}

// decodeTriggerMatchKey 把单个键值写进节点。decode 由 YAML/JSON 各自提供，
// 保证两种格式走同一份字段映射与错误文案。
func decodeTriggerMatchKey(key string, decode func(any) error, out *TriggerMatch) error {
	var err error
	switch key {
	case "all":
		err = decode(&out.All)
	case "any":
		err = decode(&out.Any)
	case "field":
		err = decode(&out.Field)
	case "contains":
		err = decode(&out.Contains)
	case "matches":
		err = decode(&out.Matches)
	case "in":
		err = decode(&out.In)
	case "not_in":
		err = decode(&out.NotIn)
	}
	if err != nil {
		return fmt.Errorf("trigger_match.%s: %w", key, err)
	}
	return nil
}

func yamlKindName(kind yaml.Kind) string {
	switch kind {
	case yaml.DocumentNode:
		return "document"
	case yaml.SequenceNode:
		return "sequence"
	case yaml.ScalarNode:
		return "scalar"
	case yaml.MappingNode:
		return "mapping"
	case yaml.AliasNode:
		return "alias"
	default:
		return "unknown"
	}
}

// HasTriggerMatch 报告订阅是否配置了结构化触发条件。
func (s SubscriptionConfig) HasTriggerMatch() bool {
	return s.TriggerMatch != nil
}

// TriggerMatchMeWitnessWarnings 报告把 {me} 嵌在更长字符串里的条件。
//
// 这类条件仍然有效——正文真的写了「@真名」时（例如群里有人引用评审人）会命中——
// 但它拿不到平台的权威 @ 判定：那个判定只回答「这条消息 @ 了我」，因此只能顶替
// **整条恰好是 {me}** 的条件。而通知卡片（本功能的主要场景）正文通常不写账号真名，
// 于是这类条件会在生产上静默恒不命中，且没有任何报错。所以它是 warning 而不是
// error：配置照写的执行，但操作者应当知道自己写的是哪一种。
func TriggerMatchMeWitnessWarnings(path string, node *TriggerMatch) []ConfigWarning {
	if node == nil {
		return nil
	}
	var warnings []ConfigWarning
	if value := strings.TrimSpace(node.Contains); value != "" && value != TriggerMatchMeToken &&
		strings.Contains(value, TriggerMatchMeToken) {
		warnings = append(warnings, ConfigWarning{
			Path: path + ".contains",
			Message: fmt.Sprintf(
				"{me} 不是整条条件（%q）：只有整条恰好是 {me} 时才认平台的权威 @ 判定，带前缀的写法只在正文真的出现「@真名」时命中，通知卡片通常不写。要按「评审人是我」过滤，请单写一条 {me} 条件，再用 all 叠加其他条件",
				value),
		})
	}
	for i := range node.All {
		warnings = append(warnings, TriggerMatchMeWitnessWarnings(fmt.Sprintf("%s.all[%d]", path, i), &node.All[i])...)
	}
	for i := range node.Any {
		warnings = append(warnings, TriggerMatchMeWitnessWarnings(fmt.Sprintf("%s.any[%d]", path, i), &node.Any[i])...)
	}
	return warnings
}

// TriggerMatchConditionCount 返回结构化条件（叶子节点）总数，0 表示未配置。
// 供运行时预算与测试断言使用，不影响匹配结果。
func (s SubscriptionConfig) TriggerMatchConditionCount() int {
	return countTriggerMatchConditions(s.TriggerMatch)
}

func countTriggerMatchConditions(node *TriggerMatch) int {
	if node == nil {
		return 0
	}
	if isTriggerMatchGroup(node) {
		children := node.All
		if len(node.Any) > 0 {
			children = node.Any
		}
		total := 0
		for i := range children {
			total += countTriggerMatchConditions(&children[i])
		}
		return total
	}
	return 1
}

func isTriggerMatchGroup(node *TriggerMatch) bool {
	return node != nil && (node.All != nil || node.Any != nil)
}

// ValidateTriggerMatch 校验结构化触发条件树。返回 nil 表示可保存、可运行。
//
// 所有能在保存前判定的错误都在这里 fail-closed：空组合、空组、未知字段、
// 未知操作、非法取值、正则编译失败、{me} 用错位置、条件数/长度超出上限。
// 运行时的匹配器因此只需要处理「身份缺失」这一类真正动态的不可判定情况。
func ValidateTriggerMatch(node *TriggerMatch) error {
	if node == nil {
		return nil
	}
	count := 0
	return validateTriggerMatchNode(node, 0, "trigger_match", &count)
}

func validateTriggerMatchNode(node *TriggerMatch, groupDepth int, path string, count *int) error {
	if node == nil {
		return fmt.Errorf("%s: empty node", path)
	}
	if isTriggerMatchGroup(node) {
		return validateTriggerMatchGroup(node, groupDepth, path, count)
	}
	return validateTriggerMatchLeaf(node, path, count)
}

func validateTriggerMatchGroup(node *TriggerMatch, groupDepth int, path string, count *int) error {
	if node.All != nil && node.Any != nil {
		return fmt.Errorf("%s: all and any cannot be combined in one node; use nested groups", path)
	}
	children := node.All
	key := "all"
	if node.Any != nil {
		children = node.Any
		key = "any"
	}
	if len(children) == 0 {
		return fmt.Errorf("%s.%s: group must not be empty", path, key)
	}
	if groupDepth+1 > MaxTriggerMatchDepth {
		return fmt.Errorf("%s.%s: groups may nest at most %d levels deep", path, key, MaxTriggerMatchDepth)
	}
	if node.Field != "" || node.Contains != "" || node.Matches != "" || node.In != nil || node.NotIn != nil {
		return fmt.Errorf("%s.%s: a group cannot carry condition fields (field/contains/matches/in/not_in)", path, key)
	}
	for i := range children {
		childPath := fmt.Sprintf("%s.%s[%d]", path, key, i)
		if err := validateTriggerMatchNode(&children[i], groupDepth+1, childPath, count); err != nil {
			return err
		}
	}
	return nil
}

func validateTriggerMatchLeaf(node *TriggerMatch, path string, count *int) error {
	operators := 0
	if node.Contains != "" {
		operators++
	}
	if node.Matches != "" {
		operators++
	}
	if node.In != nil {
		operators++
	}
	if node.NotIn != nil {
		operators++
	}
	if operators == 0 {
		return fmt.Errorf("%s: condition needs exactly one of contains, matches, in, not_in", path)
	}
	if operators > 1 {
		return fmt.Errorf("%s: condition must use exactly one of contains, matches, in, not_in", path)
	}

	field := strings.TrimSpace(node.Field)
	if !ValidTriggerMatchField(field) {
		return fmt.Errorf("%s: unknown field %q (valid fields: %s)", path, node.Field, strings.Join(TriggerMatchFields(), ", "))
	}
	if field == "" {
		field = TriggerMatchFieldContent
	}

	switch {
	case node.Contains != "":
		value := strings.TrimSpace(node.Contains)
		if value == "" {
			return fmt.Errorf("%s.contains: value must not be blank", path)
		}
		if len(value) > MaxTriggerMatchValueBytes {
			return fmt.Errorf("%s.contains: value exceeds %d bytes", path, MaxTriggerMatchValueBytes)
		}
		if strings.Contains(value, TriggerMatchMeToken) && field != TriggerMatchFieldContent {
			return fmt.Errorf("%s.contains: %s is only supported on the content field (field=%s)", path, TriggerMatchMeToken, field)
		}
	case node.Matches != "":
		pattern := strings.TrimSpace(node.Matches)
		if pattern == "" {
			return fmt.Errorf("%s.matches: pattern must not be blank", path)
		}
		if len(pattern) > MaxTriggerMatchPatternBytes {
			return fmt.Errorf("%s.matches: pattern exceeds %d bytes", path, MaxTriggerMatchPatternBytes)
		}
		// {me} 只在 contains 上展开：正则里的 token 替换需要先转义再编译，
		// 语义与错误面都会变得含混，直接拒绝并要求拆成两个条件。
		//
		// 同时拒绝转义写法 `\{me\}`：它看起来像 token 但会被当成字面量正则，
		// 永远匹配不到展开后的 `@真名`——静默不触发正是本设计要消灭的失败模式
		// （确实要匹配字面量时用 `[{]me[}]` 或 `\x7bme\}`）。
		if strings.Contains(pattern, TriggerMatchMeToken) || strings.Contains(pattern, `\{me\}`) {
			return fmt.Errorf("%s.matches: %s is only supported by contains; combine `contains: %q` with a separate matches condition", path, TriggerMatchMeToken, TriggerMatchMeToken)
		}
		if _, err := regexp.Compile(pattern); err != nil {
			return fmt.Errorf("%s.matches: invalid regular expression: %w", path, err)
		}
	case node.In != nil:
		if err := validateTriggerMatchValues(node.In, path, "in", field); err != nil {
			return err
		}
	case node.NotIn != nil:
		if err := validateTriggerMatchValues(node.NotIn, path, "not_in", field); err != nil {
			return err
		}
	}

	*count++
	if *count > MaxTriggerMatchConditions {
		return fmt.Errorf("%s: at most %d conditions per subscription", path, MaxTriggerMatchConditions)
	}
	return nil
}

func validateTriggerMatchValues(values []string, path, key, field string) error {
	if len(values) == 0 {
		return fmt.Errorf("%s.%s: value list must not be empty", path, key)
	}
	if len(values) > MaxTriggerMatchSetValues {
		return fmt.Errorf("%s.%s: at most %d values", path, key, MaxTriggerMatchSetValues)
	}
	for i, raw := range values {
		value := strings.TrimSpace(raw)
		if value == "" {
			return fmt.Errorf("%s.%s[%d]: value must not be blank", path, key, i)
		}
		if len(value) > MaxTriggerMatchValueBytes {
			return fmt.Errorf("%s.%s[%d]: value exceeds %d bytes", path, key, i, MaxTriggerMatchValueBytes)
		}
		if strings.Contains(value, TriggerMatchMeToken) {
			return fmt.Errorf("%s.%s[%d]: %s is only supported by contains on the content field (field=%s)", path, key, i, TriggerMatchMeToken, field)
		}
	}
	return nil
}
