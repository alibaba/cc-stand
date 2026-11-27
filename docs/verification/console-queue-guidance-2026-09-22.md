# 控制台排队与显式引导验证

基线：`2741ead6a`。场景均为合成消息；未修改正式配置、未向钉钉发送消息。
设计与不变量见 [控制台消息排队与显式引导](../console-queue-guidance-design.md)。

## L1 工程机制

- 将新增的忙时提交场景放回基线 Web，复现缺少排队展示、出现第二个准备气泡；基线定向测试失败。
- Web：37 个测试文件、252 项 Vitest 测试与 10 项文档/契约测试通过。
- 后端：`TestConsoleQueue*` 覆盖队列等待、显式引导后同轮重入、后续任务继续、
  8 个并发重复请求只追加一次、源已被 claim/开始、目标完成/切换/中断、跨订阅、
  非控制台源、已投递输入、持久化失败回滚、SQLite 重开、本人权限和重跑拒绝。
- 定向 race 通过，同时检查已有 `TestInstructionInterruptsProxy` 和
  `TestStartConsoleInstructionMarksOperatorOrigin`。最终追加的 prompt 内容与 Proxy 权限
  断言单独重跑 `go test -race ./bridge -run TestConsoleQueue -count=1` 通过。
- `make test-boundary-ci`、`make test-unit-ci`、`make test-integration-ci` 全部通过。
- `go vet ./bridge`、`npm run build`、`make build`（包括 pinned DWS 资源）通过。

## 实际界面

使用生产 Timeline / Composer 组件与合成 API 响应：已有 processing → Enter 提交 →
静态 queued 输入条 → 点击引导 → 输入合入当前轮次且只显示一次。1280×900 和 390×844
均通过，只有一个 Agent 处理气泡，排队消息无旋转图标；手机宽度无横向溢出。
没有控制台错误、框架错误层或外部请求。

Browser plugin 不可用，使用已有 Playwright 与本机 Chrome，未安装浏览器依赖。
首次临时预览缺少依赖路径，Vite 返回 500；修正预览配置后完整场景通过。
此项为合成页面验证，不代表正式控制台已更新。

## 构建产物启动限制

`make build` 成功，但本机运行生成 CLI 的 `--version` 被系统终止，退出 137。
用同一 Web 资源与 bundled DWS 资源、未修改的主线 Go 源码构建并签名的对照 CLI
也以 137 退出。启动原因尚未定位；不将编译成功称为二进制启动或部署成功。
正式服务未重启，未安装本次产物。

## 验证分层

本次改变确定性的队列与输入迁移；仍沿用既有本人 instruction 内容、revision fence 和
item-scoped interrupt/re-entry，不改模型提示词、工具协议、发布意图判定或发送策略。
按 L1 工程机制验证；未进行新的 L2 模型回放或 L3 外部消息写入。
