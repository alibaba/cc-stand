# 全局 Execution 会话发起验证（2026-09-30）

风险等级：L2。变更涉及 Proxy 可见的 `execute` 语法、会话来源选择和原生 provider
分叉，但不改变 DWS 消息投递或审批边界。

## L1：确定性验证

- bridge 回归验证所有已配置 Agent 的 External 发现、精确 cwd / catalog key、命名配置新建、
  来源类型和模型隔离、同目录 fork，以及 Web Console 新建/分叉只创建 Proxy round。
- Codex 假 App Server 校验 `thread/fork` 请求携带来源 ID 和 cwd，返回独立 thread ID；
  ACP 假 provider 校验仅宣告 `session/fork` 时才能调用，且第一条 prompt 发给新 ID。
- Claude Code transcript 测试要求记录中明确且一致的 cwd；OpenClaw Gateway 列表测试
  使用可恢复的 Gateway key。
- `make test-boundary-ci`、`make test-unit-ci`、`make test-integration-ci`、
  `npm run build` 与 `make build` 均通过。完整 Go unit 中 bridge 包运行约 441 秒。
  随后的 owner transport 冲突保护与配置选择整理使用定向 bridge 回归复验，未重复
  整套 441 秒测试。
- 全局发现、按配置新建、外部分叉、owner transport 冲突和控制台请求的定向
  `go test -race ./bridge` 通过；最后的命令层编译检查也通过。

## L2：真实 provider 路径

在临时 `CODEX_HOME` 与临时工作目录下，通过本机安装的 Codex CLI 启动真实 App
Server，创建来源 thread，发起一个合成 turn 后调用 `thread/fork`。provider 返回了与
来源不同的 36 字符 thread ID，两个连接均正常关闭。这个验证覆盖原生 fork RPC 与
独立身份，不声称模型已完成 turn，也不证明 Codex Desktop owner 上的 IPC/锁协调。
对刚创建、尚无 rollout 的空 thread，真实 App Server 返回 `no rollout found for
thread id`。`executeForeground` 对此走现有失败回调；这一回调结论来自代码路径和
确定性测试，不把原生 RPC 验证冒充完整 Proxy 回放。

## 未覆盖范围

Claude Code / Hermes / OpenCode / Qoder 的真实账号和真实模型回放未执行；ACP 的
`session/fork` 依 provider 宣告能力，缺失时会在发 prompt 前失败。没有进行真实钉钉
写入（L3），也没有把控制台 `accepted` 当作 Execution 完成。

## 2026-10-08：同步主干后的复验

本变更重放到当日 `origin/main` 后，处理了 Codex 测试夹具和 Agent 能力表冲突。
主干新增 Cursor；其 Managed Execution 会话仍在全局列表中，Cursor 的外部会话
发现尚未 opt-in，因此用户指南单独标明该边界。

`make test-boundary-ci`、`make test-integration-ci`、`npm test`、`npm run build`、
`make build`、`go vet ./...` 均通过。对全局发现、来源配置、外部分叉、
owner transport 冲突、控制台请求及外部接管并发执行的定向 `go test -race ./bridge`
通过。首次 `make test-unit-ci` 的 bridge 包通过，但与并行 Web 打包争用
`cmd/cc-stand/webdist`，随后命令入口编译因嵌入文件名变化失败；固定打包产物、
不再并行构建后，完整 `make test-unit-ci` 重跑通过（bridge 包使用前次成功结果的
Go 测试缓存）。本次未新增真实 provider 模型回放或真实钉钉写入；上文 L2/L3
覆盖边界保持不变。
