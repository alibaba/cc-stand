# init-memory 历史回填：单轮超时、分段落盘与断点续拉

对应 Issue #692357。本文档描述 `init-memory` 历史拉取管线的超时、重试、
落盘与恢复设计。dream/记忆巩固语义不在本文档范围内。

## 背景

旧实现有三个叠加问题：

1. `cc-stand init-memory` 只有单个 15 分钟总 ctx（`cmd/cc-stand/memory.go`）。
2. `platform/dingtalkdws` 的 `multiPassFetch` 每轮 DWS 调用没有独立超时：
   慢通道一次挂死就耗尽总预算。
3. 拉取结果全部攒在内存里最后一次性返回：总预算到期时全部作废，
   本地仓库一条消息都留不下。

结果是大窗口初始化一旦遇到慢通道就永远完不成。

## 设计

从对话工具栏初始化只回填历史。HTTP 请求省略 `enable_dream` 时，沿用该订阅当前值，不执行配置写入，异步完成也不能把启动时的值写回去。显式传入 true 或 false 的旧设置入口继续申请变更。异步响应 `started` 仅表示已启动，结果以完成、部分完成或失败事件为准。

### 单轮超时 + 有界重试（platform/dingtalkdws）

`multiPassFetch` 改为分页回调驱动（`HistoryPageHandler`），每轮 fetcher
调用套独立的 `HistoryRoundTimeout`（默认 60s）：

- 单轮生死不由总 ctx 的剩余时间决定。总预算只剩 5s 时，单轮仍有完整
  60s 预算；反之单轮挂死最多消耗 `HistoryRoundTimeout`，不会拖垮总预算。
- 双层设防：进程级 ctx 之外，给 `dws chat message list` /
  `list-direct` 传 `--timeout <秒>`（= 单轮超时 - 15s，下限 1s），
  让 DWS HTTP 层先失败、进程级 ctx 兜底挂死进程。
- 瞬态错误（超时、网络类）有界重试：默认 2 次，指数退避（1s、2s）。
  退避等待监听总 ctx，总预算到期立即退出。
- 业务类错误（`isBusinessDWSFailure`：权限、鉴权、参数非法）不重试。
- 调用方显式取消（`context.Canceled`）不重试，直接上抛。

`History()` 的对外语义不变：内部改为收集分页回调，最后去重、排序、
截取最近 limit 条。新增 `FetchHistoryPages()` 暴露逐页回调，并返回
`caughtUp`：`false` 且无错误表示单次调用的 20 轮上限耗尽，调用方应凭
游标续拉。

### 分段落盘 + 断点游标（bridge）

`Engine.InitMemory` 不再一次性 `adapter.History`，而是通过
`FetchHistoryPages` 逐页处理：

- 每页由 `Store.persistInitPage` 在同一笔 SQLite 事务中写入消息和断点，按流内消息 ID 去重。
  断点写入失败会回滚本页原文。初始化不产生受理回执，也不更新实时轮询进度。
- 游标 `MemoryInitCursor{Since, NextSince}` 保存在 `state.db` 的 `message_bindings.init_cursor`。
  `Since` 记录本次初始化的原始窗口起点，`NextSince` 是已拉到的最新消息时间。
- 总预算到期（`context.DeadlineExceeded`）时不再报错作废：已拉进度已落盘，
  以 `partial` 状态正常返回。单次轮数上限耗尽同样返回 `partial`。
- 下次运行使用相同 `--since` 时从 `NextSince` 续拉；`--since` 变化则旧
  游标作废，从新窗口起点重新拉取。
- 追平后（`caughtUp`）清除游标，从本地仓库读取完整 `[since, until]`
  窗口消息（续拉场景本轮只拉到尾部，scaffold 需要整个窗口），再进入
  memory agent scaffold 阶段。只有 completed 才生成记忆文件。

### 状态归属

- 单轮超时/重试：`platform/dingtalkdws`（Adapter 字段
  `HistoryRoundTimeout` / `HistoryRoundRetries` / `HistoryRetryBackoff`，
  测试可覆写）。
- 断点游标由 bridge 单写者持有，见[消息归档设计](message-archive-design.md)。
- completed/partial 裁决：bridge。CLI、HTTP API、Web 控制台只展示。

### 结果状态

`MemoryInitResult.status`：

- `completed`：历史已追到当前时刻，记忆文件已生成。
- `partial`：预算或轮数上限到期，消息已落盘、游标已持久化；
  保持相同 `--since` 再次运行即续拉。`next_since` 暴露断点。

CLI 在 partial 时额外向 stderr 打印续拉提示；Web 控制台对 partial
显示 warning toast（含续拉说明）。

## 不变量

1. 任何时刻 kill 进程，本地仓库中已有的历史消息与游标一致：游标指向的
   断点之前的消息必然已落盘（先落盘消息，后推进游标）。
2. 续拉不重不漏：Store 按 message ID 幂等去重；游标从最新消息时间推进，
   DWS 分页边界重叠只产生重复拉取，不产生重复入库。
3. 业务类错误永不重试；重试只覆盖瞬态故障，且总次数有界。
4. partial 不生成记忆文件、不推进 dream 相关状态；dream 游标与 init
   游标互不感知。
5. 权限拒绝仍回退空 scaffold（保持既有行为），并清除遗留游标。

## 失败模式

| 失败 | 行为 |
| --- | --- |
| 单轮挂死 | 单轮超时 kill 进程，有界重试后仍失败则本次报错；已落盘页与游标保留 |
| 总预算到期 | partial 返回，进度保留，下次续拉 |
| 20 轮未追平（超大窗口） | partial 返回，下次从游标续拉 |
| 权限拒绝 | 空 scaffold 回退（既有行为），清除游标 |
| 页落盘失败 | 本次报错，游标停在上一个成功页 |
| 显式取消（Canceled） | 报错退出；已落盘页与游标保留，可续拉 |
| `--since` 变化 | 旧游标作废，从新窗口重拉；旧消息留在仓库由 ID 去重 |

## 取舍

- 游标精度为秒（DWS `--time` 与游标格式都是秒级）：断点页边界可能重复
  拉取同一秒的消息，靠 Store ID 去重兜底，换取与 DWS CLI 参数格式一致。
- partial 也走 scaffold 之外的完整落盘，但不生成记忆文件：记忆文件必须
  基于完整窗口，半截窗口生成 scaffold 会误导 proxy。
- 单轮超时不做成配置字段：60s 默认值覆盖慢通道场景，测试通过 Adapter
  字段覆写；避免配置面膨胀。
- 未改动 `pollGroup`/`pollUser` 等轮询路径：它们单轮调用、limit 小，
  不引入分页回调复杂度。
