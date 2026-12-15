# Codex 工具展示数据的读取边界

## 背景与不变量

Codex 自己消费工具结果并持有会话上下文；cc-stand 读取 app-server 事件，用于控制任务生命周期
和显示执行过程。原来的 10 MiB Scanner 限制作用于整条 JSON，因此截图或工具正文过大会关闭
接收循环，连后续的回复、完成通知也无法处理。

恢复时使用 `excludeTurns: true`，不要求 provider 回传未被 adapter 使用的历史轮次。
实时读取保持逐行 JSON 协议，但不再以原始行长度判定连接失败。

## 接收与展示

- 使用有缓冲的流读取，逐个 JSON 值消费到行尾，不把整个工具正文先读入内存。
- 只对当前协议中 `params.item` 的展示字段设置 64 KiB 的原始 JSON 保留预算：
  `aggregatedOutput`、`result`、`error`、`contentItems`、`arguments`、`changes`、`command`。
  超出预算后继续消费和校验该字段，替换为有界前缀和「展示内容过大，后续已省略」提示。
  普通字段保持原值；工具 ID、类型、状态、exitCode、threadId、turnId 都保持完整。
- 字段顺序不参与判断；大结果可以出现在工具 ID、状态和类型之前。
- 最终回复的 `params.item.text`、轮次终态、RPC 响应和请求 ID，以及审批/用户输入/动态工具
  请求的 `params` 均保持现有语义。当前这些请求的参数不使用 `params.item` 展示结构。
- 工具结果前缀保留错误分类所需的首行；成功/失败仍由原有 status 和 exitCode 映射，
  截断本身不产生 EventError，不触发重试、会话轮换或工具重放。

这是针对已知展示字段的内存控制，不是任意协议字段的总内存上限。最终回复、审批等必须保留的
控制内容仍有与其大小相应的内存成本。没有持久化图片或临时大报文文件，也不修改 Codex 原始历史。

单纯换成 `ReadBytes` 或先 `json.Decoder.Decode` 再截断，仍会先分配整个大值的内存。
因此在 JSON 词法/结构读取阶段完成有界保留；随后仍由现有 `encoding/json` 解码和 RPC
分发处理精简后的消息，不改变 adapter 的任务和审批状态机。

## 失败与验证

无效 JSON 行不能被截断修饰为成功事件；流解析仍校验被省略的内容，坏行按原有策略忽略，
后续独立 JSON 行继续读取。真实 I/O 错误、EOF 和取消保持既有会话关闭语义。

风险为 L1：模型输入、工具执行、权限与发送策略均不变。回归需要覆盖：超过 10 MiB 的
工具结果后仍收到正常回复和完成事件、失败工具的 ID/status/exitCode/错误首行不丢失、
图片和多块结果的保留量有界、转义和中文、字段乱序、坏行之后恢复，以及大审批参数和
大最终回复不被展示规则截断。使用合成数据；L2/L3 不适用，不重放生产任务。

## 2026-09-22 验证记录

- 13 MiB 工具结果后接同一会话的回复与完成事件：修改前复现 Scanner 超限并丢失后续事件，
  修改后通过。整包 `go test -race ./agent/codex -count=1 -timeout=120s` 通过。
- `FuzzAppServerJSONReader` 与标准库 `json.Valid` / `json.Compact` 对照，30 秒、两 worker
  执行 925386 个样例，通过。大值的边界、转义与坏行另由确定性测试覆盖。
- `BenchmarkAppServerJSONReaderLargeDisplay -benchtime=1x`：13 MiB 合成消息约 94 ms，
  909336 B/op、84 allocs/op；这是读取器分配量，输入 fixture 在计时前构造，不代表进程峰值内存。
- 本机 Codex `0.155.0-alpha.9.2` 的生成 schema 已核对：command/file/permissions approval、
  requestUserInput 和 dynamic tool call 的请求参数均不使用 `params.item` 展示结构。
- `make test-unit-ci` 全仓通过（bridge 548.022s）；边界门禁和用户指南生成/搜索检查 7/7
  通过。补充的展示预算边界与恢复参数观察断言也通过定向 race。默认进程集成测试的临时二进制出现
  `signal: killed` / 启动超时；对隔离构建的测试二进制重新做 ad-hoc 签名并验证后，通过
  `CC_STAND_TEST_BIN` 运行同一 `make test-integration-ci`，通过（8.950s）。未修改运行中的服务。
