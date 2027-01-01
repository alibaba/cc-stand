# cc-stand 版本与发布流程

维护者先通过 PR 合入版本和发布说明，再给发版分支上已验证的提交打 tag。发版分支是 `main`，或某个大版本的维护分支（如 `release/3.x`）。GitHub Actions 创建 GitHub Release 后，正式版会自动发布到公共 npm，随后更新官网。GitHub Packages 保持独立发布。

## 分支模型与协作规范

仓库按四类分支分工，避免未完成的大版本重构直接污染主干或官网：

- **`main`（稳定迭代主干）**：始终保持可构建、可发布状态，仅接受已完成并通过门禁的功能、修复与文档 PR（受分支保护与必需检查约束）；**不直接承接未完成的大版本重构或半成品开发态**。
- **`release/<major>.x`（如 `release/3.x`，维护分支）**：已发布大版本的维护分支，用于该大版本的补丁修复。大版本过渡期可用 `PAGES_SOURCE_BRANCH` 临时指定维护分支。4.0 发布后官网从 `main` 构建。
- **`dev/<major>.<minor>`（如 `dev/4.0`，大版本集成开发分支）**：跨大版本或不兼容重构的协作主分支（如 4.0 北极星原型与基础模块）。各模块从 `dev/4.0` 拉短期分支开发并向 `dev/4.0` 提交 PR（触发 CI 检查）；待大版本功能闭环、升级迁移与文档就绪后，用 **Create a merge commit** 将大版本分支合入 `main`，保留贡献者的原始提交和作者关系，再发布正式版。不要对大版本集成 PR 使用 Squash 或 Rebase。`dev/*` 不触发官网部署，也不直接打正式发版 tag。
- **`feat/*`、`fix/*`、`docs/*`、`chore/*`（短期主题分支）**：按改动归属分别向 `main`、`dev/<version>` 或 `release/<major>.x` 提交 PR，合入后及时清理。

## 版本来源

`Makefile` 里的 `VERSION` 是当前唯一权威发布版本：

```makefile
VERSION := v2.0.0
```

规则：

- Go 二进制、release 文件名、git tag 和 `dist/desktop/<version>/` 使用带 `v` 的版本，例如 `v2.0.1`。
- Tauri、Cargo、Web 和 npm package metadata 使用无 `v` 的 semver，例如 `2.0.1`。
- 不要手动分别改多个 package 文件；用同步脚本统一更新。
- 发版 tag 所在分支（`main` 或 `release/*`）的 `VERSION` 必须等于该 tag；版本 PR 合入发版分支后再打 tag，
  版本文件、release notes 和依赖 pin 都留在该分支上。
- 大版本开发分支（如 `dev/4.0`）上的 `VERSION` 可承载预发布开发版本号（如 `v4.0.0-alpha.1`），
  不要求等于已发布 tag；应用内更新判定只读取 npm 与 GitHub 的已发布正式清单，不受开发分支 `VERSION` 影响。

## 应用内更新判定与本地后缀构建

`/api/version/check` 和 `/api/version/update` 用 `bridge.versionHasUpdate` 比较当前版本与
`latest.json`。规则（issue #692878、#694432）：

- 更新目标必须是**纯数字版本**，且核心号**严格大于**运行版本核心号。带后缀的构建
  （如 `v2.1.8-rc.1`）不作为更新目标；非法格式（无法解析为 semver）直接拒绝。
- 带本地后缀的构建（如 `v2.3.3-hijackfix`）视为该核心版本的**本地变体**：对**同核心版本**
  的官方发布永远不判 `has_update`，也不作为更新目标。严格 semver prerelease 排序会得出
  `2.3.3-hijackfix < 2.3.3`，导致此类构建永久显示「可更新」，一次点击就把二进制回退成
  官方版（8/13 回退事故）。
- 后缀构建升级到官方渠道是发布决策：把修复合入主干并发布更高的核心版本
  （如 `v2.3.4`），而不是走应用内更新。
- `latest.json` 只发布无后缀的正式版本；发布 prerelease 到 latest 渠道会被目标校验
  直接拒绝，不会成为任何实例的更新目标。

## 更新结果可见化（issue #694432）

`/api/version/update` 在替换二进制后、spawn 继任进程前，会在数据目录写入
`update-pending.json`（期望版本 + 请求时间）。该 marker 跨进程交接存活：

- 新进程健康启动且核心版本 ≥ 期望版本时，`/api/status` 首次调用即确认并清除 marker。
- 继任进程放弃或始终未健康起来时，继续服务的进程会在 `/api/status` 的
  `pending_update` 字段中暴露未确认状态；超过确认宽限（默认 60s）后置
  `unconfirmed: true`。自 SVIP-1 起，继任发现健康在位者时先进程内等待接管
  （上限 `runtime.handoff_wait`），在位者一直健康才按退出码 3 放弃
  （见 `architecture-heavy-daemon.md` 2026-08-28 节）；放弃变慢不改变对账结果。
- WebUI 依据该状态提示「更新未生效，请重试」：更新等待流程中超时或命中
  `unconfirmed` 都明确报错，服务信息卡片对未确认更新展示常显警告横幅。
  禁止静默假装更新成功。

## 已知局限（issue #692878）

- issue 附带发现（sub_dc3e56d1 身份错配、更新接口无鉴权、hijackfix 三修进官方）
  按群结论不在本 MR 范围。

## 修改版本号

发布前先同步版本：

```bash
scripts/sync-version.sh v2.0.1
make check-version
```

`scripts/sync-version.sh` 会更新：

- `Makefile`
- `desktop/src-tauri/tauri.conf.json`
- `desktop/package.json`
- `desktop/src-tauri/Cargo.toml`
- `desktop/src-tauri/Cargo.lock`
- `web/package.json`
- `npm/package.json`

`make check-version` 会校验这些文件是否和 `Makefile VERSION` 一致。`make release` 和
`make release-all` 已经依赖这个检查，版本不一致时会直接失败。

## 编写 Release Notes

每次发布都必须先创建对应的人工发布说明：

```text
docs/releases/v2.0.1.md
```

Release Notes 面向用户说明主要功能和重要修复，应根据实际改动整理，不要直接复制 Git commit
列表。保持简短、具体，优先写用户能感知的变化；内部重构和测试提交通常不需要逐条列出。

`scripts/build-public-pages.sh` 会读取与 tag 同名的 Markdown。当前版本缺少发布说明时，流水线
会直接失败，不用 Git commit 消息自动生成。

## 发布前检查

常规 cc-stand 发布至少跑：

```bash
make check-version
make test-boundary-ci
make test-unit-ci
npm --prefix npm test
node --test scripts/publish-npm-release.test.mjs
(cd web && pnpm install --frozen-lockfile && pnpm build && pnpm demo:build && pnpm test)
```

如果要做完整发布门禁：

```bash
make test-release
make release-all
```

如果改到桌面 sidecar、resources 或打包配置，再跑对应桌面构建：

```bash
make desktop-package-mac
```

Windows NSIS/MSI 必须在 Windows host 或 Windows CI runner 上运行：

```bash
make desktop-package-win-x64
```

## 首次配置 npm 可信发布

1. 在 GitHub 仓库的 Settings → Environments 创建 `npm`，将部署来源限定为标签 `v*`，不要添加同名分支规则。
2. 由有发布权限的维护者打开 [cc-stand](https://www.npmjs.com/package/cc-stand) 的 Settings → Trusted publishing，选择 GitHub Actions。组织填 `alibaba`，仓库填 `cc-stand`，工作流文件填 `release.yml`，环境填 `npm`。仅勾选 `npm publish`。
3. 按 [npm 可信发布说明](https://docs.npmjs.com/trusted-publishers/)，新绑定须在两天内首次发布成功。过期后删除失效配置并重新绑定。预演和跳过已发布版本都不能完成首次验证。

发布任务使用 GitHub 托管的 Linux runner 和短期 OIDC 身份。无需在 GitHub Secrets 中保存 npm Token。

## 打 tag

在版本 PR 中一并提交版本文件、依赖更新和 `docs/releases/<tag>.md`。合并后，确认发版分支上准备打 tag 的提交通过了 [CI](./testing.md#github-actions)，并核对版本和发布说明。以下命令从该提交读取版本，推送 tag 会触发正式发布；从维护分支发补丁版时，将 `branch` 改为对应分支。

```bash
branch=main
git fetch origin "$branch" --tags
commit=$(git rev-parse "origin/$branch")
tag=$(git show "$commit":Makefile | awk '$1 == "VERSION" {print $3; exit}')
git log -1 --oneline "$commit"
git show "$commit:docs/releases/$tag.md"
```

确认提交和说明无误后再执行：

```bash
git tag -a "$tag" "$commit" -m "$tag"
git push origin "refs/tags/$tag"
```

如果构建失败且版本还未发布，可在 Actions 的 Release 页面重跑原任务。手动触发时，执行工作流的提交必须与 tag 指向的提交一致。例如，用 `gh workflow run release.yml --ref "$tag" -f tag="$tag"` 选择同一 tag。若需要修改已发布的代码，请发补丁版本，保留原 tag 和文件。

## GitHub Release、官网和 npm

1. [Release](../.github/workflows/release.yml) 先检查 tag、各组件版本和发布说明，记录提交 ID。随后并行构建 Linux、macOS、Windows 的 amd64 和 arm64 二进制。
2. 打包任务生成一次 npm 启动器，检查六个平台的归档内容、启动器版本、文件大小和 SHA-256。发布任务确认 tag 仍指向同一提交，再将七个压缩包、`checksums.txt` 和 `latest.json` 上传到 GitHub Release。
3. 仅 `alibaba/cc-stand` 的正式版 `vX.Y.Z` 进入 `publish-npm`。任务从 GitHub Release 下载启动器，与打包任务记录的 SHA-256 核对后，将同一文件发布到公共 npm。预发布版本跳过此步骤。
4. Release 工作流成功后，[Pages](../.github/workflows/pages.yml) 从官网来源分支构建官网、文档和演示，复用已发布稳定版的文件与清单。官网来源分支由仓库变量 `PAGES_SOURCE_BRANCH` 指定，未设置时为默认分支。大版本开发与过渡期间，将其设为当前维护分支（如 `release/3.x`），官网就只展示已发布版本的内容；来源分支上相关路径的推送也会触发官网构建。新的大版本合入 `main` 并发布后，删除该变量或改回 `main`。可对照[官网清单](https://alibaba.github.io/cc-stand/latest.json)与 [GitHub Release](https://github.com/alibaba/cc-stand/releases/latest) 检查版本、提交和下载摘要。
   - GitHub 限制读取 Star 用户列表时，Pages 丢弃不完整的每日统计并输出警告，官网仍显示 Star 总数和趋势链接。无需增加令牌权限。读取发布信息、贡献者或校验发布包失败仍会中止构建。

### 官网搜索收录

Pages 从 `site/` 原样复制 Google Search Console 验证文件。请保留此文件，避免中断站点所有权验证。
Google 和 Bing 使用同一份 [sitemap.xml](https://alibaba.github.io/cc-stand/sitemap.xml)，其中包含首页、文档、演示和已生成的发布页。

在 [文档清单](../web/scripts/docs-pages.json) 登记每篇 [Markdown 指南](user-guide/README.md) 的路径、栏目、短标题和摘要。
Pages 用 `pnpm demo:build` 生成在线阅读器和交互演示，`node web/scripts/render-docs.mjs build/release-pages/docs.html --pages` 生成
`docs/` 目录和每篇指南的静态正文。两者合并发布，文章地址为 `docs/<slug>/`，原有 `docs.html#slug--标题` 书签仍能定位到对应章节。
新增或删除清单条目会同步更新站点地图，并在部署后通知 IndexNow。保留已发布的 slug，避免外部链接失效。
不加 `--pages` 时单独生成离线文件，保留标有 `legacy` 的章节和锚点。

仓库的 Actions secret `CC_STAND_INDEXNOW_KEY` 仅用于 IndexNow。首次部署时，Pages 将验证文件放在
`/cc-stand/` 下，并在部署成功后提交站点地图中的页面。后续构建对比 `page-digests.json`，只通知有变化的页面。
没有配置密钥时仍会生成站点地图。通知失败时，检查 Pages 工作流中的 `indexnow` 任务，单独重跑失败任务即可。
HTTP 202 表示密钥待验证，HTTP 200 表示已收到通知。实际收录情况可在 Bing Webmaster Tools 中查看。

### 验证和重试

若 GitHub Release 已创建而 `publish-npm` 失败，先检查 npm 绑定、GitHub 环境和注册表可用性，再在原运行中选择 **Re-run failed jobs**。保留已有 Release 和 tag。不要重跑已成功的创建 Release 步骤。

同版本已存在时，只有 npm 的 `dist.integrity` 与安装包的 SHA-512 一致才会跳过。出现摘要冲突要先核对来源。注册表查询异常或版本可能回退时，任务停止。发布后最多轮询 19 次核对摘要，期间不会重复上传。

在空目录中核对正式版，使用上文的 `tag` 变量。首版 `v3.1.0` 的启动器摘要仅记录在 `latest.json`，该版本已发布，无需重发。

```bash
version=${tag#v}
gh release download "$tag" --repo alibaba/cc-stand --dir "$tag" &&
  (cd "$tag" && shasum -a 256 -c checksums.txt)
expected=$(npm view "cc-stand@$version" dist.integrity --registry=https://registry.npmjs.org/)
actual="sha512-$(openssl dgst -sha512 -binary "./$tag/cc-stand-$version.tgz" | openssl base64 -A)"
test "$expected" = "$actual" &&
  CC_STAND_SKIP_BOOTSTRAP=1 npx --registry=https://registry.npmjs.org/ --yes "cc-stand@$version" --version
```

[GitHub Packages](https://github.com/alibaba/cc-stand/pkgs/npm/cc-stand) 使用独立包名 `@alibaba/cc-stand` 和 `https://npm.pkg.github.com`。更新该渠道时，单独核对包名、注册表和版本。公共 npm 的发布命令不会同步更新它。

## 构建 CLI/server release

内嵌 DWS 使用 `internal/bundledws/pinned.json` 固定版本与 SHA256，从 DWS 官方 GitHub Release 下载。v3.0.0 将返回 404 的 Gitee 镜像地址切换为官方源，版本与校验值不变；下载或校验失败时停止构建。

单平台：

```bash
make release TARGET=linux/amd64
```

全平台：

```bash
make release-all
```

产物在 `dist/`，命名格式：

```text
cc-stand-v2.0.1-linux-amd64
cc-stand-v2.0.1-darwin-arm64.tar.gz
cc-stand-v2.0.1-windows-amd64.zip
checksums.txt
```

`make release-all` 会先构建 `web/dist`，再把 Web 控制台嵌进 Go 二进制。
普通用户入口是 `npx cc-stand`。npm wrapper
会下载/复用这些 tar/zip 裸二进制，并自举 DWS CLI。Claude Code 等 agent CLI 由用户
预先安装，cc-stand 只在运行对应 agent 时调用已有 CLI。裸二进制主要供 npm 包缓存、
CI 和手动部署使用。
直接运行二进制时，无参数会启动本地 WebUI 和 daemon；后台部署仍可显式使用
`cc-stand server`。

tag 触发的自动发布见 [`.github/workflows/release.yml`](../.github/workflows/release.yml)。

## 构建桌面 release

macOS：

```bash
make desktop-package-mac-arm64
make desktop-package-mac-x64
make desktop-package-mac-universal
```

Windows：

```bash
make desktop-package-win-x64
```

桌面归档目录：

```text
dist/desktop/v2.0.1/
```

目录内包含：

- DMG、NSIS 或 MSI 安装包
- `latest.json` 草稿
- `checksums.txt`

当前 `latest.json` 由 `make desktop-dist` 生成，`downloads` 默认是空对象。正式发布前需要把实际下载 URL 补进去（公开发布用 GitHub Releases 资产地址）。

示例：

```json
{
  "version": "v2.0.1",
  "notes": "cc-stand Desktop v2.0.1",
  "pub_date": "2026-06-25T10:00:00Z",
  "downloads": {
    "darwin-aarch64": "https://github.com/alibaba/cc-stand/releases/download/v2.0.1/cc-stand_2.0.1_aarch64.dmg",
    "darwin-x64": "https://github.com/alibaba/cc-stand/releases/download/v2.0.1/cc-stand_2.0.1_x64.dmg",
    "windows-x64": "https://github.com/alibaba/cc-stand/releases/download/v2.0.1/cc-stand_2.0.1_x64-setup.exe"
  }
}
```

桌面 App 目前只检查更新并打开下载链接，不做静默自动安装。

## 回滚与补丁版本

已经发布的 tag 不复用。需要修复时发新版本：

- `v2.0.1-beta.1` 有问题，修复后发 `v2.0.1-beta.2`
- 稳定版 `v2.0.1` 有问题，修复后发 `v2.0.2`

launchd 用户更新：

```bash
git pull
make restart
```

设置页在 `source-launchd` 归属下只展示这条更新路径，不会调用二进制自替换接口。`make build` /
`make restart` 同步生成 Web resource marker；二进制和外部 Web 的 version/commit 必须一致。

桌面用户更新：下载新安装包覆盖安装；数据目录不放在安装目录内，升级不会覆盖用户配置和状态。
