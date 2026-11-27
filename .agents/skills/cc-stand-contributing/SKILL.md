---
description: cc-stand 开发贡献工作流。Use when contributing to cc-stand, especially for agent interaction changes, Aone CR/MR work, CI, DCO, licenses, package boundaries, or verification levels.
name: cc-stand-contributing
version: 0.3.0
x-source: aone-open
---

# cc-stand 开发贡献工作流

cc-stand 是面向个人工作消息流的多 Agent、多消息平台的个人数字替身工作台。
本 Skill 覆盖从领取需求到代码合入的贡献路径，以及项目特有规范。

## 先确认产品边界

当前内置钉钉 DWS 和十一类 Agent；Agent 与消息平台分别通过插件扩展。
先读 `docs/platform-plugin-design.md`，扩展复用同一 bridge 状态机和审批，不恢复旧产品入口。

- 主入口：`cmd/cc-stand`
- 配置：`dingconfig/` YAML，不使用 legacy TOML
- 运行时编排：`bridge/`
- 钉钉个人消息适配器：`platform/dingtalkdws/`
- Web 控制台：`web/`
- 桌面 App：`desktop/`
- macOS 后台部署：`deploy/install-launchd.sh`

旧通用入口、通用 bot platform 和未选 agent 已从仓库删除。不要恢复第二套产品面；需要移植上游
修复时，只移植 cc-stand 当前 package boundary 实际需要的最小改动。

## 前置工具安装

贡献工作流依赖 `a1` 和 `mcporter`。执行 CR、CI、MR 操作前先确认工具和认证。

安装 a1 CLI：

```bash
curl -fsSL https://git.cn-hangzhou.oss-cdn.aliyun-inc.com/aone-cli/install.sh | sh
```

登录并确认身份：

```bash
a1 auth login --buc
a1 auth whoami
```

禁用后台升级检查适合脚本和 CI：

```bash
export A1_NO_UPDATE_CHECK=1
```

确认仓库绑定；未绑定时按当前 git remote 绑定：

```bash
a1 link status -f json
a1 repo link
```

安装 mcporter，用于 Alibaba Code Issue：

```bash
npm install -g mcporter
mcporter --version
```

配置 Code MCP token。只检查是否设置，不要输出 token 值：

```bash
[ -n "$OPEN_AONE_AUTHORIZATION" ] && echo "已设置" || echo "未设置"
```

如果未设置，提示用户前往 `https://open.aone.alibaba-inc.com/console/home/token` 获取 token，并配置为 `Bearer <token>` 格式。

注册 Code MCP：

```bash
mcporter config get code 2>/dev/null
mcporter config add code https://mcp.alibaba-inc.com/code/mcp \
  --transport http \
  --header 'Authorization=Bearer ${OPEN_AONE_AUTHORIZATION}' \
  --scope home \
  --description "代码平台，支持 Issue 管理"
mcporter call code.get_me --output json
```

不要把 `OPEN_AONE_AUTHORIZATION`、Code private token、CI token、DWS token 或 cookie 写入 Issue、CR、MR、日志或提交。

## 设计文档纪律

涉及内核层、状态机层、持久化、daemon 编排、消息投递、审批/发送策略、cursor、并发或恢复机制的改动，先读 `docs/` 中相关设计文档，再改实现。

常用入口：

- `docs/architecture-heavy-daemon.md`
- `docs/poll-cursor-design.md`
- `docs/bug-outbound-echo-reprocess.md`
- `docs/agent-interaction-verification.md`
- `docs/desktop-app.md`
- `docs/launchd.md`

如果没有相关设计文档，在实现前或实现同时创建。改这些区域时，同一变更里更新对应设计文档，记录背景、不变量、状态归属、失败模式和取舍。

## 智能体核心交互验证

修改系统提示词、模型可见上下文、智能体工具协议、消息路由、Proxy/Execution 边界、会话并发、
审批发送或后端能力分支前，完整阅读 `docs/agent-interaction-verification.md`。

按最高风险选择验证等级：

- L1 工程机制：用合成测试场景和确定性测试检查状态、顺序、幂等与失败恢复；并发路径运行
  `go test -race`。
- L2 模型约定：在 L1 基础上，通过生产智能体适配器回放同一批测试场景，自动断言结果并保存
  提示词、结构化决策、事件和错误。
- L3 外部副作用：在 L2 通过且获得授权后，执行最小、可识别、可回滚的真实链路验证，同时检查
  本地状态、下游结果和临时配置恢复。

测试和回放使用同一批合成场景，不能用“看起来正常”代替自动断言。真实聊天、员工 ID、token、
cookie 和私有路径不得进入测试数据、回放记录或 MR。MR 要按层写明风险、场景、命令、结果、
脱敏证据和未验证项；不适用的层级说明原因。

## 包边界

选择最窄 owner：

- 新 CLI flag/command：`cmd/cc-stand`，逻辑委托到 `bridge` 或 `dingconfig`
- 新 config field：`dingconfig`，补 defaults、validation、README/docs
- 新 subscription 行为：`bridge`，补状态和策略测试
- 新 DWS 能力：`platform/dingtalkdws`，补 mocked command tests
- 新控制台能力：先在 `bridge/server.go` 增加 backend API，再做 Web UI
- 新桌面能力：`desktop/`，覆盖 sidecar 和 external-service 行为
- 新部署行为：`deploy/`，并更新 `docs/launchd.md` 或 `docs/desktop-app.md`

关键不变量：execution agent 只能返回工程结果，任何发送都必须经过 `bridge` 审批和发送策略，不允许绕过。

## Agent 接入：ACP 优先

新增 Agent，或为现有 Agent 新增/替换生产主传输时，先完整阅读
`docs/agent-adapter-integration.md` 并完成 ACP 可行性检查。

- provider 有稳定 ACP endpoint，且真实验证能满足 cwd、bridge prompt、session
  new/resume、事件终态、权限、取消和有界关闭契约时，生产主路径必须优先采用 ACP。
- 不能把“存在 `--acp`”或“initialize 成功”当成接入完成。会话连续性要用可判定的真实探针验证；
  承载 Prompt 的 process cwd、provider 启动参数 cwd 和 ACP session cwd 必须一致。只读 discovery
  可在隔离临时目录启动，但不能执行 Prompt，且 `session/list` 仍须按目标 canonical cwd 精确过滤。
- ACP 缺失、不稳定或缺少必需语义时可以使用原生协议，但设计和 CR 必须记录具体缺口、证据、
  风险与重新评估条件，不能只写“兼容性原因”。
- `ListSessions` 不等于允许外部 session 接管。只有 exact-cwd、status/resumable、身份和竞态语义
  经验证的 adapter 才能显式实现 `agentruntime.ExternalSessionDiscoverer`。
- ACP 只负责 Agent transport；Proxy/Execution、origin Proxy、run lease、结果回投、Action Plan
  和发送策略仍由 `bridge` 持有，Execution 不得直接发送钉钉消息。
- Hermes、OpenCode、OpenClaw 和 Qoder 复用 `agent/acpsession` 的最小连接/事件层。provider 差异
  留在薄 adapter；不新建通用 gateway，不恢复已删除的上游通用产品面。

相关变更至少提供 fake protocol 的 L1 覆盖；真实 session 连续性、模型约定或 Proxy 行为变化按
`docs/agent-interaction-verification.md` 补 L2。新增 SDK 同时核对许可证并更新第三方声明。

## 许可证与 DCO

项目采用 `Apache-2.0`。贡献代码即代表贡献内容以 Apache-2.0 发布。

新引入第三方依赖只允许 MIT、BSD-2-Clause、BSD-3-Clause、Apache-2.0 或 ISC。禁止新增 GPL/LGPL/AGPL、SSPL、Commons Clause 等限制性许可证依赖。

每个 commit 必须带 DCO signoff：

```bash
git commit --signoff -m "feat(bridge): add retry for dws poll errors"
```

确认每条 commit 都有：

```text
Signed-off-by: Name <email@example.com>
```

## 分支、Commit、CR 和 MR

分支格式：

- `feat/<short-description>`
- `fix/<short-description>`
- `docs/<short-description>`
- `refactor/<short-description>`
- `test/<short-description>`

Commit 使用 Conventional Commits：

```text
<type>(<scope>): <short imperative summary>

[optional body: explain why]

Signed-off-by: Name <email@example.com>
```

常用 scope：`bridge`、`dingconfig`、`dingtalkdws`、`web`、`desktop`、`deploy`、`cmd`、`docs`。

贡献流程：

```bash
git checkout -b feat/your-feature
# develop and test
git commit --signoff
a1 app cr create "$CR_DESC" --existing-branch feat/your-feature
a1 ci run get
a1 ci run rerun-failed-jobs <id>
a1 repo mr merge <mr-id> --merge-type squash --delete-branch
```

CI 未绿不得合并。

### CR / MR 描述要求

CR 和 MR 描述必须先用一句话说清楚变更目的，再像 GitHub PR 描述一样把背景和实现说清楚，不能只写“修复问题”或“详情见 Issue”。描述至少包含：

- 变更目的：只用一句话说明解决什么问题、结果是什么。先写用户或维护者能直接理解的场景，不写内部数据结构、文件名、函数名和实现步骤；必要术语放到“变更内容”。
- 背景：为什么要改，关联的 Issue/用户反馈/线上现象是什么。
- 变更内容：按模块列出主要改动，避免只复述文件名。
- 验证结果：列出实际跑过的命令和结果；没跑的说明原因和风险。
- 风险与回滚：说明影响范围、兼容性、发送策略/审批/DWS token 等敏感路径是否受影响。
- 关联信息：Issue 链接、设计文档、关键日志或截图链接。

“变更目的”要回答“原来有什么问题，这个 CR 做完后会怎样”，而不是换一种方式复述技术方案。例如：

- 推荐：`服务重启后，之前处理过的消息仍然可查，排查问题时不会丢失历史记录。`
- 避免：`为终态 inbox 条目增加按消息 ID 查询的 archive fallback。`

推荐模板：

```markdown
## 变更目的

[一句话写清原来有什么问题、这个 CR 做完后会怎样；不要写内部模块或实现动作。]

## 背景

[说明问题来源、用户场景、为什么现在要改。关联 Issue: https://code.alibaba-inc.com/alidingtalk-dws/cc-stand/issues/<id>]

## 变更内容

- [模块一] [具体改动和原因]
- [模块二] [具体改动和原因]

## 验证

- [x] make test-boundary-ci && make test-unit-ci
- [x] cd web && npm run build
- [ ] [未执行项]：原因和风险

## 风险与回滚

[影响范围、兼容性、配置迁移、发送策略/审批/DWS token 是否受影响，必要时说明回滚方式]
```

创建 CR 时先组装多行描述，再传给 `a1 app cr create`：

```bash
CR_DESC=$(cat <<'EOF'
## 变更目的

[一句话写清原来有什么问题、这个 CR 做完后会怎样；不要写内部模块或实现动作。]

## 背景

...

## 变更内容

- ...

## 验证

- [x] ...

## 风险与回滚

...
EOF
)

a1 app cr create "$CR_DESC" --existing-branch feat/your-feature
```

如果直接创建 MR，也使用同一结构作为 `--description`，并关联对应 Issue。

## Aone Issue

Issue 使用 Alibaba Code 平台 Issue，不使用 `a1 project workitem`。通过 `mcporter` 调用 Code MCP 服务。

仓库路径通常是 `alidingtalk-dws/cc-stand`。Issue 链接格式：

```text
https://code.alibaba-inc.com/alidingtalk-dws/cc-stand/issues/<id>
```

### 前置检查

如果前置工具尚未准备好，先执行「前置工具安装」中的 mcporter 和 Code MCP 配置。

快速复查：

```bash
mcporter --version
[ -n "$OPEN_AONE_AUTHORIZATION" ] && echo "已设置" || echo "未设置"
mcporter config get code 2>/dev/null
mcporter call code.get_me --output json
```

### 创建 Issue

标题必须带优先级前缀：`【P0】`、`【P1】` 或 `【P2】`。

类型选择：

- 新功能或改进：`issueType=REQ`
- 错误或异常：`issueType=BUG`

创建后必须用 `get_issue` 回读验证。

需求模板：

```markdown
## 背景

[描述为什么需要这个功能，当前存在什么问题]

## 目标

[明确要达成什么效果]

## 设计方案

[如果已有设计思路，描述实现方案]

## 验收标准

- [ ] [具体的可验证条件]
- [ ] [具体的可验证条件]

## 影响范围

[涉及哪些模块/文件]
```

缺陷模板：

```markdown
## 问题描述

[简要描述 bug 现象]

## 复现步骤

1. [步骤一]
2. [步骤二]
3. [观察到异常]

## 期望行为

[正确的行为应该是什么]

## 实际行为

[实际观察到的错误行为]

## 影响

[影响范围和严重程度]

## 相关日志/截图

[已脱敏日志或截图链接]
```

创建示例：

```bash
DESC=$(cat <<'EOF'
## 问题描述

DWS poll 后，出站消息回显被重复摄取并再次处理。

## 复现步骤

1. 启动 cc-stand server 和 daemon
2. 触发一次自动回复
3. 下一轮 poll 观察到自发消息再次进入处理流程

## 期望行为

出站回显应被过滤，不进入 proxy/execution 流程。

## 实际行为

自发消息被当作新消息处理。

## 影响

可能导致重复草稿、重复执行或噪声通知。

## 相关日志/截图

[已脱敏日志]
EOF
)

mcporter call code.create_issue \
  repo="alidingtalk-dws/cc-stand" \
  title="【P1】cc-stand: DWS poll 后出站消息被重复处理" \
  issueType=BUG \
  description="$DESC" \
  --output json
```

回读验证：

```bash
mcporter call code.get_issue repo="alidingtalk-dws/cc-stand" issueId=<id> --output json
```

查询、评论和状态流转：

```bash
mcporter call code.list_issues repo="alidingtalk-dws/cc-stand" types=BUG mineAssigned=true --output json
mcporter call code.create_issue_comment repo="alidingtalk-dws/cc-stand" issueId=<id> content="已确认复现，修复见 CR/MR ..." --output json
mcporter call code.update_issue_status repo="alidingtalk-dws/cc-stand" issueId=<id> status=done --output json
```

## 本地验证

优先跑产品边界和确定性单测：

```bash
make test-boundary-ci
make test-unit-ci
```

Web 改动额外跑：

```bash
cd web && npm run build
```

常用完整验证：

```bash
go test ./...
go test -race ./...
go vet ./...
make test
make test-full
make test-release
```

`bridge/`、`dingconfig/`、`platform/dingtalkdws/`、命令行为、发送策略或审批逻辑的 bug fix 要加回归测试。

## 发布新版本

发布前先确认下一个三段式 semver，并用同步脚本更新所有版本文件：

```bash
scripts/sync-version.sh v2.0.1
make check-version
```

然后人工整理面向用户的 Release Notes，保存到与 tag 同名的文件：

```text
docs/releases/v2.0.1.md
```

Release Notes 要从实际改动中提炼用户能感知的功能和重要修复，保持简短、具体。不能直接把
Git commit 消息当作发布说明，也不要逐条罗列内部重构、测试和合并提交。发布流水线缺少当前
版本的 Release Notes 时应直接失败。

完成定向测试、Web 构建和需要的发布门禁后，提交版本文件与 Release Notes，再创建并推送
annotated tag。完整命令和产物说明以 `docs/release-versioning.md` 为准。

## 敏感数据红线

不得提交或记录：

- DWS token、cookie、auth output
- 私聊原文、群聊敏感消息、员工个人信息
- OpenAI/Claude/Qoder 等 API key
- 带账号、项目密钥或内部业务信息的本机私有路径

运行时日志使用 `slog`。记录错误前先脱敏。DWS 登录和 token 管理交给官方 `dws auth ...` 命令。

## 代码风格

- Go 代码运行 `gofmt`
- 错误带上下文，例如 `fmt.Errorf("dingtalkdws: fetch messages: %w", err)`
- 轮询、agent 执行、DWS 调用、HTTP handlers 和 sidecar 管理都使用 `context.Context`
- 共享状态用 `sync.Mutex`、`sync.RWMutex`、`atomic` 或清晰的单 owner channel 保护
- 一次性 teardown 路径使用 `sync.Once`
- CLI 文案简短、可操作
- cc-stand 专属 Web/CLI 文案默认保持当前中文产品语言
