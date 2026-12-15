package bridge

import (
	"log/slog"
	"regexp"
	"strings"
	"sync"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

// 结构化触发条件（trigger_match）在进 Proxy（LLM）之前的廉价过滤：只用已摄取
// 消息的内存字段，不做网络、DWS、磁盘或模型调用，也不改变消息入库、去重和
// cursor 语义——和 trigger_keywords 一样，它只决定哪条消息唤醒 Agent。
//
// 设计与失败模式见 docs/trigger-matcher-design.md。
const maxTriggerRegexCacheEntries = 256

// matchesTrigger 合并订阅的全部触发条件，供 enqueueMessage 一次判定：
//
//	触发 = （trigger_keywords 命中，若有）AND （trigger_match 为真，若配置）
//
// platformVerifiedMention 必须是 DWS 给出的**原始**权威 @ 判定，而不是调用点自己
// 合取出来的 verifiedMe（即 verifiedMention && subscriptionHasMeKeyword）。合取在
// 本函数内部完成，因为两个分支对它的要求不同：
//
//   - 关键词分支：只有触发词列表里确实写了 {me} 时，权威 @ 才顶替正文里的 @真名；
//   - trigger_match 分支：条件的见证只要求条件本身是 {me}，与 trigger_keywords
//     是否配置无关（一个只配 trigger_match 的订阅没有任何触发词可言）。
//
// 调用点先合取会让「只配 trigger_match」的订阅永远等不到见证：正文不含 @真名的
// 卡片消息恒不命中。别把 verifiedMe 传进来。这一条由
// TestTriggerMatchMeOnlySubscriptionReachesTheWitnessBranch 经 worker 门禁钉住
// （2026-09-25 复核提出的缺陷，当时调用点传的正是 verifiedMe）。
//
// 只配 trigger_keywords 的订阅行为逐字不变：关键词那一段仍是旧表达式（含
// verifiedMention 对含 {me} 的触发词列表的短路）。
func (e *Engine) matchesTrigger(sub dingconfig.SubscriptionConfig, msg platformapi.Message, platformVerifiedMention bool) bool {
	if sub.HasTriggerKeywords() && !(platformVerifiedMention && subscriptionHasMeKeyword(sub)) && !e.matchesTriggerKeyword(sub, msg) {
		return false
	}
	if sub.TriggerMatch == nil {
		return true
	}
	matched, reason := e.evaluateTriggerNode(*sub.TriggerMatch, msg, platformVerifiedMention)
	if reason != "" {
		// 无法判定的条件按「不命中」处理，但绝不静默：身份缺失、正则编译失败、
		// 未经过 Validate 的节点都必须留下证据，否则订阅会看起来「莫名其妙不触发」。
		// 只记消息与订阅标识，不记消息正文。
		slog.Warn("trigger_match condition could not be evaluated; treated as not matching",
			"subscription", sub.ID,
			"message_id", msg.ID,
			"reason", reason,
		)
	}
	return matched
}

// evaluateTriggerNode 返回 (是否命中, 不可判定原因)。原因非空表示至少有一个
// 条件无法判定；此时命中与否仍按 fail-closed 给出确定结果。
func (e *Engine) evaluateTriggerNode(node dingconfig.TriggerMatch, msg platformapi.Message, verifiedMention bool) (bool, string) {
	if len(node.All) > 0 {
		reason := ""
		for i := range node.All {
			matched, childReason := e.evaluateTriggerNode(node.All[i], msg, verifiedMention)
			if !matched {
				// 与节点已确定为假，**其他**条件的不可判定不再影响结论；但这一条自己
				// 为什么判不出来必须带回去。丢掉它等于让 all 组里的 {me} 缺身份变成
				// 静默不触发且零日志——正是本文件开头承诺要消灭的失败模式，只是换了
				// 一层。Any 分支本来就是这么做的，两条分支的口径必须一致。
				return false, childReason
			}
			if reason == "" {
				reason = childReason
			}
		}
		return true, reason
	}
	if len(node.Any) > 0 {
		reason := ""
		for i := range node.Any {
			matched, childReason := e.evaluateTriggerNode(node.Any[i], msg, verifiedMention)
			if matched {
				return true, ""
			}
			if reason == "" {
				reason = childReason
			}
		}
		return false, reason
	}
	return e.evaluateTriggerCondition(node, msg, verifiedMention)
}

func (e *Engine) evaluateTriggerCondition(node dingconfig.TriggerMatch, msg platformapi.Message, verifiedMention bool) (bool, string) {
	value, known := triggerMatchFieldValue(msg, node.Field)
	if !known {
		return false, "unknown field " + node.Field
	}

	switch {
	case node.Contains != "":
		needle := strings.TrimSpace(node.Contains)
		if strings.Contains(needle, dingconfig.TriggerMatchMeToken) {
			// DWS 的权威 @ 信号是 {me} 条件本身的见证（卡片等正文不含 @占位的形式），
			// 等价于触发词列表里 {me} 的既有短路；只有整条条件就是 token 时才成立，
			// 否则「评审人：{me}」在正文没有该前缀时会被 DWS 信号错误放宽。
			if verifiedMention && needle == dingconfig.TriggerMatchMeToken {
				return true, ""
			}
			expanded, ok := e.expandMeTokenForMatch(msg)
			if !ok {
				return false, "no self identity for " + dingconfig.TriggerMatchMeToken
			}
			needle = strings.ReplaceAll(needle, dingconfig.TriggerMatchMeToken, expanded)
		}
		return strings.Contains(strings.ToLower(value), strings.ToLower(needle)), ""
	case node.Matches != "":
		pattern := strings.TrimSpace(node.Matches)
		compiled, ok := e.compileTriggerRegex(pattern)
		if !ok {
			return false, "invalid regular expression"
		}
		return compiled.MatchString(value), ""
	case node.In != nil:
		for _, candidate := range node.In {
			if triggerMatchSetEqual(value, candidate) {
				return true, ""
			}
		}
		return false, ""
	case node.NotIn != nil:
		for _, candidate := range node.NotIn {
			if triggerMatchSetEqual(value, candidate) {
				return false, ""
			}
		}
		// 黑名单语义：空字段值不在名单里，因此不拦（要拦住身份未知的消息请用 in 白名单）。
		return true, ""
	default:
		// Validate 拒绝空节点；这里兜住未经校验的配置，而不是把空条件当成全命中。
		return false, "empty condition"
	}
}

// triggerMatchFieldValue 读取节点 field 对应的消息字段。第二个返回值为 false
// 表示字段未知（只可能来自未经 Validate 的配置）。
func triggerMatchFieldValue(msg platformapi.Message, field string) (string, bool) {
	switch strings.TrimSpace(field) {
	case "", dingconfig.TriggerMatchFieldContent:
		return msg.Content, true
	case dingconfig.TriggerMatchFieldSender:
		return msg.Sender, true
	case dingconfig.TriggerMatchFieldSenderUserID:
		return msg.SenderUserID, true
	case dingconfig.TriggerMatchFieldSenderOpenID:
		return msg.SenderOpenID, true
	case dingconfig.TriggerMatchFieldConversationID:
		return msg.ConversationID, true
	case dingconfig.TriggerMatchFieldOpenMessageID:
		return msg.OpenMessageID, true
	case dingconfig.TriggerMatchFieldPlatform:
		return msg.Platform, true
	case dingconfig.TriggerMatchFieldProfile:
		return msg.Profile, true
	default:
		return "", false
	}
}

// expandMeTokenForMatch 复刻 matchesTriggerKeyword 的身份展开：使用消息所属
// profile 的账号真名（外部组织的群用该组织的身份）。身份缺失时返回 false，
// 调用方按不可判定处理。
func (e *Engine) expandMeTokenForMatch(msg platformapi.Message) (string, bool) {
	selfInfo := e.selfInfoForPlatform(msg.Platform, msg.Profile)
	if selfInfo == nil || strings.TrimSpace(selfInfo.Name) == "" {
		return "", false
	}
	return "@" + selfInfo.Name, true
}

// triggerMatchSetEqual 是 in / not_in 的比较：两端去空白，不分大小写。
func triggerMatchSetEqual(value, candidate string) bool {
	return strings.EqualFold(strings.TrimSpace(value), strings.TrimSpace(candidate))
}

// triggerRegexCache 缓存已编译的 RE2 程序。正则只在配置里出现一次，但每个
// 命中消息都会走到这里；逐条编译会白烧 CPU，也是「廉价过滤」承诺里最容易被
// 破坏的一环。缓存按 pattern 字符串索引，超过上限整体重置——它只需要防手滑，
// 不需要 LRU 命中率。
type triggerRegexCache struct {
	mu      sync.Mutex
	entries map[string]*regexp.Regexp
}

func (c *triggerRegexCache) compile(pattern string) (*regexp.Regexp, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if compiled, ok := c.entries[pattern]; ok {
		return compiled, true
	}
	compiled, err := regexp.Compile(pattern)
	if err != nil {
		return nil, false
	}
	if len(c.entries) >= maxTriggerRegexCacheEntries {
		c.entries = nil
	}
	if c.entries == nil {
		c.entries = make(map[string]*regexp.Regexp, 8)
	}
	c.entries[pattern] = compiled
	return compiled, true
}

func (e *Engine) compileTriggerRegex(pattern string) (*regexp.Regexp, bool) {
	return e.triggerRegexes.compile(pattern)
}
