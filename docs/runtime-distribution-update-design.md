# 运行时分发归属与更新一致性设计

> 状态：已采纳（2026-08-06）。本文定义 server、Web 静态资源、启动器和版本更新之间的归属契约。

## 背景

cc-stand 同时支持独立发布二进制、`make start` 的 launchd 源码部署、Desktop sidecar 和自定义
`CC_STAND_WEB_DIST`。旧实现把这几类运行方式都当成“当前二进制可以替换自己”：设置页更新只替换
可执行文件并重启，server 却继续优先加载外部 Web 目录。

因此，使用 `make start` 安装后再从设置页更新，会得到“新后端 + 旧前端”。新配置和页面已经进入
二进制，但浏览器仍看不到对应控件。Desktop 和自定义 Web 也存在相同的资源所有权冲突。

## 核心决定

`RuntimeDistribution` 是这组行为的唯一深模块。它在同一个接口后同时决定：

1. 当前运行实例由哪种安装方式管理；
2. server 应挂载哪一份 Web 资源；
3. 当前实例允许哪一种更新动作。

Web 挂载和更新接口不得各自读取环境变量后独立判断。删除该模块会让归属、资源一致性和更新权限
重新散落到 Handler、启动脚本和前端，因此该 seam 提供了实际的 locality。

模块输入是构建信息、内嵌 Web、data dir、可执行文件路径、平台和启动器声明；输出只有
`WebFS`、诊断 `Info` 和 `UpdatePolicy`。文件系统是本地可替换依赖，测试通过临时目录和内存 FS
覆盖完整接口，不为标记读取额外暴露 adapter。

## 运行时归属

启动器通过 `CC_STAND_RUNTIME_OWNER` 声明归属：

| owner | 典型入口 | Web 资源 | 更新动作 |
| --- | --- | --- | --- |
| `standalone` | 发布二进制、npx/npm 启动器 | 二进制内嵌 | 非 Windows 可在设置页更新 |
| `source-launchd` | `make start` / `make restart` | `~/.cc-stand/web-dist`，需匹配构建 | `git pull && make restart` |
| `desktop` | Tauri 管理的 sidecar | App resources，需匹配构建 | 下载新版 Desktop 安装包 |
| `custom` | 用户指定的外部 Web 或 supervisor | 尊重外部目录 | 按原安装方式手动更新 |
| `unknown` | 未识别的显式声明 | fail closed 到内嵌 Web | 禁止页面内更新 |

`CC_STAND_RUNTIME_OWNER` 是启动器协议，不是让用户把任意部署伪装成 standalone 的功能开关。
launchd 脚本固定写入 `source-launchd`；Desktop 只在启动自己管理的 child 时写入 `desktop`。
未设置 owner 且未设置外部 Web 时才是 standalone。

## Web 资源一致性

`make prepare-webdist` 在 Web 产物根目录生成 `.cc-stand-web-resource.json`：

```json
{"protocol":"cc-stand/web-resource-v1","version":"v2.3.1","commit":"..."}
```

`source-launchd` 和 `desktop` 只有在 marker 的 protocol、version 和构建 commit 都与运行中二进制
一致时才挂载外部目录。缺失、解析失败或不一致时使用二进制内嵌 Web；没有内嵌资源时不挂载过期
页面。通过校验的 managed 资源在挂载时形成进程内只读快照，目录随后被下一次部署替换也不会让旧
后端读到新前端。自定义外部目录仍按用户意图挂载，但其存在不会赋予二进制自更新权限。

这个规则保证新二进制最多暂时不用外部资源，不会出现前后端协议错配。marker 不是签名或安全凭据，
只用于同一次构建的资源一致性；更新 authority 仍由运行时归属决定。

## 更新检查与执行

`GET /api/version/check` 总是可以检查发布清单，并返回：

- `update_action`：`apply`、`source_restart`、`desktop_installer` 或 `manual`；
- `can_apply_update` 和自然语言 `update_guidance`；
- 诊断用 `runtime_owner`、`web_source`；
- 只有 `apply` 才返回兼容字段 `download_url`；
- 只有当前发布、平台包、该包的合法 SHA256 和运行时归属都可执行时才返回 `update_token`。

设置页按 action 展示操作。源码部署、Desktop 和 custom 不显示“更新到”按钮，旧前端看到空
`download_url` 也不会走二进制更新旁路。

`update_token` 用每次 server 启动生成的随机 key 对当前/目标版本、commit、manifest URL、下载 URL、
SHA256、owner、Web source 和 action 做 HMAC。它是 check/apply 之间的 CAS 令牌，不是长期凭据。

`POST /api/version/update` 的顺序固定为：

1. 重新解析归属并在任何网络或写入前校验 `CanApply`；
2. 要求调用方提交最近检查得到的 token，并 claim 进程内单飞；
3. 重新拉取 manifest，重算 token；不一致则要求重新检查，且不下载发布包；
4. 下载和校验包；
5. 在替换可执行文件前再次解析归属；
6. 替换、启动新进程并保留 claim 到旧进程退出。

任一拒绝路径必须是零可执行文件写入、零重启；归属拒绝和缺 token 还是零发布网络请求。同一 server
同时只允许一个 apply。

## 旧版本自愈

v2.3.0 及更早的 launchd plist 没有 owner，外部资源也没有 marker。为让旧更新器只替换新二进制后
立即恢复页面，新二进制只识别两种窄 legacy 布局：

- `CC_STAND_WEB_DIST == <data_dir>/web-dist`：视为旧 `make start`；
- Web 目录与可执行文件位于 Desktop resources 的已知相邻布局：视为旧 Desktop。

这两类目录缺少匹配 marker 时直接使用新二进制内嵌页面，并按对应 owner 禁止再次自更新。下一次
`make restart` 或安装新版 Desktop 后，启动器会写入显式 owner，资源也会带 marker。其他任意外部
路径不靠猜测接管，继续视为 custom。

## 失败模式与不变量

- 外部目录不存在：managed/custom 都可回退内嵌；custom 仍不可自更新。
- marker 缺字段、损坏或 commit 不同：managed 外部资源不可用，不能只按 semver 猜兼容。
- 发布包缺少合法 SHA256：检查结果不返回下载地址或 token，执行接口也必须在下载前拒绝。
- 未知 owner：不挂载其外部资源，不允许自更新。
- Windows standalone：检查可用，但必须走安装包，运行中进程不替换自己。
- check 后 manifest 或 owner 变化：token 失效，发布包下载为零。
- 下载期间 owner 变化：写入前第二次校验阻断替换。
- 并发 apply：首个请求持有 claim，后续请求立即冲突。
- 成功替换后到进程退出前：claim 不释放，关闭重复更新窗口。

关键不变量是：**提供 Web 的资源集合与允许更新它的安装方式必须属于同一个 runtime owner。**
