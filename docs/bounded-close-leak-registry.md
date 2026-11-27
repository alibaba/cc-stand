# 有界 Close 与 leak registry

关联 issue：#694431。父死亡与持久化所有权补充见 [进程所有权设计](agent-process-ownership-design.md)。

## 背景与所有权

原先的 OpenCode CLI 和 Loop.at 各有等待 worker 无界或放弃后不可见的问题。OpenCode 迁移 ACP 后，
Hermes、OpenCode、OpenClaw、Qoder 统一由 `agent/acpsession` 持有 child、连接、事件出口和关闭流程。
Loop.at 继续持有自己的 HTTP/SSE worker。共享层不拥有外部 OpenClaw Gateway。

## ACP Close

1. provider 声明支持 close 时，最多用 2 秒发送 `session/close`。
2. 对自己创建的 child 进程组发 SIGTERM，等待 3 秒。
3. 超时后 SIGKILL 整组，再等 2 秒。
4. 仍未回收则登记 leak，返回错误。Windows 的 taskkill 也有单独的调用上限，不能无限等待。

进程关闭通过 `sync.Once` 收敛；不会因并发 Close 重复关闭事件或杀其他 session。
共享 event sink 用锁保护 send/close，因此即使回收超时，也能关闭消费者通道而不触发 send-on-closed
panic。放弃后迟到的 producer 输出被丢弃。正常取消先等本轮 prompt 终态，超过 3 秒才关闭连接；
捕获的 interrupt 仅指向捕获时的 turn，不能作用于后继 turn。
ACP 的 Send/终态交接锁与 turn 取消锁分离：消费者不再读取事件或 provider 带积压事件断连时，
取消仍可取得当前轮次并进入同一有界回收路径；更新/结果背压不能把取消超时本身堵住。

## Loop.at Close

Loop.at 不拥有子进程。流 worker 绑定 session context；最多等待 8 秒，无法 join 时登记 PID=0 的
leak。它仍保留原有放弃时不关闭 events 的约束，因为原 worker 没有共享 ACP event sink 的保护。

## leak registry 与不变量

- `agentruntime.ProcessLeak` 记录 owner、PID、二进制名、放弃时间与原因。参数、prompt、凭据不进入登记。
- ACP 使用 owner `acp`，二进制名区分 provider；放弃路径直接写内存 registry。
- bridge 在 `/api/status` 读取时原子保存 `${data_dir}/leaked-processes.json`，server 启动回载。
  `doctor` 可在 server 不可达时读取历史登记。持久化失败不阻塞状态响应。
- leak 表示曾经放弃回收，不能仅因 Close 已返回就报告进程已退出；诊断仍需核对实际 PID。
- 关闭一个 ACP client 不关闭另一 client，更不能停止已有 OpenClaw Gateway。

## 验证

共享层的 `TestProcessClose*` 使用 TERM 陷阱子进程验证 SIGKILL 升级，并模拟无法 join 验证放弃登记
和重复 Close。相关 race 测试覆盖父 context 取消、断连、取消尾部事件和并发关闭。Loop.at、registry、
持久化及 status/doctor 的原回归继续运行。ACP 的 L2 会话隔离证据见
[共用 ACP 会话与订阅上下文](shared-acp-design.md)。此机制本身不触发真实 DWS 写入。

## Codex App Server

普通 Codex 会话统一 App Server 后，每个子进程使用独立进程组。父 context 取消、显式 Close
及主进程自行退出共用一次性整组回收，避免仅杀 leader 留下工具进程，也避免后来的重复 Close
再次向已释放的进程组 ID 发信号。保留原有立即终止语义，不宣称实现了新的优雅落盘协议。
Close 最多等待 worker 2 秒；失败或超时登记 codex-app-server leak 并返回错误。Windows
进程树 taskkill 单独限时 3 秒。event send/close 共用锁，超时后迟到事件被丢弃。
macOS/Linux 的本地 App Server 与共享 ACP 另有 guardian 和存活管道，覆盖 server 被 SIGKILL
后的同组清理，并通过持久化创建身份处理可证明归属的孤儿。主动脱离进程组的工具不在保证内。
Windows 保留有界关闭，不宣称父死亡清理。registry 中记录的 PID 是 guardian/进程组 leader。

## 千问办公原生 CLI

`qwenwork` 使用 guardian 监管原生 stream-json child，每轮终态后回收，后续通过原 session ID resume。
Close 先关闭 stdin，最多等 2 秒，再杀整组，最多等 3 秒回收和 1 秒输出 reader。Darwin
组杀 EPERM 最多补充等待 1 秒，仅在确认进程组已不存在时视为成功；不忽略存活进程的权限错误。
stderr 直接指向空设备，避免 exec copy pipe 被子孙继承后阻塞 Wait。

放弃回收登记 owner=`qwenwork` 的 leak，Close 返回错误。业务 result 保留原有终态并附加
`native_cleanup_failed` 元数据；出错会话停用，该 Agent 不能新建会话。终态前断连和启动失败的
清理错误也保留诊断，不丢失后继 Close 的失败状态。不把已完成的工具操作改成可重做的业务失败。
认证边界与真实回收回放见[千问办公设计](qwenwork-provider-design.md)和[验证记录](verification/qwenwork-provider-2026-10-09.md)。

## 普通 Claude 会话的主进程提前退出（2026-09-07）

`done` 只表示直接子进程已回收，不代表整个进程组已经退出。普通会话在
stdin EOF 或 SIGTERM 后直接返回，会遗漏已退出 wrapper 留下的 MCP 等后代；
反复轮换或空闲回收仍可能累积后台进程。Dream 的 ephemeral 路径已有组级清理，
普通 Close 现在也在这两个完成分支调用既有 `forceKillAndConfirmCmd`。

保留原来的优雅退出窗口和 Stop hook 机会；直接子进程退出后清理其所属组，
不扫描或杀死其他订阅的进程。组已消失视为成功，清理失败向调用方返回；
Darwin EPERM 只在确认原组消失后转为成功。逃离进程组的后代仍不在此修复范围内。
此改动修补确定性的资源回收遗漏，不宣称已定位线上 RSS 增长或启动循环根因。

L1 回归使用隔离 shell wrapper 留下重定向输出的 sleep 子进程，确认 wrapper
退出后子进程仍活着，再断言普通 Close 清理成功。测试 cleanup 自行兜底回收，
不启动真实 Agent、不连接 DWS。测试在原实现失败，修复后须通过 race 检查。
