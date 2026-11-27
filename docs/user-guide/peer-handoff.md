# cc-stand 与 task-intake

这项接入只做两件事：cc-stand 提交任务，task-intake 发送状态消息。两边都通过 CLI 调用。

## cc-stand 提交任务

对话 Agent（Proxy）直接调用 `task-intake work-item admit`，读取受理结果后回复用户，不需要先启动 Execution。

开启前，在 Proxy 所在机器安装并登录 task-intake，为 `source_type=cc-stand`、`source_tenant=订阅 ID` 配置处理规则。在 Prompt 工作台选择「需求交接」并保存；已有自定义 Markdown 不会被升级自动覆盖，需要重新载入预设或手动改成直接调用。授权交接的任务范围按用户要求和订阅规则确定。

Proxy 先为任务取得稳定请求 ID：

```sh
cc-stand handoff-id --title '修复登录页白屏' \
  --description '修复登录页白屏问题，并补充回归测试。' --json
```

结果形如：

```json
{"subscription_id":"sub_当前订阅","request_id":"hid_这次提交的标识"}
```

再使用返回的两个值直接提交（下面的占位符需要替换）：

```sh
task-intake work-item admit '<request_id>' \
  --title '修复登录页白屏' \
  --description '修复登录页白屏问题，并补充回归测试。' \
  --source-type cc-stand \
  --source-tenant '<subscription_id>' \
  --request-id '<request_id>' --format json
```

`handoff-id` 只保存并返回标识，不提交任务、不启动 Agent。它需要当前 Proxy 上下文；普通终端直接运行会报错。使用 context-file 的 Agent 给 `cc-stand` 命令加上系统提示提供的 `--context-file <路径>` 前缀即可，不需要 Execution 环境变量。编译后的系统提示在交接角色下会直接给出带该前缀、占位符已引用的整行 `handoff-id` 命令，复制即可；前缀由 Agent 传输方式决定，属于 cc-stand 侧编译产物，不是跨仓命令形状。

同一来源消息的同一个任务，标题和内容不变时重试会得到同一个 ID；多个独立任务分别提交。超时后保留原 ID、原标题和原内容，不能换 ID 再建任务。

同一个业务对象会连续来多张卡片时（例如同一合并请求先来「新建」，再来「邀请评审」），给 `handoff-id` 加上 `--stable-key`。键由调用方决定，常用 `mr-` 加编号。同一订阅、同一业务键始终得到同一个请求 ID，不随卡片或轮次变化。

```sh
cc-stand handoff-id --title '评审 mr-30272985' \
  --description '请评审该合并请求。' \
  --stable-key 'mr-30272985' --json
```

业务键去掉首尾空白后不能为空，最长 128 个字符，只允许字母、数字和 `.` `_` `:` `@` `/` `-`，并区分大小写。写错或留空会报错，不会悄悄改成按来源消息取号。这个键第一次成功时绑定当时的标题和内容；以后换了标题或内容再要同一个键，命令失败且不返回 ID，已有 ID 保持不变。请改回第一次的标题和内容再取。它仍然只能在当前 Proxy 轮次里用，Execution 环境里会拒绝。回执字段不变。

提交后的回复以真实回执为准：

| 返回结果 | 应如何说明 |
|---|---|
| 成功受理 | 已提交；不代表已经开始或完成 |
| `routing_status=unmatched` | 已保存，但尚未配置处理规则；给出工作项 ID |
| `routing_status=matched` | 已受理，等待处理 |
| 缺少路由信息 | 只报告已知的受理结果，后续到 task-intake 查看 |
| 超时、断连 | 结果不明；核对原任务或用原 ID 重试 |
| 明确拒绝 | 说明原因，不改为自己执行任务 |

读完回执只回复一次，不先发“收到”再发受理结果。后续进度由 task-intake 管理，cc-stand 不轮询。

## task-intake 发送状态消息

task-intake 的通知程序调用：

```sh
printf '%s' '登录页白屏已修复，回归测试通过。' | \
  cc-stand subs send '<subscription-id>' \
    --source task-intake --request-id '<event-id>' --stdin --json
```

消息正文直接进入 cc-stand 的审批和发送流程，不经过 Agent。通知可以来自 cc-stand 提交的任务，也可以来自其他任务，只要 task-intake 保存了明确的目标订阅。

这里沿用订阅已有设置：

- 订阅已启用，且 `allow_extended_send` 允许主动发送。
- `send_policy=approval` 时待审批；其他策略按现有规则投递。
- `--source` 是来源标签，不是调用凭证。入口面向可信本机进程，没有单独的程序开关或调用方白名单。

在 Execution 环境内（Agent 执行路径，进程带着 `CC_STAND_EXEC_ID`）这条命令直接按 `not_authorized` 拒绝、退出非 0，不发消息；它不是通用安全边界，本机其他普通进程仍可调用。

命令退出成功不等于消息已经发送。检查 JSON 的 `status`：

| 状态 | 含义 |
|---|---|
| `accepted` | 已保存投递记录 |
| `pending_approval` | 待审批，还没发送 |
| `sent` | 已发送 |
| `failed` | 已确认未送达，查看投递记录中的原因 |
| `unknown` | 无法确认是否送达，不自动再发一条 |

相同来源、订阅、请求 ID 和正文重复调用只返回原投递记录，不重复发消息；同一个请求 ID 换正文会报 `conflict`。正文从 stdin 读取并保留换行。机器结果写 stdout，诊断写 stderr。

通知记录绑定的是订阅 ID，不是某个具体会话地址。之后把订阅改绑到别的群或别的单聊，再重试这条旧通知会发到新会话；这是有意的行为，要避免就不要重试旧记录。

原有 `cc-stand subs send <id> <text...>` 是本人手动直发，行为不变；`cc-stand notify` 是浏览器通知，与本节无关。

## 从旧方案迁移

1. 在 Proxy 的 Prompt 工作台重新载入「需求交接」，或更新已有 Markdown：由 Proxy 直接取得 ID 并调用 task-intake。
2. 删除专门要求 `execute --detach` 中转、填写 `handoff_kind` / `peer_id`、读取 `CC_STAND_EXEC_HANDOFF_IDENTITY` 的旧规则。其他工程执行规则继续保留。
3. 删除 YAML 里的 `program_notify` 段。它不再生效；需要停止通知时停用目标订阅或设置 `allow_extended_send=false`。
4. 核对 task-intake 的来源路由和通知目标。通知端的 `subs send` 参数和回执结构保持兼容。已经提交过的任务继续使用原工作项和原请求 ID 核对，不用新流程重新建一次。

`prompt show`、`prompt subscription show` 或 `prompt preview` 发现旧版交接痕迹时会提醒按本节迁移；不会自动覆盖自定义规则。判据是退役方案的字段名与指令形状，不只看占位符：未填写的 `<peer_id>` / `<跟踪入口>` / `<运维前置>`、已填写的外部执行体登记行（`peer_id:`）、语义信封（`handoff_kind=`、「语义信封五项」）、`execute --detach` 委派指令，以及已删除的 `CC_STAND_EXEC_HANDOFF_IDENTITY`。因此把登记项填成真值不等于已迁移。内置预设正文用否定句提到 `execute --detach`、`handoff_kind` 和 `peer_id`，重新载入预设不会触发该提醒。

可以运行 `cc-stand health --json --source task-intake` 检查服务是否响应。健康成功不等于消息可发送。

接入前应完成真实任务提交和消息投递联调。测试结果和未完成项见 [CR 30223518 的评论](https://code.alibaba-inc.com/alidingtalk-dws/cc-stand/codereview/30223518)；实现边界与失败处理见[设计说明](../peer-handoff-epic.md)。
