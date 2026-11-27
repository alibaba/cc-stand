# 输入框上方消息队列验证（2026-09-23）

## 范围

在控制台默认排队与显式迁移能力之上，将静态排队输入从时间线移到输入框上方的固定面板。
逐条显示内容与「立即干预」，选中消息合入当前轮次后退出队列，其余消息继续等待。
复用既有 `/api/inbox/:id/steer`，不修改 bridge、Agent 协议、外部入站路由或发送策略。
风险等级 L1；L2/L3 不适用，本次没有执行真实模型或钉钉发送验证。

## 自动化结果

- `cd web && npm test`：37 个 Vitest 文件、255 项测试通过；10 项文档/契约检查通过。
  提交组件测试覆盖面板位于时间线外且在输入框前、忙时只有一个 Agent 气泡、指定消息
  干预与防重复点击、失败保留、开始执行后离开队列、同文独立排序、快照先于响应的交接、
  订阅隔离和提交失败保留输入。
- `cd web && npm run build`：TypeScript 与 Web 生产构建通过。仍有既有大 bundle 提示。
- `make build`：内嵌 Web 的 server 构建通过。本次未启动该二进制或替换运行服务；
  前轮已记录的本机构建产物启动限制未在本次重新验证。
- `git diff --check`：通过。

后端完整门禁与迁移/race 测试沿用
[2026-09-22 记录](console-queue-guidance-2026-09-22.md)。此次只修改前端与文档，未重复运行后端门禁。

## 浏览器验证

隔离预览使用生产 Timeline/Composer 组件与新构建的 CSS，API 为合成数据。
当前无独立 Browser plugin 工具，使用本机 bundled Playwright 与 Chrome 验证；
请求拦截确认没有真实 API 或外部网络请求。

在 1280×900 和 390×844 视口自动断言：

- 两条排队消息静态显示在输入框上方，同时仅有一个执行中气泡。
- 翻看历史时面板位置保持不变。
- 选择第二条「立即干预」只移除第二条，第一条继续排队；对话中只保留一份输入。
- 键盘聚焦并按 Enter 可以干预；队列耗尽后面板消失。
- 六条长消息在面板内部滚动（列表高度 240px，小于实际内容高度），输入框仍在视口内。
- 窄屏无横向溢出，浏览器无运行错误。

截图与自动断言证据名称：`console-queue-panel-desktop.png`、
`console-queue-panel-mobile.png`、`console-queue-panel-intervened-mobile.png`、
`console-queue-panel-browser-checks.json`。截图明确标记为合成数据预览，未发布或部署。
