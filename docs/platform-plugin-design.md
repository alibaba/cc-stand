# Agent 与平台插件边界

## 背景与范围

cc-stand 是面向个人工作消息流的多 Agent、多消息平台的个人数字替身工作台。

Agent 与消息平台是两条独立的扩展方向，个人上下文、任务处理、审批和发送策略由同一工作台组织。
默认平台仍为钉钉 DWS，另可显式配置 Slack、飞书（Lark）和 Gmail。合成平台用于验证共同业务路径。
这项产品决定替代旧文档中“只允许钉钉平台”的限制，不恢复旧产品 Engine 或 TOML 配置。

## 选择与取舍

采用编译进程序的 Go 包注册。Agent 与 Platform 使用各自有类型的注册表，登记显示名、
工厂和静态契约。注册不得执行外部 I/O；重复名称和未知类型明确失败；目录稳定排序。
类型与配置实例分离，工厂不在注册表锁内调用。注册表可以独立创建和注入测试。
不引入动态 Go plugin、任意命令 Execute 接口或进程插件管理器。

平台基本契约为读取权威消息与投递已经获准的内容。身份、回执、表情、撤回、附件、
待办、目录和富媒体按实际能力实现窄接口。DWS 的 profile 级发现保持原有优化，其他平台
可仅读取订阅会话。桥接层不能要求新平台伪造 DWS 命令或空实现。

## 状态归属与不变量

- bridge 拥有配置事务、游标、Seen、消息归档、Agent 会话、审批和 Action Plan attempt。
- 平台拥有 CLI/HTTP 参数、响应解码、账号规范化、协议错误与外部投递证据。
- 读取页先持久化，再推进已证明完整的 coverage；发现线索与权威会话 coverage 独立。
  不以最新消息时间推定完整区间，不在 Adapter 内写 bridge 状态。
- 身份键包含平台实例与规范账号。会话键再包含会话身份。缺少平台的历史身份仅映射到
  既有默认 DWS 实例，不能复制到其他实例。`dingtalkdws` 实例名保留给 DWS，不能绑定
  其他类型；自定义名称的 DWS 实例也使用适配器的主组织归一规则。订阅 ID 与已有 YAML/JSON 字段保持兼容。
- 发送意图、固定目标与幂等键在外部写入前持久化。结果区分拒绝、接受、确认、未知。
  未明确完成的结果不能视作成功；非幂等平台不能因超时自动重放。
- 整组能力预检在首次写入前完成。受平台限制的表情通过 `ReactionPreparer` 校验，
  `ReactionCatalog` 为随机反应和控制台提供本平台的名称。通用 Action Plan 只校验结构与引用。
- 平台把可选写入错误转换为 `MutationOutcome`；明确拒绝可失败，未证明结果默认 unknown。
  `RetryHistory` 只提供脱敏审计，bridge 不解释 DWS 错误枚举、撤回错误文案或表情编码。
- Execution 只交回结果，仍不能直接发送平台消息。
- 配置替换先验证并创建候选实例，失败保留旧配置。Adapter 构造纯本地；外部资源在
  有 context 的操作内使用并关闭，不能在配置锁内进行网络、登录或长时间 teardown。
- DWS 认证诊断保持只读；登录、授权由明确操作触发。token、原始 auth 和消息 payload
  不进入日志或公共错误。

## Slack、飞书与 Gmail

`cmd/cc-stand/platforms_official.go` 在编译期引入三个工厂，按[实例配置](user-guide/plugins.md)创建独立适配器。
原有平台的必选契约和 DWS 默认值不变。新适配器复用 `platform.Transport`，目录、卡片、历史、附件和
变更读取等能力按接口探测。连接器负责平台请求、身份核对和结果证据，bridge 保留游标、审批和发送决策。
账号不匹配、授权失效或读取不完整时，不能把缺失数据当作已处理的空页，也不能把未确认的发送当作失败重发。

- Slack 使用 Web API，可选 CLI 和 Socket Mode。Socket Mode 的 `Listen` 由调用方显式启动和取消，注册工厂不会订阅实时事件。
- 飞书通过 `lark-cli` 调用，按实例选择配置目录和账号。官方 CLI 管理授权，卡片、附件和审批操作仍受平台权限限制。
- Gmail 以邮件线程为会话，支持 Gmail API 或 IMAP/SMTP 应用专用密码。每个邮箱独占授权目录，HTML、CSS 和引用处理在适配器内完成。

[连接器插件协议 v1](CONNECTOR_PLUGIN_PROTOCOL.md) 另提供进程内注册和 stdio 两种传输。
原生工厂无需启动 RPC 进程，协议也不替代 bridge 的发送编排。工厂、模拟服务和崩溃用例验证本地契约。
启用真实写入前，还需在获授权的账号上逐平台验证身份、审批、回执和未知结果恢复。

## DWS 应用身份默认值

DWS adapter、Unix 在线安装器、内置二进制 wrapper 和 npm bootstrap 默认使用渠道
`7fc02261ecddc57e5e7d9a0616353407aea0b891` 与 AgentCode `qwenwork`。
Go 运行时和安装入口复用同一组常量；npm 启动器保持相同值并由安装测试校验。
非空的 `DWS_CHANNEL` / `DINGTALK_DWS_AGENTCODE` 环境变量优先，空值使用默认值。

应用身份归平台适配器和部署进程环境所有，与订阅的组织 profile、模型 Agent 类型分离。
后台会为 DWS 子进程补齐默认身份，因此单独修改 wrapper 默认值不能覆盖后台已经注入的值。
旧渠道失效时可能返回 `CHANNEL_NOT_AUTHORIZED`，即使登录或部分接口仍然成功。
排查时应复测失败接口，并核对运行中后台的环境；不通过刷新 token、自动扩大授权或重置游标恢复。
已显式设置旧环境变量的服务需要更新其部署环境并重启，升级代码不会覆盖操作者指定的身份。

本项按 L1 验证：覆盖运行时默认值/显式覆盖、两种 Unix wrapper 的实际执行、Windows 登录命令
以及 npm 安装产物。不改变 Prompt、模型工具协议、消息路由和审批策略，L2 模型回放不适用。
本项自动化回归不触发真实 DWS 写入；真实发送需要独立链路验证。

## Agent 契约

保留 Agent/Session 的既有 opt-in 接口。目录仅登记实例创建前已知的显示名和 prompt
投递保证；动态的模型、resume、steer 能力仍由实际 Session/Adapter 决定。
保留 Claude provider session 的原有版本封装与所有 prompt contract 字符串，避免
重构包名导致会话无谓失效。未声明系统提示词投递的 Agent 使用完整 user prompt 回退。

## 验证

### 集团版单聊 ID 校验与错误分类

手填的 openDingTalkId 不符合 DWS 当前格式时，CLI 在请求执行前返回参数错误。
适配器仅在退出码 3、validation、execution_started=false、flag 为
`--open-dingtalk-id` 且 expectedType 为 `current_d_openDingTalkId` 时，将错误转为
不含身份和原始输出的类型化错误。该错误由读写命令共用，只描述格式不兼容，不携带
读路径的联系人修复指引；bridge 的可用性 Hint 提供订阅修复建议，不设置无消费者的
Action 标识，避免控制台将内部标识直接展示给用户。bridge 将其展示为身份不兼容；不自动切换身份、
查询其他会话或重试读写。错误分类属于 L1 诊断机制，不改变模型约定和发送策略。

超时判断保留 context/net 超时证据，只检查 CLI 错误正文，不把参数 `--timeout`
解释成网关故障。本人订阅修复须以官方 get-self 和同组织精确通讯录为依据，使用现有
身份保存入口。旧标识错误且缺少 userId 时，先补全已验证的本人 userId，再按现有
每次服务运行一次的限制重启、保存正确 openId，使 EnsureSelfSubscription 按同组织
userId 认亲并保留订阅 ID、历史和发送策略。保存前备份，无法确认账号则停止修复。

基础拆包属于 L1；这次平台路由、能力预检和 prompt 接入改变至少按 L2 管理。
确定性测试覆盖真实 Engine + 临时 Store + 第二平台，从摄取、建 turn、草稿审批到发送，
并覆盖同平台多实例、不同平台相同账号/会话/消息 ID、unsupported 和 unknown。
保留 DWS fake CLI 契约测试及全部审批、游标、身份、部分成功恢复回归。
真实模型使用隔离配置和合成消息回放；真实外部投递属于 L3，单独记录其授权和证据。
合成测试通过不等于真实飞书或钉钉写入验收。

本次运行结果、首次失败与复现命令见 重构验证记录。

## 确定性测试与运行环境

门禁通过 `scripts/test-cc-stand-isolated.sh` 将只读拒绝脚本置于 PATH 首位，测试必须显式
提供 fake DWS。固定脚本路径便于并行运行和 Go 缓存，不接触用户已登录的 DWS。
本地默认按包串行。CI 的单元测试、竞态检测和覆盖率任务各自最多并行运行两个包。
包内 goroutine 并发仍由 race 检查。子进程夹具必须在失败路径关闭。
