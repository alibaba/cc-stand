# 控制台图片输入验证（2026-10-13）

设计见[控制台图片输入](../console-image-input-design.md)。图片模型输入按 L2，人工直发按 L3
管理；本次完成 L1 与 L2，未向真实聊天发送图片，未更新运行中的服务。

## 来源与版本

本机 DWS v1.0.57 的 `chat message send --help`、统一 Shortcut 和 schema 都只支持
本地图片按 file 上传发送，内联图片要求已有 mediaId。另核对官方
[最新正式发布 v1.0.63](https://github.com/DingTalk-Real-AI/dingtalk-workspace-cli/releases/tag/v1.0.63)
的[固定版本文档](https://github.com/DingTalk-Real-AI/dingtalk-workspace-cli/blob/v1.0.63/skills/mono/references/products/chat.md)，
它仍明确说明本地图片不能生成 mediaId，接收方看到可下载附件。v1.0.63 未在本机安装或实发。
官方升级检查首次因沙箱 DNS 失败，放开网络后遇到 GitHub API 限流；版本结论来自发布页与
固定 tag 内容，不把升级检查失败解释成“已经是最新版本”。

## L1 与构建

- `make test-boundary-ci`、`make test-unit-ci`：通过完整产品包门禁。
- `go test ./bridge -run '^TestConsole(Image|Input)' -count=1`（隔离脚本）：覆盖纯图/图文、
  原 JSON、路径伪造、超限、非图片、权限、取消、持久化失败、SQLite 重启、快照隔离、
  Proxy/Execution 图片参数、排队迁移、消费游标和丢失文件提示。
- 直发专项用 fake DWS 验证两张图片加文字的顺序、SHA-256、人工授权和 UUID；第二张明确
  拒绝时第一张保留 sent、文字不发送，返回受理记录而不删除附件。
- `go test -race ./bridge -run '^Test(ConsoleImage|ConsoleQueueSteer)' -count=1`
  （隔离脚本）与 `go vet ./bridge`：通过。
- `pnpm install --frozen-lockfile`、`pnpm build`、`pnpm test`：275 项组件/逻辑测试和
  12 项脚本守卫通过。保留现有 bundle 大小提醒与测试环境的 act 提醒。
- `make build CC_STAND_SKIP_BUNDLED_DWS=1`：Web、嵌入资源和签名 CLI 构建通过；这是
  本地开发构建，没有下载或验证新的 bundled DWS，不是发布产物验收。
- 进程集成首次使用测试自行构建的临时二进制被 macOS 以 `signal: killed` 结束。
  最终签名构建实际执行 `--version` 成功后，通过 `CC_STAND_TEST_BIN` 传给
  `make test-integration-ci`，全部进程/API 集成测试通过。

## L2

`TestConsoleImageModelReplay` 复用 L1 的 `consoleImageScenarios` 与 64×64 合成红色 PNG，
从 multipart HTTP 入口创建真实 Store 记录，再经生产 Codex App Server / gpt-5.5 与实际
system/user prompt 执行。固定 approval 策略、禁用 Execution，DWS 使用替身。

纯图和图文两种输入均识别出红色；两次回放均通过，最终一轮使用签名的真实 CLI 路径生成
提示词。结果为 `pending_reply`，无 IM 消息、Action Plan 或真实 DWS 写入，每场景一次
Proxy invocation。没有把纯文本提示中的“红色”当成识图证据：颜色只存在于图片像素。

重放命令：

```bash
CC_STAND_BIN="$PWD/cc-stand" CC_STAND_MODEL_REPLAY=1 \
  CC_STAND_MODEL_REPLAY_OUT=/tmp/ccstand-console-image-l2 \
  scripts/test-cc-stand-isolated.sh go test ./bridge \
  -run '^TestConsoleImageModelReplay$' -count=1 -v
```

本次记录目录为 `/tmp/ccstand-console-image-l2-20261013/`：四份 JSON 保留了首次回放与
签名 CLI 回放（`-2.json`）。记录包含图片 SHA-256、实际提示词、配置、事件、结果与
capability 扫描；经过已有脱敏与泄漏守卫，没有原始聊天、凭据或本机私有路径。

最终两份签名 CLI 回放随代码保留：[纯图](webui-images-2026-10-14/console_image_image_only-2.json)、
[图文](webui-images-2026-10-14/console_image_image_with_text-2.json)。
截图与 SHA-256 清单见 [统一 CR 证据](webui-images-2026-10-14/README.md)。

## 浏览器

Browser 插件未提供，使用已安装的 Playwright 1.57 / Chromium。地址为
`http://127.0.0.1:5178/qa-images`；加载生产 Timeline、Composer 和 CSS，替身 API 拦截
所有 `/api/` 请求，图片回读使用本次上传的 PNG 字节，没有连接生产服务。

| 检查 | 结果 |
| --- | --- |
| URL / 标题、页面非空 | 通过 |
| 框架错误层、控制台健康 | 通过；仅有刻意构造上传失败的 HTTP 500 |
| 截图 | 1280×900 与 390×844；无横向溢出 |
| 粘贴 → 预览 → 删除 → 再粘贴 | 通过 |
| multipart 边界与 PNG 字节 | 通过，没有 JSON 化文件 |
| 上传失败保留草稿 → 成功后历史图片 | 通过 |
| 直发撤销 | 上传与发送请求均为零 |

脚本、断言与截图位于 `/tmp/ccstand-console-image-qa/`。截图与替身 API 只证明浏览器组件
行为；真实上传/持久化/平台调用由上述 Go 测试单独验证。

## 未验证范围

没有实际向钉钉收件方发送图片，不能宣称接收方可见或端到端送达；未部署、发布或合并。
真实图片发送必须指定测试收件方与内容，按既有 L3 规范核对本地 attempt 与接收方附件。
真实模型只验证 Codex，其他 adapter 沿用原有图片参数契约，未逐个实跑。
