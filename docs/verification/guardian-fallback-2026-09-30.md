# Guardian 不可用时的 Agent 启动兜底验证

## 变更与风险

本次风险等级为 **L1**：共享 ACP 和 Codex App Server 在 guardian 无法启动、且失败进程
已确认回收后，重建命令及管道，直接启动一次原 Agent。模型输入、恢复会话 ID、工具协议、
审批与发送策略保持原契约。没有新的模型约定或外部业务写入，L2/L3 不适用。

直接启动失去独立 guardian 在 server 被 SIGKILL 后清理后代的保证；正常取消、Close 和
provider 自退后的进程组清理仍由 adapter 负责。用户取消、未确认回收、provider 本身错误
和 initialize/session/prompt 错误不会被解释为可降级的 guardian 故障。

## 回归证据

在修改前的 `agent/acpsession/process.go` 上运行新增
`TestGuardianExhaustionFallsBackToDirectAgent`，确定性返回“启动失败（已尝试 3/3 次）”；
恢复修复实现后，同一测试通过。使用合成 provider 和真实 OS 子进程，不连接模型服务。

| 场景 | 实际断言 |
| --- | --- |
| Guardian 连续三次 ready timeout | 三次监管尝试后直接启动一次，initialize 一次，进度 4/4 |
| Guardian 与 initialize 交错失败 | 总监管启动至多三次、额外直接启动一次，initialize 仍至多两次 |
| 登记目录不可用 | 直接启动；原目录内容不变，程序参数、环境和 cwd 一致，完整 session/prompt 仅一次 |
| 真实 guardian 启动后拒绝无效进程组 | 原 guardian 已 Wait 回收，新命令重建管道和 Setpgid，协议初始化成功 |
| 取消、清理未确认、provider 启动失败 | 不进入直接启动；没有业务 prompt |
| 直接启动或初始化失败 | 保留实际错误，不再进入重试循环，不发送 session/prompt |
| 启动前失败 | 原命令管道的两端及时关闭，不等待 GC |
| ACP/Codex 正常关闭、父 context 取消、provider 自退 | 工具子进程退出；清理失败仍传播并记录 leak |
| Bridge 进度 | 2/2 或 4/4 降级与成功提示正确；草稿、游标、prompt 恢复额度保持原值 |

macOS 真实子进程测试额外发现：SIGTERM 后只剩 zombie 的进程组，后续 SIGKILL 偶发返回
EPERM。[Apple XNU 的 killpg 实现](https://github.com/apple-oss-distributions/xnu/blob/main/bsd/kern/kern_sig.c)
会过滤 zombie，找不到可发信号的成员时可以返回 EPERM。修复仅等待最多 100ms，并且仅在
后续探测明确返回 ESRCH 时认定已清理；持久权限错误或仍存活的组不被忽略。
`TestDirectACPReapsToolProcessGroup/close` 连续 150 次通过。

## 执行结果

- `go test ./agent/runtime ./agent/acpsession ./agent/codex -count=1`：通过。
- 定向 `go test -race ./agent/runtime ./agent/acpsession ./agent/codex ./bridge`：guardian、
  ownership、直接启动、清理及 bridge 进度相关测试通过。
- `go vet ./agent/runtime ./agent/acpsession ./agent/codex ./bridge`：通过。
- `make test-boundary-ci`：通过。
- `make test-integration-ci`：通过，使用隔离 server 与 fake DWS。
- 文档渲染与检索测试：9 项通过。
- `make test-unit-ci`：全部通过，含 Bridge 全量单测（619.986 秒）。

以上是 macOS 本地工程验证。Linux/Windows 的包边界检查通过，未声称已完成对应主机的
运行测试；无 Web/桌面资源变更。本次未部署、未回放真实消息、未产生真实 DWS 写入。
