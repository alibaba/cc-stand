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

控制台“添加订阅”从服务端读取平台实例。支持目录查询的平台可以搜人、搜群或选置顶会话；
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

## 4.0 用户级插件（工作台扩展）

4.0 在编译期 Agent/平台接入之外，新增了位于 `<data_dir>/plugins/` 的用户级插件，用于扩展待办、日历、自定义触发器、CLI 动作与独立页面：

- **目录与数据隔离**：插件代码与清单 `plugin.yaml` 放在 `<data_dir>/plugins/<id>/`，持久化数据（如独立 SQLite）单独放在 `<data_dir>/plugin-data/<id>/`（通过 `CC_STAND_PLUGIN_DATA_DIR` 注入），禁止直接读写主库 `state.db` 或平台凭据。
- **安装与授权边界**：可以在控制台 `/plugins` 页直接安装内置官方插件（待办、日历），或直接输入 `github:<owner>/<repo>` / 本机文件夹零 Token 静态校验导入，也可以描述需求交给全局 Stand 编写并运行 `cc-stand plugin check <dir>` 校验。Stand 不能替用户直接安装或授权；就绪后会在全局 Stand 浮标底部、顶栏插件菜单角标和首页「动态 → 待你处理」三处提醒，由本人核对权限后点「同意并安装」。
- **导入和更新要在本机操作**：导入插件、从源更新和改索引源，只能在运行 cc-stand 的电脑上打开本机控制台（`127.0.0.1` 或 `localhost`）操作，或用本机命令行 `cc-stand plugin import`；从其他设备打开的控制台可以安装已就绪的插件和批准动作。
- **改了要重新确认**：插件的文件有变化（从源更新、让 Stand 修改、自己编辑）或申请了新权限，会先暂停，等你在上面三处之一重新确认后再继续运行；改回原样会自动恢复。插件运行时产生的文件要写到 `plugin-data/<id>/`，写在插件自己的目录里会被当成改了代码。
- **装插件就是信任它的代码**：命令行类插件以你的身份在这台电脑上运行，没有沙箱。「只读 / 本地写入 / 对外写入」由插件作者填写，cc-stand 不核实脚本实际做了什么；授权弹窗会列出它要运行的命令和请求的地址，来历不明的插件先让 Stand 通读源码。
- **导航固定与弹窗打开**：官方待办、日历安装后默认固定在主导航；第三方带页面插件（`page.kind: html`）默认收在顶栏/侧栏的「插件快捷菜单」里，点开以居中弹窗在隔离 iframe 中运行（按 `Esc` 返回当前对话），也可以随时用图钉固定到导航栏或切整页查看。
- **动作审批与结果核对**：插件支持 `builtin`、`cli` 子进程和防 SSRF 的 `http` 动作；对外写的动作遵守 CC 的 `send_policy`，默认进入「动态 → 待你处理」等待本人批准执行。批准后可以关掉页面，动作会继续做完；超时、连接中断等结果不明的情况进入 `unknown`，核对外部平台后再手动归档，避免重复执行。
- **升级说明：原有的建待办能力不变**。没装过待办插件时，对话里让 cc-stand 建、改、完成待办和以前一样；安装待办插件后，改由插件授权管理，停用、卸载插件或把某个 Stand 移出白名单，就不再允许它操作待办。
- **编写、发布与发现**：可用 `cc-stand plugin init <id> [--with-page]` 生成规范脚手架，用 `cc-stand plugin check <dir> --publish` 做发布前检查，推送到公开 GitHub 仓库并添加 Topic `cc-stand-plugin` 即可被定时索引自动收录到插件页「发现」列表（按原仓库 Star 与最近更新排序）；他人也可以立即通过 `github:<owner>/<repo>` 或 `cc-stand plugin import` 导入，已安装插件支持在详情弹窗点击「从源更新」。社区索引默认读取 GitHub Pages 托管的 `plugin-gallery/index.json`（可用 `CC_STAND_PLUGIN_GALLERY_URL` 覆盖或设为 `off` 关闭，离线自动回退本地缓存）。

完整清单格式、沙箱通信契约与安全边界见 [插件体系设计](../plugin-system-design.md)。
