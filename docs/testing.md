# cc-stand 测试与 CI 分层

默认门禁只依赖合成数据、临时目录和 fake DWS，不读取真实钉钉账号、DWS token、私聊正文或
Agent API key。真实模型和真实钉钉链路按风险分级单独执行。

## 本地命令

```bash
# 批准包运行依赖、删除路径、品牌与 go.mod 边界
make test-boundary-ci

# 公开仓库边界与占位符校验
make test-public-boundary test-release-placeholders

# 全部保留包的确定性单元测试
make test-unit-ci

# Web 控制台测试（vitest + web/scripts 下的跨语言守卫）
make test-web-ci

# build + vet + web test + unit + race + 真实进程/fake DWS 集成
make test-full

# DWS primary selector 发版阻断门禁
make test-dws-profile-release-gate

# 完整发版门禁
make test-release
```

`make test-fast` 是 boundary + unit 的日常快速入口。`make test-full` 还会执行显式产品包的
build/vet、race 和 `tests/ccstand/integration`；`pre-test`（= boundary + public-boundary + build + vet + **web test**）
是它的固定前置，所以 `test-full` 会跑到 `make test-web-ci`。该 target 要求 `web/node_modules`
已存在（缺失时**大声失败**并给出安装命令，不静默跳过）：一个静默不跑的守卫与一个不存在的
守卫是同一种假承诺。仓库不再通过 build tag 绕开旧入口；删除后的 Go 产品面应直接构建和测试。

Web 与 npm wrapper 分别验证（仓库只锁 pnpm，本地命令与 CI 保持同一解析）：

```bash
(cd web && pnpm install --frozen-lockfile && pnpm build && pnpm demo:build && pnpm test)
npm --prefix npm test
npm pack ./npm --dry-run --ignore-scripts
```

`pnpm test` 不是可选项：`web/scripts/*.test.mjs` 里放着跨语言守卫（例如
`inbox-status-parity.test.mjs` 断言 Go `openClass()` 的开放集合与 TS `isOpenItem` 白名单相等）。
只 build 不 test，这类漂移不会有任何门禁响。Makefile 的 `web` / `test-web-ci` 保留 npm 回退，
但注意 npm 解析下曾有四个与改动无关的 jsdom 测试在旧的 5s 默认超时上飘红（现在
`web/vitest.config.ts` 显式声明 `testTimeout: 20000`）。

## 包边界

`scripts/check-cc-stand-boundary.sh` 固化 `cmd/cc-stand` 的 31 个批准本地包（测试集合在其上
另加 `deploy` 与 `internal/acptest`，共 33 个 Go 包；两个数字以脚本输出为准）。新增包
必须先完成 owner 和产品必要性评审，再修改 allowlist。测试集合在此基础上额外包含 `deploy` 的
launchd shell contract test；`deploy` 没有生产 Go package，因此不进入 build 列表。

边界脚本同时检查：

- 已删除入口、legacy 配置、通用 daemon、未选 Agent 和 bot platform 不得重新出现；
- Go 源不得 import 已删除包；
- `go.mod` 不得保留已删除平台 SDK，并保持 tidy；
- 产品面不得重新写旧 workspace namespace、暴露旧工具命令或指向旧发布地址。

## 进程集成层

`tests/ccstand/integration` 使用 `//go:build integration`，构建或复用真实 `cc-stand` 二进制，
通过 fake DWS 覆盖 `poll-once`、server HTTP API、daemon start/stop、config/data-dir 隔离。

fake DWS 必须实现 production multi-profile discovery 所需的 `profile list`。malformed primary
selector 必须在任何消息读写命令前失败关闭；这类改动至少运行：

```bash
make test-dws-profile-release-gate
make test-integration-ci
```

## 智能体核心交互变更

系统提示词、模型可见上下文、工具协议、消息路由、session compatibility 或模型决策副作用变化时，
按 `agent-interaction-verification.md` 执行 L1/L2/L3：

- L1 用确定性测试固定 argv、fingerprint、状态机和零副作用不变量；
- L2 使用生产 Agent adapter 与 fake DWS 回放同一批场景；
- L3 涉及真实钉钉写入，必须取得单独授权后只跑最小链路。

真实模型和真实链路默认不进入确定性 CI。PR 必须记录实际证据或 `NOT RUN` 原因，不能用 fake
DWS 结果冒充真实链路。所有 fixture、日志和回放记录必须合成、脱敏。

## GitHub Actions

向 `main`、`release/*` 或 `dev/*` 提交 PR 或推送提交时，[CI](../.github/workflows/ci.yml) 并行运行以下检查。

| 检查 | 覆盖范围 |
| --- | --- |
| `web` | 用 pnpm 10 和锁文件安装依赖，构建控制台和交互演示，运行 Vitest 及跨语言测试。 |
| `npm` | 在 Linux、macOS 和 Windows 上测试启动器并预演打包。仅 Unix 平台执行的脚本测试保留在 Linux 和 macOS。 |
| `distribution` | 检查各组件版本、六个平台的发布文件、npm 启动器及官网使用的发布清单。离线测试还覆盖发布重试、摘要冲突和版本回退。 |
| `lint` | 检查公开源码和提交历史、Go 代码及 GitHub Actions 工作流。 |
| `go-plan` | 根据合并结果相对目标分支的改动选择 Go 测试。 |
| `Go / …` | 校验模块，保留 build 和 vet，执行选中的测试。全量模式下 unit、race、coverage 分别在独立机器上并行运行。 |
| `unit-test` | 保留分支保护要求的检查名。测试选择、Go 测试、web 和 distribution 都成功才通过。 |
| `ccstand-integration` | 启动真实进程，使用 fake DWS 验证集成路径。 |

只有 PR 全部改动都属于根目录中英文 README、文档 Markdown、官网静态资源或
`web/src`、`web/public`、`web/scripts` 下指定文件时，Go 测试才缩小到
`cmd/cc-stand` 和 `bridge` 的 `TestDocs`、`TestWeb` 契约。其他检查照常执行。
[路径规则](../.github/go-suites.cjs) 同时检查重命名前后的路径。无法确认范围、混合改动和
所有推送到 `main` 的提交均运行全量测试，覆盖率文件仅在推送时上传。

本地默认按包串行。可用 `make test-race-ci GO_TEST_PACKAGE_PARALLELISM=2`
复现 CI 的包级并发。运行 `node --test .github/go-suites.test.cjs` 验证分流规则。

在仓库根目录复现分发检查：

```bash
make check-version
python3 scripts/check-release-artifacts.test.py
node --test scripts/prepare-pages.test.mjs
node --test scripts/publish-npm-release.test.mjs
```

[发布流程](./release-versioning.md) 说明版本、产物校验、npm 可信发布和官网更新的步骤。
