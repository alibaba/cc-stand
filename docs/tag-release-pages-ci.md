# Tag 触发的 Pages Release 流水线方案

目标：只要推送 `vX.Y.Z` tag，就自动构建 cc-stand release，并发布到
`https://cc-stand.io.alibaba-inc.com`，同时保留过去版本下载历史。

## 当前仓库状态

- Aone Pages 站点已存在：`cc-stand`
- 正式地址：`https://cc-stand.io.alibaba-inc.com`
- 已有正式 Pages 流水线：`216081`，名称 `部署 cc-stand Release Pages`
- 现有正式流水线参数：
  - `site-name=cc-stand`
  - `production-branch=release-pages`
  - `build-website-command=:`
  - `deploy-dir=site`
  - 触发器：`release-pages` 分支 push
- Tag release 流水线：`218641`，名称 `cc-stand tag release`，负责构建 release 产物并更新
  `release-pages` 分支。
- 贡献者刷新流水线：`244414`，名称 `cc-stand contributors refresh`，监听 `main` 分支
  push，重新生成 `contributors.json` 并提交到 `release-pages`。`release-pages` push 随后触发
  正式 Pages 流水线。

`main` 分支新增或修改 `page/aone-pages-skill/` 下的首页/文档页后，需要通过 tag release
或手动运行 `scripts/build-release-pages.sh` 同步到 `release-pages:site/`，正式 Pages
流水线才会发布。贡献者数据除外，它由贡献者刷新流水线在每次 `main` push 后单独同步。

## 为什么需要 release-pages 分支

Aone Pages 每次部署的是一个完整静态目录。CI 工作区是一次性的，如果 tag run 只生成
当前版本的 `dist/`，下一次部署会覆盖旧版本文件。

因此历史版本必须有持久来源。推荐使用独立分支：

```text
release-pages
  README.md
  site/
    index.html                 # 产品 landing page
    docs.html                  # 从 Agent 可读 Markdown 文档集生成的 Docs SPA
    docs/
      user-guide/*.md          # 入门、架构、配置、部署和排障内容源
    latest.json
    releases.json
    releases/
      index.html               # release 列表页
      v2.0.0/
        cc-stand-v2.0.0-darwin-arm64.tar.gz
        cc-stand-v2.0.0-linux-amd64.tar.gz
        cc-stand-v2.0.0-windows-amd64.zip
        checksums.txt
        RELEASE.md
      v2.0.1/
        ...
```

`scripts/build-release-pages.sh` 会在 tag run 中：

1. 识别当前 tag。
2. 执行 `make release-all`。
3. 从 `origin/release-pages:site/` 恢复历史站点。
4. 从 `page/aone-pages-skill/*.html` 恢复产品 landing page 和配套文档页到站点根路径。
5. 用 `docs/user-guide/*.md` 生成 `docs.html`。Docs SPA 只负责
   导航、搜索和浏览器渲染，Agent 直接读取 Markdown 内容源。
6. 运行 `scripts/generate-contributors.js`，从 git log 生成 `contributors.json`。
   贡献者排序规则是：所有贡献者按 commit 数降序；commit 数相同时按工号升序；
   工号缺失或仍相同时，再按最近提交时间降序。
   `page/aone-pages-skill/contributors.overrides.json` 仍保留 `ranking.pinned`
   作为可选能力，默认不使用固定排序。
7. 花名、工号和身份归并由 `contributors.overrides.json` 人工维护。生成脚本只从 git log
   自动发现贡献者和统计提交；有工号时头像统一拼成
   `https://work.alibaba-inc.com/photo/{employeeNo}.jpg?`，没有工号时首页用首字母头像兜底。
8. 写入 `site/releases/<tag>/`。
9. 读取 `docs/releases/<tag>.md` 中人工整理的 release notes；缺失时终止发布，不从 Git
   commit 消息自动生成当前版本说明。旧版本没有对应文件时仍兼容原有 commit 列表。
10. 更新 `latest.json`（`notes` 字段为人工发布说明）、`releases.json` 和
    `releases/index.html`（每个版本展示 notes）。
11. 通过 `scripts/query-telemetry-stats.js` 调用可测试的 `scripts/fetch-telemetry-stats.mjs`，
   从 SLS `cc-stand-telemetry/npx_events` 生成 `telemetry-stats.json`。首页展示近 7/30 日
   匿名活跃设备，以及累计启动/下载与完整 UTC 日 DAU 的双轴趋势图。
12. 在 `releases/<tag>/` 下生成 `RELEASE.md`，包含完整变更日志。
13. 可选：把新站点推回 `release-pages` 分支。

SLS 统计只由 CI/脚本读取。不要在静态页面里放 AK/SK，也不要让浏览器直接查询 SLS。
如果 CI 没有配置 Aliyun 凭据，脚本会生成 `available=false` 的
`telemetry-stats.json`，首页会隐藏统计区，release 构建不失败。趋势图使用
Chart.js CDN 动态加载，不进入本仓库构建流程；如果 CDN、JSON 或时序数据不可用，
图表区会显示暂无数据或隐藏。

### 事件与指标口径

历史累计口径为以下五种事件每条各计一次：

```text
npx_run + binary_download_success
+ launcher_start + binary_install_success + binary_update_success
```

前两种是旧启动器事件，保留用于历史兼容；后三种是匿名生命周期事件。一次
`launcher_start`、`binary_install_success` 或 `binary_update_success` 只进入它自身对应的
类别，不会再映射成旧事件重复计数。快照继续保留 `total_events`、`npx_runs`、
`binary_downloads`、`platforms` 和 `daily` 字段，旧页面或旧快照仍可读取。

匿名设备和生命周期明细只统计同时满足以下条件的新事件：

- 事件是 `launcher_start`、`binary_install_success` 或 `binary_update_success`；
- `client_id` 非空；
- `environment != 'ci'`。

设备数使用 SLS `approx_distinct(client_id)`，不从 IP、旧事件或其他字段回填身份。
`current_dau` 是当前 UTC 自然日截至刷新时刻的活跃设备数；`active_devices_7d` 和
`active_devices_30d` 分别是含当前日的滚动 7/30 日去重设备数；`daily_dau` 只包含已经
完整结束的 UTC 自然日。`first_installs`、`updates`、`first_launches` 和
`repeat_launches` 分别来自安装成功、更新成功以及 `launch_kind=first|repeat` 的启动事件。
CI 可以继续上报用于链路诊断，但不会进入上述匿名设备与生命周期指标。

每日 SQL 使用 `from_unixtime(__time__, 'UTC')` 明确按 UTC 分桶。SLS GetLogs 的时间范围是
左闭右开区间，`from == to` 是无效请求；因此当前时刻恰好位于 UTC 零点，或 rollout 下界
位于未来时，查询器会把对应的空 current/rolling/collection 窗口直接视为空结果，不向 SLS
发送请求，同时继续执行时间范围有效的历史累计与每日查询。参考阿里云官方
[日期和时间函数](https://help.aliyun.com/zh/sls/date-and-time-functions-1) 与
[GetLogs API](https://help.aliyun.com/zh/sls/developer-reference/api-sls-2020-12-30-getlogs)。

首页辅助项“二进制下载成功”跨 schema 连续展示，值为
`binary_downloads + first_installs + updates`；“首次安装”和“更新成功”仍单独展示为该总数的
新 schema 明细。这只是总览与明细的呈现关系，不会让任一事件在 `total_events` 中重复计数。
快照通过 `lifecycle_collection_started` 明确标记是否已观察到合格的新 schema 事件。开始采集前，
首页隐藏“首次安装”和“更新成功”的数值，说明新版埋点尚未启用且历史数据无法回填；开始采集后
才展示这两项（包括真实的 0），并标注实际统计起始日期。

采集起点优先取符合条件的新事件在 SLS 中的首条时间 `min(__time__)`。源码中的默认
not-before 下界是提交 `7d301bf1` 引入匿名生命周期 schema 的时间
`2026-07-21T03:58:07Z`；部署方可用
`CC_STAND_TELEMETRY_COLLECTION_STARTED_AT` 设置更晚的实际灰度时间。没有合格事件或起点
位于未来时，完整天数固定为 0。首个完整 UTC 日结束前，页面显示“数据积累中”且不绘制
DAU；积累满 1 日后才绘制完整日 DAU。未满 7/30 个完整日时，卡片显示当前实际滚动值并标注
“已积累 X 天”，达到对应窗口后去掉该提示。
日期配置不是合法 ISO-8601 时间时，脚本写出 `available=false`、
`reason=invalid_configuration` 的快照并以 0 退出，不会在构造查询阶段异常终止。

推送 `release-pages` 时，统计刷新脚本会以 `RELEASE_PAGES_PUSH_REMOTE` 指向的权威 remote
作为基线，而不是假定 checkout 的 `origin` 一定是最新镜像。若首次 fetch 后目标分支又推进，
脚本会 fetch 最新 tip，只重放本次新生成的 `telemetry-stats.json`，再提交和重试推送；因此会
保留并发提交的 `contributors.json` 等无关文件。带凭据的 HTTPS push URL 会先拆成临时
credential helper 与无凭据 URL，避免 token 出现在 git 配置或命令输出。
默认最多重试 3 次，可通过 `RELEASE_PAGES_PUSH_ATTEMPTS` 调整。

## 更新首页贡献者

首页贡献者数据由 `scripts/generate-contributors.js` 生成。不要手改
`page/aone-pages-skill/contributors.json`；它是构建产物，重新生成或 release pages
构建时会被覆盖。

需要补花名、工号或归并多个 git author 时，维护
`page/aone-pages-skill/contributors.overrides.json`：

```json
{
  "contributors": {
    "domain.account": {
      "displayName": "真实姓名",
      "alias": "花名",
      "employeeNo": "工号",
      "emails": ["domain.account@alibaba-inc.com"],
      "names": ["git author name"]
    }
  }
}
```

字段说明：

- `displayName`：页面展示的姓名。
- `alias`：页面展示的花名，可为空。
- `employeeNo`：工号。填写后头像自动生成为
  `https://work.alibaba-inc.com/photo/{employeeNo}.jpg?`。
- `emails`：用于匹配 git author email。一个人有多个提交邮箱时都写进来。
- `names`：用于匹配 git author name。适合处理本地 git name 配错或历史提交名变化。

补完后本地重新生成：

```bash
node scripts/generate-contributors.js
```

生成脚本会从 `git log --no-merges` 自动发现贡献者并统计 commit 数，再用 overrides
补展示信息和身份归并。没有 `employeeNo` 的贡献者仍会显示，首页用首字母头像兜底。

当前默认排序规则：

```text
commitCount desc -> employeeNo asc -> lastCommitAt desc -> name asc
```

也就是先按非 merge commit 数降序；commit 数相同时按工号升序；工号缺失或仍相同时，
再按最近提交时间和姓名排序。`ranking.pinned` 是保留能力，默认留空，不固定核心成员顺序。

可配置环境变量：

```bash
ALIBABA_CLOUD_ACCESS_KEY_ID=...
ALIBABA_CLOUD_ACCESS_KEY_SECRET=...
ALIBABA_CLOUD_SECURITY_TOKEN=...        # 使用 STS 时需要
CC_STAND_TELEMETRY_PROJECT=cc-stand-telemetry
CC_STAND_TELEMETRY_LOGSTORE=npx_events
CC_STAND_TELEMETRY_REGION=cn-hangzhou
CC_STAND_TELEMETRY_FROM=2026-01-01T00:00:00Z
CC_STAND_TELEMETRY_DAYS=30
# CC_STAND_TELEMETRY_COLLECTION_STARTED_AT=2026-07-22T00:00:00Z # 可选，实际灰度的 UTC not-before 下界
```

## 推荐拓扑

为了避免赌 “tag 触发是否会被 Aone Pages 模板当成正式版本”，推荐两段流水线：

### 1. Tag release 流水线

职责：监听 tag，构建 release，并更新 `release-pages` 分支。

可以使用 Aone Pages 模板作为执行载体，关键是 build command 有副作用：

```bash
set -euo pipefail
RAW_RELEASE_PAGES_PUSH_REMOTE=${{secrets.RELEASE_PAGES_PUSH_REMOTE}}
if [[ "$RAW_RELEASE_PAGES_PUSH_REMOTE" =~ ^https?://[^/@]+:[^/@]+@[^/]+(/.*)?$ ]]; then
  scheme="${RAW_RELEASE_PAGES_PUSH_REMOTE%%://*}"
  without_scheme="${RAW_RELEASE_PAGES_PUSH_REMOTE#*://}"
  userinfo="${without_scheme%%@*}"
  hostpath="${without_scheme#*@}"
  host="${hostpath%%/*}"
  printf "%s://%s@%s\n" "$scheme" "$userinfo" "$host" > .release-pages-credentials
  chmod 600 .release-pages-credentials
  git config credential.helper "store --file=$PWD/.release-pages-credentials"
  git config credential.useHttpPath false
  export RELEASE_PAGES_PUSH_REMOTE="${scheme}://${hostpath}"
else
  export RELEASE_PAGES_PUSH_REMOTE="$RAW_RELEASE_PAGES_PUSH_REMOTE"
fi
export ALIBABA_CLOUD_ACCESS_KEY_ID=${{secrets.ALIBABA_CLOUD_ACCESS_KEY_ID}}
export ALIBABA_CLOUD_ACCESS_KEY_SECRET=${{secrets.ALIBABA_CLOUD_ACCESS_KEY_SECRET}}
PUSH_RELEASE_PAGES=1 RELEASE_PAGES_SITE_URL=https://cc-stand.io.alibaba-inc.com scripts/build-release-pages.sh
NPM_PUBLISH_TOKEN=${{secrets.NPM_PUBLISH_TOKEN}} scripts/publish-npm.sh
```

`RELEASE_PAGES_PUSH_REMOTE` 可以是带 token 的 HTTPS URL，但不要直接传给
`git push`。上面的命令会把凭据写进临时 credential helper，并把 push remote 改成不含
userinfo 的干净 URL，避免 CI 日志打印 token。

`scripts/publish-npm.sh` 会先检查 `@ali/cc-stand@<version>` 是否已经存在；存在则跳过，
方便重跑 tag release。CI 中需要配置 `NPM_PUBLISH_TOKEN` secret。这个 secret 对应
`//registry.anpm.alibaba-inc.com/:_authToken=...` 的 token 值，不要把个人 `.npmrc`
提交到仓库；长期建议使用机器人账号 token。

创建流水线时把上面的内容作为 `build-website-command` 参数：

```bash
A1_NO_UPDATE_CHECK=1 a1 ci pipeline create \
  --repo alidingtalk-dws/cc-stand \
  --template-id 10014197 \
  --name "cc-stand tag release" \
  --param site-name=cc-stand \
  --param production-branch=main \
  --param deploy-dir=build/release-pages \
  --param 'build-website-command=<上面的多行命令>' \
  --trigger-push-tag 'v*'
```

这条流水线可能会为 tag run 生成一次预览部署；真正稳定的正式部署由下面的
`release-pages` 分支流水线负责。

### 2. Pages 正式发布流水线

职责：监听 `release-pages` 分支，把 `site/` 发布为正式站点。

如果决定让 release 页面接管 `cc-stand` Pages 站点，建议改造现有流水线 `216081`：

```bash
A1_NO_UPDATE_CHECK=1 a1 ci pipeline update 216081 \
  --name "部署 cc-stand Release Pages" \
  --param site-name=cc-stand \
  --param production-branch=release-pages \
  --param build-website-command=':' \
  --param deploy-dir=site \
  --trigger-push-branch release-pages \
  --trigger-mr-target-branch '__never_release_pages__' \
  --trigger-mr-type opened
```

如果不想改造现有流水线，也可以先禁用它，再新建一条同等配置的 Pages 流水线。
否则后续 `main` 分支 push 仍会把 `page/aone-pages-skill` 覆盖回正式站点。
`a1 ci pipeline update` 会合并触发器配置，不能用普通 flag 清空旧 MR 触发器；
这里把 MR target 改成不会命中的占位分支，避免普通 MR 触发 Pages 预览并因为
`deploy-dir=site` 失败。

### 3. Telemetry 定时刷新流水线

职责：每 10 分钟查询 SLS，只更新 `release-pages` 分支里的
`site/telemetry-stats.json`。这条流水线不运行 `make release-all`，也不改 release
产物；`release-pages` 分支变化后由正式发布流水线自动部署。

#### 上线前的 SLS 索引前置条件

启用 schedule 前，必须先在**实际生产 Logstore**
`cc-stand-telemetry/npx_events` 完成索引检查和灰度。不要只在测试 Project 验证后直接切换定时
触发器。当前 SQL 会过滤、分组或聚合以下字符串字段，它们都需要配置为 `text` 字段索引并
开启“统计”功能：

- `event`：事件过滤和分类聚合；
- `client_id`：非空过滤与 `approx_distinct(client_id)`；
- `environment`：排除 `ci`；
- `launch_kind`：区分 `first` 和 `repeat`；
- `platform`：按平台分组统计。

SLS 官方说明：字符串参与 SQL 的 `WHERE`、`SELECT`、`GROUP BY` 或聚合分析时，应使用
`text` 字段索引并开启统计；`approx_distinct` 是近似去重聚合函数。参见
[索引数据类型](https://help.aliyun.com/zh/sls/data-types)、
[创建索引](https://help.aliyun.com/zh/sls/create-indexes/) 和
[approx_distinct](https://help.aliyun.com/zh/sls/approximate-functions)。

索引 rollout 由有 SLS 索引管理权限的运维人员在控制台或受控 SDK/OpenAPI 流程中执行：

1. 先用只读的 `GetIndex` 查看目标 Project/Logstore 的当前配置并保存完整快照；在控制台对应
   “日志存储 > 日志库 > npx_events > 查询和分析 > 查询分析属性”。不要用测试 Logstore 的
   配置代替生产快照。`GetIndex` 的资源定位是 Project 加 Logstore，接口语义见
   [GetIndex API](https://help.aliyun.com/zh/sls/developer-reference/api-sls-2020-12-30-getindex)。
2. 通过 SLS 控制台更新上述五个字段，或由经过评审的 `UpdateIndex` SDK/OpenAPI 调用提交
   **完整索引配置**；不要在流水线里临时拼写未经验证的索引修改命令。更新接口语义见
   [UpdateIndex API](https://help.aliyun.com/en/sls/developer-reference/api-sls-2020-12-30-updateindex)。
3. 等待控制台显示索引生效，再用只读查询验证：五个字段均可参与实际刷新脚本中的过滤、聚合
   或 `platform` 分组，`approx_distinct(client_id)` 能返回结果，GetLogs 响应的
   `x-log-progress` 为 `Complete`。
   索引更新只作用于增量数据；若页面需要覆盖更新前的历史区间，必须按 SLS 控制台的“重建索引”
   流程评估并执行，不能把历史空值误判为真实 0。
4. 先在修复分支手动运行一次 telemetry 刷新流水线，显式确认环境变量解析到的 Project、Region
   和 Logstore 就是生产 `cc-stand-telemetry/npx_events`，产出的 JSON 为 `available=true`，
   且与控制台只读查询一致。这个手动验证**不得修改或切换 schedule**，现有定时配置保持不变。
5. MR 合并后，才把流水线默认分支、Pages 的 `production-branch` 和 schedule 所用分支永久切换
   到 `main`。切换后至少观察连续两次定时运行，确认两次都从 `main` 执行、查询实际生产
   Logstore、生成 `available=true` 的快照并成功更新 `release-pages`，再视为 rollout 完成。

回滚时先关闭 schedule，保留线上最后一份可用 `telemetry-stats.json`；再用 rollout 前保存的
完整 `GetIndex` 快照，通过控制台或受控 `UpdateIndex` 流程恢复原配置并做同样的只读验证。
不要删除 Logstore、索引或日志数据作为回滚手段。若索引已对增量数据生效但尚未恢复，保持
schedule 关闭，避免发布部分区间或部分聚合的统计。

CI 不需要配置 `aliyun` CLI profile。把 SLS 只读凭据配置成 masked/secret 变量即可：

```bash
ALIBABA_CLOUD_ACCESS_KEY_ID=...
ALIBABA_CLOUD_ACCESS_KEY_SECRET=...
ALIBABA_CLOUD_SECURITY_TOKEN=...        # 使用 STS 时需要
CC_STAND_TELEMETRY_PROJECT=cc-stand-telemetry
CC_STAND_TELEMETRY_LOGSTORE=npx_events
CC_STAND_TELEMETRY_REGION=cn-hangzhou
CC_STAND_TELEMETRY_DAYS=30
# CC_STAND_TELEMETRY_COLLECTION_STARTED_AT=2026-07-22T00:00:00Z # 可选，晚于默认下界时使用
```

本地调试可以不导出 AK/SK，改用已配置好的 `aliyun` profile：

```bash
CC_STAND_TELEMETRY_ALIYUN_PROFILE=prod node scripts/query-telemetry-stats.js /tmp/telemetry-stats.json
```

这个 profile fallback 只用于本机调试。CI 仍建议使用上面的 masked/secret 环境变量，避免依赖构建机上的 CLI profile。

最小权限只需要读取目标 logstore，例如：

```text
Action:
  log:GetLogs
  log:GetLogStoreLogs
Resource:
  acs:log:cn-hangzhou:*:project/cc-stand-telemetry/logstore/npx_events
```

定时流水线的 build command：

```bash
export ALIBABA_CLOUD_ACCESS_KEY_ID=${{secrets.ALIBABA_CLOUD_ACCESS_KEY_ID}}
export ALIBABA_CLOUD_ACCESS_KEY_SECRET=${{secrets.ALIBABA_CLOUD_ACCESS_KEY_SECRET}}
export RELEASE_PAGES_PUSH_REMOTE=${{secrets.RELEASE_PAGES_PUSH_REMOTE}}
PUSH_RELEASE_PAGES=1 scripts/refresh-telemetry-stats.sh
```

定时刷新和 tag release 的失败策略不同：tag release 在没有 SLS 凭据时会生成
`available=false` 并继续发布；定时刷新默认会在 `available=false` 时失败，避免把线上已有
真实统计覆盖成空状态。只有临时调试时才设置 `TELEMETRY_REFRESH_ALLOW_UNAVAILABLE=1`。
定时刷新以 `RELEASE_PAGES_PUSH_REMOTE` 的权威 `release-pages` tip 为基线；推送竞争失败时，
它会重新获取最新 tip，只重新应用本次 `telemetry-stats.json`，然后最多重试
`RELEASE_PAGES_PUSH_ATTEMPTS` 次（默认 3 次）。因此并发更新的贡献者或 release 文件不会被覆盖。

触发器配置为每 10 分钟一次，这是 Aone CI schedule 当前支持的最小间隔。
如果支持标准 5 段 cron，使用：

```text
*/10 * * * *
```

## 手动验证

在本地可以先不推历史分支，只生成站点目录：

```bash
SKIP_RELEASE_BUILD=1 RELEASE_TAG=v2.0.0 scripts/build-release-pages.sh
open build/release-pages/index.html
```

完整模拟会重新构建 release：

```bash
RELEASE_TAG=v2.0.0 scripts/build-release-pages.sh
```

CI 中启用历史分支写回：

```bash
PUSH_RELEASE_PAGES=1 RELEASE_PAGES_SITE_URL=https://cc-stand.io.alibaba-inc.com scripts/build-release-pages.sh
```

只刷新匿名使用数据和趋势图：

```bash
PUSH_RELEASE_PAGES=1 scripts/refresh-telemetry-stats.sh
```

## 触发和排查

### DWS 下载的内网缓存

v3.0.0 发布时，Gitee 镜像返回 404，CI 直连 GitHub 分别出现空响应和 TLS 握手失败。
流水线 218641 的构建命令先通过内网 Git 获取 `youhuai/dws-release-cache`，从固定提交
`cfafcde4f25be4c6bb2edd89e7b0226752c19cf5` 提取官方 v1.0.58 归档到
`internal/bundledws/assets/downloads/`，再执行原发布流程。该分支只保存官方发布归档，不进入源码主分支。

缓存不改变信任依据：`scripts/fetch-bundled-dws.sh` 仍按 `pinned.json` 校验归档及解压后二进制的
SHA256，任何不符不能作为发布输入。升级 DWS 时需重新获取官方归档、核对 pin，并更新缓存固定提交；
缓存读取失败时流水线停止，不能关闭校验或跳过内嵌 DWS。此次修复通过流水线参数应用，无需重打 v3.0.0 标签。

打 tag 后触发：

```bash
git tag -a v2.0.1 -m "v2.0.1"
git push origin v2.0.1
```

查看 tag release 流水线：

```bash
A1_NO_UPDATE_CHECK=1 a1 ci run list \
  --repo alidingtalk-dws/cc-stand \
  --tag v2.0.1 \
  --trigger-mode PUSH \
  --with-params
```

查看部署地址时，以 job summary 为准，不要从 run id 或日志拼 URL：

```bash
A1_NO_UPDATE_CHECK=1 a1 ci job list --run <run-id>
A1_NO_UPDATE_CHECK=1 a1 ci job summary <job-id> --run <run-id>
```

## 注意事项

- `v2.0` 不是当前仓库的发布版本格式；tag 使用三段 semver，例如 `v2.0.0`。
- Landing page 的普通入口是 `npx --registry=https://registry.anpm.alibaba-inc.com @ali/cc-stand`；已全局配置 Ali NPM registry 的用户也可以运行 `npx @ali/cc-stand`。npx wrapper 负责检测/下载 cc-stand、按需自举 DWS CLI，并启动 WebUI + daemon。
- Claude Code 等 agent CLI 由用户预先安装，cc-stand 只在运行对应 agent 时调用已有 CLI。tag release 里的 tar/zip 裸二进制只作为 npm 包底层产物、CI 和手动部署使用。
- `make release-all` 当前只构建 CLI/server 多平台产物，不构建桌面 DMG/MSI。
- Windows 桌面安装包仍需要 Windows host 或 Windows CI runner。
- Aone Pages 不支持回滚；需要修复时发布新 tag。
- 预览版本不承诺永久可用；长期下载地址应使用正式站点下的 `releases/<tag>/`。
