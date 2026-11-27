# dws-message-trigger

钉钉消息驱动编排 — 监听指定用户/群的钉钉消息，通过 Claude 智能处理，提供 Web 面板管理策略、审批回复、接管对话。

## 架构

```
[钉钉消息] → trigger.py 轮询 (dws CLI)
                  ↓
           检测到新消息 → 写入 pending-messages/
                  ↓
           handler.py (Claude API + shell tool)
                  ↓
           返回决策: reply / notify / ignore
                  ↓
       ┌─── API 模式 ───┐
       ↓                 ↓
  SSE → Web 面板      自动处理
  人工审批/回复/接管
```

**三层架构**：
- **Runtime** — `trigger.py` 轮询钉钉，增量检测新消息
- **Handler** — `handler.py` 调用 Claude API 处理消息，agent 通过 shell tool 直接执行 dws 命令
- **管理面板** — `server.py` (FastAPI) + `web/` (React) 提供可视化管理

**无状态设计**：钉钉即数据库。本地只存配置 + 游标 + 待处理消息队列。

## 核心特性

### 三级 Prompt 分层

| 层级 | 作用 | 覆盖规则 |
|------|------|----------|
| `defaults.prompt` | 全局默认处理指令 | 基础层 |
| `listener.prompt` | 单个监听的专属指令 | 覆盖 defaults |
| `thread.prompt` | 临时接管指令 | 追加到 listener prompt |

### 消息处理

- Agent 返回三种决策：**reply**（生成回复草稿）、**notify**（通知主人决定）、**ignore**（静默忽略）
- Web 面板提供 4 个操作按钮：通过 / 回复 / 忽略 / 接管

### 对话接管 (Thread)

创建临时 thread，agent 在 thread 存活期间自动处理该 listener 的所有消息，支持 `bypass_permission` 跳过审批直接回复。

## 快速开始

### 前置条件

- Python 3.10+
- Node.js 18+
- [dws CLI](https://github.com/anthropics/dws) 已安装并认证（`dws auth status`）
- `ANTHROPIC_API_KEY` 环境变量

### 安装

```bash
# Python 依赖
python3 -m venv .venv
source .venv/bin/activate
pip install -r requirements.txt

# 前端依赖
cd web && npm install && cd ..
```

### 启动

```bash
# 1. 启动后端 (端口 8420)
source .venv/bin/activate
python3 server.py

# 2. 启动前端开发服务器 (另一个终端)
cd web && npm run dev

# 3. 通过面板或命令行启动 daemon
python3 trigger.py start
```

生产模式：构建前端后 server.py 直接托管静态文件。

```bash
cd web && npm run build && cd ..
python3 server.py  # 访问 http://localhost:8420
```

## 项目结构

```
├── server.py           # FastAPI 后端 (API + SSE + 静态文件)
├── config.py           # 配置管理 (三级 prompt、JSON 读写)
├── handler.py          # Claude API handler (Anthropic SDK + shell tool)
├── trigger.py          # 轮询 daemon (dws CLI 增量拉取)
├── requirements.txt    # Python 依赖
├── web/                # React 前端
│   ├── src/
│   │   ├── api.ts          # API 客户端 + SSE 订阅
│   │   ├── types.ts        # TypeScript 类型
│   │   ├── components/     # Layout, Sidebar, MessageFlow, MessageCard, PromptEditor, TakeoverPanel
│   │   └── pages/          # Dashboard, ListenerPage, MessageStream, Settings
│   └── ...
├── specs/
│   └── design.md       # 原始设计文档
├── handler.sh          # 旧 handler (参考)
├── start.sh            # 旧启动脚本 (参考)
└── .env                # ANTHROPIC_API_KEY 等
```

**运行时目录** (`/tmp/dws-message-trigger/`)：

```
├── config.json         # 配置文件
├── trigger.pid         # daemon PID
├── cursor.json         # 去重游标
├── pending-messages/   # 待处理消息队列
├── processed/          # 已处理消息
└── message-log/        # 处理日志 + daemon.log
```

## API

| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/api/config` | 完整配置 |
| PUT | `/api/config/defaults` | 更新全局 prompt |
| GET | `/api/listeners` | 监听列表 |
| POST | `/api/listeners` | 新增监听 |
| PUT | `/api/listeners/{name}` | 更新监听 |
| DELETE | `/api/listeners/{name}` | 删除监听 |
| GET | `/api/listeners/{name}/messages` | 消息列表 (via dws) |
| POST | `/api/actions/approve` | 通过 (发送 agent 草稿) |
| POST | `/api/actions/reply` | 自定义回复 |
| POST | `/api/actions/ignore` | 忽略消息 |
| POST | `/api/listeners/{name}/threads` | 创建接管 thread |
| DELETE | `/api/listeners/{name}/threads/{id}` | 结束 thread |
| GET | `/api/daemon/status` | daemon 状态 |
| POST | `/api/daemon/start` | 启动 daemon |
| POST | `/api/daemon/stop` | 停止 daemon |
| GET | `/api/events` | SSE 实时推送 |

## 配置格式

```json
{
  "defaults": {
    "prompt": "全局默认处理指令"
  },
  "listeners": [
    {
      "name": "敬明单聊",
      "type": "user",
      "target": "089108",
      "target_open_id": "DLTGxSUsgqiPJiSnZjjiPCIvtB100bsiSujjl",
      "interval": 10,
      "prompt": "针对敬明的专属指令",
      "threads": []
    }
  ],
  "wakeup": { "mode": "api" },
  "notification": { "channel": "dingtalk", "target_open_id": "..." }
}
```

## CLI 命令

```bash
python3 trigger.py start          # 启动 daemon
python3 trigger.py stop           # 停止 daemon
python3 trigger.py status         # 状态 (JSON)
python3 trigger.py poll-once      # 单次轮询测试
```

## 设计原则

- **策略即 Prompt** — 所有路由/语气/上下文/升级规则都是自然语言 prompt，不做结构化 JSON schema
- **不包装 dws** — Agent 通过 shell tool 直接调用 dws 命令
- **增量拉取** — 轮询基于游标增量，不做全量拉取
- **SSE 推送** — Server-Sent Events 单向推送，比 WebSocket 简单

详见 [specs/design.md](specs/design.md)
