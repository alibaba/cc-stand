# cc-stand 贡献须知

cc-stand 是面向个人工作消息流的多 Agent、多消息平台的个人数字替身工作台。

仓库只发布和运行 cc-stand 产品面；部分基础类型与 Agent adapter 的代码来源记录在 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) 中。提 issue、开 PR 或改实现前，先确认改动属于哪个 owner。

- 行为准则：[CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md)（Contributor Covenant 3.0）
- 漏洞上报：[SECURITY.md](SECURITY.md)（安全问题请通过 GitHub Security Advisories 私密上报，勿在公开 Issue 披露）
- 维护者与响应 SLA：[MAINTAINERS.md](MAINTAINERS.md)
- 新手入口：[`good first issue`](https://github.com/alibaba/cc-stand/labels/good%20first%20issue)（如接入新 Agent CLI、补充场景规则模板或英文文档）

## 本地开发环境

前置工具：

- Go 1.25+
- Node.js 20+ 与 pnpm 10+（Web 控制台与跨语言校验）

```bash
git clone https://github.com/alibaba/cc-stand.git
cd cc-stand
cd web && pnpm install --frozen-lockfile && cd ..
```

## 先确认改动范围

优先围绕这些目录做 cc-stand 相关改动（详见 [架构说明](docs/architecture.md)）：

- `cmd/cc-stand/`：CLI 命令、flags、构建信息和进程启动。
- `dingconfig/`：`~/.cc-stand/config.yaml`、默认值、校验和环境变量覆盖。
- `bridge/`：轮询、消息状态、审批、发送策略、执行会话、Web API。
- `agent/runtime/` 与 `agent/acpsession/`：Agent 契约、注册与共享 ACP 会话基座。
- `internal/oneshotcli/`：非 ACP 单轮流式 CLI 复用基座。
- `platform/`：消息平台契约与可选能力，见 `docs/platform-plugin-design.md`。
- `platform/dingtalkdws/`：通过 DWS CLI 读取和发送个人钉钉消息。
- `web/`：React Web 控制台。
- `desktop/`：Tauri 桌面壳和 sidecar 生命周期。
- `deploy/`：macOS launchd 部署脚本。
- `docs/`：架构、状态机、部署、测试和已知约束。

不要恢复已经删除的旧产品入口、legacy TOML 配置或第二套发送编排。当前 `cmd/cc-stand` 直接编译十五个 Agent（`antigravity`、`claudecode`、`codex`、`cursor`、`deepseek`、`hermes`、`kimi`、`openclaw`、`opencode`、`pi`、`qoder`、`qoderclicn`、`qwen`、`qwenwork`、`traecli`）；新增 Agent 必须先按 `docs/agent-adapter-integration.md` 评估稳定 ACP endpoint。

## 提 issue

推荐使用 `.github/ISSUE_TEMPLATE/` 下的结构化模板（Bug Report / Feature Request / Agent Adapter Proposal）。

提交 bug 时请写清楚：

- cc-stand 版本或 commit（`cc-stand --version`）。
- 操作系统和启动方式：npx / npm、Release 二进制、`go install`、launchd、Desktop 或源码运行。
- 使用的命令和配置入口，例如 `cc-stand server --config ... --data-dir ...`。
- 复现步骤，越小越好。
- 预期行为和实际行为。
- 相关日志，但必须先删除 token、cookie、DWS auth output、私聊原文和其他敏感信息。

提交功能建议时请说明：

- 这个功能服务哪类个人工作消息流或工作台操作，涉及哪些消息平台。
- 默认发送策略应该是审批还是自动发送。
- 是否会影响现有配置、状态文件、端口、data-dir 或 launchd/Desktop 行为。
- 是否需要新的设计文档或更新现有设计文档。

## 提交规范与开 PR 前

提交信息建议使用 Conventional Commits（如 `feat(bridge): ...`、`fix(dws): ...`、`docs: ...`）并附带 DCO `Signed-off-by`（`git commit -s`）。

PR 描述里至少写清楚三件事（已提供 `.github/PULL_REQUEST_TEMPLATE.md`）：

- 改了什么，以及为什么要改。
- 哪些目录或运行路径受影响。
- 跑过哪些验证命令；没跑的也直接写明原因。

如果 PR 改了行为或配置，请同步更新文档。尤其是这些区域：

- 轮询、cursor、状态恢复：看 `docs/poll-cursor-design.md`。
- daemon/server 权责、单写者状态、健康检查：看 `docs/architecture-heavy-daemon.md`。
- 出站回显和自发消息过滤：看 `docs/bug-outbound-echo-reprocess.md`。
- 桌面 sidecar、launchd、端口、data-dir：看 `docs/desktop-app.md` 和 `docs/launchd.md`。
- 测试和 CI：看 `docs/testing.md`。

涉及内核层、状态机层、持久化、daemon 编排、消息投递、审批/发送策略、cursor、并发或恢复机制的 PR，必须同时更新对应设计文档。文档不要只复述代码，要写清楚背景、不变量、状态归属、失败模式和取舍。

## 改代码时的边界

按最窄 owner 修改：

- 新 CLI flag/command：入口在 `cmd/cc-stand`，可复用逻辑放到 `bridge/` 或 `dingconfig/`。
- 新 config 字段：改 `dingconfig.Config`，补默认值、校验、兼容说明和测试。
- 新订阅行为：改 `bridge/`，补状态流转和发送策略测试。
- 新 DWS 能力：改 `platform/dingtalkdws/`，用 fake command 或 mocked command 测试。
- 新控制台能力：先补 `bridge` HTTP API，再做 `web/` UI。
- 新桌面能力：改 `desktop/`，覆盖 sidecar、外部 server、端口和 data-dir 行为。
- 新部署行为：改 `deploy/`，同步 `docs/launchd.md` 或 `docs/desktop-app.md`。

执行 agent 只能返回工程结果，不能直接发送钉钉消息。任何发送都必须经过 `bridge` 的审批和发送策略。

## 敏感数据

不要在代码、测试、文档、日志或 PR 截图里提交：

- DWS token、cookie、auth output。
- 私聊原文、群聊敏感消息、员工个人信息。
- OpenAI/Claude/Qoder 等 agent API key。
- 本机绝对私有路径中带有账号、项目密钥或内部业务信息的部分。

运行时日志使用 `slog`。记录错误前先脱敏 token、secret 和私有消息 payload。DWS 登录和 token 管理交给官方 `dws auth ...` 命令，不要在 cc-stand 里读取、复制或迁移 token。

## 本地验证

默认 PR 门禁按分层测试来跑。先跑确定性测试，不依赖真实钉钉账号、DWS token、真实 agent API key 或桌面系统能力。

```bash
# 包边界 + 公开仓库边界 + 占位符检查
make test-boundary-ci test-public-boundary test-release-placeholders

# 边界检查 + Go 单元
make test-fast

# cc-stand 进程/API 集成测试：fake DWS + 临时 config/data-dir
make test-integration-ci
```

Web 改动需要额外跑：

```bash
cd web
pnpm install --frozen-lockfile
pnpm build
pnpm test
```

`pnpm test` 不是可选项：`web/scripts/*.test.mjs` 里放着跨语言守卫（例如 `inbox-status-parity.test.mjs` 断言 Go 的 `openClass()` 开放集合与 TS 的 `isOpenItem` 白名单相等）。只 build 不 test，这类漂移不会有任何门禁响。

发布或较大改动再跑：

```bash
make test-full
make test-release
```

如果某个测试暂时无法运行，在 PR 描述里写清楚原因和风险，不要只写“未测试”。

## 代码风格

- Go 代码运行 `gofmt`。
- HTTP handler、轮询、DWS 调用、agent 执行和 sidecar 管理都要支持 `context.Context` 取消。
- 共享状态必须用 `sync.Mutex`、`sync.RWMutex`、`atomic` 或清晰的单 owner channel 保护。
- goroutine 关闭 channel 时，要能看出 channel ownership。
- 一次性 teardown 用 `sync.Once`。
- 错误要带上下文，例如 `fmt.Errorf("dingtalkdws: fetch messages: %w", err)`。
- CLI 文案要短，能指导下一步。
- cc-stand 专属中文文案保持当前产品语言；不要引入新的本地化机制，除非 PR 明确处理。

## Web 和桌面改动

Web 控制台是控制面，不是钉钉聊天客户端。前端只调用 cc-stand API，不复制后端状态流转逻辑。操作页面要紧凑、可扫描，沿用现有 React/Vite/TanStack/Zustand 结构和 UI primitives。

Desktop 是 Tauri shell。生产桌面模式管理自己的 sidecar 生命周期，不要求用户安装 launchd 服务。如果已有外部 cc-stand server 在运行，兼容时应复用并明确显示为外部服务。

## PR 检查清单

提交前逐项确认：

- 改动范围属于 cc-stand，并通过 package boundary 与 public boundary 门禁。
- 没有绕过 `bridge` 审批/发送策略直接发送钉钉消息。
- 没有记录或提交 token、cookie、private message payload 或 credentials。
- 引入或移植第三方/上游代码时，已保留原始 license notice，并按需更新 `THIRD_PARTY_NOTICES.md`。
- 行为、配置、部署、端口、data-dir 或桌面逻辑变化已更新文档。
- 新增行为有对应测试；bug fix 有回归测试。
- 已运行必要验证命令，并在 PR 描述里写清楚结果。

贡献不需要一次做大。能稳定复现一个 bug、补一条回归测试、把一个边界写清楚，都是有效贡献。
