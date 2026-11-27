# cc-stand 版本与发布流程

本文档记录 cc-stand 的版本号来源、打 tag、构建 release 产物和发布桌面更新清单的流程。

## 版本来源

`Makefile` 里的 `VERSION` 是当前唯一权威发布版本：

```makefile
VERSION := v2.0.0
```

规则：

- Go 二进制、release 文件名、git tag 和 `dist/desktop/<version>/` 使用带 `v` 的版本，例如 `v2.0.1`。
- Tauri、Cargo、Web 和 npm package metadata 使用无 `v` 的 semver，例如 `2.0.1`。
- 不要手动分别改多个 package 文件；用同步脚本统一更新。
- `main` 上的 `VERSION` 必须等于最新已发布 tag。发版提交只留在 release 分支不写回 `main`，
  会让 `main` 长期显示旧版本，也会丢掉该版本的 release notes 和依赖 pin。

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

`scripts/build-release-pages.sh` 会读取与 tag 同名的 Markdown。当前版本缺少发布说明时，流水线
会直接失败，不再用 Git commit 消息自动生成。早于这项规则的历史版本仍兼容原有 commit 列表。

## 发布前检查

常规 cc-stand 发布至少跑：

```bash
make check-version
make test-boundary-ci
make test-unit-ci
cd web && npm run build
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

## 打 tag

推荐顺序是先提交版本同步和变更，再打 annotated tag：

```bash
git status --short
git add Makefile README.md docs/release-versioning.md scripts/sync-version.sh scripts/check-version.sh \
  desktop/src-tauri/tauri.conf.json desktop/package.json desktop/src-tauri/Cargo.toml desktop/src-tauri/Cargo.lock \
  web/package.json npm/package.json
git commit -m "chore: release v2.0.1"
git tag -a v2.0.1 -m "v2.0.1"
```

推送分两步，先推分支，再推 tag：

```bash
git push origin HEAD
git push origin v2.0.1
```

如果 tag 打错，不要直接覆盖远端 tag。先确认没有人依赖该 tag，再删除并重打：

```bash
git tag -d v2.0.1
git push origin :refs/tags/v2.0.1
git tag -a v2.0.1 -m "v2.0.1"
git push origin v2.0.1
```

## 发版提交写回 main

tag 推上去之后，同一个发版提交必须写回 `main`，这一步是发版流程的一部分，不是可选收尾。
需要写回的内容至少包括：

- `Makefile` 和各 package 文件里同步过的版本号
- `docs/releases/<tag>.md`
- 本次发版一起改动的依赖 pin（例如 `internal/bundledws/pinned.json`）

如果 release 分支就是从 `main` 切出来的，直接把它合回 `main`；如果 release 分支上还有不打算进
`main` 的内容，就单独提一个只带上述改动的 CR。

校验方式：

```bash
git fetch origin main --tags
git show origin/main:Makefile | grep '^VERSION'
git describe --tags --abbrev=0 origin/main
```

两者版本不一致，说明上一次发版没有写回，先补上再发下一个版本。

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
普通用户入口是 `npx --registry=https://registry.anpm.alibaba-inc.com @ali/cc-stand`；
已全局配置 Ali NPM registry 的用户也可以运行 `npx @ali/cc-stand`。npm wrapper
会下载/复用这些 tar/zip 裸二进制，并自举 DWS CLI。Claude Code 等 agent CLI 由用户
预先安装，cc-stand 只在运行对应 agent 时调用已有 CLI。裸二进制主要供 npm 包缓存、
CI 和手动部署使用。
直接运行二进制时，无参数会启动本地 WebUI 和 daemon；后台部署仍可显式使用
`cc-stand server`。

tag 触发的自动发布到 Aone Pages 方案见
[`docs/tag-release-pages-ci.md`](./tag-release-pages-ci.md)。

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

当前 `latest.json` 由 `make desktop-dist` 生成，`downloads` 默认是空对象。正式发布到内网更新源前，需要把实际下载 URL 补进去。

示例：

```json
{
  "version": "v2.0.1",
  "notes": "cc-stand Desktop v2.0.1",
  "pub_date": "2026-06-25T10:00:00Z",
  "downloads": {
    "darwin-aarch64": "https://cc-stand-updates.xxx.alibaba-inc.com/releases/v2.0.1/cc-stand_2.0.1_aarch64.dmg",
    "darwin-x64": "https://cc-stand-updates.xxx.alibaba-inc.com/releases/v2.0.1/cc-stand_2.0.1_x64.dmg",
    "windows-x64": "https://cc-stand-updates.xxx.alibaba-inc.com/releases/v2.0.1/cc-stand_2.0.1_x64-setup.exe"
  }
}
```

桌面 App 目前只检查更新并打开下载链接，不做静默自动安装。

## 推荐完整流程

```bash
scripts/sync-version.sh v2.0.1
make check-version

${EDITOR:-vi} docs/releases/v2.0.1.md

make test-boundary-ci
make test-unit-ci
cd web && npm run build && cd ..

make release-all
make desktop-package-mac

git status --short
git add .gitignore Makefile README.md docs/release-versioning.md docs/releases/v2.0.1.md \
  scripts/sync-version.sh scripts/check-version.sh \
  desktop/src-tauri/tauri.conf.json desktop/package.json desktop/src-tauri/Cargo.toml desktop/src-tauri/Cargo.lock \
  web/package.json npm/package.json
git commit -m "chore: release v2.0.1"
git tag -a v2.0.1 -m "v2.0.1"
git push origin HEAD
git push origin v2.0.1

git fetch origin main --tags
git show origin/main:Makefile | grep '^VERSION'
```

如果工作区里还有本次 release 需要包含的功能修复文件，也在 commit 前显式加入。不要用 `git add .` 收进无关改动。

最后一步的校验必须看到 `main` 上的 `VERSION` 已经是刚发布的版本；还是旧版本就按
[发版提交写回 main](#发版提交写回-main) 把发版提交合回去。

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
