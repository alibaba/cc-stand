// Package checkpoint 是检查点：对 cc-stand 自身的管理操作、以及 CC 轮次的对外动作，
// 在生效前都到这里判定一次。
//
// 规则：
//   - 每个管理操作有一个名字（Operation），名字对应一条策略；接口层只报操作名和取证方法，
//     不自己判断调用方是谁。新增操作在这里登记，没登记的操作一律拒绝。
//   - 判定结果带着依据（哪条规则、为什么），拒绝时原样返回给调用方。
//   - 这个包只做判定，不认识 HTTP、不读配置、不碰状态库；事实由调用方通过 Facts 提供，
//     按需取（先便宜后贵）。
//   - 授权机制还没有：目前的策略只区分「本人」和「带全局管理身份的 Agent 轮次」，
//     和改造前各接口上的判断逐条一致；插件会在本机运行代码，另有两条更严的策略。
//     授权机制就绪后，在这里换策略，接口层不动。
package checkpoint

// Operation 是一个管理操作的名字。
type Operation string

// Policy 是一类操作的放行策略。
type Policy int

const (
	// OwnerOnly：只给本人。Agent 的请求（带轮次凭证或对话身份）一律拒绝；
	// 有 Agent 轮次在跑时，匿名请求要出示本机 owner 凭据或来自同源的控制台页面。
	OwnerOnly Policy = iota + 1
	// OwnerOrGlobalAgent：本人，或带全局管理身份的 Agent 轮次。
	// 普通 Agent 轮次在跑时，匿名请求要出示本机 owner 凭据或来自同源的控制台页面。
	OwnerOrGlobalAgent
	// OwnerVerified：只给本人，而且每次都要出示本机 owner 凭据或来自同源的控制台页面；
	// 没有 Agent 在跑时也不放行匿名请求。用于授权和运行插件。
	OwnerVerified
	// OwnerOrLocalCLI：和 OwnerVerified 一样，另外放行本机命令行的匿名请求（没有 Agent 在跑时）。
	// 用于引入外部代码：引入之后还要本人确认才会运行，命令行不配凭据也能用。
	OwnerOrLocalCLI
)

// 管理操作。名字是「对象.动作」。
const (
	// 对话输入与轮次控制：只给本人。
	OpConversationProactive  Operation = "conversation.proactive"          // 让某个对话的 Agent 主动处理一件事
	OpConversationDirectSend Operation = "conversation.direct_send"        // 以本人名义直接发一条消息
	OpHistoryOwnerRead       Operation = "conversation.history.owner_read" // 本人查看消息或联合回顾
	OpConversationSync       Operation = "conversation.messages.sync"      // 手动同步对话消息
	OpRoundSteer             Operation = "round.steer"                     // 把排队的输入转成对当前轮次的引导
	OpRoundInstruction       Operation = "round.instruction"               // 对轮次追加引导
	OpRoundReply             Operation = "round.reply"                     // 本人直接回复
	OpStandChatSay           Operation = "stand.chat.say"                  // 对 Stand 说一句话
	OpStandChatNewSession    Operation = "stand.chat.new_session"          // 给 Stand 的对话新开会话
	OpExecutionSessionCreate Operation = "execution_session.create"        // 新建执行会话
	OpExecutionSessionSend   Operation = "execution_session.command"       // 向执行会话下指令
	OpContinuationManage     Operation = "continuation.manage"             // 本人查看接力记录或取消等待
	OpMissionRecordsManage   Operation = "mission.records.manage"          // 管理事项记录

	// 授权和运行插件：只给本人，每次都要证明。
	OpPluginInstall       Operation = "plugin.install"        // 安装插件并授权
	OpPluginWrite         Operation = "plugin.write"          // 改插件的启停、权限与白名单，重新确认
	OpPluginDelete        Operation = "plugin.delete"         // 卸载插件
	OpPluginTodoWrite     Operation = "plugin.todo.write"     // 建待办、改待办完成状态
	OpPluginCalendarWrite Operation = "plugin.calendar.write" // 建、改、删日程
	OpPluginActionRun     Operation = "plugin.action.run"     // 不在 CC 轮次里执行插件动作
	OpPluginActionApprove Operation = "plugin.action.approve" // 批准或拒绝待你处理里的插件对外写入动作
	OpPluginSourceWrite   Operation = "plugin.source.write"   // 修改社区插件索引源地址

	// 引入外部代码：只给本人，本机命令行可以匿名。
	OpPluginImport Operation = "plugin.import" // 从 GitHub 仓库或本机目录导入、更新插件

	// 配置与规则：本人，或带全局管理身份的 Agent 轮次。
	OpConfigWrite               Operation = "config.write"
	OpGlobalSettingsWrite       Operation = "settings.global.write"
	OpConversationCreate        Operation = "conversation.create"
	OpConversationWrite         Operation = "conversation.write"
	OpConversationDelete        Operation = "conversation.delete"
	OpConversationFork          Operation = "conversation.fork"
	OpConversationPromptProfile Operation = "conversation.prompt_profile.write"
	OpConversationDismissAll    Operation = "conversation.dismiss_all"
	OpScheduleCreate            Operation = "schedule.create"
	OpScheduleWrite             Operation = "schedule.write"
	OpRoundControl              Operation = "round.control" // 批准、拒绝、对账、重跑、中断等对轮次的处置
	OpCCWrite                   Operation = "cc.write"
	OpCCDelete                  Operation = "cc.delete"
	OpCCDefaultsWrite           Operation = "cc.defaults.write"
	OpStandWrite                Operation = "stand.write"
	OpTreeFileWrite             Operation = "tree.file.write"
	OpTreeNodeCreate            Operation = "tree.node.create"
	OpTreeMove                  Operation = "tree.move"
	OpTreeRename                Operation = "tree.rename"
)

var policies = map[Operation]Policy{
	OpConversationProactive:  OwnerOnly,
	OpConversationDirectSend: OwnerOnly,
	OpConversationSync:       OwnerOnly,
	OpHistoryOwnerRead:       OwnerOnly,
	OpRoundSteer:             OwnerOnly,
	OpRoundInstruction:       OwnerOnly,
	OpRoundReply:             OwnerOnly,
	OpStandChatSay:           OwnerOnly,
	OpStandChatNewSession:    OwnerOnly,
	OpExecutionSessionCreate: OwnerOnly,
	OpExecutionSessionSend:   OwnerOnly,
	OpContinuationManage:     OwnerOnly,
	OpMissionRecordsManage:   OwnerOnly,

	OpPluginInstall:       OwnerVerified,
	OpPluginWrite:         OwnerVerified,
	OpPluginDelete:        OwnerVerified,
	OpPluginTodoWrite:     OwnerVerified,
	OpPluginCalendarWrite: OwnerVerified,
	OpPluginActionRun:     OwnerVerified,
	OpPluginActionApprove: OwnerVerified,
	OpPluginSourceWrite:   OwnerVerified,

	OpPluginImport: OwnerOrLocalCLI,

	OpConfigWrite:               OwnerOrGlobalAgent,
	OpGlobalSettingsWrite:       OwnerOrGlobalAgent,
	OpConversationCreate:        OwnerOrGlobalAgent,
	OpConversationWrite:         OwnerOrGlobalAgent,
	OpConversationDelete:        OwnerOrGlobalAgent,
	OpConversationFork:          OwnerOrGlobalAgent,
	OpConversationPromptProfile: OwnerOrGlobalAgent,
	OpConversationDismissAll:    OwnerOrGlobalAgent,
	OpScheduleCreate:            OwnerOrGlobalAgent,
	OpScheduleWrite:             OwnerOrGlobalAgent,
	OpRoundControl:              OwnerOrGlobalAgent,
	OpCCWrite:                   OwnerOrGlobalAgent,
	OpCCDelete:                  OwnerOrGlobalAgent,
	OpCCDefaultsWrite:           OwnerOrGlobalAgent,
	OpStandWrite:                OwnerOrGlobalAgent,
	OpTreeFileWrite:             OwnerOrGlobalAgent,
	OpTreeNodeCreate:            OwnerOrGlobalAgent,
	OpTreeMove:                  OwnerOrGlobalAgent,
	OpTreeRename:                OwnerOrGlobalAgent,
}

// PolicyOf 返回一个操作登记的策略。
func PolicyOf(op Operation) (Policy, bool) {
	p, ok := policies[op]
	return p, ok
}

// Operations 列出全部登记过的操作，供文档和测试核对。
func Operations() []Operation {
	out := make([]Operation, 0, len(policies))
	for op := range policies {
		out = append(out, op)
	}
	return out
}

// Facts 是判定要用到的事实，由调用方按需提供。每个方法只在判定走到它时才调用。
type Facts interface {
	// TurnCapability 报告请求是否带着 Agent 轮次的凭证。
	TurnCapability() bool
	// AgentIdentity 报告请求是否自称来自某个对话的 Agent（带对话身份头）。
	AgentIdentity() bool
	// AnyAgentTurnActive / StandardAgentTurnActive：此刻有没有 Agent 轮次、有没有不带全局管理身份的 Agent 轮次在跑。
	AnyAgentTurnActive() bool
	StandardAgentTurnActive() bool
	// OwnerCredential：请求出示了有效的本机 owner 凭据。
	OwnerCredential() bool
	// SameOriginConsole：请求来自同源的控制台页面。
	SameOriginConsole() bool
	// LocalCaller：请求从运行 cc-stand 的电脑发起，并且不是别的网页发来的。
	LocalCaller() bool
	// TurnVerified：请求带的轮次凭证对得上一个正在跑的轮次。
	TurnVerified() bool
	// TurnGlobalAuthority：那个轮次带全局管理身份。
	TurnGlobalAuthority() bool
}

// Decision 是一次判定的结果。
type Decision struct {
	Allowed bool
	// Rule 是做出判定的那条规则的名字；Reason 是给调用方看的说明（拒绝时原样返回）。
	Rule   string
	Reason string
}

func allow(rule string) Decision { return Decision{Allowed: true, Rule: rule} }

func deny(rule, reason string) Decision { return Decision{Rule: rule, Reason: reason} }

// Check 判定一个管理操作能不能做。
func Check(op Operation, facts Facts) Decision {
	policy, ok := policies[op]
	if !ok {
		return deny("unregistered-operation", "operation "+string(op)+" is not registered at the checkpoint")
	}
	return CheckPolicy(policy, facts)
}

// CheckPolicy 按一条策略判定。
func CheckPolicy(policy Policy, facts Facts) Decision {
	switch policy {
	case OwnerOnly:
		return checkOwnerOnly(facts)
	case OwnerOrGlobalAgent:
		return checkOwnerOrGlobalAgent(facts)
	case OwnerVerified:
		return checkOwnerVerified(facts)
	case OwnerOrLocalCLI:
		return checkOwnerOrLocalCLI(facts)
	}
	return deny("unknown-policy", "unknown checkpoint policy")
}

// checkOwnerVerified 不看有没有 Agent 在跑：匿名请求可能来自别的网页、同一网络的其他设备，
// 或者轮次已经结束的 Agent 进程，而放行一次就足以让插件的程序在本机运行。
// 和 OwnerOnly 一样挡不住刻意冒充控制台的本机进程，那需要操作系统级的隔离。
func checkOwnerVerified(facts Facts) Decision {
	if facts.TurnCapability() || facts.AgentIdentity() {
		return deny("owner-verified/agent-caller", "此操作只能由本人在 cc-stand 控制台进行")
	}
	if facts.OwnerCredential() {
		return allow("owner-verified/owner-credential")
	}
	if facts.SameOriginConsole() {
		return allow("owner-verified/same-origin-console")
	}
	return deny("owner-verified/anonymous", "此操作只能由本人在 cc-stand 控制台进行；命令行需要设置本机 owner 凭据")
}

// checkOwnerOrLocalCLI 不看控制台是从哪台设备打开的：cc-stand 常部署在另一台机器或云端，本人就是从远程操作。
func checkOwnerOrLocalCLI(facts Facts) Decision {
	if facts.TurnCapability() || facts.AgentIdentity() || facts.AnyAgentTurnActive() || !facts.LocalCaller() {
		return checkOwnerVerified(facts)
	}
	return allow("owner-or-local-cli/local-caller")
}

// Conversation input belongs to the owner control plane. Global Agents retain
// management authority, but communicate with other Agents through subs message.
// Checking every active Proxy also prevents a global Turn from becoming an
// anonymous manual request merely by omitting its identity headers.
func checkOwnerOnly(facts Facts) Decision {
	if facts.TurnCapability() || facts.AgentIdentity() {
		return deny("owner-only/agent-caller", "此入口仅供本人操作；Agent 跨订阅沟通请使用 subs message")
	}
	if !facts.AnyAgentTurnActive() {
		return allow("owner-only/no-active-agent")
	}
	if facts.OwnerCredential() {
		return allow("owner-only/owner-credential")
	}
	if facts.SameOriginConsole() {
		return allow("owner-only/same-origin-console")
	}
	return deny("owner-only/anonymous-while-agent-active", "活动 Agent 期间需要本人控制权限；Agent 跨订阅沟通请使用 subs message")
}

// The trusted manual control plane is preserved while ensuring an active
// standard Proxy cannot become anonymous merely by omitting its Turn headers.
// Legacy global Proxy Turns retain their established cross-subscription
// authority.
//
// This is a harness boundary, not isolation from a malicious same-UID process:
// a process that can deliberately impersonate the browser or steal owner
// authority still requires an OS sandbox/independent user boundary.
func checkOwnerOrGlobalAgent(facts Facts) Decision {
	if !facts.TurnCapability() {
		if facts.AgentIdentity() {
			return deny("owner-or-global/identity-without-capability", "active Proxy Turn authority required")
		}
		if !facts.StandardAgentTurnActive() {
			return allow("owner-or-global/no-active-standard-agent")
		}
		if facts.OwnerCredential() {
			return allow("owner-or-global/owner-credential")
		}
		if facts.SameOriginConsole() {
			return allow("owner-or-global/same-origin-console")
		}
		return deny("owner-or-global/anonymous-while-agent-active", "manual control authority required while a standard Proxy Turn is active")
	}
	if !facts.TurnVerified() {
		return deny("owner-or-global/unverified-turn", "active Proxy Turn authority required")
	}
	if !facts.TurnGlobalAuthority() {
		return deny("owner-or-global/standard-agent", "ordinary subscription proxy cannot use proactive; use subs message")
	}
	return allow("owner-or-global/global-agent-turn")
}

// ActionAllowed 判断一条 CC 的边界是否允许某个对外动作。
// allowed 为 nil 表示没有写边界、全部允许；空列表表示只整理信息、不对外做任何动作。
func ActionAllowed(allowed []string, action string) bool {
	if allowed == nil {
		return true
	}
	for _, a := range allowed {
		if a == action {
			return true
		}
	}
	return false
}
