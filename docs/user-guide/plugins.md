# Agent 与消息平台接入

cc-stand 是面向个人工作消息流的多 Agent、多消息平台的个人数字替身工作台。
当前发布内置十五个 Agent 和钉钉 DWS；飞书等尚未内置。
插件目前是编译进 cc-stand 的 Go 包，注册后重新构建程序，不支持运行时下载或安装任意插件。

仓库 Go 模块名为 `github.com/alibaba/cc-stand`，新增插件通过 `github.com/alibaba/cc-stand/agent/runtime`、`github.com/alibaba/cc-stand/platform`
等路径引用公共契约。

## 类型、实例与账号

插件类型决定协议和能力；配置中的实例名决定独立连接；`source.profile` 是该实例内的账号选择器。
同一类型可以创建多个实例。不要把已有实例名改作另一种平台或另一套身份使用，否则历史与会话归属会不明确。

```yaml
platforms:
  dingtalkdws:
    type: dingtalkdws
    options:
      dws_bin: dws
  work-dingtalk:
    type: dingtalkdws
    options:
      dws_bin: /path/to/another/dws-wrapper
subscriptions:
  - id: work-room
    name: 项目群
    platform: work-dingtalk
    source:
      type: group
      target: target-conversation-id
      profile: target-account
    send_policy: approval
```

示例路径和 ID 都需要替换成实际值。DWS 凭据仍由官方工具管理，配置中不填写或复制 token。
`dingtalkdws` 是为既有 DWS 数据保留的实例名，只能绑定 DWS 类型；已有配置、订阅 ID、历史和主组织身份兼容。
其他实例独立保存身份；同名账号或消息 ID 不会共享去重和发送状态。

控制台「添加对话」从服务端读取平台实例。支持目录查询的平台可以搜人、搜群或选置顶会话；
未提供目录查询的平台填写目标会话 ID 与账号。Fork 保留来源订阅的平台实例。
Agent 选择器只显示后端实际注册的类型；旧配置引用未安装类型时保留显示并标记“未安装”。

## 接入新 Agent

1. 阅读 [Agent 接入规范](../agent-adapter-integration.md)，优先验证稳定 ACP endpoint。
2. 实现 `agent/runtime.Agent` 与相应 Session 契约，在 `Definition()` 中声明显示名、工厂、
   system prompt 投递保证、context-file 需求与 prompt contract。
3. 在入口导入并注册包，更新边界清单、文档和模型可用性测试。
4. 验证工作目录、提示词、session 恢复/取消、权限、事件和工具身份绑定。

运行时会话能力仍由实际 Adapter/Session 的可选接口决定，注册目录不会凭类型名称猜测。

## 接入新消息平台

实现根 `platform` 包的 `Transport`：

- `Read`：分页读取权威历史；每页提供已经完整覆盖到的时间，不能用最新一条消息代替覆盖证明。
- `Prepare`：只读校验和规范化发送意图。
- `Deliver`：投递已经通过 bridge 策略的意图，返回拒绝、接受、确认或未知的证据。

按需实现身份、回执、表情、撤回、待办、富媒体或联系人目录接口。缺少能力不需要空实现，
控制台和模型工具说明按能力生成；整组 Action Plan 在第一笔写入前完成能力预检。
表情名称和随机选项由各平台提供；有目标或名称限制的表情实现 `ReactionPreparer`。
可选写入错误用 `MutationOutcome` 表达明确拒绝或未知，避免 bridge 根据协议文案猜结果。
注册工厂只做本地构造，不能登录、发消息或启动后台协程；外部资源在带 context 的调用内关闭。

新增类型在 `platform.DefaultRegistry` 注册；启动时可通过 `bridge.OpenEngine` 注入独立的平台
和 Agent 注册表。工厂错误或未知类型会阻止配置保存与发布；已有实例的类型不能原地替换。

普通回复、草稿审批、游标、Seen、会话和恢复继续由 bridge 统一处理。不要在 Adapter 内再建
消息状态机，也不要让 Execution 直接调用平台发送。未知投递结果必须先核对，不能自动重发。

## 富媒体的账号范围

Proxy 的富媒体读取与搜索自动使用当前订阅的平台和账号。独立终端可显式选择：

```bash
cc-stand rich search doc "关键词" --platform work-dingtalk --account target-account
cc-stand rich read --doc-node target-node --platform work-dingtalk --account target-account
```

消息 handle 仍从对应 Inbox 或历史消息解析。缓存按实例、账号、订阅和读取范围隔离；升级后
旧的无账号缓存会冷读重建，不会复制到其他账号。

设计不变量与验证范围见 [平台插件设计](../platform-plugin-design.md)。合成第二平台测试通过，
不代表真实飞书已接入；新平台上线需要单独完成真实账号与投递验收。

## 4.0 用户级插件：触发器

上面说的是编译进程序的 Agent 和平台。4.0 另有放在 `<data_dir>/plugins/<id>/` 的用户级插件，
可以在外部有变化时把事情交给某个 Stand。官方日历、待办插件自带触发器：

| 触发器 | 什么时候触发 |
|---|---|
| 日程开始前 | 提前 N 分钟，改期后重新触发 |
| 日程结束后 | 结束 N 分钟后；规则建立之前就结束的日程不触发 |
| 待办快到期 | 提前 N 分钟 |
| 待办已逾期 | 逾期后；只管规则建立之后才到期、且逾期不超过 24 小时的待办 |

### 把答应的事记成待办

登录钉钉，保持 cc-stand 后台运行。以 Stand「小岚」为例。官方待办插件读取钉钉待办的到期时间，创建和勾选完成都会写回钉钉。

1. 在「插件」安装并启用「待办」，在「哪些 Stand 能用」选中小岚。打开「配置触发器 CC」，选「待办快到期时」，提前 **10 分钟**，交给小岚，处理要求填「只告诉我哪件事几点截止」，点「添加规则」。
2. 打开报名对话，在负责这次交办的 CC 的「边界」里允许「待办」，外发选「请求批准」并保存。单说「简介我来写」不会自动建单。输入「给我加一条个人待办，周五 17:00 前提交报名材料，不用回复小满」，点「交给 Stand」。
3. 在「行动方案」确认只有创建待办一项，对象是自己，标题和截止时间正确。选「整组忽略」就不写入。选「批准并执行」后，到「待办 → 待完成」核对记录。
4. 周五 16:50 起，后台检查到这条待办仍未完成时，会触发小岚。打开全局「动态」，展开标有「插件触发」的记录，在「触发内容」核对状态、标题和截止时间。提交材料后勾选完成，在「已完成」核对。勾选只更新待办状态，材料仍需自己提交。

提前 10 分钟是 Stand 的检查窗口，钉钉自身的提醒时间另设。详见[钉钉待办](./configuration.md#钉钉待办)。

### 改期后核对日程提醒

登录钉钉，保持后台运行。在「插件」安装并启用官方「日历」，确认「哪些 Stand 能用」包含小岚。触发器读取钉钉主日历，新建和改期会直接写入主日历。

1. 在「日历」准备一条周四 19:00–20:00 的日程「写作品简介」，地点填「阅览室」。保留具体时间，全天日程不会触发。
2. 在日历插件里打开「配置触发器 CC」，选「日程开始前」，提前 **10 分钟**，标题关键词填「作品简介」。交给小岚，处理要求填「按这条日程告诉我几点开始、在哪儿」。点「添加规则」，核对列表里的条件和执行者。
3. 如果决定推迟一小时，在 **18:50 前**点原日程的编辑按钮，改为 20:00–21:00，点「保存修改」。回到日历确认原记录已更新。
4. 这条日程不再于 18:50 进入触发窗口。19:50 起，后台轮询命中后，在全局「动态」展开「插件触发」记录。对照「触发内容」核对标题、新时段和地点，再看小岚是否答对了「20:00，阅览室」。

若没有记录，回到「配置触发器 CC」检查规则状态和标题关键词。后台若错过从 19:50 到 20:00 的整个窗口，不会事后补发。

### 自定义脚本触发器

也可以自己写脚本触发器。在 `plugin.yaml` 里声明检查命令，cc-stand 按周期运行它：

```yaml
id: ci
name: 流水线
runtime: {kind: cli, interval_sec: 120}   # 10～3600 秒，缺省 60
triggers:
  - id: failed
    name: 流水线失败时
    command: [node, ./scripts/check.mjs]
    timeout_sec: 10                       # 最多 30 秒
```

脚本从 stdin 收到 JSON（`params`、`cc_created_at`、`now` 等），向 stdout 输出命中：

```json
{"events":[{"entity_id":"build-42","occurrence_time":"第 2 次","title":"构建失败","context":"单测未通过"}]}
```

- 没有命中要输出 `{"events":[]}`，不能省略 `events`。总长不超过 64 KiB。
- 每次返回当前满足条件的全部命中，重复的由 cc-stand 去掉。同一次变化的 `occurrence_time` 要保持不变，不写则同一个 `entity_id` 只触发一次。
- 脚本以你的身份在这台电脑上运行，没有沙箱。安装前会列出它要运行的命令，来历不明的插件不要装。
- 自己的数据写进环境变量 `CC_STAND_PLUGIN_DATA_DIR` 指向的目录。

插件页的「配置触发器 CC」会显示规则没有触发的原因。检查连续失败时会放慢，修改规则后立即重试。
每条规则每次最多处理 10 条命中，其余留到下次检查。cc-stand 停止期间错过的时间窗口不会补触发。
