# 参与 cc-stand 开发

欢迎用中文或英文参与。**每个人都可以报告问题、提出想法、分享实践。PR 仅向拥有写权限的仓库协作者（含维护者）和已列入名单的贡献者开放。**

Everyone can report bugs, suggest improvements, and share workflows. **Only repository collaborators with write access (including verified maintainers) and approved contributors may open PRs.** See [who can submit a PR](#pr-policy).

## 选择合适的入口

| 你想做什么 | 从这里开始 |
| --- | --- |
| 提议功能改动或接入新 Agent | 先在 [Ideas](https://github.com/alibaba/cc-stand/discussions/new?category=ideas) 说明场景、期望行为和实际收益。 |
| 咨询安装、配置或使用问题 | 在 [Q&A](https://github.com/alibaba/cc-stand/discussions/categories/q-a) 说明目标和卡住的步骤，解决后可标记有用的回答。 |
| 分享自己做的工具或工作流 | 在 [Show and tell](https://github.com/alibaba/cc-stand/discussions/categories/show-and-tell) 展示脱敏示例和复现步骤。 |
| 交流实践、发起投票或查看公告 | [General](https://github.com/alibaba/cc-stand/discussions/categories/general) 用于交流经验，[Polls](https://github.com/alibaba/cc-stand/discussions/categories/polls) 用于征集意见，[Announcements](https://github.com/alibaba/cc-stand/discussions/categories/announcements) 用于维护者公告。 |
| 报告缺陷或文档错误 | 先[搜索已有 Issue](https://github.com/alibaba/cc-stand/issues)，再[选择对应表单](https://github.com/alibaba/cc-stand/issues/new/choose)。已有同类问题时，直接补充证据。 |
| 报告安全漏洞 | 按[安全政策](SECURITY.md)走[私密报告](https://github.com/alibaba/cc-stand/security/advisories/new)，不要在讨论、Issue、PR 或群聊披露。 |

参与讨论时请遵守[行为准则](CODE_OF_CONDUCT.md)。[维护者](MAINTAINERS.md) 通常在 3 个工作日内初步分类缺陷和功能请求，在 3–5 个工作日内首次评审 PR。涉及核心状态机或发送策略的方案可能需要更多时间。

<a id="pr-policy"></a>

## 谁可以提交 PR · Pull request policy

- **仓库协作者**当前拥有本仓库的 Write、Maintain 或 Admin 权限时，可直接提交 PR。
- **维护者**必须同时列在 [`.github/MAINTAINERS`](.github/MAINTAINERS) 中，并且当前拥有本仓库的 Write、Maintain 或 Admin 权限；除提交 PR 外，还拥有将未列名外部 PR 重开作为单次例外的权限。
- **其他贡献者**必须已列在 [`.github/APPROVED_CONTRIBUTORS`](.github/APPROVED_CONTRIBUTORS) 或动态受邀名单（`pr-gate-allowlist` 分支）中。维护者根据可信的既往工作主动维护名单，不接受申请；经核验的维护者也可在 Discussion 或 Issue 评论中回复 `/approve`（默认授权楼主）或 `/approve @username` 自动加入动态名单，回复 `/revoke @username` 撤回。请勿为加入名单提交 Issue、讨论或 PR。
- **未列名的外部 PR 会自动关闭**，包括文档、小修复和草稿。报告缺陷、讨论获得支持、收到评论或完成实现，都不会取得提交资格。仅经核验的维护者可以重开某个 PR 作为单次例外。请勿抱着等待重开的想法先提交 PR。

Collaborators who currently have write, maintain, or admin access on this repository may open PRs directly. A verified maintainer must be listed in [`.github/MAINTAINERS`](.github/MAINTAINERS) and currently have write access or higher; only a verified maintainer can reopen an unapproved external PR as a one-time exception. Other contributors must be on [`.github/APPROVED_CONTRIBUTORS`](.github/APPROVED_CONTRIBUTORS). Maintainers invite contributors based on trusted prior work and do not accept applications. Issues, discussions and comments cannot authorize PRs. Unlisted contributors’ PRs close automatically.

本仓库的 Dependabot 和 GitHub Actions 自动化 PR 不受上述人员名单限制。

## 提交与评审

列名只允许提交 PR，不授予维护权限，也不保证方案获采纳。功能改动和新 Agent 仍请先到 [Ideas](https://github.com/alibaba/cc-stand/discussions/new?category=ideas) 讨论。

1. [Fork 仓库](https://github.com/alibaba/cc-stand/fork)，从目标基线分支创建主题分支（常规功能与修复基于 `main`；大版本重构如 4.0 基于对应开发分支 `dev/4.0`；历史大版本补丁基于对应 `release/*` 分支）。按[本地验证](#本地验证)记录复现步骤、命令和结果。
2. 向对应目标分支（日常为 `alibaba/cc-stand:main`，大版本开发为 `alibaba/cc-stand:dev/4.0`，维护补丁为对应 `release/*`）提交 PR，说明改动范围，附上相关 Issue 或讨论链接（如有），详细分支规范见 [版本与发布流程](docs/release-versioning.md#分支模型与协作规范)。
3. 查看 Checks 和 CLA Assistant 留言。若 `license/cla` 提示未签署，请本人阅读并按提示处理。已签署但仍在等待时，可点留言中的 `recheck`。提交时的 DCO 签名和 CLA 分别处理。
4. 维护者按 [CODEOWNERS](.github/CODEOWNERS) 中的目录分工评审。修改实现后，请在 PR 中补充最新验证结果。等待评审的 PR 不会因长期无活动被自动关闭。

## 本地开发环境

准备 Git、GNU Make 和 Go 1.25+。开发 Web 控制台和运行跨语言校验时，建议使用 Node.js 24 和 pnpm 10。将下面的 `YOUR_GITHUB_USER` 换成自己的 GitHub 用户名。

```bash
git clone https://github.com/YOUR_GITHUB_USER/cc-stand.git
cd cc-stand
git switch -c fix/reproduce-issue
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
- `npm/`：下载并启动对应平台程序的 npm 启动器。
- `docs/`：架构、状态机、部署、测试和已知约束。

不要恢复已经删除的旧产品入口、legacy TOML 配置或第二套发送编排。当前 `cmd/cc-stand` 直接编译十五个 Agent（`antigravity`、`claudecode`、`codex`、`cursor`、`deepseek`、`hermes`、`kimi`、`openclaw`、`opencode`、`pi`、`qoder`、`qoderclicn`、`qwen`、`qwenwork`、`traecli`）；新增 Agent 必须先按 `docs/agent-adapter-integration.md` 评估稳定 ACP endpoint。

## 报告缺陷和提出建议

请先搜索已关闭和开放的 Issue。遇到可复现的缺陷时，请用最短的步骤描述问题。暂时无法复现时，可先在 [Q&A](https://github.com/alibaba/cc-stand/discussions/categories/q-a) 求助。

- cc-stand 版本或 commit（`cc-stand --version`）。
- 操作系统和启动方式：npx / npm、GitHub Packages、Release 二进制、launchd、Desktop 或源码运行。
- 使用的命令和配置入口，例如 `cc-stand server --config ... --data-dir ...`。
- 复现步骤，越小越好。
- 预期行为、实际行为和对工作的影响。
- 相关日志，但必须先删除 token、cookie、DWS auth output、私聊原文和其他敏感信息。

在 Ideas 提交功能建议时，请说明以下内容。

- 这个功能服务哪类个人工作消息流或工作台操作，涉及哪些消息平台。
- 默认发送策略应该是审批还是自动发送。
- 是否会影响现有配置、状态文件、端口、data-dir 或 launchd/Desktop 行为。
- 是否需要新的设计文档或更新现有设计文档。

## 提交规范与开 PR 前

提交信息建议使用 Conventional Commits（如 `feat(bridge): ...`、`fix(dws): ...`、`docs: ...`）并附带 DCO `Signed-off-by`（`git commit -s`）。

请在 [PR 模板](.github/PULL_REQUEST_TEMPLATE.md) 中说明以下内容。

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

以下命令从仓库根目录运行。先用合成数据、临时目录和 fake DWS 验证，日常测试无需登录真实钉钉或提供 Agent 密钥。

| 改动范围 | 验证方法 |
| --- | --- |
| 所有改动 | `git diff --check` 和 `make test-boundary-ci test-public-boundary test-release-placeholders`。检查前将新增文件加入 Git 暂存区，确保扫描覆盖这些文件。 |
| 文档、截图或示例 | 预览改过的页面，点开链接，验证示例命令，检查截图是否脱敏。 |
| Go 代码 | 用 `gofmt` 格式化，运行 `make test-unit-ci`。也可用 `make test-fast` 一并运行边界和单元测试。 |
| CLI、daemon、HTTP API 或 DWS | `make test-integration-ci`。涉及 DWS 账号选择时加跑 `make test-dws-profile-release-gate`。 |
| Web、官网或前后端共享状态 | `(cd web && pnpm install --frozen-lockfile && pnpm build && pnpm test)`。演示页改动再跑 `(cd web && pnpm demo:build)`。 |
| npm 启动器 | `npm --prefix npm test` 和 `npm pack ./npm --dry-run`。核对包内文件，无需发布。 |
| 大范围改动或发版 | 先安装 Web 依赖，再运行 `make test-full`。发版用 `make test-release`，已包含完整测试。 |

Web 测试会核对 Go 和 TypeScript 的状态定义。涉及 Agent 核心交互时，按[分层验证说明](docs/agent-interaction-verification.md)记录各层结果，真实消息发送需要单独授权。更多命令见[测试说明](docs/testing.md)。

PR 里写清楚命令、观察到的结果和未覆盖的风险。例如「修复前同一条消息产生两条草稿，修复后只产生一条。已用 fake DWS 复现，未发送真实消息」。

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

- 我拥有本仓库写权限（含经核验的维护者）或已列入贡献者名单。
- 改动范围属于 cc-stand，并通过 package boundary 与 public boundary 门禁。
- 没有绕过 `bridge` 审批/发送策略直接发送钉钉消息。
- 没有记录或提交 token、cookie、private message payload 或 credentials。
- 引入或移植第三方/上游代码时，已保留原始 license notice，并按需更新 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。
- 行为、配置、部署、端口、data-dir 或桌面逻辑变化已更新文档。
- 新增行为有对应测试；bug fix 有回归测试。
- 已运行必要验证命令，并在 PR 描述里写清楚结果。

贡献不需要一次做大。能稳定复现一个 bug、补一条回归测试、把一个边界写清楚，都是有效贡献。
