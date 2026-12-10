# 配置参考

## 修改原则与路径

cc-stand 只读取 YAML。优先通过运行中 WebUI 或 `cc-stand config edit` 修改；手工编辑前先确认实际路径：

```bash
cc-stand config path
cc-stand config show
```

路径解析顺序：

1. `CC_STAND_CONFIG`；
2. `${CC_STAND_DATA_DIR}/config.yaml`；
3. `~/.cc-stand/config.yaml`；
4. 仅在 home 无法解析时使用 `/tmp/cc-stand/config.yaml`。

顶层可包含：

```yaml
prompt_profile: {}
global_execution_rules: ""
global_reply_rules: ""
runtime: {}
agents: {}
platforms: {}
subscriptions: []
notifications: {}
a2a: {}
delivery_retry: {}
```

WebUI 整份配置保存使用 ETag / If-Match。HTTP 409 表示另一页面已先保存：保留本地草稿，让用户选择查看最新、采用最新，或基于最新版本明确覆盖；不要自动重试旧 PUT。

## Agent 类型与角色

当前 `cmd/cc-stand` 编译入口注册：`antigravity`、`claudecode`、`codex`、`cursor`、`deepseek`、`hermes`、`loopat`、`openclaw`、`opencode`、`qoder`、`pi`、`qwenwork`。以当前二进制的 `cc-stand status --json` 为最终准则。

```yaml
agents:
  subscription_proxy:
    type: codex
    work_dir: /path/to/context
    model: gpt-5.5
    permission_mode: suggest
    options:
      reasoning_effort: high
      expose_in_codex_app: true
  execution:
    type: opencode
    work_dir: /path/to/project
```

- `cc-stand agent set-default <type>` 同时修改默认 proxy 和 execution；保留其余模板字段，不覆盖订阅显式选择。
- Hermes 只允许 execution。配置到 proxy 或执行 `agent set-default hermes` 会被校验拒绝。
- Codex 支持模板与订阅级 `model` 覆盖；`reasoning_effort`、`expose_in_codex_app` 放在 `options`。
- `cc-stand doctor` 按实际配置逐个构造并检查 Agent，不再只看 Claude；显式二进制路径可能位于 PATH 外仍然有效。

Hermes 使用 one-shot `hermes -z`，完成轮次后从 usage 回读 session ID，并在下一轮尝试 `--resume`；Bridge 每轮仍重建 bootstrap，避免续链失效时变成零上下文。它以 yolo 运行，没有交互审批通道，文件系统隔离仍需 OS sandbox。

Hermes 默认继承父进程环境。只要出现 `env_allowlist`，就切换为 deny-by-default：只保留最小进程环境、列出的变量和 Bridge 注入的 `CC_STAND_*`。空列表也会启用收紧模式。`env` 是明文赋值，不要写凭证：

```yaml
agents:
  execution:
    type: hermes
    work_dir: /path/to/project
    options:
      hermes_bin: /path/to/hermes
      env_allowlist:
        - ANTHROPIC_API_KEY
      env:
        HOME: /tmp/cc-stand-hermes-home
```

改写 `HOME` 不是安全边界；同一 OS 用户仍可通过绝对路径读取真实 home。

## Prompt、规则与会话切换

全局 Prompt 工作台保存一份 canonical Markdown：

```yaml
prompt_profile:
  role: engineering
  risk: balanced
  source: |
    ## 工作角色 · 研发

    - 先检查现状，再修改并验证。
```

角色可选 `general`、`operations`、`hr`、`engineering`、`handoff`（需求交接，只载入 Proxy 层骨架，Execution 层仍须单独粘贴）；风险可选 `permissive`、`balanced`、`conservative`。角色/风险只是载入起始 Markdown 的预设，与 `agent_role` 权限和 `send_policy` 完全独立。固定身份、授权来源、工具协议、重大最终提交边界和发送裁决由 Bridge 追加，用户 source 不能覆盖。全局默认仍是 `general` + `balanced`。

新的订阅级微调使用每轮动态规则：

```yaml
global_execution_rules: "执行前核对范围和验收条件"
global_reply_rules: "先说结论"

subscriptions:
  - id: ops-group
    execution_rules: "只处理当前群明确指派的项目"
    reply_rules: "普通回复不超过三句"
```

规则以“全局在前、订阅在后”的顺序进入 typed JSON turn context，不写进 Proxy system prompt，因此只改规则不会轮换 session。旧的订阅 `prompt_profile.source` 继续兼容并参与编译，但 WebUI 不再提供第二套完整订阅 Prompt 工作台；新微调优先使用 `execution_rules` / `reply_rules`。

Prompt source 保存后不打断当前 turn；受影响 Proxy 在下一轮按新的 Prompt fingerprint 安全轮换。不要手工复用不同 Agent、model、workdir 或 Prompt fingerprint 的 session ID。

## 订阅与默认订阅

```yaml
subscriptions:
  - id: team-support
    name: 团队答疑群
    platform: dingtalkdws
    source:
      type: group
      target: cidXXXXXXXX
      profile: corpId-for-secondary-org
    send_policy: approval
    execution_policy: auto
    trigger_scope: others
    trigger_keywords: ["帮忙", "看下"]
    reaction_emoji: random
    reaction_scope: mentions
    allow_extended_send: true
    proxy_agent: subscription_proxy
    execution_agent: execution
```

- `source.type` 只能是 `user` 或 `group`，并提供稳定 `target` 或 `target_open_id`；多组织订阅保留 `source.profile`。
- 新订阅先用 `send_policy: approval`，群聊收窄 trigger。
- `trigger_scope` 只接受 `all` / `others` / `me` / `none`（缺省 `others`）。`trigger_keywords`
  是 scope 命中之后**叠加**的过滤器，不是 scope 的取值：写 `trigger_scope: keywords`
  不报错但会静默回落为 `others`。`cc-stand doctor` 会把这类未知值列为配置告警。
- 关键词匹配不区分大小写（`task-intake` 也命中 `TASK-INTAKE`），但空白有意义
  （`task intake` 不命中 `task-intake`）；`{me}` 展开为 `@真名`。
- `allow_extended_send` 默认开启，允许主动轮次和群聊显式 @ 额外成员；关闭它不会改变普通回复或 `send_policy`。
- `skip_if_owner_replied` 只对单聊生效，默认开启；本人已在 trigger 后手动回复时跳过 AI 自动发送（发送时闸）。
- `skip_pre_round_if_owner_replied` 独立控制 pre-round 闸（agent 启动前就丢轮次以省 token），
  不写时继承上一个开关。**同账号多实例部署**（云端数字员工 + 本机 cc-stand）建议显式写
  `false`：另一个实例的回复在 DWS 层与本人手动回复不可区分，pre-round 闸会让本机对单聊
  静默失效，而且不报错、Inbox 里只有一行 `ignored`。被跳过时 `decision.reasoning` 会带上
  命中的 self 消息 id 与时间。

默认订阅：

```yaml
runtime:
  default_subscriptions:
    direct:
      enabled: true
      first_match: create_and_process
      send_policy: approval
      reply_rules: ""
    group_mentions:
      enabled: true
      first_match: create_and_process
      send_policy: approval
      reply_rules: ""
```

`create_and_process` 创建并处理首次命中；`create_passive` 只建订阅并同步展示，不触发 Agent。旧 `auto_subscribe_*` 会在加载时迁移，保存后不再输出。

`reply_rules` 只在默认订阅自动创建时复制到新订阅的回复规则；之后修改只影响新创建的订阅，已有订阅、手动创建、复制订阅和群快捷命令 `create` 都不套用。所有订阅都生效的规则用 `global_reply_rules`。

## 发送、投递与 Inbox 保留

`send_policy`：

| 值 | 普通 reply | 强制草稿 |
| --- | --- | --- |
| `approval` | 整组待审批 | 整组待审批 |
| `auto` | 直接执行 | 整组待审批 |
| `always` | 直接执行 | 直接执行 |

回复、附件、Agent 主动表情、撤回和待办属于同一不可变 Action Plan。`approval` 批准整组；`unknown` / `sending` 必须先对账。默认发送带钉钉 AI 角标；`runtime.reply_disclaimer`、订阅 `reply_disclaimer` 与 `reply_disclaimer_text` 控制标识和追加文案。

出站重试：

```yaml
delivery_retry:
  send_attempts: 3
  send_retry_backoff: 2s
  send_idempotent_replay: true
```

瞬态故障有界重试；确定业务拒绝立即失败；结果不明仅在同一 UUID 的服务端幂等重放开启时自动对账。自定义 DWS 网关若不保证 UUID 去重，应将 `send_idempotent_replay` 设为 `false`，让结果保持 `unknown` 等人工核对。

```yaml
runtime:
  inbox_terminal_retention: 168h
```

该字段只控制 `sent` / `ignored` / `superseded` 终态轮次的内存驻留；SQLite 归档仍可按需回读。`0` 使用 7 天默认值，负值关闭逐出，正值不得低于 10 分钟。草稿和非终态条目不受影响。

## 跨订阅协作与 owner 控制

```yaml
runtime:
  allow_cross_subscription_coordination: false

subscriptions:
  - id: trusted-requester
    allow_cross_subscription_coordination: true
```

订阅显式值优先，否则继承全局默认。它只授权创建 Mission，不替代目标订阅的 `allow_extended_send`、`send_policy` 或免责声明。结果不明时 Mission 不自动重发，未订阅联系人也不会自动创建。

本机 operator 使用 `cc-stand mission list/show` 时，为 server 与 CLI 设置同一个至少 32 字符的 `CC_STAND_OWNER_CONTROL_TOKEN`。该 token 不写入 YAML、data dir 或日志，并从 Agent session 环境中清除。它只区分普通 harness 和本地 operator，不替代 OS 用户或 sandbox 隔离。

## A2A 与外部地址

`a2a.targets` 注册命名目标供内部 `cc-stand a2a --target <name>` 使用；配置 `auth_token` 时 agent-card 和 JSON-RPC 都要求 Bearer token。不要把 token 写进 Issue、Prompt 或日志。**未配 token 时 A2A 只在回环绑定下挂载**：判据是进程**实际绑定**的地址（`--addr` 覆盖后的 `listenAddr` 优先、`server_addr` 兜底），它为 `0.0.0.0:8420`、`:8420`（空 host = 绑全部网卡）或任何非回环地址时，`/a2a` 与 `/a2a/agent-card.json` 不挂载并记 ERROR（日志同时给生效地址与配置地址）；回环下无 token 仍挂载但记 WARN（同机任意进程可驱动 agent 轮次，`auto` 档订阅上即真实外发）。

反向代理或端口映射场景可设置 `runtime.external_url`，但它只帮助来源校验，不提供访问鉴权；仍需在代理或网络层保护 WebUI。
