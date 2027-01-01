# 可选连接器 · LinkedIn 与个人微信

LinkedIn 会把授权会话交给第三方 Unipile，个人微信依赖另行部署的非官方接收器。两者都需要单独评估账号限制、平台服务条款、联系人隐私、消息留存和第三方数据处理。因此这组改动独立提交，维护者可以自行决定是否合入。请只使用本人获授权的账号和会话。授权或条款不明确时，请勿启用。

这两个类型由 `cmd/cc-stand/platforms_optional.go` 注册。仅注册不会登录、联网或启动接收器。已有配置无需迁移，默认钉钉实例保持不变。启用后，所选会话的正文与附件可能进入本机历史和已配置的 Agent 上下文。建议先用隔离测试会话，保留 `send_policy: approval`，逐条核对目标和内容。

## 启用前

**LinkedIn** 需要在 Unipile 完成账号授权，取得 v2 REST 服务密钥、账号 ID、本人会员 ID 和已有会话 ID。cc-stand 没有内置登录页面。每个账号单独创建一个私有目录（Unix 模式 `0700`），在其中放置仅本人可读写的 `linkedin-key.secret`（`0600`，Windows 使用仅受信任主体可访问的 ACL），内容格式为 `{"key":"替换为服务密钥"}`。请勿将密钥写入订阅、命令行或版本库。

- 默认请求 `https://api.unipile.com/v2`。如服务分配了独立地址，在启动进程前用 `CC_STAND_UNIPILE_API_URL` 指定可信 HTTPS 根地址，省略 `/v2`。该地址会收到密钥。仅本机回环测试允许 HTTP。客户端拒绝跟随重定向。
- 首次操作向服务核对账号、提供方和本人身份。目录下的 `linkedin.json` 保存账号、联系人和读取进度，按私有数据保护。更换账号应新建实例和目录。更换密钥后重启服务。
- 订阅面向已有会话，支持读取、附件下载和文本回复。不会自动发出好友邀请或新建 InMail。读取受频率和分页限制，默认同一会话每小时定时读取一次。发送前的本人回复检查可在此期间另读最近一页，仍受账号预算限制。分页未到达所需时间或跳过本次读取时，bridge 不会得到完整覆盖证明。

**个人微信** 需要自行安装兼容的 `wechat-cli`，授权、运行接收器并维护本地推送缓冲。将可执行文件放入 `PATH` 或用 `CC_STAND_WECHAT_CLI_BIN` 指向可信的绝对路径。此 PR 不分发该程序。核对所选 CLI 配置的 `auth status` 返回账号、本人 wxid、`buffer_ready` 与 `hook_active`，确保其支持 JSON 格式的 `messages list`、`messages send` 和 `media download`。

- `options.profile` 选择 CLI 配置，默认 `default`。订阅的 `source.profile` 填状态里的 `account`，不能用 wxid 代替。适配器只调用本地 CLI，不读取云端凭据，也不直接向微信服务发 HTTP 请求。CLI 本身具有用户权限，可能联网。普通文本发送使用 CLI 参数，可能在本机进程列表中可见，引用回复通过标准输入传递。
- 缓冲只包含接收器保留的推送。每个订阅只读取自己的账号和会话，不替其他会话确认全局队列，不声明远端历史已覆盖。接收器离线或队列下限超过已确认位置时，暂停本次摄取。请由接收器管理端核对遗漏、容量和确认位置后再恢复。
- 适配器支持名册、引用、图片、视频、文件和语音资源。语音由 CLI 提供，cc-stand 不在本地解码 SILK。部分媒体发送需要另行授权的公网回调，文件可能经公开地址被第三方取回。仅在核实访问控制、有效期和内容权限后启用。该 PR 不开隧道、不改回调设置，也不增加媒体发送界面。

## 配置示例

将所需实例和订阅合并到现有 `config.yaml`，保留原有 Agent 和其他实例。只启用一个平台时，删去另一组示例。路径和标识均为占位值。

```yaml
platforms:
  work-linkedin:
    type: linkedin
    options:
      config_dir: /absolute/path/to/linkedin
      account_id: acc_example0001
  personal-wechat:
    type: wechat
    options:
      profile: default
      config_dir: /absolute/path/to/wechat-cli
subscriptions:
  - id: linkedin-test
    name: LinkedIn 测试对话
    platform: work-linkedin
    source:
      type: user
      profile: my_member_id
      target: existing_chat_id
      conversation_id: existing_chat_id
      target_open_id: peer_member_id
    send_policy: approval
  - id: wechat-test
    name: 微信测试对话
    platform: personal-wechat
    source:
      type: user
      profile: receiver_account
      target: wxid_example
      conversation_id: wxid_example
      target_open_id: wxid_example
    send_policy: approval
```

保存后先核对账号和新到的测试消息，确认草稿停留在待审批状态。投递超时、响应不明确或缺少消息回执时，先在平台核对，避免重复外发。停用时先禁用相关订阅，再移除实例。远端授权、CLI 接收器和本地数据需分别撤销、停止或按留存要求处理。

接口和审批边界见[平台插件设计](platform-plugin-design.md)。自动化验证使用合成消息、回环服务和模拟 CLI，未验证真实账号授权、网络可达性或实际送达。
