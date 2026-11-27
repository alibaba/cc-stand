# 历史：前三阶段解耦计划与证据

此文件记录当时的计划、包数和验证。当前状态见 [解耦设计](../cc-connect-decoupling.md)。

# cc-stand 上游解耦设计与实施记录

状态：Phase 1–3 已实施，Phase 4–5 延后
审计基线：`origin/main@11f84a2c`（2026-08-05）

## 目标与定义

本轮目标是让 cc-stand 的产品入口、运行依赖、构建和测试不再携带未使用的通用多平台桥代码，
同时保留必要的代码来源和许可证记录。

这里区分两件事：

- **代码血缘**：部分 Agent adapter 和运行时基础类型来源于既有开源项目。这是事实，继续记录在
  `THIRD_PARTY_NOTICES.md`、`UPSTREAM.md` 和历史文档中。
- **工程依赖**：cc-stand 是否还会编译、测试、发布或运行旧入口、旧平台和旧配置链路。本轮
  Phase 1–3 删除这部分依赖。

完成前三阶段不等于完成全仓改名。`core/` 的最小化和 Go module identity 迁移分别留到
Phase 4、Phase 5。因此现阶段不得宣称仓库中已经没有旧 module path 或上游实现痕迹。

## 阶段状态

| 阶段 | 状态 | 本轮结果 |
| --- | --- | --- |
| Phase 1：建立边界 | 已实施 | 在 Linux/macOS/Windows 固化 13 包运行依赖与 14 包仓库面，并建立路径、依赖、品牌和 UI 门禁 |
| Phase 2：清理活跃残留 | 已实施 | Claude 只接收 bridge prompt；新 staging 使用 `.cc-stand`；Codex client identity 改名 |
| Phase 3：删除不可达上游面 | 已实施 | 删除旧入口、TOML 配置、通用 daemon、未选 Agent/平台及其测试；收紧 Makefile/CI |
| Phase 4：抽取最小 Agent Runtime | 延后 | 见“后续 Phase 4” |
| Phase 5：迁移 canonical module path | 延后 | 见“后续 Phase 5” |

## 运行依赖基线

`go list -deps ./cmd/cc-stand` 允许依赖的本仓库包固定为：

```text
a2a
agent/claudecode
agent/codex
agent/loopat
agent/opencode
agent/qoder
bridge
cmd/cc-stand
cmd/cc-stand/tui
core
dingconfig
internal/textutil
platform/dingtalkdws
```

新增本地运行依赖必须先说明 owner、产品必要性和发送边界，再更新门禁 allowlist。不能通过恢复
旧入口或宽泛平台目录来绕过评审。

## 不变量

本次删除和后续两阶段都必须保持：

- `bridge` 是模型提示词协议和钉钉聊天发送的唯一 owner。
- Execution 只返回工程结果，不得直接产生聊天发送、表情、待办或撤回副作用。
- `send_policy`、revision/CAS、action 幂等、`sending/unknown` 恢复语义不变。
- server/daemon 对同一 data dir 保持单写者。
- 配置只使用 `dingconfig` YAML；DWS token、cookie 和认证输出仍由官方 DWS 管理。
- 产品入口只注册 Claude Code、Codex、LoopAt、OpenCode 和 Qoder。
- 模型可见 prompt、tool protocol 或 adapter prompt delivery contract 变化时，旧 session 不得继续
  以兼容 session 恢复。
- 新附件和图片只通过受限写入口写入 workspace 的 `.cc-stand/`；`.cc-stand`、staging 子目录或
  目标文件是 symlink/reparse point 时必须失败关闭。旧 `.cc-connect/` 内容不搬迁、不删除、
  不重新写入；仅在 fork 时作为只读兼容目录排除，防止复制历史敏感附件。

## Phase 2：活跃残留处理

### Claude prompt 所有权

旧 Claude adapter 在 bridge 提供的完整 `--system-prompt` 之外，还会隐式追加一段通用桥提示词。
该段提示词声称普通终端文本会自动发送，并暴露当前产品不存在的发送、定时和 relay 命令，和
cc-stand 的 Action Plan 协议直接冲突。

处理后，Claude 只接收 bridge 传入的 system prompt。这个变化同时作用于 Proxy 和 Execution。
Claude adapter 的 prompt-delivery contract 进入 runtime fingerprint；旧记录缺少或不匹配该
contract 时必须 fresh start。命名/脱离式 Execution 的独立 session record 也携带相同契约：
已有命名 session 会清空旧 provider context 后 fresh start，旧契约 source 不允许 fork。

当前契约产生的 Claude provider session ID 使用版本化、旧二进制不可作为进程参数使用的 envelope
持久化。这样回滚到不了解新契约的旧二进制时会失败关闭，而不会静默恢复新上下文。Execution event
和终态/等待输入 callback 同时携带 `exec_id` 和 prompt contract；只有 registry 中当前 running run
与两者都匹配时才允许更新 provider session ID，避免迟到的旧 callback 在 cutover 后恢复旧上下文。
contract 不匹配时仍正常关闭或暂停对应 run，只丢弃不可信的 provider session ID。对外状态和当前版本
resume/fork 会透明解码真实 provider session ID。

### Workspace staging

文件和图片的新写入统一为：

```text
<workdir>/.cc-stand/attachments/
<workdir>/.cc-stand/images/
```

迁移采用“新写新路径、旧文件原地保留”的策略。自动移动或删除旧目录可能触碰用户项目中的
敏感附件、symlink 或仍被历史 session 引用的绝对路径，因此明确禁止。

所有保留 Agent adapter 和通用附件必须通过 `core` 的 workspace artifact 写入入口落盘。从 workspace 根以下开始，
`.cc-stand`、`attachments` / `images` 以及已存在的目标文件只要是 symlink，就拒绝本次 staging；
Windows 上对任意 `FILE_ATTRIBUTE_REPARSE_POINT` 同样失败关闭。写入使用 workspace-root 约束的
文件操作，即使目录在检查后被并发替换，也不能越出 workspace。workspace 根路径本身可由调用方
通过 symlink 选定，但其内部 staging 链不得包含链接或 reparse point。Windows junction 的真实运行
验证需要 Windows host，本轮只完成专用检测测试和 amd64/arm64 交叉编译。

### Codex client identity

Codex app-server handshake 和 runtime config reader 使用 cc-stand client name/title。该元数据不进入
模型 prompt、thread ID 或 session fingerprint，无需额外轮换。

## Phase 3：删除范围

删除的产品外代码包括：

- `cmd/cc-connect/`、legacy TOML `config/`、通用 `daemon/`、根部旧 TOML embed/example；
- 未被入口选择的 Agent：ACP、Antigravity、Copilot、Cursor、Devin、Gemini、iFlow、Kimi、Pi、tmux；
- 除 `platform/dingtalkdws` 外的通用 bot platform；
- 只验证上述入口/平台的 blackbox、旧 integration、e2e、performance、mock 和 release-local tests；
- 旧安装文档、旧 issue 模板、上游赞助配置、未引用的赞助/banner 素材、旧 provider preset 和
  失效的未验证清单。

保留 `deploy/install-launchd.sh` 及其测试、`tests/ccstand/integration`、Web/Desktop、A2A、五个
Agent adapter、`bridge`、`dingconfig`、`platform/dingtalkdws` 和当前仍需的 `core`。删除内容可从
Git 历史恢复，不迁移任何用户数据。

Web 的 Agent fallback 和模型选择器也只保留 Claude Code、Codex、LoopAt、OpenCode、Qoder，避免
后端代码删除后控制台仍生成不可运行的配置。

## 自动门禁

`scripts/check-cc-stand-boundary.sh` 是 Phase 3 门禁，负责：

1. 在 Linux、macOS、Windows amd64 对比 `cmd/cc-stand` 的 13 包精确运行依赖图，并冻结包含
   `deploy` 的 14 包仓库编译面；
2. 拒绝旧入口、旧配置、旧 daemon、未选 Agent/平台路径重新出现；
3. 拒绝 Go 源重新 import 已删除包，或活跃产品路径重新引用 deferred `AgentSystemPrompt`；
4. 检查 `go.mod` 不再携带已删除平台的 SDK，并要求 module files tidy；
5. 拒绝 Web 选择器重新出现已删除 Agent，或产品面重新写 `.cc-connect`、使用 `CC_CONNECT_*`、
   暴露旧工具命令和旧发布 URL。

Go module 声明和内部 import 暂时使用旧 module identity，是 Phase 5 的显式例外。fork 对
`.cc-connect` 的排除是唯一运行代码例外：它只读、不创建，目的是防止旧附件被复制。来源与
许可证文档中的名称属于 provenance，不是产品依赖。

Phase 4–5 完成后启用 final strict scan：除 `THIRD_PARTY_NOTICES.md`、`UPSTREAM.md`、
`CHANGELOG.md` 和明确归档的历史/验证记录外，全仓不再允许旧 identity。

## 失败模式与回滚

- **误删仍需包**：`go list`、跨平台 build、全包 unit/race 和进程集成测试会失败；从本分支父提交
  精确恢复该文件，先补入依赖设计再决定是否保留。
- **旧 Claude session 被误恢复**：contract mismatch 必须失败关闭或 fresh start；不得用忽略 hash
  的方式“兼容”。持久化失败沿用既有事务回滚。
- **附件路径回退或越界**：门禁和 adapter 测试必须阻止新写旧目录；workspace 内 staging 链出现
  symlink/reparse point 时不得跟随，写入失败或跳过本地副本。不得用自动迁移或放宽路径检查修复。
- **发送行为变化**：L1/L2 出现未计划 DWS write、Execution 直发或绕过 approval 时立即回滚
  prompt/session 变更，不用放宽 oracle。
- **module tidy 删除过多依赖**：以保留的 13 包、部署测试和产品集成测试为准恢复真实依赖，不能
  为了保留历史 SDK 而添加空白 import。

## 验证等级与证据

本变更包含系统提示词和 session compatibility 变化，整体按 L3 风险记录：

- L1：确定性测试覆盖 Claude argv、Proxy/inline/named Execution session cutover、staging 路径、
  traversal 与 symlink ancestor 拒绝、fork exclusion、Codex identity、边界脚本、build/vet/unit/race/
  Web/跨平台构建。Windows reparse-point 检测至少需要交叉编译；真实 junction 运行验证未执行时必须
  明确记录 `NOT RUN`。
- L2：必须使用生产 Claude adapter 和 fake DWS 回放 reply、ignore、schedule、附件与 Execution
  场景；断言 argv 不含旧工具协议，真实 DWS 写入为 0。
- L3：真实钉钉最小链路需要单独外部写入授权。未获得授权时记录为 `NOT RUN`，不能把 fake DWS
  结果写成真实链路证据。

本轮用户明确指定 L2 使用 Codex，并授权 L3。Codex L2 已用生产 adapter 和实际 bridge prompt 覆盖
reply、ignore、scheduler 触发的 proactive、附件与 Execution 零聊天发送，fake DWS 写入为 0；它只
证明 bridge prompt/Action Plan/DWS 边界，不能替代 Claude adapter 动态回放，因此 Claude 动态 L2
仍明确记录为 `NOT RUN`，L1 argv 契约继续承担确定性门禁。L3 使用当前工作树的独立临时 server、
approval 和授权隔离测试群，只批准一次精确 Action Plan；本地唯一 attempt 为 `sent`，远端唯一 marker
恰好 1 条且消息/会话匹配。测试后生产配置、launchd、health 和运行 commit 均未变化，临时私密目录
已清理；真实 DWS 写入 1，部署 0。详细脱敏证据见 `agent-interaction-verification.md`。

最终执行结果同步记录在 `docs/agent-interaction-verification.md`。

## 后续 Phase 4：抽取最小 Agent Runtime

**Status: deferred**

### Entry criteria

- Phase 3 门禁持续为绿，运行依赖图无漂移；
- 完成五个 Agent 和 bridge 对 `core` 符号的逐项使用清单；
- 为 session、event、permission、context usage、spawn/redaction、attachment staging 和 registry
  定义最小稳定契约；
- 单独评审包名和公开/内部 API 边界。

### 当前债务

`core` 仍编译通用 Platform、Engine、cron/relay、i18n、web manager、updater/provider preset
远端 URL 等旧实现，也保留旧 module identity 和历史文案。删除本地 `provider-presets.json` 不代表
这些 deferred 远端 preset 代码已经移除。它们不在 cc-stand 运行入口上，但增加依赖和测试面。

### 目标依赖图

```text
cmd/cc-stand -> bridge -> minimal agent runtime <- selected agent adapters
                       -> dingconfig
                       -> platform/dingtalkdws
```

目标 runtime 不拥有平台发送、审批、daemon 或产品配置。完成后删除 legacy `core/`，或将唯一保留
的最小包改为经评审的新名字。

### 验收与回滚

- `go list -deps ./cmd/cc-stand` 不再包含 legacy `core`；
- 五个 Agent、bridge unit/race、进程集成和跨平台 build 全绿；
- final dependency audit 证明旧 Platform/Engine/cron/relay 不可达且不再编译；
- 迁移按小提交逐 adapter 进行，任一 adapter 行为回归时可独立回退，不同时改 module path。

## 后续 Phase 5：迁移 canonical module path

**Status: deferred**

### Entry criteria

- Phase 4 完成并稳定一个发布周期；
- 仓库 owner 决定 canonical Go module path，以及内部仓库与可能的公开镜像策略；
- 盘点脚本、npm metadata、文档链接、生成产物和外部消费者；
- 明确是否需要临时兼容 module 或一次性 breaking migration。

### 实施与验收

统一修改 `go.mod`、所有 Go import、构建脚本和仓库 metadata；清理 preset/upstream URL 的运行时
依赖；启用 final strict identity scan。验收至少包括 `go mod tidy -diff`、全包 unit/race、Web、
macOS/Linux/Windows build、npm tests 和发布产物检查。

module rename 与 Phase 4 分开实施。失败时回退 module identity，不恢复已经删除的旧产品入口或平台。
