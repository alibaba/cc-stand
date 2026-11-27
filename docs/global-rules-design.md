# 全局执行规则与全局回复规则

## 背景与范围

订阅已有 `execution_rules` 和 `reply_rules`，但相同行为需要逐个订阅重复配置。本设计增加
两项全局配置，不新增“默认规则”层级：

- `global_execution_rules`：所有 Proxy 回合的执行决策约束，并同时约束所有 ExecutionSession。
- `global_reply_rules`：所有 SubscriptionAgentSession / Proxy 回合的全局回复约束。

旧 YAML 没有这两个字段时按空字符串处理，原有订阅行为保持不变。全局内容只保存在顶层
配置，不复制进订阅，避免后续修改时出现多份状态。

## Append 不变量

运行时在构建当前轮配置快照前执行 append，不覆盖或回写订阅字段：

```text
最终执行规则 = 全局执行规则 + 订阅 execution_rules
最终回复规则 = 全局回复规则 + 订阅 reply_rules
```

每个非空来源均有独立标题。append 顺序固定为全局段在前、订阅段在后，并明确标注订阅规则更具体、
冲突时优先。空来源不生成标题或空段落。

两类规则共享同一个 Proxy turn 输入边界，但用途互相隔离：

- 合并后的执行规则和回复规则分别作为 `source=configuration` 的 `execution_rules` /
  `reply_rules` directive 进入每个 `cc-stand/turn-input-v2` Proxy user prompt；空值省略。
- 执行规则还进入 `buildExecutionSystemMessage` 和 Execution task，约束被委派的执行；回复规则
  不进入 ExecutionSession。
- 两类规则都不再写入 Proxy system prompt 的 `custom.rules`。system prompt 只声明 typed JSON
  的解释方式和不可覆盖的身份、安全、权限、目标解析、工具与发送边界。

全局或订阅规则保存成功后，server 原子替换进程内配置。正在进行的回合不在中途改写输入；后续
Proxy 回合从当前配置重新合并规则。纯规则变化不轮换 Proxy runtime/session，避免丢失既有对话上下文；
全局或订阅执行规则变化仍会改变 Execution runtime fingerprint，因为执行规则属于 Execution system
prompt，受影响的 Execution runtime 在下一次安全边界替换。

## 状态归属与 API

`dingconfig.Config` 是唯一配置状态源，仍由 `dingconfig.Save` 持久化到当前 YAML。bridge
暴露 cc-stand 自己的 management settings 兼容接口：

- `GET /api/v1/settings`：读取两项全局规则。
- `PATCH /api/v1/settings`：部分更新；显式传空字符串表示清空。

PATCH 不接受未知字段，避免通用 management 字段被误认为已保存。保存失败时不替换内存
配置，也不重置 runtime。

Web 设置页把两项全局规则作为 Prompt 工作台左侧的小配置项，与全局 Markdown Prompt 一起通过窄
settings API 保存；状态仍归属于顶层配置，不复制到单个 Agent。两个规则输入框支持展开全屏编辑，并在
全屏内切换源码与 Markdown 预览；这只是前端视图能力，不改变 settings API 契约、保存时机和状态归属。
订阅 inspector 只提供两个紧凑规则输入，不重复展示全局角色、风险、Markdown 或最终 Prompt；这两个
输入复用同一个全屏编辑器组件，同样只是视图能力，保存仍走订阅 PATCH，不改字段归属与保存时机。
Headless 环境使用 `cc-stand subs edit <id> --execution-rules ... --reply-rules ...` 修改相同的订阅字段。

## 最终 Prompt 预览

`GET /api/subscriptions/{id}/prompt-preview` 针对指定订阅继续返回执行和回复两条链路，供 CLI、旧客户端
和诊断使用。当前订阅 inspector 不再展示完整预览；主要审阅入口是全局设置页的 Prompt 工作台，必要时
可以在范围选择器中选订阅。API 继续返回完整诊断数据：

- 按顺序排列的全局、订阅来源；
- 带来源标题的最终合并规则；
- 最终 system prompt（不含执行/回复规则正文）；
- 最终 user prompt（typed JSON 中包含本轮合并规则）。

预览直接复用 `bridge/prompts.go` 的真实构建函数，不在 Web 端拼接。消息正文、执行任务和
时间等动态私有内容使用明确的安全占位符，因此预览与实际结构及规则注入点等价，同时不会
读取或返回历史私聊内容。路径和 agent 基础配置按该订阅当前配置解析。

## 失败模式与取舍

- 配置文件写入失败：API 返回错误，内存和 runtime 保持旧值。
- 订阅不存在：预览返回 404。
- agent 配置无法解析：预览返回构建错误，不返回近似结果。
- 纯全局或订阅规则修改不停止 Proxy runtime；当前轮保持原快照，下一轮 user prompt 一定使用新规则。
  Execution rules 变化会让下一次 Execution turn 使用新 fingerprint，不能恢复带旧 Execution system
  prompt 的 session。
- 预览使用安全占位符，不声称复现某个历史回合的消息正文；验收重点是最终规则、来源、
  顺序和两条真实 Prompt 构建链路。
