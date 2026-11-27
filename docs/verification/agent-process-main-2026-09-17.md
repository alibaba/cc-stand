# Agent 生命周期：合并 main 后复验（2026-09-17）

开发分支合入 main `3c327f2fa`，生产代码基线为 `81c9515ea`；后续仅更新文档与子进程测试断言。
采用 agent/runtime 与主干 turnEventWriter，不恢复旧 core 或 WorkspaceAgentOptions。

## 验证结果

- L1：产品边界、进程集成（6.50 秒）、全部产品包 vet、定向 runtime/Codex/bridge/CLI race 通过。
- 完整产品单测除 CLI 编译外全部通过（bridge 536.13 秒）；同时执行 make build 替换了 embedded Web
  文件，导致 CLI 编译缺资源。构建结束后独立补跑完整 CLI 包通过（5.78 秒）。这不是单次全绿记录。
- make build 通过，包含匹配的 Web 静态资源。
- L2：真实 Codex/Qoder 各两轮恢复回放全部通过（4/4）；Codex 57.19 秒、Qoder 18.75 秒是
  两轮测试总耗时，不是冷/热启动性能对比。随机口令、恢复 ID 连续性、逐轮释放均有自动断言；
  合成输入，模型工具调用和 DWS 写入均为 0。原始记录见 agent-process-release-main-2026-09-17.json。
- 合并时曾遇到已删除 WorkspaceAgentOptions 引用及 synthetic turn 缺 inbox 行的测试失败，
  分别移除过时测试、补充合法 inbox fixture 后重跑通过。

## Linux 容器测试修正

首轮远端 CI 73060300 报告 9 个失败项（含父测试汇总），均为新增进程退出断言。
本地 Linux arm64 / Go 1.25 容器复现：以测试进程作为不回收孤儿的 PID 1 时，旧 ESRCH
断言失败；ps 明确显示 guardian、provider、sleep 均为 Z 状态。它们已退出，不能继续执行。
修正为仅接受不存在的 PID 或 /proc 明确的 Z 状态，读取/解析失败不能通过；不修改生产清理逻辑。
同一无 reaper 容器下，四种 owner/身份回收情形与三种 Codex 退出情形全部通过；macOS 对应
race 复验通过。Linux CI 的最终结论以 CR 所绑定的新流水线为准，不以本地容器结果替代。

L3 不适用：未改变发送/审批权限，未执行真实 DWS 写入。Windows 仅有编译验证，未做真实进程测试。

## 覆盖率补测

流水线 73070219 的增量行覆盖为 200/319（62.70%），低于 70% 门槛。
新增登记原子替换、0600 权限、冲突保留/临时文件清理、非法 registry、额外 FD、启动失败、
lease 关闭和 Codex 清理错误诊断测试。抽出登记落盘函数，生产语义不变；同时修复新测试发现的
macOS 已死亡 PID 查询 EIO 问题，仅在独立 kill(pid,0) 返回 ESRCH 时归一化为不存在。
并行测试还发现测试辅助进程 PID 标记的短暂空文件窗口，改为原子发布，runtime race 连续三轮通过。

流水线 73084461 覆盖率报告已达 229/319（71.79%），增量分支 125/184（67.93%）；但该轮
新增诊断断言错误地把 Snapshot 的最后一项当作新记录，读到了前一项 PID=0 的超时记录，
不能视为 CI 通过。初步排查曾怀疑 Wait 后 PID 失效，随后完整包回归否定了该归因。测试
现按 newest-first 契约核对新记录，使用存活的受控进程并在结束后显式清理；最终状态以
修正后的 CR 绑定流水线为准。
没有降低阈值或增加覆盖排除。生命周期集成再次通过，Codex/ACP 全包 race 通过。
