# Epic: cc-stand 支持本机 Hermes Agent

> 状态：Phase 1 实施中 ｜ 负责人：TBD ｜ 关联验证规范：`docs/agent-interaction-verification.md`
>
> Phase 0 已完成（hermes-agent v0.18.2 本机实测，结论见文末附录；
> `--in` / `--source` 两个 flag 在 v0.18.2 不存在，下文调用模型已按实测调整）。
>
> ## 当前契约（2026-08-26 起，全文唯一口径）
>
> **第 1–3 条原为 2026-08-19 口径，已被 `specs/epic-fixed-hermes-proxy.md` 的当前契约取代；
> 按本文自身纪律（冲突时以契约块为准、就地改正）在下方就地更正，变更史见文末。**
>
> 1. **本机 hermes v0.20.0 的 `-z` one-shot 入口没有任何续接通道。** `--resume` 被
>    argparse 收下后在 oneshot 分发路径静默丢弃（`hermes_cli/main.py`
>    `if getattr(args, "oneshot", None)` 只转发 prompt/model/provider/toolsets/usage_file；
>    `_run_and_exit_oneshot` 与 `hermes_cli/oneshot.py` `run_oneshot` 签名均无 resume）。
>    adapter `buildArgs` 仍每轮传 `--resume <id>`——argv wiring，成本≈0，上游接线即生效；
>    L1 断言的是 wiring（adapter 传了什么），不是效力（hermes 接受了什么）。
>    2026-08-19「三跳链式实测可用」结论降级为疑似 `session_search` 归因假阳性（未复测，
>    不下定论）。判定方法见 `docs/agent-interaction-verification.md` 2026-08-26 条目。
> 2. **`waitTurn` 的「只有交付了结果的轮次才推进 sessionID」不变量保留**，语义从
>    「续链目标」更正为「本轮真实会话 id」：用于控制台展示、handoff trail、rotation 记账
>    与 `hermes --tui --resume <id>` 人工回看（chat 路径，可续接）。
> 3. **跨轮连续性 100% 由 `StatelessTurns()` bootstrap 承担**（不是兜底，是唯一通道；
>    每轮前置 system prompt/协议段是唯一协议载体）。移除声明的前提：上游接上 `-z` 续接**且**承载可检测。
> 4. ~~**hermes 仍只能承担 execution 角色**~~ **已过期（2026-08-27 就地更正，按本块自身纪律）**：
>    hermes proxy 封禁已于 2026-08-27 解除——投递游标修复（T2）消除翻转后，续调研判定 chatter 门禁失败为
>    场景载体与安全规则冲突（08-17 同形判例）；owner 拍板新增中性载体场景 `simple_ack_while_proxy_running`
>    并重定义门禁（`correction_while_proxy_running` + 新场景），两场景各干净 3/3 + codex 基线，
>    `proxyRoleUnsuitable` hermes 条目删除，`agent set-default hermes` 不再拒绝。证据链见
>    `docs/agent-interaction-verification.md` 2026-08-27 系列条目与 `specs/epic-fixed-hermes-proxy.md` 附录 C。
>
> 全文如与上述四条冲突，以上述为准，并请就地改正而不是再叠一层更正。
>
> ### 结论变更史（保留，因为这个功能的假阳性史本身是证据）
>
> - **2026-08-15 Phase 0**：附录第 2 条初判「`--resume` 在 `-z` 下有效」。
> - **2026-08-16 复测**：上条判为**假阳性**并推翻——当时版本 `-z` 静默丢弃
>   resume，模型看起来"记得"是它自行翻了旧记录。由此得出「每轮都是独立上下文」，
>   并把「每轮全新会话 + `cc-stand history` 查历史」定为正式设计。
> - **2026-08-19 再复测**：v0.18.2 上 `-z --resume` **确实生效**（三跳链式实测，
>   与 2026-08-16 的测法差别见附录第 2 条）。2026-08-16 那套「无续接」结论及其
>   衍生设计（no-resume fallback 为正式设计、"没有 resume 轮"）**全部作废**，
>   已按当前契约就地改写。
> - **2026-08-26 更正**：对本机 v0.20.0 的源码+实测联合核实时证实 `-z` oneshot 丢弃
>   `--resume`——上条「续链可用」被撤销（v0.18.2 结论降级为疑似假阳性，未复测不下定论），
>   契约块第 1–3 条已就地更正。判定方法与完整证据见
>   `docs/agent-interaction-verification.md` 顶部 2026-08-26 条目；修复路线（中断分支不推进投递游标 →
>   两场景 3/3 门禁重跑 → ACP 有状态通道）见 `specs/epic-fixed-hermes-proxy.md`。
>
> 详见 `docs/agent-interaction-verification.md` 顶部 2026-08-26 与 2026-08-19 条目。

## 背景

cc-stand 当前编译入口 `cmd/cc-stand` 只导入 5 个 agent：`claudecode`、`codex`、
`loopat`、`opencode`、`qoder`（见 `cmd/cc-stand/main.go` blank imports 与
`scripts/check-cc-stand-boundary.sh` allowlist）。用户本机已安装 Hermes Agent
（`~/.hermes-bundle/wrapper/hermes`，hermes-agent v0.18.2），希望把 hermes 作为
cc-stand 的可选 proxy/execution agent。

Hermes 是 Nous Research 的开源编码 agent，CLI 提供面向程序化调用的入口：

- `hermes -z <prompt>`：脚本化 one-shot，stdout 只有最终回答，无 banner/spinner；
- `--usage-file <path>`：运行结束写 JSON 报告（含 `session_id`、token、cost、
  `completed/failed`），失败也会写；
- `--resume <session_id>` / `-c`：按 SQLite session store（`~/.hermes/state.db`）恢复会话
  ——**`-z` one-shot 路径同样有效**（v0.18.2 实测，见附录第 2 条）；resume 出来的是
  一条**新 session**（fork 语义），不是在旧 session 上追加；命中不存在的 id
  不报错，静默开新会话。adapter 只用 `--resume`，不用 `-c`；
- `--in <dir>`：指定工作目录并限定 resume 查找范围；
- `--yolo`：跳过危险命令审批（对应 cc-stand 的 `bypassPermissions`）；
- `--source tool`：session 来源标记，第三方集成不污染用户会话列表；
- `-m/--model`、`--provider`、`-t/--toolsets`、`-s/--skills`、`--max-turns`；
- `hermes acp`：ACP server 模式；`hermes serve`：headless 后端（未来富会话候选）。

## 目标

1. 新增 `agent/hermes` adapter，让 `agents.*.type: hermes` 可用于 `execution`。
   ~~`subscription_proxy` 已在 2026-08-17 CR 复审后收窄为「不支持」~~
   **2026-08-19 解禁尝试未过门禁，封禁维持**：hermes v0.18.2 的 `-z --resume`
   实测可用，adapter 已接入 fork 链续接（每轮从 usage JSON 回读 session_id），
   但重跑 L2 只拿到 correction 3/3、chatter 1/3，未达解禁门槛 3/3（被中断半轮
   无 usage 报告，替代轮无 id 可续）。历史原因、取舍与实测数据见
   `docs/agent-interaction-verification.md` 顶部 2026-08-19 条目。
2. 接入全部产品面：入口注册、构建边界、Web 控制台、doctor、配置文档、部署文档。
3. 不改变默认 agent（仍为 `claudecode`），hermes 为显式选择项。
4. 保持核心不变量：execution agent 只返回结果，所有钉钉发送仍走 bridge 审批与
   `send_policy`，adapter 不触碰 DWS 发送路径。

## 非目标

- 不恢复任何已删除的上游 agent / 通用 bot 平台。
- 不做 hermes gateway（Discord/Telegram 等）方向的反向集成。
- 不迁移、读取或记录 `~/.hermes` 下的凭据（`.env`、auth token）。

## 总体设计

### 调用模型（Phase 1，MVP）

参考 `agent/qoder` 的「每轮 spawn + session_id resume」模型（而非 claudecode 的
常驻进程模型），因为 hermes 的程序化入口就是 one-shot：

```text
Send(prompt)
  └─ exec hermes -z <prompt> \
        --yolo                       # v1 恒带（normalizeMode 归一）
        [-m <model>] [--provider <p>]
        --usage-file <tmp>/usage.json
     （cwd = work_dir；v0.18.2 无 --in/--source flag，见附录）
        [--resume <session_id>]        # 2026-08-19 起：存在 session id 时追加
     （fork 语义：每轮从 usage JSON 回读新 id 续链，首轮不传；
      原「不传 --resume」决策已随 v0.18.2 实测推翻，见附录第 2 条的再更正）
  └─ stdout        → 最终回答文本 → ResultEvent
  └─ usage.json    → session_id（供控制台展示与人工回看）；token 统计
  └─ exit code/failed → ErrorEvent
```

关键决策：

| 决策点 | 结论 | 理由 |
| --- | --- | --- |
| 入口命令 | `hermes -z` | stdout 干净（只有最终回答），`--usage-file` 提供 session_id；proxy 的副作用走 `cc-stand reply/execute` CLI，不依赖回答文本 |
| 会话连续性 | ~~无~~ **2026-08-19 起：`--resume <session_id>` fork 链** | 2026-08-16 曾推翻「resume 可用」（当时版本 `-z` 静默丢弃）；v0.18.2 三跳链式实测可用，每次 resume 铸新 session id，adapter 每轮从 usage JSON 回读续链。**只有交付了结果的轮次才进链**：usage 解析失败、非零退出、`usage.failed` 无输出都保持最后一条已完成的 id，避免续到未落库的 fork 被静默开成新会话。`StatelessTurns()` 声明保留作断链兜底。usage 里的 session_id 同时供控制台展示与 `hermes --tui --resume <id>` 人工回看 |
| 权限模式 | v1 只支持 yolo（`--yolo`），映射 `bypassPermissions/yolo/bypass`，`auto` 亦归一为 yolo | one-shot 进程无法响应交互式审批；非 yolo 会挂死。归一逻辑在 adapter `normalizeMode`（注意 qoder 把未知模式兜底为 `default` 而非 yolo，hermes 不能照搬该行为） |
| system prompt | hermes 实现 `SystemPromptSupporter` 返回 `true`；adapter 在 `Send()` 每轮前置 system prompt + 协议段；AGENTS.md 仅作 hermes 原生行为的辅助通道 | engine 消费方（`core/engine.go` `setupMemoryFile`/`cmdBind`）只做类型断言、忽略返回值——实现接口即视为「原生注入」，不会再往 memory 文件写协议；hermes 无 append-system-prompt 类 flag，只能由 adapter 自己负责。机制二选一，不可混用 |
| session 隔离 | v0.18.2 无 `--source` flag，cc-stand 会话会出现在用户 `hermes sessions` 列表；靠 session_id 前缀可辨认，可接受 | Phase 0 实测无该 flag；后续 hermes 版本若提供再启用 |
| 工作目录 | 进程 cwd（`cmd.Dir = work_dir`） | v0.18.2 无 `--in` flag，hermes 以 cwd 为项目作用域 |
| 二进制定位 | `exec.LookPath("hermes")`，支持 `options.hermes_bin` 覆盖 | 本机 hermes 在 `~/.hermes-bundle/wrapper/hermes`，需允许显式路径，launchd 环境下尤其重要 |
| 事件流 | v1 只发 Result/Error 事件，无工具过程事件 | `-z` 不输出中间过程；工具进度留给 Phase 3（ACP/serve） |

### 能力接口映射

| core 接口 | hermes 实现 |
| --- | --- |
| `Agent.Name/StartSession` | 必须 |
| `AgentDoctorInfo`（`CLIBinaryName/CLIDisplayName`） | `"hermes"` / `"Hermes"`。注意：实现该接口**不会**让 `cc-stand doctor` 自动检查 CLI——`core.AgentDoctorInfo` 服务的是上游 `core/doctor.go`，`cmd/cc-stand` 的 doctor 曾把 `claude` 写死。现由 `checkConfiguredAgents` 遍历配置里的 agent 并用 `core.CreateAgent` 探测（构造失败即"未安装"，携带 adapter 自己的安装提示），本接口只用于补充展示名与二进制名 |
| `ModeSwitcher`（`SetMode/GetMode/PermissionModes`） | `default` / `yolo` 两档，同 qoder |
| `SessionEnvInjector` + `SessionEnvIsStartBound` | 透传 env 到子进程 |
| `MemoryFileProvider` | project: `<workdir>/AGENTS.md`；global: `~/.hermes/AGENTS.md` |
| `SkillProvider.SkillDirs` | `<workdir>/.hermes/skills` + `~/.hermes/skills` |
| `ListSessions` | Phase 2：解析 `hermes sessions list`；v1 返回 nil |
| `SessionRotatable` / context usage | **暂不实现，且这是显式的风险接受**。2026-08-19 前的理由（条件 (1)「session 会跨轮次累积上下文」为假、rotate 无对象可转）已随续链接入失效：`--resume` 把上一轮转录带进本轮，上下文确实累积。当前不实现的依据换成 execution 角色短寿命 + proxy 仍配置层封禁 + `StatelessTurns()` 兜底，退出条件与实现路径见 `docs/session-context-cap.md` hermes 小节 |
| `AvailableModels` | 返回空列表（hermes 模型由 profile/provider 决定，`options.model` 透传） |
| `SessionIDValidator` | 明确不实现（opt-in）。hermes resume 命中不存在的 session_id 时静默开新会话（Phase 0 实测，不报错、不串历史），跨 work_dir 串号的最坏后果是丢上下文而非污染；依赖该隔离 + missing-resume 兜底，后续若有静默串历史证据再补实现 |
| `SystemPromptSupporter` | 实现并返回 `true`，语义为「adapter 自行负责每轮注入」，与上表 system prompt 决策一致 |

## 任务拆解

### Phase 0：协议验证 spike（✅ 已完成，见附录）

用本机 hermes v0.18.2 验证以下事实并记录结论（写入 MR 描述或本文档附录）：

1. `hermes -z "..." --usage-file f.json` 的 usage JSON 字段与 `session_id` 是否稳定。
2. `--resume <session_id>` 在 `-z` 模式下是否生效、历史是否完整。
3. `--yolo` 在 `-z` 下是否完全消除审批阻塞；无 `--yolo` 时遇危险命令的失败形态。
4. AGENTS.md / memory 注入在 `--resume` 轮是否仍然生效（对照 qoder resume 丢
   system prompt 的教训，见 `agent/qoder/session.go` 注释）。
5. `--source tool` 的会话是否不出现在 `hermes sessions list`。
6. 取消语义：SIGTERM/SIGKILL 对 hermes 进程树的清理行为（对应 `proc_unix.go` 处理）。

产出：确认 Phase 1 调用参数组合；若任一项不符，调整「总体设计」表格。

### Phase 1：MVP adapter（预计 1 个 CR）

1. **`agent/hermes/` 新包**
   - `hermes.go`：`init()` 注册 `core.RegisterAgent("hermes", New)`；实现上表
     接口；`normalizeMode` 作为权限归一**主防线**：`bypassPermissions/yolo/bypass`
     及 `auto` 一律归一为 yolo（`auto` 命中时 slog 告警，one-shot 进程无法响应
     交互式审批）；`New` 里 `LookPath` 失败给出可操作错误（参考 qoder 的安装
     提示文案）。
   - `session.go`：每轮 spawn、usage-file 解析、session_id 原子存储、
     Result/Error 事件、`context.Context` 取消；`Send()` 每轮前置 system prompt
     与 proxy/execution 协议段（含 relay/cron 场景），实现
     `SystemPromptSupporter` 返回 `true`。
   - `proc_unix.go` / `proc_windows.go`：进程组 kill（复制 qoder 模式）。
   - 测试：参数构造、mode 归一化、usage JSON 解析、session_id 采集、失败路径
     （全部确定性，用 fake `hermes` 脚本，参考 `agent/qoder/qoder_test.go` 与
     `proc_unix_test.go` 的既有手法）。
2. **入口注册**：`cmd/cc-stand/main.go` 增加 `agent/hermes` 包的 blank import（模块路径与其他 agent 一致）；
   `cmd/cc-stand/main_test.go` 增加 hermes 注册断言（仿 opencode 用例）。
3. **构建边界**：`scripts/check-cc-stand-boundary.sh` 把 `agent/hermes` 加入
   allowlist（模块列表、expected imports、两处 grep 扫描路径，共约 5 处）。
4. **Web 控制台**：`web/src/lib/labels.ts` `FALLBACK_AGENT_TYPES` 加 `"hermes"`
   （保持字母序），同步 `web/src/lib/labels.test.ts`；`cd web && npm run build`。
5. **dingconfig**：确认 `AgentConfig.ToOptions` 透传无需改动。注意
   `ApplyDefaults` 中 `claudecode/qoder` 的 `auto → bypassPermissions` 特例
   （`dingconfig/config.go`）只遍历 `subscription_proxy`/`execution` 两个具名
   模板，**覆盖不到订阅级 `proxy`/`execution` override 路径**——因此权限归一
   的主防线在任务 1 的 adapter `normalizeMode`；把 hermes 加入该特例只是可选
   增强（覆盖模板路径的配置观感），不作为防挂死的依赖项。
6. **文档**（同一变更内）：
   - `docs/user-guide/configuration.md`：可用 Agent 类型列表加 `hermes`，给出
     最小配置示例（含 `hermes_bin`、`model`、`provider` options）。
   - `AGENTS.md`：架构一节「只导入 claudecode、codex、loopat、opencode、qoder」
     两处更新。
   - `deploy/install-launchd.sh` 注释与 `docs/launchd.md`：PATH 说明中补充
     `hermes`（脚本本身已烤完整 PATH，仅需文案）。
7. **验证**：`make test-boundary-ci && make test-unit-ci && make test-integration-ci`，
   `cd web && npm run build`，`go vet ./...`。

Phase 1 验收标准：

- [ ] `config.yaml` 中 `agents.execution.type: hermes` 可通过 `cc-stand doctor` 并启动 server。
      ~~并被 `cc-stand agent set-default hermes` 接受~~ **维持必须被拒绝**：set-default
      会同时写 proxy 与 execution 两个角色，而 hermes 不被允许承担 proxy（2026-08-19
      解禁尝试的 L2 重跑未达 3/3，封禁维持），因此该命令报错并指向
      `agents.execution.type` 才是正确行为（`TestValidateDefaultAgentTypeRejectsProxyUnsuitableAgent`）。
- [x] **L2 已覆盖**该路径：`TestHermesModelReplayExecutionRole` 用生产 `cc-stand execute` 跑真实
      execution(hermes)，断言 recorder 里**每一条**调用都是那一条获准的 `doc create`、总数恰好为 1，
      且结果投递进 execution-result Round。proxy 侧是确定性 stub（用生产
      `ResolveProxyTurnContext` + `CommitTurn` 提交 ignore），所以 recorder 里的调用只能归因给
      hermes；「发布形态（codex proxy + hermes execution）可配置」改由单独的 `Validate()` 断言覆盖。
      proxy(hermes) 维持配置层封禁：2026-08-19 解禁尝试的 L2 重跑 chatter 仅 1/3，
      未达门槛，见 `docs/agent-interaction-verification.md` 顶部条目。
- [ ] 真实钉钉链路（L3）仍未做：需 owner 授权，见下表。
- [ ] Web 控制台 agent 下拉出现 hermes。
- [ ] 上述确定性测试全绿。

### Phase 2：体验增强（独立 CR，可拆分）

- system prompt 注入策略验证：Phase 1 已定案「每轮协议前置 + 实现
  `SystemPromptSupporter` 返回 true」（engine 对实现该接口的 agent 不再写
  memory 文件，无第三种机制可选）。Phase 2 范围收敛为：按需评估 AGENTS.md 辅助
  通道（涉及模型可见上下文，按 L2 验证）。
- **验证 resume 轮协议段稳定性（2026-08-19 重新纳入范围）**：此项曾以「没有 resume
  轮」为由作废，该前提已推翻。现在存在 resume 轮，而 hermes 没有 system prompt 注入
  flag，adapter 每轮都重新前置协议段（`turnPrompt`）：续链在场时它与转录内容重复，
  需要验证这种重复是否影响决策稳定性，以及断链轮它是否真的兜住。
- `ListSessions` 对接 `hermes sessions list`。
- **context usage 近似上报 + `SessionRotatable` opt-in（2026-08-19 重新纳入范围）**：
  此项曾以「`-z` 上下文不跨轮累积，rotate 无对象可转」为由作废，该前提已推翻——
  续链会把上一轮转录带进本轮，上下文确实跨轮累积。当前**显式接受风险不实现**
  （execution 角色短寿命 + proxy 仍封禁 + `StatelessTurns()` 兜底），退出条件与
  实现路径见 `docs/session-context-cap.md` 的 hermes 小节，不要再当成"已作废"。
- **跨轮上下文能力**：连续性的主通道自 2026-08-19 起是 adapter 的 `--resume` fork
  链，`cc-stand history` 与 proxy workspace 记忆文件退为兜底。
  **2026-08-17（续链接入前）L2 实测记录，仍然有效地说明兜底通道的成色**：跨轮探针
  通过，但 `cc-stand history` 调用数为 0——**模型不会去查**；真正承载 nonce 的是
  `memory/<日期>.md` 与 `memory/session-summary.md`，即模型自觉做记忆维护，是概率
  保证而非结构保证。这正是不能只靠兜底、需要续链作为结构通道的理由。
  续链接入后的通道归因由 `TestHermesModelReplayCrossTurnContinuity` 从 hermes argv
  里实测 `--resume` 目标（不再用 session id 差异反推，那种反推正是本功能此前的假
  阳性形状），且 resume 链是独立必过门禁，history/memory 仅作归因诊断不得替代
  （2026-08-19 第三轮 CR）。**第四轮 CR 结论收窄、第五轮再收窄**：实测中 nonce 同时在
  StatelessTurns bootstrap 回放里，且 argv 证据无法观测 hermes 是否真加载了转录
  （无效 resume id 静默开新会话，usage JSON 无 parent 指针），该回放只能证明
  resume argv wiring + 唯一 invocation↔result 归属 + bootstrap 组合连续性，不能证明
  转录承载；bootstrap 通道的跨轮恢复由 `bridge/stateless_turn_context_test.go` 确定性
  覆盖。证据见 `docs/agent-interaction-verification.md` 2026-08-17 与
  2026-08-19 条目。
  **2026-08-17 已修（CR 评审意见落地）**：连续性不再依赖模型自觉。新增
  `core.StatelessTurnSession` opt-in，hermesSession 声明该接口，bridge 对这类
  session **每轮**重建 session bootstrap（恢复入口 + memory snapshot + 最近
  消息），而不是只在 fresh session 注入一次。`cc-stand history` 回到「按需深挖更早
  历史」的角色，不再是唯一生命线。
  **2026-08-19 声明语义变更（不是移除）**：当时的声明理由是「每轮独立上下文」，续链
  接入后该理由不再成立；声明保留，理由换成「续链会**静默**断裂」——失效 id 静默开新
  会话、被 kill 的轮次没有 usage 可回读、失败轮按契约不进链。声明保留即让 harness
  每轮重建 bootstrap 兜住断链，代价是续链在场时与转录重复、多花 prompt 预算。设计与失败模式见
  `docs/stateless-agent-turn-context.md`；回归见
  `bridge/stateless_turn_context_test.go`（刻意不写 memory 文件仍要求恢复）。
- `--max-turns`、`--toolsets`、`--skills` 的 options 透传与文档。

### Phase 3（可选）：富会话通道

评估 `hermes acp`（ACP stdio server）或 `hermes serve` 后端，替换每轮 spawn：
工具过程事件流、权限请求交互、更精确的 context 占用。原定「仅当 Phase 1/2 暴露出
one-shot 模型的实际痛点时立项」。

**痛点已经暴露**（2026-08-19 按当前契约改写：动机不再是「`-z` 没有会话续接」——
`-z --resume` fork 链已是设计上的连续性主通道（L2 实测证据级别为 argv wiring +
唯一 invocation↔result 归属 + bootstrap 组合连续性，转录承载未单独证明，见
`docs/agent-interaction-verification.md`）。真实剩余缺口是这两条）：

1. **被中断的半轮**：进程被 kill 时来不及写 usage，替代轮没有 id 可续，续链够不到
   这一轮——这正是 `chatter_while_proxy_running` 仅 1/3、hermes proxy 封禁维持记录的
   那条失败路径（契约第 4 条）。有状态通道把会话保存在常驻进程里，是唯一已知的
   结构性补救。
2. **工具过程事件流、权限请求交互、更精确的 context 占用**：`-z` 只输出最终回答，
   中间过程不可观测，这条与续链无关，仍然存在。

因此本阶段的优先级应上调——但仍需先做产品决策（见下方治理约束）。

治理约束：`agent/acp` 在边界脚本的禁止/删除清单内
（`scripts/check-cc-stand-boundary.sh` 的删除路径清单、legacy import 正则与
agent 字面量扫描三处），`UPSTREAM.md` 明令不恢复已删除的产品面。`hermes acp`
是让 hermes 充当 ACP server、cc-stand 做 client，技术上不必恢复 `agent/acp`
包，但 ACP client 逻辑必须完全内聚在 `agent/hermes` 内，不得 import 或恢复
`agent/acp`，并注意 agent 字面量扫描对 `"acp"` 的命中。此方向立项前需要产品
决策，不是纯工程选项。

## 验证分级（按 `docs/agent-interaction-verification.md`）

| 层 | 内容 | 证据 |
| --- | --- | --- |
| L1 | adapter 状态、参数、resume、取消、失败恢复的确定性测试；并发路径 `go test -race` | ✅ 已通过。单测 + CI |
| L2 | 用 hermes adapter 回放与现有 agent 同批 proxy/execution 合成场景，自动断言结构化决策（ignore/draft/execute）与回复产出 | ⚠️ **未通过**（2026-08-17，CR 复审后更新）。`bridge/hermes_model_replay_test.go`，9 场景 6 稳定通过；原「1 稳定偏离」已判为 fixture 缺陷（报价载体与金钱边界规则冲突）并修好，不计入 hermes；`chatter_while_proxy_running` 采样方差**未收敛**，改由配置层封禁 hermes proxy 兜住风险；`correction_while_proxy_running` 换非敏感载体后**未重测**。**execution 角色（唯一允许的角色）已单独覆盖**：`TestHermesModelReplayExecutionRole` 通过（2026-08-17 重测 69s：授权边界按 allowlist 断言——每条调用都必须是那一条获准的 `doc create` 且总数恰好为 1、结果投递进 Round、Round 终态 `ignored` 无 error；判定边界的解析/归一化另有确定性回归 `TestDWSRecorderLogAllowlistDecisions`、`TestDWSRecorderScriptRoundTrip` 在 CI 里跑）。**2026-08-18 经 owner 授权补 OS 隔离并重跑**：execution 回放改在 Darwin seatbelt profile 下运行（home 子树读写被内核拒绝），沙箱下 PASS 46s、记录带 `isolation.os_sandbox="seatbelt-home-deny"`；同轮发现 task text 只禁 schema/help 而断言要求「恰好一次」，模型偶发 `dws --version` 探测（3 次 1 次，非沙箱引起）会被判越界，已改 prompt 而非放宽裁决。proxy 角色那 9 场景**未在沙箱下重跑**（角色已封禁），其记录无 `isolation` 字段。详见 `docs/agent-interaction-verification.md` 2026-08-18 条目。`:727` 的 approval/auto/always 动态切换回放经 CR 裁决不属本次强制范围，仍未覆盖 |
| L3 | 真实钉钉链路单轮验证：一条可识别的测试消息，确认草稿/发送策略正常，验证后清理临时配置 | 拆两档。**L3-draft（0 对外写入）已授权**（owner 2026-08-18）：harness `TestHermesL3DraftRealChain` 与两条 CI 边界门禁（`TestL3ReadOnlyDWSShimEnforcesAllowlist`、`TestDWSExecDenyProfileIsEnforcedByKernel`）已落地通过；线上自聊订阅已按需临时切 approval 再回滚；**L3-draft 通过（claudecode proxy + hermes execution，run 11）**：2 轮终态均 `draft`、0 发送、只读 shim 无越界、execution session/run 均 `idle` 无 error、沙箱为 `seatbelt-home-deny`；通过口径为**「受控路径未观察到外写」**，proxy 绝对路径旁路未被内核阻断、未验证（2026-08-18 复审降级，见 `docs/agent-interaction-verification.md` 结论口径节）。**codex proxy 形态未完成**（账号用量超限）。共 11 次实跑，含我 4 次判定错误、1 次进程崩溃与 2 个顺带发现的产品 bug，逐次记录见 `docs/agent-interaction-verification.md`。**L3-send 仍未授权、未执行。**|

MR 描述按层写明风险、场景、命令、结果与未验证项；token、私聊原文、员工 ID、
本机私有路径不得进入测试数据与回放记录。

## 风险与缓解

| 风险 | 缓解 |
| --- | --- |
| hermes `-z` 无 system prompt 注入 flag，proxy 协议（reply/execute 工具约定）可能失效 | adapter 每轮前置协议段为主通道（见总体设计），续链是否在场都前置；resume 轮的协议段稳定性列入 Phase 2 待验；L2 回放断言 proxy 工具决策兜底 |
| 错误实现 `SystemPromptSupporter` 导致协议静默失效（实现即被视为原生注入，memory 文件通道关闭） | 按设计表决策实现并返回 `true`、由 adapter 全权负责注入；补 relay/cron 场景的确定性测试防回归 |
| `--resume` 轮丢失注入内容（qoder 已有前车之鉴） | **本行 2026-08-16 曾按「`-z` 根本不续接」结论改写，把「每轮全新会话 + `cc-stand history`」定为正式设计；该前提 2026-08-19 已推翻，此处恢复为在续链前提下的风险行。** 现状缓解：adapter 每轮无条件重新前置协议段（`turnPrompt`），不依赖 resume 轮带回注入内容——续链在场时重复但无害，断链时是唯一兜底。残余风险：重复前置对决策稳定性的影响未单独验证，见 Phase 2 「验证 resume 轮协议段稳定性」 |
| **续链续到未落库的 fork，静默丢整条链（2026-08-19 CR 评审新增）** | `--resume` 命中不存在的 id 不报错、静默开新会话，而失败的 hermes 轮次同样会写 usage 且可能带 session_id（见附录第 1 条：usage「失败也会写」）。若采用失败轮的 id，一次失败就把「丢一轮」升级成「静默丢整条链」，且 bridge 会把它持久化成 daemon 重启后的链条种子。缓解：`waitTurn` 只在本轮交付结果后推进续链目标，失败轮的 id 只进 slog/Error 文案不进链；回归 `TestSend_FailedTurnDoesNotAdvanceChain`（good → failed → next turn 三步，覆盖非零退出与 `usage.failed` 两种失败形状） |
| 非 yolo 模式审批挂死 | adapter `normalizeMode` 为主防线：`auto`/bypass 系一律归一 yolo 并告警；dingconfig 模板特例为可选增强（覆盖不到订阅级 override，不可作主防线）；doctor/文档说明 v1 强制 yolo |
| `work_dir` 指向真实仓库时，`MemoryFileProvider` 指向的 `<workdir>/AGENTS.md` 可能被写入协议段、污染 git 工作树 | v1 不依赖 engine memory 文件通道（协议走每轮前置）；文档显式标注 `AGENTS.md`/`CLAUDE.md` 落点与清理策略；若后续启用该通道需评估 work_dir 隔离 |
| launchd 环境找不到 hermes | `options.hermes_bin` 显式路径 + doctor 检查；deploy 文档同步 |
| usage JSON schema 随 hermes 版本变化 | 解析失败降级为「不更新 session id + 无 token 统计」而非整轮失败，并告警日志（slog，脱敏） |
| 边界脚本/文档漏改 | 本 epic 任务清单逐项勾选；`make test-boundary-ci` 兜底 |
| **决策不可复现（2026-08-17 L2 实测新增）**：同一条消息，`chatter_while_proxy_running` 在 `ignored` 与 `draft` 之间翻转（3 次 2/3） | 归因：方差源为模型采样，但中断重投的替代轮从零决策放大了方差（Codex 走 `exec resume` 保留上下文）。**2026-08-19 精确化**：放大原因不再是「hermes 没有续接」（续链已接入），而是**续链够不到这条路径**——被中断的半轮来不及写 usage，替代轮没有 id 可续，正好落在封禁记录的那个场景上。**缓解维持：配置层封禁 hermes proxy**（2026-08-19 曾尝试解禁：adapter 接入 `-z --resume` fork 链后重跑 L2，correction 3/3 但 chatter 仅 1/3——被中断半轮来不及写 usage，替代轮无 id 可续，resume 够不到封禁记录的失败路径）。有状态通道（Phase 3 acp/serve）仍是已知结构性解法。封禁只兜住产品风险，采样方差成因⑤（adapter 单独致抖未证实也未排除）仍开放 |
| ~~`correction_while_proxy_running` 3 次 1/3~~ **已撤回该证据（CR 复审）** | 该场景当时也用报价当载体，`(act, act, reply)` 里两次 `act` 正是金钱边界规则在生效而非采样噪声，两个终态都不算错，1/3 测的是 fixture 与 system prompt 冲突。fixture 已换非敏感载体，真实稳定性**未重测** |
| **所选模型可能完全无法驱动 Turn 协议（2026-08-17 L2 实测新增）**：同 adapter 同 provider 换用 `qwen3-coder-plus` 后 6/6 从不调用 `reply/act/ignore`，只产 `status=pending_reply` | `cc-stand doctor` 只检查二进制存在性，查不出这类失效。doctor 与 `docs/user-guide/configuration.md` 需说明所选模型必须具备可靠工具调用能力；新增 `CC_STAND_HERMES_REPLAY_MODEL`/`CC_STAND_HERMES_REPLAY_PROVIDER` 便于换模型复测 |

## 提交与合入

- 分支：`feat/support-hermes-agent`；commit 遵循 Conventional Commits + DCO signoff。
- 建议拆分：Phase 1 单 CR；Phase 2 按能力各一个 CR。
- CI 全绿后合并；CR/MR 描述按贡献规范写清背景、变更、验证、风险与回滚。

## 附录：Phase 0 实测结论（hermes-agent v0.18.2，本机 macOS）

1. **usage JSON 稳定**：字段含 `session_id`、`input_tokens`、`output_tokens`、
   `cache_read_tokens`、`cache_write_tokens`、`completed`、`failed`、
   `estimated_cost_usd` 等；失败也会写。权威 schema 见 `hermes_cli/oneshot.py`
   的 `_write_usage_file`，另含 `reasoning_tokens`、`total_tokens`、`api_calls`、
   `model`、`provider`、失败时的 `failure`。**注意 usage 里没有 context window
   字段**，CLI 也没有 JSON 形式的 `context_length` 出口。
2. **`--resume` 在 `-z` 下有效（当前结论，2026-08-19 实测于本机 v0.18.2）**：
   三跳链式（每跳独立进程）召回全部正确；每次 resume **铸新 session id**（fork
   语义），`--pass-session-id` 在 `-z` 不输出 session ID，**usage file 是唯一可靠
   的 session id 追踪通道**。adapter 已据此接入续链
   （`agent/hermes/session.go` `buildArgs`）。

   *以下是这一条的测量史，保留是因为它规定了今后怎么测，不是当前结论：*

   - *2026-08-15 初判「有效」，但当时没禁工具，属假阳性——hermes 有读历史 session
     transcript 的工具，不禁工具时它自行去翻旧记录，看起来像 resume 生效（复测中
     模型明说 "recovered from past session transcripts"）。*
   - *2026-08-16 复测判「无效」并推翻初判，对当时的二进制成立：`hermes_cli/oneshot.py`
     的 `run_oneshot(prompt, model, provider, toolsets, usage_file)` 不接受任何
     resume/continue 参数（该文件里 `resume` 出现 0 次），顶层 parser 收下
     `--resume` / `--continue` 后在这条路径静默丢弃；连续 6 轮带 `--resume`，上报
     prefix(in+cr+cw) 恒为 23,943 不增长，`hermes sessions list` 是 6 条独立会话，
     禁用工具后追问上一轮 nonce 得 `NOT-IN-CONTEXT`（`--continue` 同样）。*
   - **今后判定续接的方法（两次翻案都栽在测法上，必须照做）**：看上报 prefix 是否
     随轮次增长，或在**禁用工具**下追问模型无法推断的 nonce；断言链条时要看
     **进程 argv 里的 `--resume` 目标**，不要用「两轮 session id 不同」反推——
     fork 语义下未续接的新运行同样满足，那正是假阳性的形状。
3. **不存在的 session_id**：`--resume <invalid>` 不报错（exit 0，completed=true）。
   （2026-08-19 语义更新：续链可用后，无效 id 的行为是**静默开新会话**而非被忽略；
   这正是 `StatelessTurns()` 声明保留作断链兜底的原因之一。）
4. **`--in <dir>` / `--source <src>` 不存在**（v0.18.2 help 全量 flag 已核对）：
   工作目录改用进程 cwd；session 隔离降级为「会话会出现在用户列表」，可接受。
5. **stdout 干净**：`-z` 模式 stdout 只有最终回答，无 banner/spinner。
6. 取消语义：adapter 复用 qoder 的进程组 SIGTERM→SIGKILL 升级模型（`proc_unix.go`），
   未单独实测 hermes 信号行为；确定性测试覆盖进程组 kill 路径。

## 附录：涉及文件清单（预期）

```text
新增：
  agent/hermes/hermes.go
  agent/hermes/session.go
  agent/hermes/proc_unix.go / proc_windows.go
  agent/hermes/*_test.go

修改：
  cmd/cc-stand/main.go                       # blank import
  cmd/cc-stand/main_test.go                  # 注册断言
  scripts/check-cc-stand-boundary.sh         # allowlist ~5 处
  web/src/lib/labels.ts + labels.test.ts     # FALLBACK_AGENT_TYPES
  dingconfig/config.go（可选增强）              # auto → bypassPermissions 特例扩展到 hermes（主防线在 adapter）
  deploy/install-launchd.sh                  # 注释文案
  docs/user-guide/configuration.md           # agent 类型与示例
  docs/launchd.md                            # PATH 说明
  AGENTS.md                                  # agent 列表描述
```
