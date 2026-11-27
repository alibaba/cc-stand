# 千问办公 provider 本地部署验证（2026-10-10）

用户明确要求本地部署当前工作版本。已安装并启动独立二进制，版本为
`v2.6.5+qwenwork.local`，build time `2026-10-10T09:06:18Z`。
源码包含 v2.6.5 基线 `32071f07`、当前未提交的千问办公 provider 和本次启动修复；
该版本标签不代表正式发布，也没有推送、发布或更新远端。

本记录描述首次部署。随后针对已读自聊的采集延迟更新了本地二进制，最新构建和验证见
[自聊优先扫描记录](self-chat-scan-2026-10-10.md)。

## 安装与认证

- 二进制位于标准 `~/.cc-stand/bin/cc-stand`，Web 使用二进制内嵌资源。
  已备份原二进制、配置、SQLite 一致性快照和订阅文件。
- 本地构建安装后 SHA-256：
  `77d1008b2a071205bebf13cc9929ead75fcfcc2923368005cbcabc2c4f5eaf1f`。
- 复用此前正常 PKCE 集团登录获得的同一 access/refresh 对，迁到默认共享
  `~/.cc-stand/qwenwork`，旧临时认证文件已移除；没有重新登录或执行刷新。
  目录权限 0700、凭据文件 0600，不读取 App 缓存、Keychain、cookies 或 DWS 凭据。
- 安装后的 `cc-stand qwenwork status` 返回 logged_in/group/refresh_available 为 true，
  login_required/token_expired 为 false；到期时间仍为 `2026-10-16T09:56:53Z`。
- 原有 Codex Proxy/Execution agent 配置保持不变；本次注册千问办公能力，不批量切换订阅。

## 启动修复（L1）

首次启动没能确认 DWS 主组织，`EnsureSelfSubscription` 没有认出已经绑定主组织、
保留 legacy 空 profile ID 的自订阅，又创建了同 ID 条目。配置增量校验因此阻断轮询。
原有 13 条订阅全部仍在；经官方 DWS 管理信息确认主组织与旧自订阅绑定一致，
停止本次启动的独立服务，备份异常配置，只移除本次新增的空 profile 重复项。
恢复后配置语义与部署前备份一致，没有重命名 ID、改绑组织或删除历史。

生成侧新增派生 ID 占用检查：已有明确绑定的条目不因 discovery 失败被重用或覆盖；
新 ID 冲突时暂缓创建，内存和磁盘配置均不动。设计同步到
[profile 修复设计](../profile-repair-engine-design.md)。
回归使用合成 primary/secondary 身份；补丁前两例均复现失败，补丁后通过。
它不改变模型 prompt、工具协议或外发裁决，新增风险为 L1，不重新声称完成 L2/L3。

## 门禁与运行证据

| 检查 | 结果 |
| --- | --- |
| 自订阅、重启身份与 PollOnce 定向 race | PASS，16.426 秒 |
| profile、订阅 ID 和重复订阅相关回归 | PASS，69.230 秒 |
| `make test-boundary-ci` | PASS |
| `make build VERSION=v2.6.5+qwenwork.local COMMIT=32071f07-qwenwork-local` | PASS |
| 已安装二进制的 `make test-integration-ci` | PASS，6.017 秒，隔离配置和替身 DWS |
| `/healthz` | daemon_running=true，poll.failed=false；成功轮询时间持续推进 |
| `/api/status` | 版本、构建时间正确，qwenwork 已注册 |
| `/api/version/check` | runtime_owner=standalone，web_source=embedded |
| `/api/dws/status` | installed/authenticated/version_ok/self_ok 均为 true |
| `/api/subscriptions` | 13 条、13 个唯一 ID，部署前所有 ID 保留 |
| Web 首页与链接的 JS/CSS | HTTP 200 |
| SQLite `PRAGMA quick_check` | ok |
| 已备份的 165 个记忆、消息等文件 | 全部仍存在且哈希不变 |
| inbox/missions/mission_records/round_message_ids/cursors 行数 | 分别为 531/3/4/558/14，与备份一致 |

最终启动后的日志没有重复 ID、poll failed 或 profile discovery failed。
独立服务在启动脚本退出后仍存活，并完成后续成功轮询。

## 宿主限制与未验证

一次新构建的 `--version` 被 macOS SIGKILL，静态签名验证通过，未定位终止原因；
重新写到全新 inode、签名后，两次版本探针、原子安装后的探针、实际启动和进程集成均通过。
不将签名成功本身当作启动成功，也不推断所有宿主启动问题已消失。

此次保持独立进程运行方式，没有安装开机 LaunchAgent。重启系统后需要按原独立启动方式启动。
更新页显示官方 v2.6.6 可用；应用该正式版本会替换当前本地构建，千问办公改动是否包含在其中
没有验证。本次没有执行正式更新。

没有主动发送真实测试消息，也没有重新验证任务扣费明细、App 任务列表或媒体生成；
此前四项原生 CLI L2 结果仍以 2026-10-09 的验证记录为准。

## 后续只读模型诊断

自聊优先扫描版本运行后，用户将自聊 Proxy 切换为 `qwenwork`，模型字段为空。
17:40 创建的自然轮次在 17:43 更新为本地 sent 状态，其原生会话记录中的 model ID 为
`mode-8a8dd030c1ac46eab434e59b9b9a951a`。未另发诊断任务或独立检查这次自然回复的下游送达。

在无活跃 turn 时，复用同一份集团 access token，对原会话仅执行原生 initialize 读取元数据，
CLI 返回 `model=高级`，模型目录也将该 ID 标记为 `displayName=高级, isDefault=true`。
目录另有旗舰、基础、Qwen3.8-Max、Qwen3.8-Flash、Qwen3.8-Max-DogFooding；
这是此时当前身份的可用目录，不能推广为所有用户、版本或后端的永久清单。
“高级”是路由档位，未确认其底层具体模型。CLI `--list-models` 的文字列表只列出三个 Qwen3.8 名称，
因此不能仅凭它把当前 mode ID 认作某一个 Qwen3.8 型号。

此次初始化未发送 user prompt，未创建模型执行任务或执行 refresh；凭据文件 SHA-256 前后不变。
同时确认控制台恢复命令生成器未包含 `qwenwork`，即使原生 ID 与目录已存在也返回空命令。
当前“等待 session 初始化”的空态文案不准确；本次只记录并说明该边界，未新增终端接续入口。

后续已按用户要求补上终端恢复，并更新本地构建；新增行为、实测范围和运行限制见
[终端恢复验证](qwenwork-terminal-resume-2026-10-10.md)，不改写本记录中首次部署时的边界。
