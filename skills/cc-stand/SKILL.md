---
name: cc-stand
description: 安装、升级、配置、使用和排查 cc-stand 个人数字替身工作台，面向个人工作消息流、多 Agent 和多消息平台。Use for npm/npx 与内置 DWS、WebUI/TUI/桌面或 launchd、DWS profile/授权、Agent 与 Prompt、订阅与 Action Plan、跨订阅协作、Memory/Dream，以及 Inbox、投递、更新、锁和日志故障。
version: 0.2.0
---

# cc-stand 使用与运维

cc-stand 是面向个人工作消息流的多 Agent、多消息平台的个人数字替身工作台。

当前内置钉钉 DWS，监听用户选择的群聊和单聊，由 subscription proxy 判断如何处理，必要时把工程任务交给 execution Agent，再由 bridge 按当前订阅策略生成草稿或执行 Action Plan。其他消息平台需实现并验证适配器后接入。

先判断任务类型，只读取需要的 reference。具体命令、配置字段或恢复动作必须以对应 reference 和当前安装版本的 `cc-stand --help` / `cc-stand status --json` 为准。

## 安全与恢复不变量

- 不读取、复制、打印、迁移或保存 DWS token、cookie、原始认证输出、私聊正文、员工标识或 Agent API key；引用日志和状态前先脱敏。
- DWS 登录和凭据归 DWS 所有。行为授权会扩大真实业务能力，必须在展示目标 profile、影响和实际命令后由用户确认；健康检查不得静默授权。
- execution Agent 只能返回任务结果。回复、附件、表情、撤回和待办写入必须进入 bridge 的 Action Plan 与目标订阅 `send_policy`，不能直接调用 DWS 绕过。
- 投递状态为 `unknown` / `sending` 时先到钉钉核对，不能盲目重试。不要通过删除 `state.json`、SQLite、cursor、memory checkpoint 或整个 data dir 触发重放。
- WebUI 默认只绑定回环地址。对外暴露前说明个人消息控制面的风险，并使用可信网络、VPN、反向代理鉴权、SSH 隧道或受控端口映射。
- 修改 Prompt 或配置时只改用户指定的层和字段，保留并发冲突；不要用整份旧配置覆盖服务端新状态。

## 工作流选择

- 安装、升级、匿名统计、DWS bootstrap/离线安装、首次登录、启动 WebUI、macOS launchd、Desktop、容器或自定义进程管理：读取 [安装、部署与升级](references/install.md)。
- 日常使用、首次引导、WebUI/TUI、订阅与 Fork、Prompt 工作台、默认订阅、Action Plan、发送策略、「我自己」、`/cc-stand`、跨订阅协作、Memory/Dream：读取 [使用说明](references/usage.md)。
- YAML 路径、Agent 模板、Hermes/Codex 选项、Prompt source/规则、Inbox 保留、投递重试、跨订阅开关或其他精确字段：读取 [配置参考](references/configuration.md)。
- DWS、Agent、消息游标、投递对账、阻塞 Inbox、待办、Dream、配置冲突、leak registry、页面版本、端口、锁、Windows 和日志故障：读取 [故障排查](references/troubleshooting.md)。

任务跨多个区域时，只加载相关 reference；例如“升级后 Prompt 不生效”依次读取安装、使用和排障，不必加载无关 YAML 细节。

## 默认动作

- 安装或运行：确认安装归属，执行一次 cc-stand 命令触发 bootstrap，随后验证 `cc-stand doctor` 和 `/healthz`；返回实际 WebUI 地址和下一步 DWS 登录动作。
- 登录或授权 DWS：优先使用 WebUI 的 DWS 可用性区域；命令行只作无头环境或排障备选。`cc-stand dws status --json` 查询运行中后端实际上下文，比单独的 `dws auth status` 更权威。
- 修改 Prompt：先 `show` 当前可编辑 source；预设会替换该层，先保留用户内容。保存后用 `preview` 核对最终编译结果，绝不把只读预览写回 source。新的订阅级微调优先改 `execution_rules` / `reply_rules`。需求类长程任务的 Proxy 层骨架可用 `cc-stand prompt preset --role handoff --risk <档>` 载入，Execution 层仍须单独粘贴执行规则。
- 切换 Agent：先看 `cc-stand status --json` 的已注册类型和 `cc-stand doctor` 的逐 Agent 检查。Hermes 只能作为 execution，不能用 `agent set-default hermes`。
- 恢复失败动作：区分明确失败、结果不明和卡在发送中；只对明确失败使用重试，结果不明先人工对账。
- 升级：按当前 runtime owner 使用对应更新方式，同时更新二进制和受管理 Web 资源；保留配置、消息、memory 和状态目录。

## 交付前验证

安装、升级或运行类任务至少确认：

```bash
cc-stand doctor
curl -fsS http://127.0.0.1:8420/healthz
```

配置、Prompt 或订阅修改后，重新读取目标字段并运行 `cc-stand doctor`；Prompt 变更再运行相应 `prompt preview`。恢复投递动作后同时核对本地 Action Plan 状态和钉钉实际结果。

只回答概念问题时无需操作用户机器；答案依赖本机版本或状态时先做只读确认，不要猜。
