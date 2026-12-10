package dingconfig

import "github.com/alibaba/cc-stand/platform/dingtalkdws"

const ReactionEmojiRandom = "random"

const (
	ReactionScopeTriggered = "triggered"
	ReactionScopeMentions  = "mentions"
)

func DefaultDingTalkEmojiNames() []string         { return dingtalkdws.DefaultEmojiNames() }
func IsDefaultDingTalkEmojiName(name string) bool { return dingtalkdws.IsDefaultEmojiName(name) }

func IsReactionEmojiSetting(name string) bool {
	return name == "" || name == ReactionEmojiRandom || IsDefaultDingTalkEmojiName(name)
}

func IsReactionScopeSetting(scope string) bool {
	return scope == "" || scope == ReactionScopeTriggered || scope == ReactionScopeMentions
}
