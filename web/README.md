# cc-stand WebUI

cc-stand 控制面前端。设计与契约见：

- [specs/design.md](../specs/design.md) — 设计系统与页面约束
- [specs/backend-api-contract.md](../specs/backend-api-contract.md) — 后端接口契约
- [specs/ideal-webui-control-plane.md](../specs/ideal-webui-control-plane.md) — 产品模型草图

## 技术栈

React 18 + TypeScript + Vite · Tailwind CSS v4 · Radix UI（shadcn 风格自维护组件）·
TanStack Router / Query / Virtual · Zustand · CodeMirror · Lucide Icons

## 开发

```bash
# 先启动后端（默认 :8420）
go run ./cmd/cc-stand server

# 再启动前端（/api 代理到 :8420）
cd web
npm install
npm run dev
```

## 构建

```bash
npm run build   # 输出到 web/dist，可由 Go server 托管或任意静态服务
```

## 帮助中心与演示

在 `web/` 下运行。演示复用控制台组件，不需要启动后端。

```bash
pnpm demo:dev --host 127.0.0.1 --port 5190
# 打开 http://127.0.0.1:5190/help/demo

pnpm demo:build
# dist-demo/cc-stand-demo.html 可直接打开，Pages 将它放在官网首页旁的 help.html
```

正式控制台从 `src/main.tsx` 启动。点击「使用帮助」或打开旧书签 `/help/demo` 会转到独立帮助页，并保留查询参数与锚点。本地联调时可在另一个终端运行 `VITE_HELP_URL=http://127.0.0.1:5190/help/demo pnpm dev`。

演示入口是 `src/demo/main.tsx`，使用哈希路由。共享组件通过 `@/api/transport` 发起请求和订阅事件。只有演示的 Vite 和 TypeScript 配置把该模块指向模拟实现，未覆盖的请求返回本地 404。

## 错误展示与复制

- 页面内错误统一使用 `CopyableError` / `ErrorCopyButton`；全局错误 Toast 统一通过
  `errorToast`，不要在业务调用点直接调用 `toast.error`。
- 复制按钮保持独立点击区域，使用 `aria-label="复制完整错误"`，并支持键盘触发及成功、
  失败反馈；普通和成功 Toast 不添加错误复制操作。
- 展示文本可以折叠或截断，但 `copyText` 必须保留完整原始错误，包括换行、堆栈、JSON、
  stderr/stdout 和命令输出。长 URL 或无空格文本必须限制在错误区域内换行。
- 复制实现复用 `src/lib/clipboard.ts`，保留内网 HTTP 环境下的 `execCommand` / prompt
  降级能力。

## 外观与主题

- 页面 Header 右上角、连接状态左侧是唯一主题入口；设置页不重复提供“外观”卡片。
- 主题控件提供浅色、跟随系统、暗色三种互斥选项。默认跟随系统，并在系统深浅色变化时实时更新。
- 用户偏好保存在浏览器 `localStorage` 的 `cc-stand-theme` 中；首屏渲染前应用该偏好，避免暗色主题闪烁。
- 主题控件使用图标分段选择器，并为每个选项保留可访问名称和 Tooltip。

相关 Web 改动至少运行：

```bash
pnpm test
pnpm typecheck
pnpm build
```

## 页面

| 路由 | 页面 |
| --- | --- |
| `/` 与 `/subscriptions/:id` | ChatOps Inbox（侧栏 / 时间线 / Subscription Inspector） |
| `/runtime` 与 `/runtime/:sessionKey` | Runtime Debugger（按 `subscription_id + session_id` 聚合） |
| `/settings` | 全局默认值与诊断；DWS 可用性紧跟 Daemon，并在同一卡片按需展示统一行为授权明细；浏览器通知紧邻 Agent 配置，Agent 会话默认展示前 8 条，按名称、来源、Agent 和真实工作目录展示，支持本机 macOS Terminal 继续对话，不可恢复的会话显示禁用原因 |
