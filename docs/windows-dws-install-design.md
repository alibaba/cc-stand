# Windows DWS 内嵌安装设计

状态：2026-11-01 实现。关联问题：群 3 消息 84–87（Windows 一键安装报
`ConversionSupportedOnlyToCoreTypes`，`config.yaml` 权限另案）。

## 背景

Windows 发布产物此前不含内嵌 DWS（`internal/bundledws/embed_unsupported.go`），
WebUI「一键安装」只能在新 PowerShell 窗口里执行：

```powershell
Invoke-RestMethod .../scripts/install.ps1 | Invoke-Expression
```

这条路径有两个问题：

1. 官方 `install.ps1` 顶层使用 `[pscustomobject]` 字面量，在
   ConstrainedLanguage（企业 AppLocker/WDAC 常见）下直接失败；
2. 后端只负责打开窗口，拿不到退出码/输出，也无法在完成后复检，UI 会误报成功。

方案收敛为：**Windows 发布产物内嵌官方 DWS，安装时直接从内嵌 payload 落盘**；
不执行 PowerShell、不做在线下载，安装状态与最终版本/路径回传 WebUI。

## 目标与非目标

**目标**

- Windows 上点击「一键安装」→ 从构建内嵌 payload 写 `dws.exe` → 校验
  SHA256/版本 → 原子替换 → 返回实际版本/路径。
- 安装过程可观测：`installing` / `success` / `failed`，前端展示最终结果并自动复检。
- 失败不破坏已有可用版本；错误分类可操作（未内嵌、校验失败、版本过低、执行策略、占用）。
- 不依赖 PowerShell 脚本；不修改执行策略/注册表；不绕过 AppLocker/WDAC/EDR。

**非目标（本轮不做）**

- 在线下载 DWS zip：会增加一套下载/解压/镜像逻辑，收益低于内嵌；不实现。
- 登录授权流程重写：只修“新安装后裸 `dws` 找不到/环境变量缺失”的必要问题，
  不自动登录、不退出真实账号。
- `config.yaml` DACL：私有 ACL 不变量保持不变；权限问题另行采证，不默认放宽。
- 通用安装器重写：复用现有 `bundledws` 的 pin/embed 与 `dingtalkdws` 的版本校验。
- DWS agent skills 安装：本轮只落盘 `dws.exe`；cc-stand 不读取官方 skill 包，若用户
  另有 DWS skill 需求，沿用官方安装器自行安装。

## 内嵌资产

`internal/bundledws/pinned.json` 在原有 linux/amd64、darwin/arm64 之外增加：

- `windows_amd64`：官方 `dws-windows-amd64.zip`，archive SHA256
  `b8c50d9111115eafdb466978f1dd8f9421bcc2d5fac848023108353dc5a236cb`，二进制
  SHA256 `fc9ef0000ab48be1b30849e272e32bfdc724fefcb5d1628a76dbc5ade1e790f3`，
  zip 10,762,889 B；
- `windows_arm64`：官方 `dws-windows-arm64.zip`，archive SHA256
  `e1303ded8a863be9affc41c89ac1a889a14374888702b749c8d0507ad6abd202`，二进制
  SHA256 `c035a81953e8a143ac30d6a2feb0fa3ea682be97435665bd90fbc548f41df609`，
  zip 9,761,803 B。

`scripts/fetch-bundled-dws.sh` 按平台下载并解出裸二进制：Windows zip 取根目录
`dws.exe`，落盘到 `internal/bundledws/assets/windows_<arch>/dws.exe`（gitignore，
不入库），构建时由 `embed_windows_amd64.go` / `embed_windows_arm64.go` 嵌入。
`-tags ccstand_bundled_dws` 的发布构建覆盖四个平台；默认构建仍无 payload。
2026-11-01 实测：v1.0.58 的 Windows zip 在 Gitee 镜像可用，fetch 脚本已成功解出
amd64/arm64 `dws.exe` 并通过 SHA256 校验。

## 安装流程

```text
POST /api/dws/install (Windows)
  → 状态置 installing，返回当前状态
  → 后台 goroutine（5 分钟预算）
      → 解析目标路径（配置的 dws_bin，默认 ~/.local/bin/dws.exe）
      → 已有版本 ≥ 1.0.55？→ success(skip)，不落盘
      → 取内嵌 payload；为空 → failed（该构建未覆盖 Windows）
      → 校验 payload SHA256 == pinned binary_sha256
      → 写同目录临时 .exe（0755），执行 `dws.exe version --format json`
      → 版本 ≥ 1.0.55？失败则删除临时文件、保留旧版本
      → 原子替换：旧文件改名为唯一备份，新文件 rename 到位；失败恢复备份
      → 状态置 success（version/path/source）或 failed（error）
GET /api/dws/install
  → 返回同一状态，供前端轮询
```

非 Windows 保持原行为：打开终端执行现有安装命令，返回 `opened`。

npm/npx 在 Windows 仍不自动安装 DWS（`npm/run.js` 的既有分支）；首次打开 WebUI 点
「一键安装」即可从已下载的 cc-stand.exe 内嵌 payload 落盘，不需要额外网络请求。

## 不变量

1. **单写者**：同一 server 同时只允许一个安装任务；安装中重复 POST 返回当前状态。
2. **旧版本可用性**：任何失败都不得删除/破坏旧 `dws.exe`；新文件通过 SHA/版本校验后
   才替换，替换失败回滚备份。
3. **完整性**：内嵌 payload 的 SHA256 必须等于 `pinned.json` 的 `binary_sha256`。
4. **策略合规**：不执行 PowerShell 脚本，不改执行策略/注册表；新二进制被
   AppLocker/WDAC/EDR 阻止时按失败返回并提示 IT 许可渠道。
5. **无副作用**：安装只写目标 bin 目录及临时/备份文件；不动 `config.yaml`、DACL、
   DWS 登录态。
6. **结果可操作**：状态包含 `status/version/path/source/error`；成功后可被
   `/api/dws/status` 复检。

## 失败模式与处置

| 失败 | 处置 |
| --- | --- |
| 构建未内嵌 Windows DWS | `failed`，提示使用 Windows 发布产物；不下载、不改策略 |
| payload SHA256 不符 | `failed`，保留旧版本；提示安装包损坏/构建异常 |
| 新 exe 无法执行（AppLocker/WDAC/EDR/杀软） | `failed`，保留旧版本；提示联系 IT 许可/签名分发，不尝试绕过 |
| 版本低于 1.0.55 | `failed`，删除临时文件，保留旧版本 |
| 目标被占用/无法改名 | `failed`，旧版本原样保留；提示关闭占用进程后重试 |
| 磁盘空间不足 | `failed`，保留旧版本；提示清理空间 |

## 登录路径的最小修复

Windows 没有 unix wrapper，`LoginCommand` 的裸 `dws` 依赖 PATH，且缺少
`DWS_CHANNEL`/`DINGTALK_DWS_AGENTCODE`。安装成功后，登录入口改为：

- 使用解析后的绝对 `dws.exe` 路径；
- 在新 PowerShell 中显式设置上述两个环境变量后再执行 `auth login`；
- 不改变登录/授权语义，不自动登录、不退出账号。

## 体积取舍（已拍板）

同一基线（origin/main `64dc0c8`，v2.6.8，`-tags ccstand_bundled_dws`，
`-ldflags "-s -w"`，同一 webdist）实测：

- windows/amd64：exe 22,710,272 → 52,441,600 B；发布 zip 9,114,416 → 19,614,441 B
  （+10,500,025 B，约 +10.01 MiB）；
- windows/arm64：exe 20,747,264 → 48,387,584 B；发布 zip 8,221,037 → 17,666,834 B
  （+9,445,797 B，约 +9.01 MiB）。

现网 v2.6.8 release zip 为 amd64 8,511,787 B、arm64 7,712,878 B；内嵌后约增加
10.50/9.45 MB 下载量，已确认可接受。内嵌省去在线下载器与首次安装网络依赖。

## 验证边界

- 单元测试覆盖：内嵌 payload 落盘、SHA 不符、版本过低、未内嵌、已有版本跳过、
  替换失败回滚、真实官方 dws.exe 与 pinned SHA 一致。
- `GOOS=windows GOARCH=amd64/arm64` 交叉编译与相关 Go 测试。
- 真实 Windows 目标机（含 ConstrainedLanguage/AppLocker）验收待补；macOS 交叉
  编译不能替代 Windows 实测。
- 内嵌 PE 可能触发杀毒/EDR 的“嵌入可执行文件”启发式；需在目标机验证落盘与执行，
  被阻止时按策略拒绝处理，不做绕过。
