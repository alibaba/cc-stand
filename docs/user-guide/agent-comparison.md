# 个人钉钉助手、群机器人和 OpenClaw 该怎么选？

先看同事平时把消息发给谁。同事照常私聊你或在群里 @ 你，希望 AI 起草、你来确认，可以用 cc-stand。团队需要一个共同呼叫的助手，可以把机器人加进群。已有 OpenClaw 的用户可以保留自己的 Gateway，让 cc-stand 负责钉钉个人会话和回复审批。

## 同一句话，三种接入方式

假设同事要问「这次发布的变更清单在哪？」。

| 你希望怎样处理 | 可选方案 | 需要准备什么 |
| --- | --- | --- |
| 同事直接问你，你核对链接后亲自决定是否回复 | [cc-stand 个人账号接入](./dingtalk-personal-assistant.md) | 登录钉钉 DWS 和所选 Agent，订阅会话，保留「请求批准」 |
| 大家在钉钉里找同一个机器人，请它调用 Claude Code | 钉钉应用机器人 | 按接入指南创建应用、配置机器人权限和消息接收方式，例如 Stream 模式 |
| 在多个聊天渠道使用自托管助手，希望统一管理会话和路由 | [OpenClaw Gateway](https://docs.openclaw.ai/) | 运行 Gateway，为目标渠道配置相应插件和访问权限 |

[cc-connect 的钉钉接入指南](https://github.com/chenhg5/cc-connect/blob/main/docs/dingtalk.md)演示了表中的机器人方案。cc-stand 的部分代码[源自该项目](../../UPSTREAM.md)，但不复用 cc-connect 的 project/session 配置。已有机器人配置的用户需在 cc-stand 里单独登录 DWS、选择会话。

## 已有 OpenClaw，怎样和 cc-stand 一起用？

1. 确认 OpenClaw CLI 和正在运行的 Gateway 均为正式版 2026.9.2 或更新版本，并已完成原生授权。先验证 OpenClaw 自己能连接 Gateway、回答问题。
2. 对照[OpenClaw 配置](./configuration.md#openclaw)，将订阅的 Proxy 设为 OpenClaw。按需指定 CLI 路径和 Gateway 中的 Agent。cc-stand 通过 [OpenClaw ACP](https://docs.openclaw.ai/cli/acp) 连接现有 Gateway，启动和升级 Gateway 仍由你负责。
3. 选一个允许测试的钉钉会话，设置「请求批准」。请同事发一个明确问题，展开原消息下的 Agent 气泡，确认会话启动成功，检查生成的草稿是否停在「待审批」。只做验证时放弃草稿即可。

如果只需要 Claude Code 或 Codex 代拟个人回复，可以直接在 cc-stand 里选用它们，无需额外部署 Gateway。若改用 OpenClaw 后无法创建会话，先核对正在运行的 Gateway 版本和工作目录权限，详见[会话排查](./troubleshooting.md#openclaw-acp-无法创建会话)。
