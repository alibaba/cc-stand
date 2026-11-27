# 千问办公 provider 验证记录（2026-10-09）

新增 `qwenwork` AgentType，经正常集团登录取得独立 deviceToken 凭据，直接运行千问办公 CN
原生 `qoderclicn`。同一认证目录的任务共享 access/refresh 凭据，由 provider 提前刷新。
验证等级为 L2；真实模型和认证已通过。2026-10-09 验证时正式服务未部署，
2026-10-10 的[本地部署验证](qwenwork-local-deployment-2026-10-10.md)另行记录。
逐任务额度扣费没有独立明细证据。

## 版本与范围

- macOS arm64；千问办公 CN 1.2.5，内置 `qoderclicn` 1.1.59。
- 原生 CLI SHA-256：`28bdafe56306be19c3deeb58760ddb9e3d98f819420ab7d22a91a27ca32e4f5e`。
- 使用当前 worktree 的生产 `agent/qwenwork`、原生 stream-json 和 cc-stand CLI；不经 SDK
  转发，不通过 App 创建任务。未增加第三方依赖。
- 登录和 CLI profile 使用私有临时目录；模型输入是合成消息、合成记忆标记和临时 cwd。
  DWS 替身禁止真实写入，并独立记录 CLI 调用。`real_dws_writes=0`。
- [脱敏认证元数据、ACP 失败与完整原生回放](qwenwork-provider-2026-10-09.json)保存提示词、
  事件、工具调用、终态、CLI 退出状态与错误。发布前检查 access/refresh 原值、三个身份 ID
  和私有路径均不存在。错误字符串另有带事件下标的记录，避免 Go error 被编码为 `{}` 后丢失原因。

## ACP-first 的实测例外

`--acp` 的 initialize 成功，实际 `session/new` 携带有效集团 job token 返回
`-32000 Authentication required`。内置 ACP bootstrap 源码只有 Qoder browser auth / PAT
入口，没有 job/device token 认证方法。不能把 initialize 成功当作集团任务可用，也不能把集团
token 填成 PAT 或伪造本地登录缓存。

原生 stream-json 用相同集团 access token 成功创建和恢复任务，支持 stdio 权限裁决与取消。
因此生产主路径采用原生协议。当 CN ACP 正式支持集团 job/device token，且同样的 cwd、
会话连续性、权限和 bridge 场景通过时，重新评估 ACP。设计见
[千问办公 provider](../qwenwork-provider-design.md)。

## 独立认证与真实刷新

正常 PKCE S256 集团登录已完成，没有读取 App 缓存、Keychain、cookies 或进程凭据。
provider 验证回调 nonce/challenge、集团标识以及用户/组织/team 三元组。

真实 `POST /api/v1/deviceToken/refresh` 通过：access 与 refresh 均轮换，三个身份 ID 保持
不变；新 JWT 的 `exp-iat=604800` 秒，即七天。refresh token 的最长寿命尚未确认。
原生 `/api/v1/jobToken/refresh` 在该 gateway 的探测返回 HTTP 404，不能据此认为原生 CLI
能够自行续签 device refresh token。当前实现只向子进程传 access token；refresh token 留在
认证模块。上述接口是当前版本的观测，没有稳定公开 API 的保证。

L1 覆盖同进程八个 manager、四个真实子进程同时读取过期凭据，只产生一次自动刷新。
覆盖轮换前落盘 intent、响应不明、身份变化、落盘失败和重启后不重试可能已消费的旧 refresh。
凭据、锁和目录的属主权限、symlink、锁取消、HTTP 错误脱敏及重定向拒绝也有回归。

## L2：生产原生 CLI 与 bridge

最终回放生成于 `2026-10-09T11:13:44Z`，四项全部通过，整体 80.88 秒。
原生终态没有 `native_cleanup_failed` 标记；门禁显式检查该标记，清理失败不能借业务 result
被保留而误判为通过。回放构建的 SHA-256 在 JSON 记录中。

| 场景 | 自动断言 | 结果 |
| --- | --- | --- |
| native_history_and_cwd | 无工具记住随机标记；下一轮及关闭后 resume 精确恢复；两个 cwd 的实际 `pwd` 正确且 session ID 不同；关闭其中一个不影响另一个 | PASS，28.29 秒 |
| proxy_context_binding | 生产 bridge prompt、订阅环境、真实 cc-stand CLI；查询 context 并提交 ignore；Inbox 为 ignored，独立 CLI recorder 记录 `ignore:0:environment` | PASS，21.19 秒 |
| native_permission_and_interrupt | 默认模式收到写入权限请求；拒绝后无文件；捕获当前工具轮次中断，在 30 秒内终止；同一 session ID 下一轮返回 AFTER_CANCEL | PASS，20.40 秒 |
| execution_progress | 生产 execute CLI 与 Execution adapter；实际 `pwd` 输出经 progress milestone 提交；sequence=1，session 最终 idle | PASS，10.98 秒 |

复跑方式，options 文件只包含隔离目录与原生 CLI 路径，不能包含 token：

```bash
CC_STAND_MODEL_REPLAY=1 \
CC_STAND_ACP_REPLAY_PROVIDER=qwenwork \
CC_STAND_REPLAY_BIN=/path/to/signed/cc-stand \
CC_STAND_ACP_REPLAY_OPTIONS=/private/path/options.json \
CC_STAND_MODEL_REPLAY_OUT=/private/path/replay \
go test ./bridge -run '^TestACPModelReplay$' -count=1 -v
```

最后补齐 A2A backend 的默认认证目录，使自定义 runtime data dir 下也复用相同凭据。
这项只改变 provider options 解析，已跑独立 L1 race 回归；上述四项 L2 不覆盖真实 A2A 调用。

## 工程门禁

| 检查 | 结果与范围 |
| --- | --- |
| `make test-boundary-ci` | PASS，Linux / Darwin / Windows 编译依赖边界与产品注册 |
| `make test-unit-ci` | 最终源码全量 PASS；bridge 546.505 秒，CLI 8.558 秒，新 provider 7.576 秒 |
| `go test -race ./agent/qwenwork` | PASS，21.445 秒，含最后补齐的断连清理失败回归 |
| `go test -race ./cmd/cc-stand ./dingconfig` | PASS，CLI 11.955 秒、配置 1.685 秒 |
| bridge A2A backend 定向 race | PASS，1.727 秒，默认共享认证和显式 auth_dir 均保留 |
| `make test-integration-ci` | 同源独立签名构建 PASS，4.021 秒；内置 DWS 构建在本机有启动失败，见下文 |
| `make test-vet-ci` | PASS |
| Web frozen-lockfile 安装、`make test-web-ci`、`pnpm build` | PASS |
| `make build` | PASS，Web、内置 DWS 和 Go 构建完成；最终产物版本冒烟正常返回 v2.6.5 |

L1 原生 CLI 替身独立解析 stdin，检查 initialize 后才发送 user、cwd、权限模式、环境、resume
ID 和进程回收。覆盖工具关联、附件、并发拒绝、旧权限与中断句柄隔离、启动取消、断连不重放、
投递结果不明确不得当作“未投递”同步错误，以及 guardian 必须存在。终态与断连清理失败都停用
出错会话，并保留 Close 诊断和进程 leak；已完成的业务结果不改成可重试失败。

## 发现过的失败与处理

- 初始记忆探针把随机值称为 token，模型将其误认为凭据而拒绝复述。改为明确的合成随机记忆
  标记，保留精确值、无工具读取和 resume 的断言；这是模型解释问题，不是认证失败。
- Execution 首轮把带空格的 cwd 放进 shell `$()`，导致 progress 中没有实际目录，门禁正确
  失败。测试任务明确要求把真实 `pwd` 输出作为单引号字面值提交；没有更改期望 cwd 或伪造结果。
- 接入 guardian 后，中断回收暴露 inherited stderr copy pipe 对 Wait 的阻塞，以及 Darwin
  进程组消失时的 EPERM。stderr 改为直接 `/dev/null`；EPERM 仅在随后确认组已不存在时视为
  成功。加入 L1 回归及 L2 清理断言后重新跑过上述四项。
- 本机多个 Go CLI 启动曾被系统 `signal: killed` 终止。延长冒烟超时不能解释全部失败，原因
  未定位。`make build` 产物能通过版本冒烟和四项真实回放，但一次进程集成整组仍失败；同一
  源码不内置 DWS 的独立 stripped/ad-hoc signed 构建跑同一门禁通过。不能把构建或签名通过
  等同于所有本机启动正常，也不能把该宿主现象归因为 provider 协议。

前期被覆盖的原生失败回放不作为已保留 trace 声称；当前 JSON 包含最终通过回放及独立 ACP
失败探针。原始私有 stdout/账户响应和浏览器登录资料未复制到仓库。

## 未验证与不适用

- CLI 返回 `native_total_credits=0`；这不是扣费回执。本次确认集团身份和 gateway/scene 路由，
  不能确认逐任务实际扣除多少千问办公额度。
- 未验证 CLI 任务进入 App 任务列表、App 媒体服务、PPT/视频技能一致性或外部会话发现。
- Windows 凭据存储暂不支持；Linux 编译边界通过，本次没有 Linux 真实登录和模型回放。
- 单条 stream-json 行当前上限 10 MiB；超限等终态前断连显式失败，不自动重执行任务。
- 2026-10-09 接入验证不改变真实消息投递契约，未发送真实 DWS 消息、修改正式配置、重启服务或发布。
  后续本地部署及启动修复的范围与证据见单独部署记录，不作为真实消息外发验收。
