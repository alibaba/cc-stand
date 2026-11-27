# 消息摄取进展隔离验证（2026-09-16）

## 范围

基线为远端 main `dbcad9dcfb88f47bbb23afaca79c68cddca81d9d`，已包含背压提交 `2661e446b`。
分支 `xinhhd/fix/poll-progress-isolation`，隔离 worktree；不部署、不重启现有服务，不发送真实消息。
风险等级 L1：不改变 prompt、工具协议、审批策略、cursor 提交规则或模型决策。

第一批复用 main 的独立历史 reader、相同元数据免写、文本批次与 UI 限频，补齐查询取消、SQL rows
提前释放和轻量健康/诊断。第二批实现提交栅栏、可取消会话门、合并轮询与独立回收。

## 阻塞与退出回归

`bridge/poll_progress_test.go` 使用真实 Engine/Store、SQLite 和内存 syntheticPlatform；
网络和真实 DWS 不参与。等待通过 channel、连接池 WaitCount 和受锁保护的调度状态同步，
进展断言上限 3 秒不是生产延迟 SLA。

| 场景 | 主动制造的条件 | 断言 |
| --- | --- | --- |
| 历史读挂起 | 占满两个只读连接，确认历史请求已在连接池排队 | 独立业务写入和真实 PollOnce 仍返回；取消历史请求后无额外连接占用 |
| 状态锁挂起 | 持有 Store 门及 daemonMu | health 仍返回；历史等待在 context 到期退出 |
| 轮询合并 | 首个周期挂起，24 个调用者进入 pending cohort | 只运行一个后续周期，所有等待者获得同一结果 |
| 轮询取消 | 持有周期门，或取消最后一个 pending waiter | 不启动迟到周期；scheduler 恢复为空；执行者返回前已退出实际执行函数 |
| 旧事件与 reset | session 事务在故障注入点挂起，并发 reset | Engine 注册表可查询；reset 等待提交后清理；旧 runtime 的晚到 ID 被拒绝 |
| session 提交取消 | 分别占住 Store 门和唯一写连接 | context 到期返回；内存及持久 session ID 不接受取消结果 |
| 全局重置等待 | 持有 lifecycle 写门 | runtime 请求到期退出，不创建迟到 runtime |
| 回收 Close 挂起 | fake session.Close 等待显式 release | 同时 PollOnce 继续；取消并释放 Close 后回收 worker 确认退出 |
| 扫描后 turn 变忙 | rt.mu 在真正回收前被占用 | 回收跳过，不等待活动 turn |
| 诊断与健康 | 无 owner 权限、取消采样、进程退出状态切换 | 拒绝无权请求，归还采样控制权，健康快照同步 daemon 退出 |

已有 reset、轮转、会话持久化回滚、归档覆盖、关闭、PollOnce cursor 和会话 teardown 测试一同回归。

## 验证结果

- `make test-boundary-ci`：通过，包含三平台包边界与 go mod tidy 一致性。
- 定向 `go test -race ./bridge`：通过，169.862 秒；覆盖 Runtime、ResetProxy、Session、Poll、Health、
  Residency、Archive 及新增阻塞场景。
- `make test-vet-ci`：全部产品包通过。
- `make test-integration-ci`：隔离进程/API 测试通过，16.900 秒。
- `make build`：Web/内嵌资源/官方固定版本 DWS 校验/Go 二进制/本机签名完整通过；Web 只有已有
  bundle 大小提示。DWS 使用另一隔离 worktree 中按固定 SHA256 核验过的官方缓存。
- `GOFLAGS=-v make test-unit-ci`：整批通过，退出码 0。日志统计 3,098 条 PASS、45 条条件 SKIP
  （含子用例），0 FAIL；bridge 包 738.565 秒，DWS 包 72.176 秒。条件跳过不计为通过。
- 新增 13 项进展/取消/诊断测试全部通过；`gofmt -l` 和 `git diff --check` 无问题。
- 本地日志保留在 `/tmp/poll-progress-unit-complete.log`、`/tmp/poll-progress-race-complete.log`、
  `/tmp/poll-progress-vet-complete.log`、`/tmp/poll-progress-boundary-complete.log`、
  `/tmp/poll-progress-integration-complete.log` 和 `/tmp/poll-progress-build-complete.log`。
  这些是本地验证，不代表远端 CI 或已部署服务。

先前诊断中修正了两处兼容细节：手动 reset 继续保留 provider 当前 session ID 的交接语义；
预先取消的 turn 继续关闭空闲旧 session，但不等待或关闭其他 turn 占用的会话。初次新增进展测试
误用了默认 DWS 测试配置，改为显式 syntheticPlatform 后验证真实 PollOnce 的推进。旧代码的被
中止整批运行和中间失败运行均不计入最终门禁。

## 构建产物的独立 HTTP 验证

用最终 `make build` 产物启动全新 config/data、随机回环端口、DWS fail-closed shim，未启动 daemon。
验证 `/healthz` 包含 poll 阶段投影，匿名 profile 请求返回 403；携带临时 owner token 的 goroutine、
mutex、block 请求返回有效 gzip profile。结束后进程正常退出（code 0）。

证据目录：`/Users/xinhhd/.codex/tmp/poll-progress-smoke-a7tivyxp/`，包含 `result.json`、三个 profile
和测试实例日志；三个 profile 均通过 `go tool pprof -top` 解析，没有保存 owner token。该检查只证明独立产物的启动、路由、权限及退出，不是
对当前后台服务的部署验证。

## 实现边界

- 不使用普通请求的超时掩盖仍在运行的周期：周期由调用者同步执行，回收 worker 属于 daemon
  generation，后者退出时 join。取消等待者不启动后台等待锁的 goroutine。
- 不支持 context 的 adapter Close 继续受既有 bridge join/adapter 关闭策略约束。join 到期
  不等同底层方法已退出；单独回收执行门防止重启 daemon 造成重叠回收。旧结果不能写回新 runtime。
- 这批验证证明合成阻塞下的进展、退出及状态一致性，不是对历史 21 分钟空档的逐线程重建，也不是
  已部署服务的延迟测量。原有 Dream/归档定时维护顺序不在本次空闲 session 回收拆分范围。
