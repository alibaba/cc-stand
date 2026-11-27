# DWS 事件同步可靠性排查（2026-10-23）

范围：消息摄取、游标和失败恢复。未修改日常同步实例，未发送消息；真实账号只做读取和有界事件观察，结束正常退订。以下区分历史错误证据、已复现缺陷和验收边界。

## 已确认并修复：事件创建时间被丢弃

- 集团版 DWS 1.0.63 的 75 秒事件观察收到 3 条群事件，`create_time` 都是本地 `YYYY-MM-DD HH:mm:ss`。观察实际运行 84.950 秒，ready、正常退订、退出码 0；不保存正文、身份或会话 ID。
- 原事件解析只接受 RFC3339/毫秒数，而历史解析接受本地时间。事件解析后的 `CreatedAt` 为零，bridge 用当前时间替代；当延迟事件早于已完成 coverage，可能从过新的窗口查询，持续找不到命名边界消息。
- 事件和历史现在共用同一解析函数，兼容本地时间、RFC3339Nano 和毫秒数；无时区时间沿用既有历史解析的进程本地时区。历史仍是消息内容和 coverage 的唯一权威。
- 原代码回归失败，明确得到零 `CreatedAt`；修复后通过。跨 adapter/bridge 回归验证：旧时间事件回退窗口、索引尚未可见时不推进 coverage、索引出现后单份摄取、重复 hint 不重复处理、非空历史/coverage 重开存储后保留。

## 已确认：两次未读查询失败是 TLS 建连超时

- 通过命令、时间和执行记录关联本次两次失败：DWS 官方审计均为 `api / tls_timeout`，工具请求分别约 10.54 / 10.41 秒；调用目标为钉钉 MCP 网关。此时间不包含完整 CLI 启动开销。
- 两次之后分别可见成功未读查询：18:21:05、18:25:04（北京时间），并非永久停止同步。同期权限审计为放行，没有据此修改授权或网络设置。
- 合成故障回归从生产 `PollOnce` 进入：unread 返回同类 TLS 错误时，hint 历史摄取仍成功；只对失败 collector 退避，恢复成功后清除退避，重复消息保持单份。单轮执行继续受现有超时约束，不新增无限重试。

## 订阅创建失败与历史错误的证据边界

- 历史创建失败在 5.348 秒以 CLI 退出码 1 结束，早于应用 30 秒 startup deadline。DWS 保护记录为 retryable/cooldown；等到 next_allowed_at 后的有界尝试 ready 成功，说明没有形成持续的配置/权限拒绝。
- 创建失败发生在同一网络异常窗口，审计同时出现 TLS 超时和 request_failed；原 CLI stderr 未保留，无法追认这次创建请求究竟是哪一种 HTTP 错误，不能把时间相关性写成已证明的同因。
- 原先 3 次 `poll failed` 只有计数，原始诊断不可恢复。时间解析缺陷已复现，但不能宣称这 3 次全部由该缺陷造成。订阅失败仍沿用既有保守保护和轮询降级，不通过清理保护文件或循环重建来恢复。

## 验证结果

- `go test -race ./platform/dingtalkdws -count=1`：通过，97.100s。
- bridge 消息事件、conversation scan 和 unread 失败共享状态定向 race：通过，8.924s；包含上述时间边界、TLS 隔离和非空存储重开回归。
- `make test-boundary-ci`、`go vet ./bridge ./platform/dingtalkdws`、`git diff --check`：通过。并发/调度机制为 L1，不改变模型、路由决策或发送策略，不新增依赖。
- 从修复源码构建的实际二进制，独立脚本只使用 fake DWS：首次 poll 摄取 1 条，隔离 server 被 SIGKILL 后原目录重启保留 1 条，重复 poll 新增 0，持久记录 1 份；实例已关闭，合成运行目录已删除。这不是生产账号的真人消息/断网验收。
- 初次产物的 SIGKILL 已定位为主机执行拒绝：对子进程保留 zombie 后读取 `PROC_PIDEXITREASONINFO`，得到 namespace 27、code 1，内核描述为 “An Endpoint Security product on the system denied the process from executing.”。最小 `version` 调用同样复现，与同步逻辑无关；不是仅根据 SIGKILL 或签名告警推断。未停用或绕过安全措施。
- 从干净的 `bb854e85` 源码重建产物后，仓库原有四项进程集成测试完整通过（配置隔离摄取、错误 primary 拒绝、HTTP/daemon 生命周期、init-memory 续拉）；没有放宽断言。初次执行仍有主机拒绝，后续正常执行；执行拒绝不能由 cc-stand 消息代码修复。
- 脱敏聚合证据：[JSON](dws-message-events-reliability-2026-10-23.json)。远端单测/质量结果以当前源提交的 MR 检查为准。

## 补验：非空历史的完整进程恢复

运行源码为 `bb854e85fc35edadf8eafef91c87f8095011a1dc`，实际产物 SHA256 为 `113cd1201d6ee8e89fc583d37b20e1a077c06c2835ca916bd6e1dbdcf6c31df2`。只使用合成 fake DWS、隔离配置和数据目录，不涉及生产账号、真实外发或主机断网。

- 单聊和群聊各投递一条事件，经真实 consumer、daemon 和历史路径落库。
- ready 后令 consumer 退出；在没有新 hint 时，各新增一条历史消息，fallback unread 将两条补回；同代 consumer 没有被自动重建。
- 以已有四条消息的目录为基础，仅 SIGKILL 隔离 server；停机期间再各新增一条历史消息。同目录重启后，ready 补偿从历史发现并补回两条。
- 再对持有活跃 consumer、已有六条记录的 server 执行 SIGKILL；consumer 因 stdin EOF 退出，停机期间各新增一条消息。同目录再次启动 ready 后补回两条。
- 最终八条消息各保存一份；旧历史保留，重发的旧事件和重复历史没有产生额外副本。两个活跃 consumer 分别在父进程崩溃和正常停止时收到 stdin EOF 并退出。总运行 7.470 秒。
- 额外 181.017 秒真实 DWS 自然观察 ready 成功，收到三条群事件和一条单聊事件，均为本地时间格式；正常退订退出。只保存类型/时间格式，不据此判断该单聊由真人还是机器人发送，也不冒充应用落库验收。

## 补验：当前产物的真实单聊和群聊摄取

同一 `bb854e85` 产物通过只读 DWS 观察代理运行 110.891 秒；代理在进入隔离实例前清除正文/附件，未发送消息或操作日常同步实例。

- 生产 adapter ready，收到自然单聊和群聊事件各一条；两次只读历史核对均匹配事件消息 ID，核对耗时各 0.935 秒。
- 实际 bridge 历史摄取后，各观察到一份持久记录；从收到事件到观察落库，群聊 3.061 秒、单聊 1.647 秒（包含临时路由建立和轮询/查询，不能解释成纯 Stream 延迟）。
- DWS 命令失败、越界调用、路由创建失败和 poll failed 均为零。server 与 consumer 正常退出；隔离运行目录已删除。未获取单聊发送类型，因此不额外声称这条来自真人。
- 本轮证明自然单聊/群聊事件到应用历史的链路；真实账号在断线期间新增消息的补回、长时网络重连仍不在这次样本内，不能用前节合成验证替代。

内核 namespace 的解释依据 [Apple XNU reason.h](https://github.com/apple-oss-distributions/xnu/blob/main/bsd/sys/reason.h)，读取结构依据 [proc_info_private.h](https://github.com/apple-oss-distributions/xnu/blob/main/bsd/sys/proc_info_private.h)；实际退出描述来自上述本机子进程。

MR 保持 WIP：生产账号中断期间补回和长时网络重连仍缺完整样本；历史三次错误与创建失败的精确 HTTP 原因因未留原始诊断而不可追溯，不能据此给出具体归因。未合并或部署。
