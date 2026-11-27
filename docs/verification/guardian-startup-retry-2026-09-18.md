# Guardian 启动诊断与恢复验证（2026-09-18）

## 范围与基线

基线 `d5116b870`（v2.6.3）。本次修复发生在 ACP initialize 和 session/prompt 之前：
保留必需的进程监管，补齐启动失败诊断，清理确认后对暂时性失败有界重试。
不修改模型输入、工具契约、session ID 恢复或发送权限，风险等级为 L1。
未部署到现有服务，未重放失败 Inbox，未调用真实模型或写入 DWS。

历史报错没有记录超时/退出原因，不能追溯为已证实的启动超时。本次也不宣称复现了
历史事件的具体根因，不调整原 10 秒就绪预算。

## 场景与断言

| 场景 | 必须满足的结果 |
| --- | --- |
| Agent 可执行文件不存在 | 明确 provider_start / ENOENT，清理后退出，零重试，不泄露路径 |
| guardian 未成为进程组 leader | 明确 process_group，provider 不启动 |
| 就绪等待超时 | 明确 ready/timeout，guardian 被回收后才允许恢复 |
| 确认管道关闭、非法或敏感 payload | closed 与 protocol 区分，未知字段不进入错误；清理前不可恢复 |
| 两次 guardian 暂时性失败后成功 | 3 次启动尝试、1 次 initialize；重试期间零 session/new、零 prompt |
| 三次 guardian 失败 | 3/3 终止，无第四次启动 |
| guardian 与 initialize 失败交错 | 合计最多 3 次进程启动，initialize 请求最多 2 次 |
| 权限错误、清理失败、退避中取消 | 不发起下一次启动；取消保留标准 context 错误身份 |
| Runtime 进度 | 显示 2/3、3/3 和实际成功次数；业务 prompt 仅一次，prompt 恢复额度为零 |
| 父进程死亡、重启核查、身份不匹配 | 既有真实子进程回收与不误杀门禁继续通过 |

## 基线对照

在隔离的基线 checkout，用真实 guardian 启动不存在的合成 provider，断言错误包含阶段和
ENOENT。旧版失败：只返回 `owned process: guardian startup failed`；同一测试在修改版
通过。临时测试和基线 checkout 已移除，合成测试源和输出保留于忽略目录。

首次定向测试暴露两处夹具更新：旧错误次数断言需要区分启动预算 1/3；没有成功启动时
ACP 请求记录文件本来就不应存在，按零请求断言处理。修正后定向测试通过。

## 验证结果

- `make test-boundary-ci`：通过。
- 定向 Go 测试（runtime、acpsession、bridge）：通过。
- 最终定向 `go test -race -p 1`：通过，包括父死亡、登记失败、启动分类、取消、重试上限和进度。
- `make test-integration-ci`：通过，9.214 秒；使用独立 server 和 fake DWS。
- `go vet ./agent/runtime ./agent/acpsession ./bridge`：通过。
- Windows/amd64 的 acpsession 测试二进制交叉编译：通过；不表示 Windows 实机运行验证。
- 完整 `make test-unit-ci`：通过，19 个有测试的包及 2 个无测试文件的包；bridge 710.035 秒。
- 文档渲染与搜索测试：7/7 通过。首次缺少隔离工作树的 React 依赖，复用现有本地依赖后通过。

启动前 context 检查的最后一处补充已包含在最终 race、进程集成和 vet 验证中。
新增 ACP 恢复测试明确使用独立临时进程登记目录，调整后的定向 race 通过（2.356 秒）。
L2/L3 不涉及：没有改变模型可见约定，所有场景均使用合成数据和替身协议。

原始本地证据位于 `tmp/guardian-startup-verification/`（Git 忽略）：`baseline.log`、
`diagnosis-fixed.log`、`unit.log`、`race-final.log`、`integration.log`、`boundary.log`、
`vet.log`、`windows-build.log`、`docs.log`、`docs-final.log`、`isolated-guardian-race.log`。

## CR 评审修正：混合故障阶段与进度

在 `1afcce0a5` 上复现：先 guardian 失败、再 initialize 失败时，第二条进度仍是
`process_start`；只修改 producer 阶段会被 bridge 的 initialize 2/2 过滤条件丢弃，最终
还会显示过时的启动成功 2/3。临时覆盖测试确认这两条断言均失败，未触及生产服务。

首次定向 race 因新增测试将 initialize 等待缩短到 300 毫秒，在本机负载下早于替身处理请求
超时；调整为 3 秒测试等待、10 秒故障注入延迟后，相同范围通过。生产超时配置未改变。
修改后的取消及 bridge 进度回归用旧生产代码覆盖重跑，仍按预期失败；修正版通过。

修正只调整 L1 诊断与进度契约：当前错误决定阶段，共享启动上限独立保留；最终失败和
退避取消沿用最近失败阶段。bridge 按已知阶段及合法次数接收进度，不重设重试预算。

回归精确核对双向交错的阶段、原因、次数；包含 initialize 超时、两种最终失败、零等待及
等待中取消。bridge 同时验证 initialize 3/3、最终成功提示、未知阶段/首次尝试/越界次数
过滤，以及零重复 prompt、游标一次推进、业务草稿和 prompt 恢复计数不受影响。

首轮全量单测中既有 `TestInitializeRetryIsOnlyBeforeSessionCreation` 报 initialize 超时，
单独原样重跑也失败；旧生产代码覆盖的一次对照通过，因此不把首轮整批记录成通过。
该夹具只有 200 毫秒响应预算；调整为显式注入第一次 10 秒响应延迟、测试等待 3 秒，
并补强为两次 launch、两次 initialize、零 session/new 和 prompt 的断言。生产预算不变。

| 评审修正检查 | 结果 |
| --- | --- |
| 原生产代码覆盖的新取消/进度回归 | 按预期 FAIL，证明断言能抓到缺陷 |
| 修正版定向 race（ACP、bridge） | PASS，19.931 / 12.088 秒 |
| 修正后的初始化超时夹具 race | PASS，4.975 秒 |
| ACP 整包单测重跑 | PASS，27.684 秒 |
| `make test-boundary-ci` | PASS |
| `make test-integration-ci` | PASS，48.927 秒 |
| `go vet ./agent/runtime ./agent/acpsession ./bridge` | PASS |
| 文档测试 | PASS，7/7 |
| `git diff --check` | PASS |
| 首轮完整 `make test-unit-ci` | FAIL，初始化夹具超时，以及未修改的 `TestScheduledDreamReturnsStatePersistenceFailure` 超时 |

Dream 失败用例的单次结果等待上限为一秒；原样单独连续重跑三次均 PASS（0.04、0.04、
0.07 秒），没有修改 Dream 实现或测试。第二次完整单测在 ACP 包运行期间主动中止，
不计为通过；本轮没有取得最新代码的整批全绿记录，不能用上述单独复测代替。

定向命令：

```sh
scripts/test-cc-stand-isolated.sh go test -race ./agent/acpsession ./bridge \
  -run '^Test(Guardian|ACPStartup|ACPGuardian)' -count=1
scripts/test-cc-stand-isolated.sh go test -race ./agent/acpsession \
  -run '^TestInitializeRetryIsOnlyBeforeSessionCreation$' -count=1 -v
scripts/test-cc-stand-isolated.sh go test ./agent/acpsession
scripts/test-cc-stand-isolated.sh go test ./bridge \
  -run '^TestScheduledDreamReturnsStatePersistenceFailure$' -count=3 -v
```

日志保存在忽略目录 `tmp/acp-review-fix-verification/`；首轮失败、基线对照、重跑和中止记录
分别保留，不覆盖成通过记录。

本次不改变模型约定，未重跑 L2；同一 CR 的 prompt 扩展仍保留此前模型入口 HTTP 502
导致 L2 未通过的限制。没有真实 DWS 写入、生产部署或历史任务重放。
