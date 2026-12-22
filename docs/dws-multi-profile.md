# DWS 多 Profile 消息流设计

## 背景

cc-stand 过去只使用 DWS 当前组织 profile。钉钉个人账号同时加入多个组织时，当前
profile 的消息接口不一定返回其他组织拥有的内部群，因此跨组织群可能无法被搜索、订阅
或轮询。

cc-stand 将 DWS `1.0.55` 作为最低版本，并使用全局 `--profile <selector>` 为单次业务
命令选择组织。cc-stand 需要在不
读取或迁移 DWS token 的前提下，把多个组织的消息统一接入现有订阅工作流。

## 登录、数据授权和有效期

DWS profile 登录与跨组织聊天数据授权是两层独立状态：

- `dws auth ...` / `dws profile ...` 建立某个组织的登录身份；
- `dws chat data-auth cross-org ...` 为该登录身份授予
  `chat.data:cross-org` 数据读取权限。

登录成功不等于已经具有跨组织数据读取权限；反过来，切换 current profile 或新增另一个
profile，也不应被当成已有授权自动失效或需要续期的证据。只要授权仍在有效期内、绑定的
profile 与 agentCode 都和实际读取一致，就应复用已有授权。

`cross-org` 支持 `once`、`session`、`timed` 和 `permanent` 四种策略。授权并非一定要指定
时间：`timed` 有有效期，CLI 默认 `24h`，建议显式传 `--ttl`；`permanent` 不使用 TTL；
`session` 使用 `--session-id`。例如：

```bash
# 有界授权，72 小时后失效
dws chat data-auth cross-org --all --grant-type timed --ttl 72h \
  --profile <profile-selector> --agentCode <runtime-agent-code> --format json

# 长期授权，不指定 TTL
dws chat data-auth cross-org --all --grant-type permanent \
  --profile <profile-selector> --agentCode <runtime-agent-code> --format json
```

这里的 `--all` 表示该次授权的 `targetOrgId` 为 `*`，不表示自动覆盖本机保存的所有 DWS
profile。多 profile 环境应对每个需要跨组织读取的 profile 单独执行一次，并始终显式传
`--profile`，以便准确审计各组织的成功、失败和有效期。

授权还必须绑定到实际发起读取的 agentCode。授权命令的 `--agentCode`、cc-stand 运行时的
`DINGTALK_DWS_AGENTCODE` 和 DWS 请求身份必须一致；否则命令即使返回“授权成功”，也不能
授权另一个 agentCode 的读取。cc-stand 不读取 token，也不会自动扩大或续期 DWS 数据
权限；出现 `AUTH_PERMISSION_DENIED` 时应先核对 profile、agentCode、授权策略和到期时间，
不要直接重复授权。

## 配置和兼容

cc-stand 默认通过 `dws profile list --format json` 自动发现已登录组织。platform
options 也允许关闭自动发现，或补充额外 selector：

```yaml
platforms:
  dingtalkdws:
    type: dingtalkdws
    options:
      dws_bin: ~/.local/bin/dws
      discover_profiles: true
      profiles:
        - corp-secondary
```

`discover_profiles` 默认为 `true`。自动发现使用 profile 列表中的 active corpId，并以 1
分钟 TTL 缓存；新组织登录后无需重启即可被发现。`profiles` 是可选的额外 profile
selector，可用于补充尚未出现在 profile 列表中的组织。selector 可以使用 DWS 已支持的
profile 名或 corpId；profile list 可用时，cc-stand 会把组织名立即规范化为 active profile
的稳定 corpId，再参与去重、轮询、订阅匹配和消息标记。配置仍建议直接写 corpId，避免同名
组织产生歧义；cc-stand 不保存对应 token。

DWS 1.0.54 起 `primaryProfile` 可能使用 `corpId:userId` 标识具体账号。cc-stand 的消息
路由仍以组织为边界，因此会把合法的复合 primary selector 规范化为对应 active corpId；
旧版纯 corpId 和单 profile 时的空值回退保持兼容，畸形复合 selector 仍按无稳定 primary
失败关闭。

缓存刷新失败时保留最后一次成功的 profile 列表和 primary。此时即使最后一次只发现一个
profile，也会临时显式传入该 primary，避免空 source 跟随 DWS current profile。进程启动后
若从未成功发现 primary，任何依赖空 profile 的读写都直接报错；显式带 profile 的订阅仍可
独立工作。该失败关闭策略优先保证不会跨组织误发。

bridge 的轮询目标同时包含启用订阅显式声明的非空 profile。因此即使 discovery 首次失败，
或关闭 `discover_profiles` 且没有把 selector 重复写入 platform options，显式 secondary
订阅仍会使用自己的单一 profile 继续读取；只有无法安全解析的空 primary 被跳过。

如果 DWS 返回的既有 primary 已变为非 active，而 secondary 仍然 active，cc-stand 不会把
secondary 自动提升为 primary。已有最后成功快照时继续把空 source 固定到旧 primary，让
对应 DWS 调用明确失败；没有快照时直接返回发现错误。

DWS 只有一个 active profile 时，cc-stand 继续不传 `--profile`，因此已有订阅 ID、cursor
和本地消息目录保持不变。发现两个及以上 profile 后，所有 DWS 命令都使用固定 corpId；
primary profile 对外仍标记为空字符串，以兼容已有订阅 ID 和 cursor，其他组织标记固定
corpId。空 profile 在内部稳定解析为 primary，不再跟随 DWS current profile。设置
`discover_profiles: false` 且不配置 `profiles` 可恢复严格的旧读取行为，但此时空 profile
仍按 DWS current profile 解释。
`discover_profiles: false` 且显式配置 `profiles` 时，只轮询这些固定 selector，不再
隐式加入空 profile；调用方必须把需要读取的每个组织都明确列出。

## 数据模型

`dingconfig.SourceConfig` 增加可选 `profile` 和 `conversation_id`。多 profile 自动发现、搜索和置顶会话把
非 primary 组织的固定 corpId 写入 source；primary 保持 legacy 空标记，但运行时固定解析
为 primary corpId。`dingtalkdws.Message` 同样记录可选 `profile`，用于附件下载和审计。
`source.profile` 必须是单个 selector，配置加载和 adapter 执行前都会拒绝 CSV 值。旧配置若
使用组织名，运行时会按 profile list 规范化为 corpId；名称和 corpId 同时出现时只形成一个
轮询目标，bridge 也按规范化后的 tag 匹配订阅，不会把同一组织采集两次。

`conversation_id` 是单聊的稳定路由键。群聊的 `target` 本身就是 conversation ID；单聊
过去只保存对方 user/open ID，无法路由“本人发出的消息”。升级时 cc-stand 先从已有本地
消息补全该字段；若尚无缓存，则在下一条可识别对端身份的入站消息到达时学习并保存。
`conversation_id` 不参与确定性订阅 ID 哈希，因此补全不会迁移现有订阅、cursor 或目录。

确定性订阅 ID 的 key 为：

```text
[profile + ":"] + source.type + ":" + (target_open_id || target)
```

profile 为空时保持旧 key，避免现有订阅迁移。显式创建的额外 profile 订阅即使使用相同会话
ID，也会得到不同订阅 ID。各自的 `poll_cursor`、`sync_cursor` 和 Seen 集合相互隔离。
[消息归档](message-archive-design.md)按平台实例、规范账号和会话身份隔离原文。
默认自动发现会额外按稳定 `conversation_id` 去重跨 profile 镜像：已有订阅优先，同批首次发现
时 primary 优先；不同 conversation ID 和无法证明同源的未绑定私聊仍按 profile 隔离。该规则
只阻止自动创建副本，不合并或删除用户显式配置的订阅。

subscription ID 仍是 inbox、处理游标、memory 和 Agent session 的状态边界。
归档原文使用稳定的流 ID，订阅绑定分别保留同步和初始化进度。
已有 ID 的 platform、profile、source type、target 或 target_open_id 不允许通过单订阅 PUT
或全量配置 PUT 原地修改；需要换组织或会话时必须创建新订阅。`conversation_id` 仍允许按前述
学习流程补全，因为它不改变对端身份和确定性 ID。

这里有一个只用于升级兼容的窄例外：`40fbccf4` 之前创建的群订阅没有 `source.profile`，升级后
空值会稳定路由到 primary；若该群原本属于 secondary，bridge 可在有确定证据时只补写正确的
profile，并保留原 subscription ID。允许触发的证据仅有两种：secondary 采集已在同一
`conversation_id` 读到该群；或空 profile 的群消息读取明确返回
`CrossOrgPermissionDenied`，随后对本轮 DWS 新鲜发现的其他 active profile 逐一探测，且恰好一个
可访问。超时、认证错误、profile discovery 失败或多个 profile 可访问都属于不确定结果，不改配置。
保存失败会回滚内存中的 profile。这个例外不是通用换组织入口，Web/API 的 routing identity
不可变约束保持不变。

补写只更新 YAML 中该订阅的 `source.profile`。原 ID 若等于空 profile 时代的确定性 ID，后续启动
迁移会识别并保留它，因此原 inbox、时间线、消息、cursor、memory、Proxy/Execution session 和规则
继续由同一 ID 拥有；当次触发修复的消息批次也在保存成功后继续进入原订阅。

`#692955` 起，空 profile 的**单聊**订阅另有一条启动期一次性解析路径（不做运行时动态
rebind）：多 profile 环境下空 profile 只能走 primary 发现路径，会话实际属于另一组织时，
错组织的 `list-direct` 返回空且无错误，订阅静默失效。启动时（subscription ID 迁移之前）
cc-stand 对每个这类订阅、每个 active profile 做一次轻量 `list-direct` 探测（`--limit 1`，
每次探测独立超时，整轮解析有总预算），恰好一个 profile 能读到会话证据时，把该 profile
的稳定 corpId 写入 `source.profile` 并持久化；0 个或多个候选不改配置，记结构化日志，并在
`/api/dws/status` 的 `subscription_issues` 中暴露未决提示，等待人工指定组织。该解析只覆盖
`source.type=user` 且 profile 为空的订阅，不触碰群订阅和已带 profile 的订阅；单组织环境
空 profile 无歧义，直接跳过。绑定后保留空 profile 时代的确定性订阅 ID，启动迁移据此跳过，
不搬 inbox、cursor 和目录。探测报错、超时或 profile 发现不可用都视为不确定，不绑定。
若唯一候选恰好是 primary 组织，后续启动的规范化步骤会先按 primary legacy 语义把它还原为
空 tag，启动解析会再次钉回 corpId；运行期读取始终使用固定 corpId，不依赖发现路径选组织。

## 读取流程

主消息采集先读取带 TTL 的 profile 列表，再按 profile 运行混合采集：

```text
每轮：list-unread-conversations --profile <corpId>
      -> 仅未读指纹变化的已订阅会话调用 message list --profile <corpId>
每 30 秒：list-mentions --profile <corpId>
每 60 秒：list-all --profile <corpId>
```

只有单 profile 兼容模式省略 `--profile`。

每批结果在进入 bridge 前标记 profile；时间范围搜索按 DWS cursor 完成分页和 message ID
去重。bridge 按 `(profile, openConversationId)` 路由到订阅。只有低频 `list-all` 批次完整
持久化后才推进 profile ingest cursor。普通错误下未读、@我、全量补偿和单会话补拉分别退避；
任一读取返回 `RATE_LIMIT_ERROR` 时，该 profile 的所有读取采集器共享冷却，但 DWS 限流多为
瞬时抖动而非持续限流：前 3 次连续命中只暂停 5 秒（远低于旧版 30 秒），只有连续超过 3 次
才开始指数拉长（15 秒起步），且封顶 1 分钟（不再是旧版 5 分钟）。期间任何一次成功都会
清零连续计数，下一次命中重新按 5 秒起步，避免一次偶发限流拖慢整个 profile 的实时性。
其他 profile 继续工作。

`History`、未读群补偿和按需历史查询仍只使用 `source.profile`，不会跨 profile 查询同一
会话；后台主轮询不再逐订阅执行 `Poll`/`History`。

`list-all` 只作为每分钟一次的增量防漏补偿，不作为每秒消息流。cc-stand 只持久化已订阅
会话，以及符合默认订阅规则的入站单聊或群 @ 消息；普通未知群消息不会落入本地仓库。
如果未读摘要已经指向新消息、但所属 profile 的单会话消息列表因服务端一致性延迟暂时为空，
该会话保持未完成状态并独立退避重试，不影响另一个 profile 的读取。

`list-mentions` 的结果带有服务端已验证的 @ 当前用户语义。bridge 用它满足 `{me}` 关键词和
已有群订阅的 `reaction_scope=mentions`，但不绕过 trigger scope 或其他自定义关键词。默认群
@ 订阅开启，或目标 profile 存在已启用、已配置自动表情的 mentions 范围订阅时，collector
都会运行；默认订阅开关只决定是否从结果自动创建订阅。尚未学习 `conversation_id` 的单聊则在
catch-up 周期按 peer 做一次 profile 固定的 `list-direct` 兜底，解决首批仅有本人消息时无法
路由；学习成功后自动退出该兜底。

未读群若需要额外读取消息窗口才能判断是否 @ 当前用户，每个 profile 每个轮询周期最多补拉
1 个。其余候选先持久化并至少顺延 5 秒，不增加失败次数；冷启动、重启恢复或大量未读群不会
形成同轮请求突发。已有订阅在另一 profile 下的镜像会在补拉前跳过。

## 写入不变量

任何发送、引用回复、emoji 操作和媒体下载只能使用消息/订阅所属的单一 profile：

- 普通发送、引用回复、emoji：使用 `source.profile`；
- 媒体下载：使用 `message.profile`；
- 单 profile 模式下 profile 为空：不传 `--profile`，沿用当前 DWS profile；
- 多 profile 模式下 source 的 profile 为空：固定路由到 primary profile；
- primary 无法从本轮或最后一次成功发现中确定：写操作失败，不回退到 current profile；
- 禁止把 CSV profile selector 用于任何写命令。

发送仍由 bridge 的 `send_policy` 裁决，execution agent 不能直接发送钉钉消息。

## 身份和失败模式

primary 的 `self_info` 继续使用原有持久化字段，保持自订阅和 WebUI 兼容。启动时 cc-stand
按启用 profile 分别执行 `get-self`，额外组织身份保存在运行时 profile map 中；消息按
`message.profile` 选择对应 user/open id 判断 `IsSelf`。某个额外 profile 身份缺失时，
`others` / `me` 等依赖身份的触发失败关闭，不把本人消息猜成他人消息；`all` 仍保持显式
“不区分发送者”的语义。

`/api/dws/status` 只允许稳定 primary profile 的 `get-self` 结果更新持久化 `self_info`。
如果 profile list 不可用，当前 profile 身份可以用于健康状态展示，但不得写入 primary 缓存，
避免 DWS current 指向 secondary 时串改主身份。

primary 的“我自己”订阅只能复用空 `source.profile` 的 user 订阅。即使 secondary profile
恰好返回相同 userId/openId，也必须保留为独立订阅，不能被置顶或改写成 primary self。

WebUI 设备登录成功后会立即失效 profile 发现缓存，并重新读取全部 profile 身份；新增组织
不需要重启 cc-stand。通过 DWS CLI 新增的 profile 会在下一次 profile list 刷新（最长约 1
分钟）后被轮询发现，并在读取消息前单独补取该 profile 的身份；补取失败只让该 profile 的
身份触发失败关闭，不阻断其他 profile 的消息采集。全量刷新会原子替换 secondary 身份表，
已退出组织不会保留陈旧身份。

全局设置会按 DWS 返回的 exact account selector 展示 profile。删除前必须显式确认，并且该 profile
不能仍被任何订阅引用；后端再次读取 profile list 后，只执行带 exact `--profile` 的
`dws auth logout --yes`。无 profile 的全量 logout 和只带 bare corpId 的组织级 logout 都不允许。
删除成功后立即刷新运行时 profile 缓存和身份；cc-stand 不删除本地消息，也不会把原订阅静默改绑
到其他 profile。

订阅内的文档和 AI 听记读取同样使用 `source.profile`，不会因为 DWS current profile
切换而跨组织读取。

已知失败模式：

- profile 未登录或过期：该 profile 本轮跳过，其他 profile 继续；
- profile 读取触发 DWS 限流：该 profile 的所有读取采集器共享冷却（前 3 次连续命中 5 秒
  快速重试，之后才逐步拉长、封顶 1 分钟；任意一次成功清零连续计数），其他 profile 继续；
- profile 列表刷新失败：使用最后一次成功快照；没有快照时空 profile 操作失败；
- current profile 被切换：不改变已发现 source 的归属；
- 会话只存在于另一 profile：群订阅必须由搜索/未读/置顶结果创建带 profile 的订阅；空 profile
  单聊订阅由启动期解析在证据唯一时自动钉死，否则按未决提示人工指定组织；
- `40fbccf4` 前的 secondary 群订阅遗漏 profile：仅在上述两类唯一、确定证据下自动补写；其余情况
  继续按 primary 失败关闭，等待人工诊断；
- 多个 active 组织使用同一名称：名称无法稳定消歧，配置改用对应 corpId。

## 验证

- primary selector 单元矩阵覆盖 legacy corpId、合法 `corpId:userId`、空字段和多分隔符；
- 真实 `cc-stand poll-once` + fake DWS 集成测试确认 malformed primary 在任何
  `list-unread-conversations`、消息读取、发送、回复或表情命令前失败关闭；
- 单 profile adapter 测试确认业务命令不增加 `--profile`；
- 多 profile adapter 测试确认 primary/current 切换后仍使用固定 corpId；
- fake DWS 覆盖 `profile list` 自动发现和 1 分钟缓存；
- fake DWS 覆盖刷新失败后固定 last-known primary，以及首次发现失败时禁止空 profile 写入；
- fake DWS 覆盖 primary 失效时不把唯一 active secondary 提升为 primary；
- fake DWS 覆盖当前 profile + 额外 profile 聚合和部分失败；
- `list-unread-conversations`、`list-mentions` 和 `list-all` 覆盖 profile 固定路由、分页和独立退避；
- 20 个订阅 / 2 个 profile 的空闲周期只执行 2 次未读查询；只有未读指纹变化的会话才执行
  `message list`，`list-all` 每分钟每 profile 最多一次；
- 多个未知未读群同轮出现时，每个 profile 最多补拉 1 个群消息窗口，其余候选持久化后
  按至少 5 秒间隔排空；已有订阅的跨 profile 镜像不重复补拉；
- 一个 profile 的任意读取触发 `RATE_LIMIT_ERROR` 后，其未读、@我、全量补偿和单会话补拉
  共享冷却，前 3 次连续命中只 5 秒快速重试、之后封顶 1 分钟，成功后清零；另一个 profile
  仍继续采集；
- 默认自动发现同一稳定 conversation ID 时已有订阅优先、首次同批 primary 优先；不同
  conversation ID 和显式订阅保持 profile 隔离；
- Poll/History/Send/Reply/DownloadMedia 覆盖单 profile 路由；
- profile 级 self identity 覆盖额外组织本人消息识别；
- 富内容读取覆盖订阅所属的单一 profile；
- 订阅 ID 测试覆盖空 profile 兼容和跨 profile 隔离；
- Web/CLI 创建订阅时透传 `source.profile`；
- 配置和 adapter 测试覆盖 CSV profile selector 被拒绝；
- DWS 登录后 profile 缓存失效和新增组织身份刷新；
- profile 管理覆盖 exact account 展示、订阅引用删除门禁、写前重读、exact logout 和删除后刷新；
- DWS CLI 新增 profile 后，轮询路径惰性补取 secondary 身份且不要求重启；
- 组织名与 corpId selector 规范化为同一轮询和订阅路由 tag；
- DWS 状态查询不会把 current secondary 身份写入 primary self_info；
- 单订阅和全量配置更新均拒绝已有 subscription ID 跨 profile/会话原地换绑；
- 旧 secondary 群由采集命中或唯一可访问 profile 自愈时保留 subscription ID 和已有状态，并继续
  处理触发修复的当前批次；重启后也不执行 ID 迁移；
- 启动期空 profile 单聊订阅在唯一 profile 有会话证据时钉死该 profile 并持久化，保留原
  subscription ID；0 个或多个候选不绑定，DWS 状态暴露未决提示；
- 已带 profile 的订阅、群订阅和单组织环境不触发启动期 list-direct 探测；
- 网络超时、认证错误、profile discovery 失败、多个 active profile 可访问、保存失败均不改绑；
- profile discovery 首次失败或关闭时，显式 secondary subscription 仍能独立轮询；
- 并发手工 poll 与 daemon poll 串行执行，运行时配置写入不与 PollOnce 竞争；
- 结构化 mention 在正文无字面 `@真名` 时仍能按 `create_and_process` 触发；
- conversation ID 未知且首批仅有本人消息时，低频 direct fallback 能绑定并入库；
- 跨 profile 搜索、未读和置顶聚合不超过调用方的总 `limit`；
- 隔离 data-dir 运行集成测试，不使用真实 token 或私聊内容。
