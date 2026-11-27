# 墨陌订阅主动发送 Web UI E2E 记录

验证时间：2026-06-10  
验证对象：`庄潮丰(墨陌)` 单聊订阅  
验证地址：`http://127.0.0.1:18420`

## 联系人与订阅

通过 DWS 搜索确认联系人：

```json
{
  "name": "庄潮丰",
  "nick": "墨陌",
  "userId": "340282",
  "openDingTalkId": "DU3Xf0yqhmVOYiPoemxHUnm8KBIsS9tmDW"
}
```

通过 Web UI `+ 添加订阅` 创建订阅：

```yaml
id: momo_proactive_e2e
name: 庄潮丰(墨陌) 主动发送 E2E
platform: dingtalkdws
source:
  type: user
  target: "340282"
  target_open_id: DU3Xf0yqhmVOYiPoemxHUnm8KBIsS9tmDW
mode: translate_private
send_policy: approval
```

订阅规则要求：

- 主动发送测试要生成自然、简短、低打扰的中文消息；
- 不暴露 session、JSON、DWS、CR、token 或实现细节；
- 用户在控制面追加指令后，最终回复要吸收最新指令；
- 简单日常消息允许 SubscriptionAgentSession 直接 `reply`，跳过 ExecutionSession。

## 服务启动

临时配置：

```text
/tmp/cc-stand-momo-e2e/config.yaml
```

启动命令：

```bash
go run ./cmd/cc-stand server \
  --config /tmp/cc-stand-momo-e2e/config.yaml \
  --addr :18420
```

## Web UI 验证步骤

### 1. 创建订阅

Browser 打开：

```text
http://127.0.0.1:18420
```

在侧边栏点击 `+ 添加订阅`，填写 `ID`、`名称`、`target`、`target_open_id` 和订阅规则后保存。

保存后页面跳转到：

```text
http://127.0.0.1:18420/subscription/momo_proactive_e2e
```

DOM 快照确认订阅详情页包含：

```text
庄潮丰(墨陌) 主动发送 E2E
target: 340282
target_open_id: DU3Xf0yqhmVOYiPoemxHUnm8KBIsS9tmDW
SubscriptionAgent 模式: translate_private
发送策略: approval
主动发送 / 上下文测试
生成主动消息
```

### 2. 主动发送入口

在订阅详情页 `主动发送 / 上下文测试` 输入：

```text
请结合这个订阅的上下文，生成一条主动发给庄潮丰（墨陌）的简短测试消息：说明 cc-stand Web 控制面已经完成主动发送链路测试，这只是低打扰验证，不需要他处理。
```

点击 `生成主动消息` 后进入执行流：

```text
/inbox?item=momo_proactive_e2e-proactive-1781022970531850000
```

页面显示：

```text
status: draft
SubscriptionAgent Decision
action: reply
```

判断依据：

```text
这是一条主动发送测试，任务是生成一条自然、简短、低打扰的消息。
无需代码执行或工程操作，直接按订阅规则拟稿即可。
```

结论：SubscriptionAgentSession 可以针对日常/简单主动消息直接 `reply`，跳过 ExecutionSession。

### 3. 控制输入进入 ExecutionSession

在执行流详情页 `控制输入` 填写：

```text
请把最终发给墨陌的消息压缩成一行，语气自然；明确这是 cc-stand Web 控制面 E2E 主动发送测试，不需要回复。
```

点击 `发送给执行会话` 后，页面状态进入 `processing`，事件流出现：

```text
execution text
execution thinking
execution result
```

ExecutionSession 返回建议：

```text
这是一条 cc-stand Web 控制面 E2E 主动发送测试消息，确认链路正常即可，无需回复～
```

结论：Web UI 控制输入可以把用户干预送入 ExecutionSession，执行事件会在控制面展示。

### 4. 改写并发送

将 `回复草稿` 改写为：

```text
这是一条 cc-stand Web 控制面 E2E 主动发送测试消息，确认链路正常即可，无需回复～
```

点击 `改写并发送`。

页面状态变为：

```text
sent
```

DWS 反查墨陌单聊：

```bash
~/.local/bin/dws chat message list-direct \
  --user 340282 \
  --time '2026-06-10 00:39:32' \
  --forward false \
  --limit 10 \
  --format json
```

返回确认：

```json
{
  "content": "这是一条 cc-stand Web 控制面 E2E 主动发送测试消息，确认链路正常即可，无需回复～",
  "createTime": "2026-06-10 00:39:38",
  "sender": "有怀"
}
```

结论：Web UI 改写草稿后可以触发 Bridge 的真实 DWS 单聊发送逻辑。

## 状态竞态修复与复测

第一轮测试发现一个状态竞态：

```text
Web UI 已发送成功
-> DWS 已确认墨陌收到消息
-> 后台追加指令流程稍后收到 context canceled
-> 同一个 inbox item 被覆盖成 failed
```

修复点：

- Web 长任务使用独立 15 分钟 operation context，不再绑定浏览器请求取消；
- `sent` / `ignored` 视为 terminal status；
- terminal item 不再被后续 `fail` / `finalizeDraft` 覆盖成 `failed` / `draft`。

第二轮复测通过：

说明：第二轮重启服务后，Browser 文本输入接口返回 `virtual clipboard is not installed`，因此第二轮主动 item 使用同一 Web API 触发；后续 draft 查看、`批准发送` 和状态观测仍在 Browser 执行流页面完成。第一轮主动发送、控制输入和改写发送均已通过 Web UI 完成。

主动 item：

```text
momo_proactive_e2e-proactive-1781023337120875000
```

Browser 执行流页显示：

```text
status: draft
SubscriptionAgent Decision action: reply
回复草稿: 墨陌，cc-stand Web 控制面的主动发送和状态回写链路已验证通过，一切正常，不需要你做任何操作 👌
```

点击 `批准发送` 后页面显示：

```text
status: sent
```

等待后本地 state 仍保持：

```json
{
  "status": "sent",
  "error": null,
  "reply_draft": "墨陌，cc-stand Web 控制面的主动发送和状态回写链路已验证通过，一切正常，不需要你做任何操作 👌",
  "sent_at": "2026-06-10T00:42:37.864325+08:00"
}
```

DWS 反查：

```bash
~/.local/bin/dws chat message list-direct \
  --user 340282 \
  --time '2026-06-10 00:42:31' \
  --forward false \
  --limit 10 \
  --format json
```

返回确认：

```json
{
  "content": "墨陌，cc-stand Web 控制面的主动发送和状态回写链路已验证通过，一切正常，不需要你做任何操作 👌",
  "createTime": "2026-06-10 00:42:37",
  "sender": "有怀"
}
```

## 覆盖能力

本轮已覆盖：

- Web UI 创建 `庄潮丰(墨陌)` 单聊订阅；
- Web UI 主动发送入口；
- SubscriptionAgentSession 根据订阅上下文生成低打扰消息；
- SubscriptionAgentSession 直接 `reply` 并跳过 ExecutionSession；
- Web UI 控制输入进入 ExecutionSession；
- ExecutionSession 事件流展示；
- Web UI 改写并发送；
- Web UI 批准发送；
- Bridge 通过 DWS 真实发送钉钉单聊消息；
- DWS 反查确认钉钉侧消息可见；
- 已发送状态不会被后台长任务覆盖成失败。

## 截图说明

本轮再次尝试 Browser 截图：

```text
Page.captureScreenshot timed out
```

因此没有保存截图文件。验证依据为 Browser DOM 快照、页面状态读取、本地 state 和 DWS 反查结果。
