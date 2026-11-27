# Agent 输出图片展示验证（2026-10-14）

设计见 [Agent 消息里的图片展示](../agent-image-display-design.md)。本次只改变输出展示和
只读图片传输，原始 Agent 文本、模型上下文、状态、审批和发送策略保持原有契约，风险 L1。
输入图片的 L2、DWS 文件发送的 L3 范围见 [前一项验证](console-image-input-2026-10-13.md)。

## 确定性检查

- `TestAgentImageServesReferencedBytes` 使用实际生成的 PNG、真实 Store 与 HTTP Handler，
  覆盖绝对路径、file URL、空格、转义/平衡括号、图片文件链接、引用式 Markdown、Proxy
  相对路径、reply draft、decision draft、execution result 与 proxy/execution 公开事件。
  响应字节与源 PNG 完全相等，没有尾随 JSON；MIME、nosniff、no-store 以及原有 Inbox JSON
  详情接口均正确，查看没有修改发送状态。
- `TestAgentImageRejectsUnreferencedSources` 覆盖不属于该轮的路径、接收消息、instruction、
  thinking、工具输入/结果、control、inline/fenced/indented code、未完成的图片标记和
  不存在的轮次。`TestAgentImageRejectsInvalidFilesAndTraversal` 覆盖文件丢失、目录、
  HTML/SVG 假图片、空文件、超过 20 MiB、相对路径穿越、symlink 逃逸与非 GET。
- 隔离 `go test ./bridge -run '^TestAgentImage' -count=1`、对应 `-race` 和 `go vet ./bridge`
  通过；DWS 使用仓库隔离脚本，没有真实平台写入。
- 前端覆盖 Markdown 图片、图片文件链接、file URL、空格与括号、引用式图片、安全 URL、
  字面代码与 HTML、失败重试、流式文本更新时保留查看器、Escape 关闭、编辑保留原文、
  运行记录按原始 source item 绑定；完整 Web 构建、292 项组件/逻辑测试与 12 项脚本守卫通过。
  测试环境保留既有 act 提醒，生产构建保留既有 bundle 大小提醒。
- `make test-boundary-ci`、本地 `make build CC_STAND_SKIP_BUNDLED_DWS=1` 和签名二进制
  实际执行通过。使用该最终签名路径的 `make test-integration-ci` 通过，未安装、发布或
  重启运行中的服务。这个本地构建没有下载或验收新的 bundled DWS。
- 完整 `make test-unit-ci`：首轮 bridge 通过（650.140s）；同一时间执行 `make build`
  替换了嵌入资源，CLI 包因旧 hash 文件名不存在而编译失败。这是验证编排的共享资源冲突。
  固定最终资源后串行重跑完整门禁通过，bridge 复用同一最终代码的通过缓存，CLI 单元测试
  重新执行通过（12.878s）。日志分别为 `/tmp/ccstand-agent-image-unit.log` 和
  `/tmp/ccstand-agent-image-unit-final.log`。后续不得在该门禁运行时替换 `cmd/cc-stand/webdist`。

## 浏览器

Browser 插件未提供，使用已安装的 Playwright 1.57 / Chromium。在
`http://127.0.0.1:5178/qa-images` 加载生产 Timeline、AgentBubble、查看器和 CSS，
所有 `/api/` 请求由合成 Inbox/PNG 响应替代，没有连接生产 cc-stand 或钉钉。
图片实际为 720×280 PNG，对 DOM 的 `complete` 和 `naturalWidth` 作断言。

| 检查 | 结果 |
| --- | --- |
| URL、标题、页面非空、无框架错误 | 通过 |
| Agent 私有正文中的图片与 Markdown 粗体 | 通过 |
| 点击查看、双击缩放、Escape 关闭 | 通过 |
| 编辑完整原文，取消后恢复图片 | 通过 |
| 1280×900 / 390×844，手机无横向溢出 | 通过 |
| 图片 404 提示，重新加载成功 | 通过 |
| 查看与编辑的非 GET 请求 | 0 |
| 浏览器控制台 | 无异常；仅刻意构造图片丢失的 HTTP 404 |

脚本、断言 JSON、实际 PNG 和 desktop/mobile/viewer 截图位于
`/tmp/ccstand-agent-image-qa/`。浏览器替身证明组件渲染与交互；真实本地文件、类型和
HTTP 字节由上面的 Go Handler 测试单独证明，不混同为生产部署验收。

CR 中可直接查看 [Agent 消息截图](webui-images-2026-10-14/agent-message.png)、
[手机截图](webui-images-2026-10-14/agent-mobile.png)、
[浏览器断言记录](webui-images-2026-10-14/browser-results.json) 与
[证据清单](webui-images-2026-10-14/README.md)。

## 边界

本地文件没有额外复制或缓存，删除后历史预览会失效。相对路径使用订阅 Proxy 工作目录；
Execution 图片用绝对路径。Windows 路径按服务端 OS 解析，但本次未进行 Windows 浏览器
或文件系统实测。没有改写提示词或发送路径，也没有执行新的模型回放、真实 IM 外发、
官方发布、部署或合并。
