# DWS Profile 管理与行为授权

## 背景

Issue #688474 最初计划在全局设置中检测并逐项展示 DWS PAT 行为授权。DWS v1.0.56 和 v1.0.57
无法通过公开 CLI 安全读取服务端计划，因此产品范围调整为：不检测授权状态，但保留由用户明确触发的
服务端推荐授权；同时在现有「DWS 可用性」中提供 profile 展示和删除。

页面不再显示“已全部授权”“待授权”或“暂无法检测”。这些状态都需要只读计划证据，cc-stand
不能从登录成功、业务命令是否报错或一次授权命令成功反推。

## 不变量

1. `GET /api/dws/status` 只检查安装、版本、登录和基础身份，不调用 `pat.batch_plan`、`pat chmod`
   或任何授权写命令。
2. `GET /api/dws/authorization` 只返回 DWS `profile list` 的 allow-list 字段：精确 profile selector、
   corpId、组织名、账号名、状态及 Current/Primary 标记。响应不包含 token、clientId、刷新时间、
   授权计划或 DWS 原始输出，所有集合稳定序列化为 `[]`。
3. `POST /api/dws/authorization` 必须带 exact active profile、固定的 `permanent` 类型和用户确认。
   后端在写入前重新读取 profile list；目标仍 active 时才执行
   `dws pat chmod --recommend --grant-type permanent --yes --format json --profile <exact-profile>`。
4. 推荐授权不做预检，也不展示具体 scope。Web 必须在行内明确说明 DWS 会授权当前服务端推荐的
   全部长期能力、可能产生的数据访问与操作风险，并建议持续监控和约束 Agent 行为；未勾选确认时
   后端零写调用。
5. profile 删除使用独立的 `POST /api/dws/profiles/delete`。后端必须再次确认目标仍是 DWS 返回的
   exact account profile，且没有订阅引用，才执行
   `dws auth logout --yes --format json --profile <exact-profile>`。禁止无 `--profile` logout，也禁止
   用 bare corpId 退出整个组织的全部账号。
6. 授权和删除均只作用于一个 profile，不修改 DWS 全局 current profile。删除后失效运行时 profile
   缓存并刷新身份；本地消息不删除，订阅不静默改绑。仍被订阅引用的 profile 必须先迁移或删除订阅。
7. DWS 登录保持原有独立状态行；登录/重新登录仍复用设备登录入口。Profile 管理直接内嵌在
   「DWS 可用性」中，不增加顶级设置项或弹窗。
8. DWS `exit=4` 只解析固定 PAT 错误码和允许字段。原始 stderr、token、cookie、client secret、
   私有消息和 flow ID 不进入 API、日志或用户文案；pending URL 仅由显式授权 POST 返回。

## 状态归属与交互

- DWS 拥有 profile 登录态、服务端推荐计划和最终授权结果；cc-stand 不持久化这些数据。
- 页面使用扁平 profile 行展示真实组织名、账号名、exact selector、Current/Primary 和失效状态。
- active profile 可以展开行内授权确认；expired profile 不允许授权，但仍可删除。
- 删除按钮在 profile 缺少 exact selector 或仍被订阅引用时禁用；订阅引用数只在删除按钮
  hover/focus 时提示，不长期占用 profile 行空间。
- 每个 active profile 行只保留一个「一键授权」入口，不再渲染 scope 清单或
  “行为授权 → 组织 → 授权计划”的三层结构。
- 业务命令遇到 allow-listed `exit=4` 仍提示用户到对应 profile 发起授权，但不能据此维护全局
  已授权/未授权摘要。

## DWS 兼容边界与上游缺口

DWS v1.0.55 起内部已有 `pat.batch_plan`。官方 `dws pat chmod --help` 说明 `--dry-run` 应只返回
授权计划且不写入，但截至 v1.0.57，通用 runner 会在传输前返回
`execution skipped by --dry-run`，实际不调用只读计划。

cc-stand 因此停止主动检测，而不是用 `--yes` 冒充检测。用户确认后的推荐授权是独立写操作：DWS
在命令内部生成当前服务端计划并授权其推荐集合，但 cc-stand 不声称在写入前或写入后掌握逐项状态。
若上游以后修复稳定只读接口，重新引入检测必须单独评审，不得从当前写接口推导。

## 失败模式

- 未安装、未登录或版本过低：不展示 profile 管理和授权入口，继续使用原有安装/登录/升级动作。
- profile 在确认后变化、失效或删除：写入前返回 409，不执行授权/logout。
- profile 仍被订阅引用：删除返回 409；不自动停用、迁移或改绑订阅。
- `PAT_ORG_POLICY_DENIED`、`PAT_SCOPE_AUTH_REQUIRED`、`AGENT_CODE_NOT_EXISTS`：显示 allow-list 后的
  可操作错误，不回显原始 DWS payload。
- `PAT_BATCH_AUTH_PENDING`：只展示 allow-list 校验后的 HTTPS 授权链接；不轮询授权计划。
- 授权命令退出成功：只表示 DWS 已接受该次写操作，不显示“全部授权”。
- 删除成功后的 profile 刷新失败：删除结果保持成功，其他 profile 继续按既有发现失败关闭规则运行。

## 取舍与验证等级

推荐授权和 profile 删除都是外部副作用，最高按 L3 管理。L1 使用 fake DWS 覆盖：GET/status 零 PAT
调用、未确认零写、exact active profile 授权、stale profile 写前拒绝、exact logout、订阅引用阻断、
删除后刷新、多 profile、空数组和敏感字段不外泄。Web 覆盖行内确认、命令展示、无授权状态文案、
失效 profile 和删除门禁。

测试和开发不得执行真实授权或真实 profile 删除。真实 L3 仅在用户另行授权隔离账号后进行；fake DWS
通过不能声称真实 DWS 写入成功。
