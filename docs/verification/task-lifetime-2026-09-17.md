# 普通任务生命周期验证（2026-09-17）

风险 L1：harness 计时/取消修复；未修改模型可见提示词、工具协议、权限或发送策略。
不使用等待 15/30/60 分钟的脆弱测试；以手动 timer、无 deadline 的实际 context、
HTTP 登记/续租与持久化终态断言覆盖。

## 行为与回归

- 普通回合、控制台/主动回合和旧异步 Execution 使用可取消、无默认 deadline 的 context。
- 独立 Execution 新 run 不生成 deadline；包括带旧 timeout_mins 的配置，存储中也无 deadline。
- 零预算不调用 WithTimeout(0)，不立即取消；父 context 取消仍传播。
- 静默阈值触发后 session 存活，随后可正常完成；也能响应显式取消并关闭 session。
- 前台 CLI 与 detached child 均登记并续租；无期限任务不会上报 now+0 的伪截止时间。
- 无 PID 启动登记 lease 到期能够持久回投；登记后心跳到期能够关闭任务。
- 新续租使旧 watchdog 失效；完成结果持久化重试期间继续续租。
- 调用方明确提供的 deadline/取消继续兼容；任务没有默认上限不等于忽略用户停止。
- 空闲 session 回收持有 runtime 锁，不会回收有活动 turn 的 session。
- Dream、init-memory 等独立维护操作预算未改。

## 本地结果

- bridge/cmd 生命周期定向 race 通过，分别 5.26 秒、3.84 秒。
- 最终 CLI 全包 race 通过，9.23 秒；调用方 deadline 错误不会被误报成 0 秒任务超时。
- 进程/API 集成门禁通过，21.14 秒。
- 产品边界、相关包 vet、Web 构建通过；Web 保留既有 chunk 大小提示。
- 完整单测门禁通过（退出码 0）：Makefile 原有包集合、-p 1，整包测试上限 25m；
  bridge 483.88 秒、CLI 5.06 秒，其余包通过或命中有效缓存。未跳过用例或放宽断言。
- 本轮无真实模型/L3 回放；不修改生产配置，不部署，不宣称远端 CI 通过。
