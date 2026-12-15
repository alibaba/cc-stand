# Pi

Pi 通过官方 CLI 的双向 JSONL RPC 接入 cc-stand，可作为 subscription proxy 或 execution。
cc-stand 继续负责消息路由、审批和发送策略；Pi 负责模型、工具、认证和原生会话历史。

## 安装与登录

Pi 1.5.0 要求 Node.js 22.19.0 或更新版本。安装官方 CLI：

```bash
npm install -g @earendil-works/pi-coding-agent
pi --version
```

按 Pi 自身方式完成 provider 认证，并确认 `pi` 在 cc-stand server 的 PATH 中可用。
官方 v1.5.0 存在启动确认后持久化异常不再返回失败响应的缺口，不能直接作为
生产运行时。cc-stand 只接受 `pi --version` 报告为 `1.5.0-cc-stand.1` 的构建；该构建必须
包含 `rpc-mode.ts` 对 `session.prompt(...).catch(...)` 始终返回失败响应的修复，并通过
`options.cli_path` 固定路径。不要把 API key 写入 cc-stand YAML、Prompt 或日志。
桌面 App 或 launchd 找不到 CLI 时，也可通过该选项显式配置。

## 配置

```yaml
agents:
  execution:
    type: pi
    work_dir: ~/projects/my-app
    permission_mode: auto
    options:
      # 可选；默认从 PATH 查找 pi
      cli_path: /absolute/path/to/pi
      # 可选；默认 <runtime.data_dir>/pi/sessions
      session_root: /absolute/path/to/private-pi-sessions
```

`model` 可填写 Pi 原生模型 ID；未填写时沿用 Pi 的原生选择。会话根目录会再按 canonical
工作目录分区。更换目录会改变会话身份，不能用另一个目录中的原生 ID 恢复当前会话。

Pi 没有逐工具审批 RPC。cc-stand 只接受 `auto` / `yolo` 到 `bypassPermissions` 的映射，
其他权限模式会明确失败，不会生成虚假的工具审批。`bypassPermissions` 不是操作系统沙箱，
也不改变消息发送边界：Execution 的结果仍须经过 bridge 审批与发送策略。

## 会话与终端恢复

Execution 在同一业务会话中复用 Pi 进程。Proxy 在每轮终态后关闭进程，下一轮按同一原生
会话 ID 恢复，以便重新绑定当轮环境。cc-stand 不开放外部 Pi 会话发现，也不扫描或接管
用户常用的 Pi store。

运行记录中的「终端续聊」由后端生成固定身份和目录的命令。也可直接执行：

```bash
cc-stand pi resume \
  --session <原生会话 ID> \
  --cwd <原会话绝对工作目录> \
  --session-root <私有会话根目录> \
  --cli-path /absolute/path/to/pi
```

启动前会重新核验会话文件、ID 和工作目录；核验失败不会新建替代会话或提交 Prompt。
该快照检查不是跨进程写锁。不要同时在 daemon 和终端中恢复同一会话；先在原客户端完成或
取消当前轮次，再打开另一入口。

## 能力边界

- 图片使用 Pi 原生图片输入；文件先安全暂存到工作区，全部成功后才提交任务。
- Dream 使用临时、无工具、无历史会话，不读取项目或全局 Prompt 资源。
- 不支持同轮追加输入、会话分叉和外部会话接管。
- 当前未接入本地用量账本；控制台显示「未接入」，不表示零消耗。
- 所选 Pi 版本必须能在启动确认后的异常路径返回可判定失败。静默超时不能替代故障闭环；
  版本验证记录见 [Pi 接入设计](../pi-agent-integration-design.md)。

传输选择、身份核验、投递分类、终态、中断和进程回收的完整约束见
[Pi 接入设计](../pi-agent-integration-design.md)。
