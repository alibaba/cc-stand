# 2026-09-15 运行时解耦与平台插件重构验证

## 范围

基线 `e4a75ea85`，隔离分支 `xinhhd/refactor/complete-decoupling`。
本地实现删除整个旧 core，模块改为 `code.alibaba-inc.com/alidingtalk-dws/cc-stand`；
提取实际使用的 Agent runtime，并统一 Agent/Platform 注册、平台实例、能力、读取与投递契约。
入口仍内置七个 Agent 和 DWS。新增平台验证使用合成实现，没有实现真实飞书适配器。

机械提取按 L1；平台路由、模型可见能力与工具说明按 L2。真实外部副作用需 L3 验收。
本次未部署、安装或重启正式服务，也未运行远端 CI。

本文前述整批结果对应 2026-09-15 的模块身份。2026-09-16 已按用户选择切换为本地模块
`cc-stand`，该次修改和重新验证单独记录于 [本地模块名验证](local-module-2026-09-16.md)。

## 已验证的行为

- 两种合成平台、三个实例使用相同账号、会话与消息 ID，完整经过 PollOnce、Proxy、
  内部回复工具、待审批草稿、批准与投递；身份、去重、缓存及重启后状态相互隔离。
- 工厂未知/失败、非法来源、试图占用历史 DWS 实例名均在配置发布前拒绝；
  无关配置修改复用已有实例，整组 Action Plan 使用预检时固定的实例。
- 不支持的后续动作在第一笔写入前拒绝；未知投递不会自动重放；明确拒绝与重试历史按
  平台契约保留。其他平台可使用自己的表情名，DWS 在适配器中校验自己的表情。
- 撤回结果由平台解释。包含 “already recalled” 的其他协议含糊错误仍是 unknown，
  不能套用 DWS 的文本规则。失败诊断不保留原始敏感内容。
- 默认 DWS 的已有主组织缓存与订阅 ID 兼容；命名 DWS 实例的 corpId/别名也归一为
  本实例主组织，不读写默认实例身份。
- 富媒体缓存按平台实例、账号、订阅与读取预算隔离；目录与表情目录选择当前平台。
- Web 使用后端 Agent 目录；新增订阅能选择平台，无目录的平台可输入会话和账号。

## 本地门禁

最终状态在各命令结束后记录；单项复测不能代替整批通过。

| 检查 | 结果 |
| --- | --- |
| `make test-boundary-ci`，三种 OS 依赖图、无旧 core/module、无逆向依赖 | 通过；入口 19 个本地包，仓库 21 个包 |
| `make test-unit-ci`，全部 21 个包 | 通过；bridge 完整套件 659.737 秒，退出码 0 |
| `make test-race-ci` 与最终协议路径增量 race | 通过；全部 21 个包检查完成，bridge 完整套件 686.566 秒，退出码 0；协议路径增量检查也通过 |
| `make test-vet-ci` | 通过 |
| `scripts/test-cc-stand-isolated.sh make test-integration-ci` | 通过 |
| `cd web && npm test` | 通过：35 个测试文件、217 项 Vitest、7 项 Node 测试 |
| `cd web && npm run build` | 通过 |
| Markdown 文档渲染（7 页） | 通过 |
| 内嵌 DWS 的 `make desktop-prepare`、CLI 版本冒烟 | 通过；准备并校验固定版本 DWS 产物、构建、签名、资源复制及版本启动 |
| Linux/amd64、Windows/amd64 交叉构建 | 通过；macOS 本机构建及 Linux/Windows 交叉构建 |
| 实际浏览器 1280×900、390×844 | 通过；选择 Agent、切换平台、手动账号、创建请求与无横向溢出 |

浏览器只拦截并响应 `/api/` 请求，使用合成目录和账号，没有连接正式服务。
临时预览入口已删除，预览进程已关闭。桌面检查只准备 sidecar/web 资源，不声称产出或安装
完整 DMG、NSIS、MSI 安装包。

## L2：真实模型回放

使用生产 Codex exec / `gpt-5.5`，合成消息、临时 SQLite、内部 CLI/API 与替身平台。
四个场景均生成一份待审批草稿，替身平台的发送计数为零：

| 场景 | 记录 | 结果 |
| --- | --- | --- |
| 合成第二平台 | `synthetic_platform.json` | 通过 |
| 普通 DWS 单聊未读 | `profile_ingress_ordinary_direct_unread.json` | 通过 |
| 公共账号群聊未读 | `profile_ingress_public_group_unread.json` | 通过 |
| 缺身份、已验证提及 | `profile_ingress_missing_identity_verified_mention.json` | 通过 |

复现命令：

```bash
CC_STAND_MODEL_REPLAY=1 \
CC_STAND_MODEL_REPLAY_OUT=/tmp/cc-stand-platform-replay \
scripts/test-cc-stand-isolated.sh go test ./bridge \
  -run '^(TestPlatformModelReplay|TestProfileIngressModelReplay)$' -count=1 -v
```

记录由现有 recorder 校验工具轨迹并脱敏；本次本地证据目录为
`/tmp/cc-stand-decoupling-20260915/`，回放在其 `model-replay/` 下。
回放不等于真实钉钉或飞书写入验收，也不证明所有七个 Agent 的真实账号都已回放。

## 首次失败与处理

1. 新读取契约把 DWS 重复返回的旧重叠页误判为窗口外覆盖。DWS wrapper 现将其转为
   零新增覆盖，保留分页 complete 语义；跨组织、补扫和暂停同步回归通过。
2. 旧空 `platforms` 配置在无关更新时重建默认适配器，覆盖测试替身。修复有效默认类型与
   options 的比较；失败回滚、复用与命名实例回归通过。
   其中一次测试确实到达了本机 DWS，返回资源不存在，未获得发送成功回执；不能写成
   从未尝试外部调用。后续确定性门禁统一使用拒绝默认 DWS 调用的隔离脚本，测试必须显式
   提供替身二进制；没有把这次失败调用作为 L3 证据。
3. Codex 参数测试读取了模拟 CLI 尚未写完的文件。替身现先完整写临时文件再重命名，
   相同四类参数测试连续 30 轮通过；未改动生产启动参数。
4. 新注册表拒绝带空格的旧 Dream 测试注册名。仅规范化测试名称，生产校验保持严格。
5. 命名 DWS 实例未归一主组织，且历史实例名可被其他类型占用。两项先复现失败，再修复，
   定向单测与 race 通过。
6. 第一轮完整 race 未发现数据竞争，但原有 `TestSessionMutationStaysFlatAsInboxGrows`
   耗时比例断言失败：100 条 Inbox 为 1.74 ms，4000 条为 78.16 ms；当时多个构建和套件
   同时运行。原样单独复测三轮通过，但在另一批 race 中再次失败。
   计时前增加首次写入预热与显式 GC，排除历史数据迁移的准备成本，8 倍阈值不变；
   修改后 race 连续五轮通过。对照 `f531fe2af` 主工作区的同名测试与 SetSession 写入路径没有相关
   性能实现差异，三轮也通过；没有据此修改生产持久化逻辑。
7. 浏览器初次启动缺少 Playwright 自带浏览器，改用本机 Chrome。预览路由最初误拦截了
   前端 `/src/api/` 模块，收窄为 `/api/` 后通过；均为预览测试设施问题。
8. 后续全量 race 发现 `TestRoundWorkerPanicRecovered` 的日志 `bytes.Buffer` 被断言与
   后台日志并发读写。替换为同时保护 Write/String 的测试缓冲区，30 轮 race 通过。
   一条等待续接的测试在 2 秒内未完成，将有界等待由 2 秒调为 5 秒，断言内容不变。
9. Codex 中断测试的一轮子进程启动未在 5 秒内返回 thread ID；补充失败路径也能关闭
   替身进程的 cleanup；原启动超时保持 5 秒，连续 30 轮 race 通过。
   race 门禁与 unit 一样按包串行，避免同时启动多组外部进程夹具；包内并发仍由 race 检查。
10. 两次开发中的整批编译与源文件/嵌入资源更新重叠而失败。最终门禁在实现冻结、
    Web 资源稳定后运行，失败记录保留，不用这些途中运行代表最终源码。

## 限制与回滚

尚无真实 Feishu/其他消息平台账号验收，未做真实外部发送。插件为编译注册的 Go 包，
没有动态安装器或进程插件管理器。DWS 的账号发现、默认订阅、profile 修复与诊断控制面
继续由 bridge 调度，DWS 命令、解析、认证/安装、表情和协议错误归 adapter。

新增 `platform_self_info` KV 与隔离富媒体缓存。已有默认 DWS 配置可直接使用；
新增平台配置不能交给旧版本运行。回滚前保存数据，恢复兼容配置；旧无账号缓存重新生成。
上游代码血缘和许可证继续保留，旧产品实现可以从 Git 历史查看。

## 2026-09-16：为 GitHub 迁移解除域名锁定

用户明确后续迁往 GitHub。Go module 名称与 imports 仍需固定，但边界检查不应要求
内部托管域名。检查脚本现从 `go.mod` 读取模块名，以完整包路径比较依赖方向；继续拒绝
旧上游模块，并禁止 runtime 依赖具体 adapter。随后按用户选择采用本地模块名，见
[本地模块名验证](local-module-2026-09-16.md)。

本次只修改边界脚本和文档。`make test-boundary-ci` 通过；用临时 Go 模块分别验证
GitHub 模块可通过、逆向依赖被拒绝、runtime 引入 adapter 被拒绝、旧模块身份被拒绝，
四项均通过。未重跑上述运行时全量套件，其生产源码没有变化。
