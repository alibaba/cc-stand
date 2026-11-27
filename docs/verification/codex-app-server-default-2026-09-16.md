# Codex 普通会话统一 App Server 验证

风险等级 L2：普通 Proxy/Execution 的默认传输变化，模型提示词、bridge 权限与外部发送策略未改。
普通会话取消 backend 选择；旧 backend: exec 配置也使用 App Server。output-only 保留隔离 exec。

## 设计与测试场景

- 省略 backend 时启动独立 stdio App Server，传入 bridge system prompt，取得 thread ID。
- 历史 backend: exec 配置也通过 thread/resume 恢复指定 ID；不重新暴露 backend 选择。
- 初始化失败返回错误，不通过 exec 自动重放；Desktop owner lock 未释放时禁止竞争 writer。
- 连续两轮复用同一子进程；关闭后新进程恢复相同 ID，并准确复述未再次提供的随机口令。
- 使用生产旧版 exec 创建的会话，在当前 App Server 下恢复相同 ID，再继续一轮。
- 保留取消、迟到 interrupt、权限模式、事件映射和 output-only 工具禁用的既有确定性覆盖。

L1 的子进程替身只实现启动 RPC，验证真实启动参数、新建/恢复身份、system prompt、异常返回及
Close 回收；语义连续性由生产适配器 L2 检验。取消与权限使用既有确定性测试，本轮不宣称真实
模型取消、真实权限交互或完整 Proxy/DWS 链路经过验证。

## L2 结果

2026-09-16，本机 Codex CLI 0.154.0-alpha.6.2，模型 gpt-6-astra。
系统提示词要求不调用工具、按精确文本返回；工作目录为独立临时目录，不包含仓库或订阅文件。
复用既有 CLI 登录与用户配置，未复制凭据；原生会话会保存于 CLI 自身状态目录。

- 未指定后端的三组新建/同进程续聊/关闭后恢复：9/9 通过。
- 使用生产 804c0c02e 快照的 exec 创建口令会话：1/1 通过。
- 当前源码读取旧 backend: exec 配置，通过 App Server 恢复上述会话并继续下一轮：2/2 通过。
- 所有口令回答精确匹配，所有恢复 ID 相同，所有 warm 轮主进程 PID 不变；重建 PID 改变。
- 所有轮次工具调用为 0；关闭采样无剩余后代；结束后另按全部观测 PID 核对，无进程存活。

第一组 9 轮在“默认 app-server、保留显式 exec”的中间版本运行；随后按用户要求移除普通 exec
选择。最终版本的 2 轮迁移验证使用历史 exec 选项并确认实际进程为 app-server。不能将中间版本
测试描述成最终版本完整重跑。adapter 的 RPC 实现未修改，最终 L1/race 单独复验。

可审阅的脱敏输入、响应和断言摘要见
[codex-app-server-default-2026-09-16.json](codex-app-server-default-2026-09-16.json)。

L3 不适用：未执行真实 DWS 写入、部署或生产配置迁移。以下原始验证阶段尚未包含 Proxy 提前释放或历史孤儿回收；后续补齐结果见下节。

## App Server 进程回收回归

旧 HEAD 的隔离副本先运行相同三场景：显式 Close 留下工具子进程；父 context 取消及 leader
自行退出后消费者通道不关闭，3/3 失败。测试退出时自行清理合成工具子进程。
当前实现设置独立进程组，共享一次性整组终止，父 context 取消或 leader 退出也触发有界 Close。
超时/失败返回错误并登记 leak；send/close 加锁丢弃迟到事件。三个真实子进程场景和模拟 worker
无法 join 的超时登记测试均通过 race，重复 Close 不重复登记。Windows taskkill 增加独立上限。

expose_in_codex_app=false 继续禁止发布会话标题；App Server 自身的原生会话可见性不等于
cc-stand 的标题/source 修补开关，用户文档已明确边界。

## 工程门禁

- 产品边界门禁通过（切换默认路径阶段）；未新增依赖或产品入口。
- Codex 全包 race 最终通过，22.76 秒；此前一次旧 exec 强杀收尾测试等待事件关闭超时，原样
  单独重跑通过，未放宽超时或修改该实现。首次失败保留，不能表述为从未失败。
- bridge Codex/回收相关及全量超时发生时所在的 scheduler API 用例定向通过。
- 进程集成门禁通过，15.72 秒（切换传输阶段；后续收尾变更另行复验）。
- Web/用户文档构建通过，保留既有大 chunk 提示。
- 两次完整单测均在 bridge 包累计运行约 10 分钟时触发默认总时限；超时时单个用例仅运行
  约一秒，不据此认定该用例死锁。其他定向结果不替代整批门禁，当前不宣称全量单测绿。

最终整组回收实现又独立回放一组新建、同进程续聊及关闭后恢复，3/3 通过，口令、ID、PID
关系和全部观测进程退出均经自动断言；该组独立保存在 JSON 的 final_lifecycle_turns 字段，
不与中间版本合并为同一次实验。

最终收尾版本的进程集成再次通过（12.80 秒），Codex 静态检查与 Windows amd64 测试包交叉
编译通过；Windows 仅编译验证，未进行实际进程树清理运行。
第二次整批单测另有 core 的 TestCmdCronExec_TriggersJob 临时目录清理失败（directory not empty），
与 bridge 总时限分开记录；未修改该 Cron 逻辑。
该 Cron 用例原样单独重跑通过（0.49 秒）；仍保留整批首次失败，不以重跑替代全量门禁。


## 后续补齐：Proxy 释放与父进程死亡

设计见 [agent-process-ownership-design.md](../agent-process-ownership-design.md)。

- StartBoundSessionEnv Proxy 的真正 Done 保存后立即 Close；checkpoint 不关闭，Execution 保留。
- Close 失败保留成功结果和清理诊断，阻止当前 runtime 直接开启替代会话，避免自动重放。
- macOS/Linux Codex App Server、共享 ACP 使用 guardian 和 parent-only 管道；身份记录先于
  provider 启动落盘。父进程 SIGKILL、活 owner 保留、身份不匹配保留和孤儿重新核查均有真实
  进程测试。Windows 为编译验证，不声明父死亡能力。
- .proxy.pid 改为包含精确创建身份的原子 JSON；老整数记录不再自动杀活进程。
- 新增真实 bridge 生命周期回放：Codex gpt-6-astra 与 Qoder Qwen3.8-Flash 各两轮，
  4/4 精确回答通过。每轮结束 session 已释放；第二轮恢复同一 ID 并答对仅首轮提供的随机口令；
  工具调用 0、DWS 写入 0。不是生产提示词或真实收发链路 L3 验证。
- 原始合成输入和输出见 [agent-process-release-2026-09-16.json](agent-process-release-2026-09-16.json)。
- 本机一次性核查并清理 9 个旧 Qoder 孤儿：PPID=1、独立进程组、cc-stand 启动参数及工作目录
  均核对，发送信号前再次比对精确创建身份。9/9 退出；清理前主进程 RSS 合计 684.9 MiB，
  不代表整机物理内存减少的精确值。活跃服务所属 Qoder 未清理。
- 自动 Dream/summarize 改造不在本轮范围；没有修改生产配置或重启生产服务。

最终补齐版本的真实模型回放再次独立通过，Codex 22.51 秒、Qoder 15.92 秒，各两轮总计
4/4。此耗时为冷启动、模型生成、关闭及恢复的端到端耗时，不是 warm/cold 启动性能对照。

工程复验：Codex 全包 race 16.25 秒、ACP 全包 race 25.03 秒通过；bridge 生命周期与 PID
回收定向 race 通过；core 父死亡/身份/回收定向 race 通过。进程集成门禁 7.47 秒通过；
相关包 vet、产品边界、Web 构建、Linux core 与 Windows Codex 测试包交叉编译通过。
Windows 和 Linux 未在本轮做实际宿主运行，不把交叉编译当成进程故障注入通过。

扩大到 core 全包 race 时，既有 TestDeleteMode_ConfirmAndSubmitDeletesSelectedSessions
报告 expected refreshed result card via RefreshCard；原样定向重跑通过，无 race detector 报告。
随后原样重跑 core 全包 race 通过（13.31 秒）；首次失败仍保留，不把它归因于本轮进程修改。
一次完整单测构建与源码编辑重叠，发生 os/signal
导入构建失败，已固定源码重新跑完整门禁。此前失败记录保留，定向通过不替代完整门禁。


最终固定源码的完整单测门禁已通过（退出码 0）：使用 Makefile 原有 CC_STAND_TEST_PACKAGES
和 -p 1，仅将整包超时上限设为 25m；bridge 实际 421.56 秒、core 10.76 秒，其余包通过或
命中 Go 有效缓存。未更改用例超时、跳过失败用例或放宽断言。本次未运行整仓全量 race；
上文列明已完成的全包/定向 race 范围。当前是本地源码与验证完成，未提交、未部署、无远端 CI。
