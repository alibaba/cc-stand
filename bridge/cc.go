package bridge

import (
	"errors"
	"fmt"
	"strings"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/dingconfig"
)

// CC 是事件订阅：某个来源发生某件事时，交给某个 Stand 处理。
// 一条 CC = 来源 + 什么时候 + 交给谁（Stand 和它底下的工作子目录）+ 提示词 + 边界。
// 对话消息和定时规则可属于同一订阅，按 source.kind 分别匹配和计时。
//
// 每个对话始终有一条 Takeover 为 true 的接管 CC（见 cc_ensure.go），对话的消息整体由它交给的
// Stand 处理；「交给别的 Stand」就是改这条 CC 的 stand_id。其他 CC 叠加在上面。

const (
	CCSourceConversation = "conversation"
	CCSourceTimer        = "timer"
	CCSourceScript       = "script"
	// CCSourcePlugin：插件触发器来源，Ref 形如 "<plugin_id>:<trigger_id>"。
	CCSourcePlugin = "plugin"
	// CCSourceDoc：知识库文档变化来源，Ref 为单篇文档相对 workspace 的路径。
	CCSourceDoc = "document"
	// CCSourceChat：本人在控制台里直接和一个 Stand 说话（见 stand_chat.go）。每个 Stand 一条，系统建，
	// Ref 是 Stand 的 id；不是用户管理的 CC，不进 CC 列表和 Stand 的 CC 计数，也不能经 /api/cc 改或删。
	CCSourceChat = "chat"

	CCStateActive = "active"
	CCStatePaused = "paused"

	CCCreatedByUser   = "user"
	CCCreatedBySystem = "system" // 系统为对话补的接管 CC、Stand 对话的 CC
)

type CCRule struct {
	ScriptRun *scriptRun  `yaml:"-" json:"script_run,omitempty"`
	ID        string      `yaml:"id" json:"id"`
	StandID   string      `yaml:"stand_id" json:"stand_id"`
	Folder    string      `yaml:"folder" json:"folder"` // Stand 底下的工作子目录；同一类 CC 指向同一个
	Takeover  bool        `yaml:"takeover,omitempty" json:"takeover,omitempty"`
	State     string      `yaml:"state" json:"state"`
	Source    CCSource    `yaml:"source" json:"source"`
	When      CCWhen      `yaml:"when,omitempty" json:"when,omitempty"`
	Prompt    string      `yaml:"prompt,omitempty" json:"prompt,omitempty"`
	Boundary  *CCBoundary `yaml:"boundary,omitempty" json:"boundary,omitempty"`

	CreatedBy string `yaml:"created_by,omitempty" json:"created_by,omitempty"` // user / system / stand:<id>
	CreatedAt int64  `yaml:"created_at,omitempty" json:"created_at,omitempty"`
	UpdatedAt int64  `yaml:"updated_at,omitempty" json:"updated_at,omitempty"`
}

func (c CCRule) scheduled() bool {
	return c.Source.Kind == CCSourceTimer || c.Source.Kind == CCSourceScript
}

type CCSource struct {
	Kind string `yaml:"kind" json:"kind"`
	Ref  string `yaml:"ref" json:"ref"` // conversation、timer、script：订阅 id；chat：Stand 的 id
}

// CCWhen 按 Source.Kind 解释；对话来源沿用现有订阅的消息触发字段。
// 形状定义在 dingconfig：新对话的默认规则（config.yaml）和 CC 共用它。
type CCWhen = dingconfig.CCWhen

type CCBoundary struct {
	// nil：全部允许；空列表：只整理信息，不对外做任何动作。
	// 不能 omitempty：空列表和 nil 意思相反，存库再读回来必须分得开。
	AllowedActions []string `yaml:"allowed_actions" json:"allowed_actions"`
	// 空：请求批准。发送策略只在 CC 上。
	SendPolicy string `yaml:"send_policy,omitempty" json:"send_policy,omitempty"`
}

// EffectiveSendPolicy 是这条 CC 外发时要用的发送策略，不写就是请求批准。
// Stand 对话一律请求批准：对话里说的话不会自己发出去。
func (c CCRule) EffectiveSendPolicy() string {
	if c.Source.Kind == CCSourceChat || c.Boundary == nil || c.Boundary.SendPolicy == "" {
		return dingconfig.SendPolicyApproval
	}
	return c.Boundary.SendPolicy
}

// allows 判断这条 CC 是否允许某个对外动作；没写 allowed_actions 就是全部允许。
func (c CCRule) allows(a ActionType) bool {
	if c.Boundary == nil {
		return true
	}
	return checkpoint.ActionAllowed(c.Boundary.AllowedActions, string(a))
}

var ccActionTypes = map[ActionType]bool{
	ActionTypeReply: true, ActionTypeReact: true, ActionTypeReactText: true, ActionTypeUnreact: true,
	ActionTypeTodoCreate: true, ActionTypeTodoUpdate: true, ActionTypeTodoDone: true,
	ActionTypeRecall: true, ActionTypeAttachment: true,
}

// ErrCCInvalid 标记校验失败，接口据此返回 400。
var ErrCCInvalid = errors.New("invalid cc")

func ccInvalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrCCInvalid, fmt.Sprintf(format, args...))
}

// normalizeCC 补默认值并做与外部无关的校验；来源是否存在、Stand 是否存在由调用方检查。
func normalizeCC(c *CCRule) error {
	c.ID = strings.TrimSpace(c.ID)
	c.StandID = strings.TrimSpace(c.StandID)
	c.Folder = strings.TrimSpace(c.Folder)
	if strings.HasPrefix(c.Folder, "/") {
		return ccInvalid("folder must be a relative path")
	}
	c.Folder = strings.TrimRight(c.Folder, "/")
	if c.ID == "" {
		return ccInvalid("id is required")
	}
	if c.StandID == "" {
		return ccInvalid("stand_id is required")
	}
	if c.Folder == "" {
		return ccInvalid("folder is required")
	}
	if err := validateRelativeFolder(c.Folder); err != nil {
		return err
	}
	if c.State == "" {
		c.State = CCStateActive
	}
	if c.State != CCStateActive && c.State != CCStatePaused {
		return ccInvalid("state must be %q or %q", CCStateActive, CCStatePaused)
	}
	if c.Source.Kind != CCSourceConversation && c.Source.Kind != CCSourcePlugin && c.Source.Kind != CCSourceDoc && !c.scheduled() {
		return ccInvalid("source.kind %q is not supported yet", c.Source.Kind)
	}
	if c.Source.Kind != CCSourceConversation && c.When.Semantic != nil {
		return ccInvalid("语义匹配仅适用于对话 CC")
	}
	if (c.Source.Kind == CCSourcePlugin || c.Source.Kind == CCSourceDoc) && c.Takeover {
		return ccInvalid("%s cc cannot be takeover", c.Source.Kind)
	}
	c.Source.Ref = strings.TrimSpace(c.Source.Ref)
	if c.Source.Ref == "" {
		return ccInvalid("source.ref is required")
	}
	if c.Source.Kind != CCSourceScript && c.ScriptRun != nil {
		return ccInvalid("脚本运行记录仅适用于脚本 CC")
	}
	if c.scheduled() {
		if err := validateTimerCC(*c); err != nil {
			return err
		}
	} else if err := validateCCWhen(c.When); err != nil {
		return err
	}
	if c.Boundary != nil {
		if err := validateCCBoundary(c.Boundary.AllowedActions, c.Boundary.SendPolicy); err != nil {
			return err
		}
	}
	if c.CreatedBy == "" {
		c.CreatedBy = CCCreatedByUser
	}
	return nil
}

// validateCCWhen / validateCCBoundary 校验触发条件和边界；CC 和新对话的默认规则用同一套。
func validateCCWhen(when CCWhen) error {
	if when.Script != nil {
		return ccInvalid("when.script 仅适用于脚本 CC")
	}
	if when.Schedule != nil {
		return ccInvalid("when.schedule 仅适用于定时 CC")
	}
	if err := when.ValidateSemantic(); err != nil {
		return ccInvalid("%v", err)
	}
	switch when.TriggerScope {
	case "", dingconfig.TriggerScopeAll, dingconfig.TriggerScopeOthers, dingconfig.TriggerScopeMe, dingconfig.TriggerScopeNone:
	default:
		return ccInvalid("when.trigger_scope %q is invalid", when.TriggerScope)
	}
	if when.TriggerMatch != nil {
		if err := dingconfig.ValidateTriggerMatch(when.TriggerMatch); err != nil {
			return ccInvalid("when.trigger_match: %v", err)
		}
	}
	return nil
}

func validateCCBoundary(allowedActions []string, sendPolicy string) error {
	switch sendPolicy {
	case "", dingconfig.SendPolicyApproval, dingconfig.SendPolicyAuto, dingconfig.SendPolicyAlways:
	default:
		return ccInvalid("boundary.send_policy %q is invalid", sendPolicy)
	}
	for _, a := range allowedActions {
		if !ccActionTypes[ActionType(a)] && !isValidPluginCCAction(a) {
			return ccInvalid("boundary.allowed_actions has unknown action %q", a)
		}
	}
	return nil
}

func isValidPluginCCAction(action string) bool {
	if !strings.HasPrefix(action, "plugin:") {
		return false
	}
	parts := strings.Split(action, ":")
	if len(parts) != 3 {
		return false
	}
	return pluginIDPattern.MatchString(parts[1]) && pluginSubIDPattern.MatchString(parts[2])
}

func validateRelativeFolder(folder string) error {
	if strings.HasPrefix(folder, "/") || strings.Contains(folder, "\\") {
		return ccInvalid("folder must be a relative path")
	}
	for _, part := range strings.Split(folder, "/") {
		if part == "" || part == "." || part == ".." || strings.HasPrefix(part, ".stand") {
			return ccInvalid("folder %q is not allowed", folder)
		}
	}
	return nil
}

// CCFilter 列 CC 时的筛选条件，空字段不筛。
// SourceKind 为空时不含 Stand 对话的内部 CC；要列它们得明确写 CCSourceChat。
type CCFilter struct {
	SourceKind string
	SourceRef  string
	StandID    string
	Takeover   *bool
}
