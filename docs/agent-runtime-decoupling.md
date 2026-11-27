# 最小 Agent Runtime 与模块身份迁移

状态：实现完成。基线为 `e4a75ea85`（2026-09-15 主干）。

## 背景与范围

前三阶段删除了旧产品入口和平台，但 `core` 仍携带通用 Engine、Platform、cron/relay、
管理接口、更新器和远端预设逻辑。cc-stand 只使用其中的 Agent 契约与少量进程、事件、
附件工具，却同时承担整包的编译和测试成本。

本次完成剩余两个阶段：抽取实际使用的运行时，再迁移 Go module identity。用户明确要求
一次完成彻底解耦，因此不沿用旧计划中“间隔一个发布周期”的排期；两步仍分别验证。
Go module 使用本地工程名 `cc-stand`，内部 imports 使用 `cc-stand/...`。用户已明确后续迁往
GitHub，但 owner 与仓库名尚未确定；本地模块名不绑定当前 Git remote，也不要求随仓库改名。
边界脚本从 `go.mod` 读取名称，只约束包依赖方向与旧 cc-connect 依赖禁用，不绑定托管域名。

当前二进制、npm 包和桌面 App 的构建与分发可继续使用本地模块名，仓库内编译注册的插件
也沿用该命名空间。它不是可供其他工程直接远程下载的公共 Go 模块；提供公共 Go SDK、
独立 Go 插件接口或远程 `go install ...@version` 前，必须确定可下载的正式模块路径，
统一修改 `go.mod` 和内部 imports，并验证 Go 模块的版本与发布规则。发布地址、npm 仓库
元数据和更新清单地址独立维护，不从模块名推导。

## Interface 与所有权

新的 `agent/runtime` 包声明为 `agentruntime`，避免与 Go 标准库 `runtime` 混淆。
它仅承载被八个生产 Adapter、bridge 和命令入口实际使用的 Interface：

- Agent 注册、创建、会话列表以及显式外部会话续接资格；
- AgentSession 的发送、事件、权限、终止，以及 opt-in 的中断、steer、压缩和轮换；
- 上下文用量、模型选项、provider 配置和仍被 Adapter 使用的 provider 代理；
- 子进程环境合并、受限身份启动、参数脱敏与失联进程登记；
- 原子文件写入、受 workspace 约束的附件落盘和事件噪声判断。

```text
cmd/cc-stand -> bridge -> agent/runtime <- agent/{八个 Adapter,acpsession}
                     -> dingconfig
                     -> platform <- platform/dingtalkdws
```

运行时不持有订阅、Inbox、Round、Action Plan、发送策略、daemon 或配置持久化。
不引入兼容 `core` 包、不保留旧 Engine/Platform 注册入口，也不将旧代码移入归档源码目录。
需要的实现保留其行为和许可证来源；删除的实现可从 Git 历史恢复。

## 提取方法与不变量

先从仓库外部调用点取得实际引用的 `core` 符号，再按 Go 类型信息计算声明依赖。
同时检查 Linux、macOS、Windows，避免遗漏 build tag 选择的实现。保留所选类型的方法和
实现依赖，人工核对清单，不以同名字段、注释或字符串判断可达性。

- 保持事件字段、JSON 字段、权限判定、取消顺序、会话 ID、prompt contract 原值。
- 机械抽取保留默认 Agent/模型与 prompt contract；平台能力变化进入 prompt 和 session fingerprint。
- `bridge` 继续独占消息发送与审批；Execution 不新增直接发送能力。
- 不改变 DWS 身份、profile、认证或用户数据路径。
- 旧 workspace staging 目录继续只在 fork 时排除，防止历史附件被复制；不创建或迁移它。
- 仍保留的来源声明和上游 issue 注释必须可追溯，不能把派生实现宣称为全新原创。

## 门禁与失败模式

更新精确包清单，禁止 `core/` 及旧产品目录重新出现；禁止旧 module import、旧运行时
下载 URL、旧工具协议和产品品牌。来源文档、历史验证记录与只读 staging 排除单独列明。
运行时必须保持依赖向下，不能 import bridge、dingconfig 或平台 Adapter。

误删仍需声明会表现为编译/测试失败，按调用清单恢复最小声明及原测试；不恢复整个旧包。
接口或事件行为偏差由既有 Adapter、bridge 契约与并发测试检出。模块名迁移必须同时覆盖
构建脚本、测试包清单和生成资源。不能用降低测试/覆盖率门槛掩盖迁移遗漏。

模块和运行时可逆序恢复。平台扩展另增 `platform_self_info` KV；旧版本不能处理新增平台配置与身份。

## 验证计划

运行时抽取本身按 L1；本次同时改变平台路由和模型工具目录，整体按 L2。真实外部投递仍须 L3 验收。

- 基线：旧 core、七个 Agent、共享 ACP 单测已通过。
- 抽取后：保留运行时能力的原有测试，移除仅属于已删除产品的测试，补最小注册契约测试。
- 最终：边界、完整单测、进程集成、race、vet、Web 构建、npm 测试与跨平台构建。
- Server/Web 打包与桌面 sidecar 资源通过项目构建入口验证。
- 编译依赖与最终产物核对旧 module、旧产品实现和旧发布地址的残留。

实际结果与首次失败另行记录，不能以局部重跑代替整批通过。
本地模块名切换的验证见 [2026-09-16 模块更名验证](verification/local-module-2026-09-16.md)。

## 平台重构

DWS 原生命令、版本、安装与认证解析已移入 `platform/dingtalkdws`；bridge 保留控制面和状态事务，
`internal/bundledws` 提供嵌入产物。新的平台契约和验证见 [插件设计](platform-plugin-design.md)。
