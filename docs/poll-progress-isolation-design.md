# 消息摄取进展与并发隔离

## 背景与分批落地

背压优化已合入 main：历史查询独立只读池、订阅 SQL 过滤、锁外解析、相同 session 元数据免写、展示事件有界合并、UI 刷新合并。剩余风险是不可取消的轮询排队、同步 session 回收，以及 Engine 注册表锁覆盖 Store 持久化。

第一批补齐历史查询取消、轻量健康快照与轮询诊断。第二批收窄运行时锁、合并轮询请求、隔离回收并验证取消和旧会话提交。

## 不变量

- SQLite 业务写入继续单连接事务；历史只读连接不参与写入队列。SQL rows 必须在 JSON 解码前释放，取消须返回错误而非伪装成空历史。
- 同时最多一个轮询周期；执行中的重复请求合并为必要的后续周期。取消的等待者不能触发新周期。共享周期的所有者负责退出，不能通过每次请求启动一个等待锁的 goroutine 实现取消。
- poll_cursor / sync_cursor 的既有提交规则不变；配置权威仍由 pollMu 保护。
- Engine.mu 仅保护运行时注册表和短内存操作。会话提交和删除以独立提交栅栏排序；校验与持久化之间不得允许 reset/rotate 完成。
- 回收仅尝试获取空闲 runtime，不能排队等待活跃 turn。并发回收有界；周期拉取不等待 Close。Close 仍遵循既有 bounded-close 与 leak registry 契约。
- 取消不等于退出：同步操作继续遵守 context，无法取消的 adapter Close 由现有有界关闭策略承担；不能让迟到事件写回新 session。
- /healthz 使用独立快照，不能等待 Store 的业务锁或数据库。最近开始、结束、成功分别记录，失败不更新成功时间。

## 失败与取舍

历史查询失败由新的 context API 返回给 HTTP 调用者；旧内部调用保持现有降级语义。健康信息允许短暂滞后，不能作为业务裁决依据。回收竞争失败跳过本轮，下一轮再试。诊断采样按需开启，默认无 mutex/block 采样开销。

## 验证

风险等级 L1：不改变 prompt、模型工具协议、审批或发送策略。使用隔离脚本与假 adapter，覆盖历史读池耗尽、回收挂起、reset 与旧事件竞争、多个轮询入口并发和取消。除 race detector 外直接断言进展与退出。禁止使用真实 DWS/模型请求作为单元测试依赖。

## 实现边界与资源预算

- 第一批：独立 reader 及输出/UI 合并复用已合入的 `2661e446b`。本次补齐 QueryContext、SQL rows
  提前释放、可取消 Store 门、原子健康快照、分阶段耗时与按需 profiler。历史 HTTP 失败显式返回。
- 第二批：per-key commit gate 同时覆盖 session 事件写入与删除；运行时工厂在 Engine.mu 外。
  全局 lifecycle 读写门使用 x/sync 加权信号量，可取消等待且保留 writer 公平性；每 key 和 turn 门
  用可取消 channel。业务持久化仍是 Store 单写事务，不更改审批/发送 claim 的一致性边界。
- 调度器不增加 worker：一个调用者同步执行周期，执行期间请求合并到一个 pending cohort。
  cohort 的第一个存活调用者成为执行者，使用它的 context；执行者取消时其他等待者同样收到失败，
  不转移未完成工作、不偷偷再跑。群订阅 bootstrap 在两个调度门释放后运行并继承原 context。
- 回收每分钟一次、跨 daemon generation 最多一个 worker，TryLock 跳过忙碌会话；取消后不再选取
  下一个 victim，daemon generation 退出前 join worker。adapter Close 不支持 context 时继续使用
  现有 150 秒 bridge join 上限及 adapter 自身更短的关闭预算。daemon stop 的原有 10 秒 join 到期
  只表示调用方停止等待，不代表底层 Close 已退出；新 generation 不会再并发启动另一个回收者。
- x/sync 使用依赖图中已有校验和的 v0.20.0；没有升级 SQLite 或其它依赖。
- 健康驻留投影在 Store 解锁前发布，复制的只有计数及读用途小表，不遍历/序列化历史对象。
  context 门等待显示在 block profile；sync.Mutex 等待在 mutex profile。采样为运行时累计数据，
  不是请求窗口的自动差分。

本次取消能力覆盖轮询排队、历史读连接/状态门、会话生命周期/turn/提交门以及会话元数据 SQL
事务。已有 DWS CommandContext/WaitDelay 和会话执行名额取消继续沿用。同步文件系统调用和不支持
context 的 adapter 工厂/Close 无法被 context 强行中断；不能把请求期限宣传为全系统硬实时上限。
既有 Dream/归档定时维护顺序未调整，不在本次空闲 session 回收隔离范围。

## 对话归档读写隔离

[消息归档](message-archive-design.md)中的正文只按页交给调用者。时间线、Dream、按 ID 定位和联合历史读取
均先获得本页的键与原始字节，再关闭 SQL 游标、结束读事务，最后解析平台消息。等待只读池时不持有
Store 锁。请求被取消时不能把已读的一部分作为完整历史交付。

实时交付需要的绑定 ID 和小型进度记录沿用 Store 的串行写连接，避免两条只读连接都在服务历史请求时
阻塞已提交事件。这个路径不读历史正文。消息页版本用原子计数复核，避免释放读连接后再次排队等写者。
`TestIMArchiveReadPoolSaturationCannotBlockAdmission` 占满只读池，验证取消、实时提交和派发。
