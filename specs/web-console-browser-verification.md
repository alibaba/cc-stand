# Web 控制面 Browser 验证记录

验证时间：2026-06-10  
验证对象：cc-stand Web 控制面  
验证地址：`http://127.0.0.1:18420`

## 验证目的

确认新 Web 控制面具备以下能力：

1. 能展示 subscription 列表；
2. 能展示 Bridge inbox；
3. 能展示 SubscriptionAgentSession decision；
4. 能展示 ExecutionSession 的 cc-stand agent event 流；
5. 能展示回复草稿；
6. 能提供用户干预输入框，将指令发送给 ExecutionSession；
7. 能展示 approve / rewrite send / ignore 等发送控制按钮；
8. 明确 SubscriptionAgentSession 可以直接 `reply` / `ignore`，跳过 ExecutionSession。

## 验证前置

使用前一轮真实端到端测试产生的运行态：

```text
config: /tmp/cc-stand-e2e/config.yaml
data_dir: /tmp/cc-stand-e2e/run
```

服务启动命令：

```bash
go run ./cmd/cc-stand server \
  --config /tmp/cc-stand-e2e/config.yaml \
  --addr :18420
```

该运行态中已有一条真实钉钉 E2E 记录：

```text
DingTalk self message
-> dws list-by-sender
-> Bridge inbox
-> SubscriptionAgentSession
-> ExecutionSession
-> reply draft JSON
-> send_policy=auto
-> dws chat message send
-> dws list-direct confirmed final reply
```

最终钉钉可见回复：

```text
cc-stand bridge e2e 已完成 ✅
时间：2026-06-10 00:25，流程确认正常。
```

## Browser 验证步骤

使用 `/browser` 打开 in-app Browser，并导航到：

```text
http://127.0.0.1:18420
```

### 1. 工作台验证

DOM 快照确认页面包含：

```text
cc-stand
Bridge Console
工作台
执行流
订阅
自己单聊 E2E
Bridge 工作台
Poll once
启动 daemon
最近执行
```

工作台指标显示：

```text
订阅: 1
处理中/草稿: 0
已发送: 1
Daemon: 已停止
```

最近执行卡片显示：

```text
自己单聊 E2E
sent
有怀: 请执行 cc-stand bridge e2e 测试并自动回复。时间 2026-06-10 00:25
草稿：cc-stand bridge e2e 已完成 ✅
时间：2026-06-10 00:25，流程确认正常。
```

结论：工作台可以展示 subscription、inbox 聚合状态和最近执行结果。

### 2. 执行流详情验证

点击左侧 `执行流` 后，DOM 快照确认详情页包含：

```text
执行流
Bridge inbox / execution events
自己单聊 E2E
sent
外部消息
SubscriptionAgent Decision
Execution Events
控制输入
回复草稿
```

详情页展示的外部消息：

```text
有怀
请执行 cc-stand bridge e2e 测试并自动回复。时间 2026-06-10 00:25
```

SubscriptionAgent decision 展示：

```text
action: reply
```

reasoning 展示：

```text
订阅规则要求所有消息自动回复，且回复必须包含'cc-stand bridge e2e 已完成'。
执行结果确认流程正常，生成符合规则的回复草稿。
```

结论：控制面可以展示订阅代理的结构化决策。

### 3. ExecutionSession event 流验证

执行流中展示了多条来自 cc-stand agent event 模型的事件，包括：

```text
proxy text
proxy thinking
proxy result
execution text
execution thinking
execution result
```

其中 ExecutionSession 返回：

```text
cc-stand bridge e2e 测试执行完成。
执行结果：
- 时间：2026-06-10 00:25
- 状态：✅ 流程确认正常
- 回复草稿：「cc-stand bridge e2e 已完成」
```

结论：Web 控制面可以展示 ExecutionSession 的中间过程和结果，不只是最终回复。

### 4. 控制输入验证

Browser 定位并填写控制输入框：

```text
Browser 验证：这里可以向 ExecutionSession 追加控制指令。
```

页面状态读取结果：

```json
{
  "hasDraft": true,
  "hasExecutionEvents": true,
  "hasProxyDecision": true,
  "hasSentStatus": true,
  "textareas": [
    "Browser 验证：这里可以向 ExecutionSession 追加控制指令。",
    "cc-stand bridge e2e 已完成 ✅\n时间：2026-06-10 00:25，流程确认正常。"
  ],
  "buttons": [
    "重新处理",
    "发送给执行会话",
    "忽略",
    "改写并发送",
    "批准发送"
  ]
}
```

没有点击 `发送给执行会话`，原因是当前 E2E subscription 使用 `send_policy=auto`，点击后可能再次触发真实钉钉发送。当前验证只确认控制输入框存在、可填写，并且发送按钮可见。

结论：Web 控制面具备向 ExecutionSession 注入干预指令的 UI 能力；真实发送路径已经通过前一轮 DingTalk E2E 验证。

## SubscriptionAgentSession 直接跳过 ExecutionSession

当前 Bridge 已支持以下逻辑：

```text
SubscriptionAgentSession output action=ignore
-> Bridge 标记 ignored
-> 不进入 ExecutionSession

SubscriptionAgentSession output action=reply
-> Bridge 生成 reply draft
-> 根据 send_policy 等待审批或自动发送
-> 不进入 ExecutionSession

SubscriptionAgentSession output action=execute
-> Bridge 调用 ExecutionSession
-> ExecutionSession event 流进入控制面
-> SubscriptionAgentSession 生成最终 reply JSON
```

这对应日常对话场景：

```text
简单确认 / 寒暄 / 不需要代码执行的问题
-> SubscriptionAgentSession 可直接回复或忽略
```

也对应工程执行场景：

```text
需要查 issue / 读 commit / 改代码 / 跑测试的问题
-> SubscriptionAgentSession 转成 task
-> ExecutionSession 执行
```

## 截图说明

本轮尝试使用 Browser 截图接口保存控制面截图，但 `Page.captureScreenshot` 连续超时；随后尝试 macOS `screencapture`，当前环境返回：

```text
could not create image from display
```

因此本次没有产出截图文件。验证依据为 Browser DOM 快照和页面状态读取结果。

后续如果需要截图，可以在有可用显示输出的环境中重新执行：

```bash
go run ./cmd/cc-stand server \
  --config /tmp/cc-stand-e2e/config.yaml \
  --addr :18420
```

然后打开：

```text
http://127.0.0.1:18420/inbox
```

截图重点区域：

```text
Execution Events
控制输入
回复草稿
批准发送 / 改写并发送 / 忽略
```

## 验证结论

Web 控制面验证通过：

- 工作台能展示订阅和执行概览；
- 执行流能展示 Bridge inbox；
- 详情页能展示 SubscriptionAgent decision；
- 详情页能展示 ExecutionSession 的 cc-stand agent event 流；
- 控制输入框可填写，具备向 ExecutionSession 追加干预指令的 UI 能力；
- 回复草稿和发送控制按钮可见；
- SubscriptionAgentSession 具备直接 `reply` / `ignore` 跳过 ExecutionSession 的路径。
