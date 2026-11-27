# 千问办公

`qwenwork` provider 用千问办公 CN 的集团身份运行原生 `qoderclicn`，任务走双向 stream-json，认证和
续签由 cc-stand 管理。当前支持 macOS/Linux；Windows 的私有凭据存储尚未实现。

## 安装与登录

macOS 安装千问办公 CN 后会自动发现 App 内置 `qoderclicn`；也可以在 PATH 安装原生 CLI，
或指定 `options.qoderclicn_bin`。不需要打开 App 执行任务。

```bash
cc-stand qwenwork login
cc-stand qwenwork status
```

登录打开正常集团登录页面；已有集团会话可继续使用。多集团时用 `login --team-id <团队 ID>`
明确选择。远程终端可加 `--no-browser`，在浏览器打开输出的地址。凭据由 CLI 保存到私有目录，
不能把输出的登录地址转给其他人完成登录。

默认认证目录是 `<runtime.data_dir>/qwenwork`。profile 使用自定义目录时，通过同一个配置
和 profile 登录，保证服务和登录命令共用凭据：

```bash
cc-stand qwenwork login --config /path/to/config.yaml --agent qwen_execution
cc-stand qwenwork status --config /path/to/config.yaml --agent qwen_execution
```

`--auth-dir <目录>` 可直接指定目录，优先于 config/profile。配置与权限错误会直接返回；不会
静默切换账号。认证目录和文件必须仅属主可访问；目录按 0700、凭据和锁文件按 0600 设置。
已有目录权限不符合要求时命令会报错，需要调整权限或选择新目录。

## 配置

以下片段合并到现有 YAML；在订阅中选择相应命名 profile：

```yaml
agents:
  qwen_proxy:
    type: qwenwork
    permission_mode: bypassPermissions
  qwen_execution:
    type: qwenwork
    permission_mode: bypassPermissions
    work_dir: ~/projects/example
    options:
      # 通常可以省略，使用相同 data_dir 的 profile 默认共享凭据
      # auth_dir: ~/.cc-stand/qwenwork
      # config_dir: ~/.cc-stand/qwenwork/cli
      # qoderclicn_bin: /Applications/QwenWorkCN.app/Contents/Resources/bin/qoderclicn
      {}
subscriptions:
  - id: example
    # 保留该订阅已有 source 等字段
    proxy_agent: qwen_proxy
    execution_agent: qwen_execution
```

默认使用原生 CLI 的模型档位。需要固定档位时可填该版本 CLI 接受的 `model` ID；不把国际版
Qoder 档位当作千问办公模型承诺。`permission_mode` 使用 `default` 时按工具权限确认，
`bypassPermissions` 时自动执行工具，消息发送依然受 cc-stand 的发送策略与审批约束。

Web 设置页会在注册类型中显示 `qwenwork`。先用 CLI 登录，再选择 profile；Web 不接收或展示 token。

## 终端继续会话

会话初始化后，运行时页和订阅详情提供可复制的终端恢复命令；设置页的会话列表也可在 Mac
本机打开 Terminal。命令先用 cc-stand 复用共享凭据、按需续签，再直接启动原生 `qoderclicn`。
命令中只有 ID、目录和 CLI 选项，不含 token，也不需要为每个终端重新登录。

```bash
cc-stand qwenwork resume --session <原生会话 ID> --cwd /path/to/original/workspace
# 自定义 profile 使用同一份配置：
cc-stand qwenwork resume --config /path/to/config.yaml --agent qwen_execution \
  --session <原生会话 ID> --cwd /path/to/original/workspace
```

控制台命令会明确传入原会话的认证目录、CLI 配置目录、原生二进制和模型/权限选项。
手动指定时，`--auth-dir`、`--config-dir`、`--qoderclicn-bin`、`--model`、`--permission-mode`
覆盖 profile 对应值。不填 `--cwd` 时使用当前目录；必须是原会话的工作目录。
恢复入口不自动发消息，不取得会话独占权；长期人工续聊前应暂停相关订阅，避免 daemon 同时使用
该原生会话。终端长期运行中 token 过期时，退出并重新运行恢复命令。

## 自动续签与故障

所有共用 `auth_dir` 的任务复用同一份 access/refresh 凭据。每轮投递前检查到期时间，在剩余
不足五分钟时调用 deviceToken refresh，核对用户/组织/team 不变并保存新凭据；文件锁避免
多个任务同时刷新。当前实测 access token 生命周期为七天，refresh token 的最长寿命没有确认，
不能保证永不需要重新登录。

```bash
cc-stand qwenwork refresh  # 手动验证一次真实续签
cc-stand qwenwork logout   # 删除本地凭据
```

`status` 只读本地元数据，不触发刷新；`token_expired` 表示 access token 已到期，仍可由可用的
refresh token 续签。`login_required` 表示缺失/损坏的凭据或上次续签结果不明确，需要重新登录。
刷新失效、身份改变、网络响应丢失或保存失败都会停止本轮；不会回退到个人额度或重复执行任务。
`logout` 不会撤销远端凭据，也不会影响 App 登录；已经在执行的任务继续持有此前的 access token。

每轮结束关闭原生进程，下一轮通过原会话 ID resume，因此能取得最新 token 和 bridge 工具环境。
长期任务中途过期会显式失败，不重启并重做已执行的工具操作。认证信息不进入 YAML、prompt、argv
或日志；refresh token 不传入任务子进程。私有凭据文件是本机敏感文件，不应复制到仓库或共享工作目录。
进程清理失败会保留业务结果并记录诊断，出错会话停用；应先检查 doctor 中的进程残留，再恢复执行。

这是 CLI 任务链路，当前不提供将任务写入千问办公 App 任务列表的能力。额度路由使用集团 gateway
和场景标识；逐任务的扣费明细、App 媒体服务、skill 目录共享等需要各自的独立证据。
