# cc-stand 上游解耦设计与实施记录

当前基线：`e4a75ea85`（2026-09-15）。Phase 1–5 实现完成，验证见 [插件设计](platform-plugin-design.md)。
前三阶段的原始计划和证据保存在 [历史记录](history/cc-connect-decoupling-phases-1-3.md)，延期安排与旧包数不再表示当前状态。

## 阶段结果

| 阶段 | 结果 |
| --- | --- |
| 1：建立边界 | 检查三种操作系统的入口依赖、仓库包与适配器清单 |
| 2：活跃残留 | Claude 使用 bridge prompt；附件与 Codex 客户端改用 cc-stand 身份 |
| 3：旧产品面 | 删除旧入口、TOML、通用 daemon、旧 bot 平台和未选 Agent |
| 4：最小运行时 | 删除整个 `core/`，必要 Agent 契约与工具迁入 `agent/runtime` |
| 5：模块身份 | module 使用本地工程名 `cc-stand`，内部 imports 使用 `cc-stand/...`，不绑定托管域名 |

## 当前边界

```text
cmd/cc-stand -> bridge -> agent/runtime <- agent/*
                     -> dingconfig
                     -> platform <- platform/dingtalkdws
```

当前入口依赖 19 个本地包，仓库编译面共 21 个包。内置七个 Agent 和 DWS。
多平台扩展使用独立有类型注册表；新增适配器要更新入口、配置、文档与门禁清单。
不恢复旧 Engine、Platform 注册、cron/relay、管理 Web、远端 preset、TOML 或第二套发送编排。

最小运行时通过生产引用的类型依赖闭包提取，覆盖 Linux/macOS/Windows build tag。
它保留 Agent/Session、事件、provider、进程/环境、脱敏、取消/泄漏登记和受限文件写入。
工作树没有旧源码归档或 `core` 转发包；删除内容仍可从 Git 历史恢复。

## 不变量与失败模式

- bridge 独占游标、Seen、归档、会话、审批、发送策略和 Action Plan attempt。
- Claude prompt contract 与 provider session ID 版本封装保持原值；机械改包不改变恢复资格。
- 投递区分拒绝、接受、确认和未知，保留部分待办成功与幂等规则，未知结果不能自动重放。
- DWS 命令、解析、账号规范化、安装/升级、版本与认证诊断位于 `platform/dingtalkdws`。
  bridge 保留 HTTP API、发现调度、修复事务与产品决策；token 仍由官方 DWS 管理。
- 默认 DWS 的 YAML、订阅 ID、历史和身份缓存兼容；其他平台实例使用独立身份命名空间。
- 平台构造失败先于配置保存，旧配置与实例保持有效；新缓存按实例、账号和读取范围隔离。
- 派生代码继续保留 `THIRD_PARTY_NOTICES.md` 与 `UPSTREAM.md`，消除工程依赖不取消版权。
- `.cc-connect/` 仅在 fork 时被只读排除，防止复制历史附件；不创建、迁移或删除它。

## 验证与回滚

机械提取按 L1；平台能力、路由和 prompt 的整体变化按 L2。真实模型回放使用合成消息、
隔离数据和替身平台；真实外部发送属 L3，另行授权验收。局部或本地通过不等于远端 CI 通过。
门禁拒绝旧模块 import、旧入口/core/TOML、逆向依赖与旧产品身份，来源与专用负例按精确路径放行。
未来飞书等 SDK 可以随新适配器、注册及验证进入，不能被历史删除名单永久禁止。

回滚前备份数据；旧版本不能服务新增平台配置，也看不见新增 `platform_self_info` KV。
富媒体 v2 缓存可重新生成，缺少账号归属的旧 standalone 缓存不能回填到新平台。
具体接口见 [运行时设计](agent-runtime-decoupling.md) 与 [插件设计](platform-plugin-design.md)。
