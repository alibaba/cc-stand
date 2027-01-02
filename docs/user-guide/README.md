# cc-stand 用户文档

cc-stand 是面向个人工作消息流的多 Agent、多消息平台的个人数字替身工作台。

本目录是 cc-stand 面向用户和 Agent 的产品文档内容源。浏览器中的 `cc-stand Docs`
由这些 Markdown 构建生成；需要理解、安装或排查 cc-stand 的 Agent 应优先读取这里，
而不是解析生成后的 `docs.html`。

## 建议阅读顺序

1. [入门指南](./getting-started.md)：安装、登录与首次启动。
2. [架构说明](./architecture.md)：产品边界、组件职责与消息流。
3. [配置指南](./configuration.md)：YAML 路径、Agent、订阅与发送策略。
4. [跟一件几周的事](./long-running.md)：长期跟进、谁来叫醒、回复要不要批准怎么分开定，停住了怎么处理。
5. [CLI 任务交接与状态通知](./peer-handoff.md)：cc-stand 调用任务 CLI，task-intake 调用 cc-stand
   向指定订阅通知状态。章内区分已实现能力与尚未完成的两端联调，并说明配置前提和验收方法。
6. [部署指南](./deployment.md)：本地、macOS launchd 与桌面 App。
7. [插件接入](./plugins.md)：类型、实例、账号和能力边界。
8. [故障排查](./troubleshooting.md)：从 `doctor`、状态和日志定位问题。
9. [用量统计](./codex-usage.md)：查看已采集的汇总、最近十次处理记录和缺失说明。

千问办公集团 CLI 登录、共享凭据、自动刷新和终端恢复见[千问办公](qwenwork.md)。
Pi 的安装、RPC 会话、权限边界和终端恢复见 [Pi](pi.md)。

从 Codex Desktop 当前聊天主动向钉钉联系人发起单聊、把后续消息回到原聊天，以及任务完成后
结束临时监听，见[从 Agent App 发起临时单聊](agent-initiated-conversation.md)。真实联系人回复
唤醒原聊天与主动关闭已验证；busy 时通过官方 CLI 排入 App 原生 Queue，支持范围与逐层验证边界以该章为准。

## 场景问答

- [如何把任务交给另一个 Stand，或让它稍后再检查？](./configuration.md#stand-接力与一次性唤醒)
- [一件事要跟几周，怎样不让它悄悄停下？](./long-running.md)
- [不加群机器人，怎么让 Claude Code 或 Codex 帮我回钉钉？](./dingtalk-personal-assistant.md)
- [怎样让 AI 只在指定钉钉群有人 @ 我时起草回复？](./group-mentions.md)
- [钉钉 DWS 已登录，为什么群里 @ 我却没有回复草稿？](./dws-diagnostics.md)
- [个人钉钉助手、群机器人和 OpenClaw 该怎么选？](./agent-comparison.md)

## 内容边界

- cc-stand 的产品入口是 `cmd/cc-stand`。
- 当前内置消息平台是 DWS，扩展平台通过根 `platform` 契约接入。
- 当前入口直接编译的 Agent 共十五类：`antigravity`、`claudecode`、`codex`、`cursor`、`deepseek`、`hermes`、`kimi`、`openclaw`、`opencode`、`pi`、`qoder`、`qoderclicn`、`qwen`、`qwenwork` 和 `traecli`；
  十五者当前都可配置为 subscription proxy 或 execution，但 transport、续接和可选能力不同。
  DeepSeek Harness 的安装、凭据和 preview 限制见[配置](configuration.md#deepseek-harness)。
- 新增平台与 Agent 必须显式注册，并同步更新入口、依赖门禁与验证。
- 运行时配置以 `dingconfig/` YAML schema 和 `cc-stand init-config` 的输出为准。
- 外部任务交接由 Proxy 直接调用 task-intake CLI；状态通知由 task-intake 调用 cc-stand CLI，沿用订阅审批和发送策略。用法与旧配置迁移见[外部任务交接](peer-handoff.md)。

## 维护规则

修改产品行为时同步更新对应 Markdown。不要直接编辑 release 产物 `docs.html`；网页结构、
搜索和导航由 `web/scripts/render-docs.mjs` 负责，正文只在本目录中维护。
