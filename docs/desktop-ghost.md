# cc-stand-ghost 设计

`desktop-ghost/` 是 cc-stand 在 macOS 上的浮层桌面 App。它把 cc-stand server 生成
的回复草稿以一条"幽灵条"（ghost bar）的形式，实时展示在 DingTalk 输入框正上方，
并允许用户一键把草稿文本注入到当前会话。

本篇文档固化幽灵条的产品与工程边界，作为对应模块的设计基线。首次实现见
`../desktop-ghost/`。

## 目标

- 首版仅支持 macOS，随 DingTalk 前后台状态与会话切换自动出现/隐藏/跟随。
- 面向"我自己看当前会话的草稿"这个高频动作：不显示全局 inbox，不做订阅管理。
- 幽灵条只消费 cc-stand server 已有的 `/api/inbox` + `/api/events`，不新增后端 API。
- 用户点击「采纳」时，把草稿文本写入 DingTalk 输入框（不发送）；发送仍由用户自己
  在 DingTalk 里完成，或走 `bridge` 的审批/发送策略。
- 独立进程独立打包，`desktop/` 控制台壳完全不受影响。

## 非目标

- 首版不支持 Windows/Linux（`platform/windows.rs` 只保留 stub）。
- 首版不做订阅管理、审批工作流、agent 触发；这些仍在 cc-stand server 侧。
- 首版不做自动发送、不做撤回，不绕过 `bridge` 的 send policy。
- 首版不代管 DWS token / cookie / 私聊内容，任何 DWS 交互都通过 cc-stand server
  的 API 完成。
- 首版不做安装包自动更新，只提供本地 `tauri build` 出 DMG。

## 与现有 desktop/ 的关系

`desktop/` 是控制台壳：加载 `web/dist`，管理 cc-stand server sidecar 生命周期。
`desktop-ghost/` 是浮层壳：读 DingTalk 上下文，做 AX 注入。

两者互相独立：

- 各自 `package.json`、`Cargo.toml`、`tauri.conf.json`，各自打包出独立 App。
- 幽灵条不启动 sidecar，也不读 `~/.cc-stand/config.yaml`；它假定 cc-stand server
  已经在跑（Web 控制台/桌面 App/launchd 任一入口都行）。
- 幽灵条的 `identifier` 是 `com.cc-stand.ghost`，不与 `com.cc-stand.desktop` 冲突。

在需要一起打包分发时，可以在 Makefile 里加独立 target（例如未来的
`desktop-ghost-package-mac`）；本次先只提交源码，构建集成放到后续 CR。

## 架构

```text
+-----------------------------+       +----------------------------+
|  DingTalk (frontmost app)   |       |  cc-stand server           |
|  - main window / input box  |       |  - /api/inbox              |
|                             |       |  - /api/events (SSE)       |
+--------------+--------------+       +--------------+-------------+
               ^                                     |
               | AX read (BFS) / AX write (AXValue)  | HTTP / SSE
               |                                     v
        +------+-------------------------------------+-------+
        |                cc-stand-ghost                     |
        |                                                    |
        |  fast follow loop (40ms)                           |
        |     - NSWorkspace.frontmostApplication             |
        |     - reads latest snapshot slot                   |
        |     - moves/hides the ghost NSPanel                |
        |                                                    |
        |  AX BFS worker (120ms)                             |
        |     - walks DingTalk main window                   |
        |     - resolves title + input rect                  |
        |     - writes shared snapshot slot                  |
        |     - emits ghost://snapshot on change             |
        |                                                    |
        |  webview (UI in desktop-ghost/ui/)                 |
        |     - fetch /api/inbox, subscribe /api/events      |
        |     - match by conversation title                  |
        |     - render draft + timeline                      |
        |     - invoke("inject_reply", { text })             |
        +----------------------------------------------------+
```

## 关键不变量

- **发送不变量**：幽灵条只做 AX `AXValue` 写入到 DingTalk 输入框，不触发发送。
  任何真正的发送都必须走 `bridge` 的审批/发送策略。
- **单写者**：`AppState.latest_snapshot` 是唯一共享状态槽，由 AX BFS worker 独占
  写入；快循环只读。锁使用 `std::sync::Mutex`。
- **Panel 焦点不变量**：幽灵条窗口必须被 isa-swizzle 成 `CcStandGhostPanel`（`NSPanel`
  的运行时子类），并保持 `NonactivatingPanel + NSStatusWindowLevel +
  becomesKeyOnlyIfNeeded`。这样点击「采纳」不会抢焦点，DingTalk 输入框保持
  first responder，AX 写入才会被 DingTalk JS 层识别。
- **设置面板的焦点例外**：设置面板复用同一个窗口，且包含文本输入框，因此打开期间必须
  临时让窗口能成为 key window，否则「cc-stand 服务地址」会静默吞掉全部键盘输入。
  仅摘掉 `NonactivatingPanel` 位是不够的：该窗口是 borderless 的，AppKit 对
  `NSWindow`/`NSPanel` 的默认 `canBecomeKeyWindow` 依然返回 NO（实测对照：
  普通 `NSPanel` 在 `styleMask=0x8004`、非激活位已清除时
  `canBecomeKey=false / isKey=false`）。所以 `CcStandGhostPanel` 重写了
  `canBecomeKeyWindow` 与 `canBecomeMainWindow`，在非激活位缺席时返回 YES
  （同条件下实测 `canBecomeKey=true / isKey=true`）。
  `set_panel_key_focusable(win, true)` 在此基础上摘掉非激活位、置
  `becomesKeyOnlyIfNeeded = false`、`activateIgnoringOtherApps` +
  `makeKeyAndOrderFront`，并对 `contentView` 调用 `makeFirstResponder:`——成为
  key window 还不够，`WKWebView` 必须同时是 first responder 才收得到按键。
  关闭设置时必须还原为非激活模式，把键盘交还给 DingTalk。这是唯一允许打破上一条
  不变量的路径，且必须成对调用——覆盖 `set_settings_open` 的 open/close 两个分支、
  托盘「设置…」菜单、以及首启未配置时自动弹出设置的路径。
  排查时设 `GHOST_FOCUS_DEBUG=1`，会打印窗口类名、`styleMask`、`canBecomeKeyWindow`
  和 `isKeyWindow`。
- **AppKit 主线程不变量**：所有直接操作原始 `NSWindow` 的代码必须在主线程执行。
  Tauri 自带的 `set_size`/`set_focus` 会自行切主线程，但这里是拿到 `ns_window()`
  裸指针后直发 Objective-C 消息，绕过了那层保护，执行线程取决于调用方。因此裸实现
  只保留在 `configure_ghost_as_panel_on_main` / `set_panel_key_focusable_on_main`
  两个 `unsafe fn` 里，对外只暴露同名的安全包装，由 `run_on_main_blocking` 统一切到
  主线程。不要在这两个包装之外新增裸 `msg_send!` 调用点。
  之所以阻塞等待而不是 fire-and-forget：这些调用要和相邻的 `set_size`/`set_focus`
  保持顺序，而后者本身就是阻塞式主线程调用。当调用方已在主线程时，Tauri 的
  `run_on_main_thread` 会内联同步执行闭包再返回，因此不会自死锁——这也是 Tauri
  内部 `run_main_thread!` 的写法。macOS 上同步 `#[tauri::command]` 目前确实落在主
  线程（WebKit 在主线程投递 IPC 回调，Tauri 对同步 handler 内联调用、不走
  `async_runtime::spawn`），但那是 WebKit 的保证而非 Tauri 的 API 契约，改成
  `async fn` 或 `#[tauri::command(async)]` 就会失效，所以不依赖它。
- **表单可编辑性**：`body` 上的 `user-select: none` 会向下传播到表单控件，必须为
  `input`/`textarea` 显式恢复 `user-select: text`，否则设置项无法选中或落光标。
- **AX 权限门**：无辅助功能权限时，幽灵条降级为不显示，`ax_status` command 会返回
  false，前端提示用户去系统设置授权。
- **平台隔离**：非 macOS 平台通过 `platform/unsupported.rs` 返回 stub，crate 仍能
  编译通过，但 `ding_snapshot` 会返回空快照。

## 失败模式

| 场景 | 期望行为 |
|-----|---------|
| DingTalk 未运行 | 快循环发现 pid 缺失，隐藏幽灵条并等待 |
| 未授权辅助功能 | AX 初始化失败，`ax_status` = false，UI 提示"需要辅助功能权限" |
| ad-hoc 签名 cdhash 变更 | 每次重编后 TCC 会静默失效；App 启动时自检并提示重新勾选 |
| cc-stand server 不可达 | 前端 fetch 失败，UI 显示"无待处理"，同时通过 header 诊断标注 lastFetchError |
| SSE 断流 | 前端保留 15s `/api/inbox` 轮询兜底 |
| 会话名与 subscription 不匹配 | 显示"无待处理"，允许用户手动切换到匹配的草稿 |
| AX BFS 超时（>500ms） | 沿用上一次快照，`GHOST_TIMING=1` 时打点 |
| 设置面板无法输入 | 用 `GHOST_FOCUS_DEBUG=1` 打点：窗口类名应为 `CcStandGhostPanel`、`nonActivating=false`、`canBecomeKey=true`、`isKey=true`；否则检查 `set_panel_key_focusable(win, true)` 是否在该入口被调用，以及 `input` 是否被 `user-select: none` 波及 |

## 性能约束

- AX BFS 中位延迟需保持在 300ms 以内。当前实现通过懒取 `pos`/`size`、命中标题后
  `depth+2` 早停、`MAX_VISIT=4000` 兜底把中位数控制在 ~226ms。
- 快循环 40ms tick 只做 `NSWorkspace.frontmostApplication` 检查和窗口位置更新，
  不做 AX IPC。慢线程 120ms 独立跑重活。

## 环境变量

以下环境变量仅影响 desktop-ghost 进程本身：

- `CC_BASE`：cc-stand server base URL 的默认值（可被设置面板覆盖）。
- `CC_THEME`：`auto` / `light` / `dark`，默认 `auto`。
- `GHOST_TIMING=1`：打开 AX 时延日志（默认关闭，release 构建也仅在设置时打印）。
- `GHOST_DEBUG_BFS=1`：打印 AX BFS 命中候选，仅调试用。
- `GHOST_FORCE_SHOW=1`：绕过前台/AX 判断强制显示，仅用于截图/调试。**布尔判断必须**
  **`!empty && !="0" && !eq_ignore_ascii_case("false")`**，否则空字符串会误开。

## 敏感数据边界

- 幽灵条不持有 DWS token / cookie / 私聊原文。所有 DingTalk 内容通过 AX 读取，仅
  写入 App 内存，不落盘。
- cc-stand server URL 落在 `~/Library/Application Support/com.cc-stand.ghost/`
  的 Tauri 默认 Store 里，不写业务 token。
- 日志（`GHOST_TIMING`/`GHOST_DEBUG_BFS`）默认关闭；开启时也不打印消息正文，只打印
  visited 计数、depth、role 等结构性字段。

## 打包与分发

- macOS：`npm run package:mac` → `src-tauri/target/release/bundle/dmg/...`。
- Windows/Linux：不支持，`platform/windows.rs` / `unsupported.rs` 仅保证编译通过。
- ad-hoc 签名的重编 cdhash 变更问题：本仓库不做正式签名，用户重编后需在
  「系统设置 → 隐私与安全 → 辅助功能」重新授权。发布正式包时应改用有效
  Developer ID + notarization，此项作为遗留工作。

## 后续工作

- Makefile 集成：新增 `desktop-ghost-package-mac` / `desktop-ghost-dev` target。
- 与 `desktop/` 的联动：控制台里加"打开幽灵条"入口，或让幽灵条读取当前 server 端口
  而不是环境变量。
- Windows 平台：需要评估 UI Automation 是否能提供等价的会话上下文识别与输入框
  写入能力。
- 正式签名 + 自动更新：与 `desktop/` 保持一致的分发方式。
