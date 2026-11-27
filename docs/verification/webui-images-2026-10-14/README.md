# WebUI 图片输入与输出的 CR 证据

本目录只含合成场景，不含真实聊天、员工身份、凭据或本机私有路径。

- [纯图模型回放](console_image_image_only-2.json) 与 [图文模型回放](console_image_image_with_text-2.json)：
  2026-10-13，生产 Codex App Server / gpt-5.5，签名 cc-stand CLI，合成 64×64 红色 PNG；
  HTTP 输入、真实模型图片参数、Store 状态和零 DWS 外发均通过断言。JSON 保留实际 prompt、
  模型配置、图片 SHA-256、事件和结构化结果；不将普通提示词中的颜色当成识图证据。
- [桌面粘贴预览](paste-desktop.png) / [手机粘贴预览](paste-mobile.png)：2026-10-13，
  生产 React 组件，合成 API；对应交互断言与 Go/模型边界见
  [输入验证记录](../console-image-input-2026-10-13.md)。
- [Agent 消息图片](agent-message.png) / [手机图片](agent-mobile.png) / [放大查看器](agent-viewer.png)：
  2026-10-14，生产 React 组件，合成 Inbox 与 720×280 PNG；不是实际模型生成图或生产会话。
  [浏览器断言](browser-results.json) 的全部 API 已被替代，非 GET 请求为 0；本地文件读取
  的独立 HTTP 字节与拒绝路径由 Go 测试验证，见 [展示验证记录](../agent-image-display-2026-10-14.md)。
- [SHA-256 清单](sha256.json) 固定复制到本目录的原始回放、截图及规范化浏览器记录；
  浏览器记录只把合成绝对路径和回环地址换成占位符，没有改变断言结果。

输入图片按 L2，展示机制按 L1。DWS 真实图片文件投递的 L3 尚未执行，不宣称收件方可见；
此 CR 没有发布或部署，Windows 运行面没有实测。
