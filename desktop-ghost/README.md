# cc-stand-ghost

`desktop-ghost/` 是 cc-stand 的 macOS 浮层桌面应用，独立于 `desktop/`（控制台壳）
之外，负责在 DingTalk 输入框上方渲染 cc-stand 的回复草稿与 agent 时间线。

- 产品定位：桌面浮层（ghost bar），随 DingTalk 会话切换自动跟随、显示当前会话的
  最新草稿，并允许一键把草稿注入到 DingTalk 输入框。
- 平台：仅 macOS（依赖 AX / NSPanel / CGWindow API），Windows 目录保留 stub。
- 数据源：cc-stand server `/api/inbox` 与 `/api/events` SSE。App 本身不持有任何
  DWS token，也不绕过 `bridge` 的审批/发送策略——草稿仍由 cc-stand server 生成，
  幽灵条只是把它渲染出来并把用户点击「采纳」的文本写到 DingTalk 输入框。
- 详细设计：参见 `../docs/desktop-ghost.md`。

## 快速开始

```bash
cd desktop-ghost
npm install
npm run dev            # cargo run (debug)，需 macOS + AX 权限
npm run package:mac    # 打包 dmg
```

App 首次启动后需要在「系统设置 → 隐私与安全 → 辅助功能」勾选
`cc-stand-ghost`，否则读取 DingTalk 上下文会失败。

## 目录结构

```text
desktop-ghost/
  package.json           # tauri CLI 脚本
  ui/                    # 前端 HTML/JS/CSS
  src-tauri/
    Cargo.toml
    tauri.conf.json
    Info.plist           # LSUIElement=true, 菜单栏 accessory app
    icons/               # 托盘与 dmg 图标
    src/
      main.rs
      lib.rs             # commands、快慢双线程、NSPanel 配置
      platform/
        mod.rs
        macos.rs         # AX BFS + AX 注入
        windows.rs       # stub
        unsupported.rs
```

## 与 cc-stand server 的集成

- server 地址通过环境变量 `CC_BASE` 或首启动的设置面板配置。
- 前端只调 `GET /api/inbox` 与 `GET /api/events`（SSE），没有其他新增 API。
- 幽灵条不做重试或状态流转，出错时降级为"无待处理"，与 Web 控制台文案一致。

## macOS 权限

- 辅助功能（Accessibility）：读取 DingTalk 窗口/输入框，写入草稿文本。
- 屏幕录制：**不需要**。幽灵条不截屏。
