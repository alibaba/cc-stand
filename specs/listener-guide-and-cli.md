# 添加监听引导 + CLI 化

## 背景

当前添加 listener 需要手动填写 userId / openDingTalkId 等内部 ID，用户不知道怎么获取。
应封装为花名或工号搜索，同时所有管理操作同步支持 CLI。

## dws aisearch 能力

```bash
# 按花名搜（默认 dimension=all）
dws aisearch search --keyword "敬明" --format json

# 按工号搜
dws aisearch search --keyword "089108" --dimension jobNumber --format json
```

返回结构（精简）：
```json
{
  "result": [{
    "userId": "089108",
    "openDingTalkId": "DLTGxSUsgqiPJiSnZjjiPCIvtB100bsiSujjl",
    "title": "敬明",
    "meta": {
      "name": "王子敬",
      "nick": "敬明",
      "department": "阿里控股-平台技术-AI推理平台-常先-专属模型工程",
      "position": "",
      "supervisor": "陈乐"
    }
  }]
}
```

## 改动清单

### 1. server.py — 新增搜人 API

```python
@app.get("/api/search/person")
def search_person(q: str):
```

- 判断 `q` 是否纯数字 → 是则 `--dimension jobNumber`，否则 `--dimension all`
- 调用 `dws aisearch search --keyword <q> --format json`
- 返回精简列表：`[{name, nick, userId, openDingTalkId, department}]`

### 2. trigger.py — 新增 CLI 子命令

在现有 argparse `sub = parser.add_subparsers(dest="command")` 基础上添加：

```python
# 新增子命令
add_p = sub.add_parser("add", help="添加监听（花名/工号搜索）")
add_p.add_argument("keyword", help="花名或工号")

sub.add_parser("list", help="列出所有监听")

rm_p = sub.add_parser("remove", help="删除监听")
rm_p.add_argument("name", help="监听名称")

cfg_p = sub.add_parser("config", help="查看/修改配置")
cfg_p.add_argument("key", nargs="?", help="配置项 (如 defaults)")
cfg_p.add_argument("value", nargs="?", help="新值")
```

**`add` 命令实现**：
1. `q` 是纯数字 → `dws aisearch search --keyword <q> --dimension jobNumber --format json`
2. 否则 → `dws aisearch search --keyword <q> --format json`
3. 解析 result 列表，打印表格：`序号 | 花名 | 姓名 | 部门`
4. `input("选择序号: ")` 交互选择
5. 提取选中项的 userId、openDingTalkId、nick
6. 创建 listener：`name=nick+"单聊"`, `type="user"`, `target=userId`, `target_open_id=openDingTalkId`
7. 调用 `config.add_listener(...)` 写入
8. 可选 `input("输入 prompt (回车跳过): ")`

**`list` 命令**：读 config，打印表格 `名称 | 类型 | 目标 | prompt 前40字 | 待处理数`

**`remove` 命令**：调用 `config.delete_listener(name)`

**`config` 命令**：
- 无参数 → 打印完整配置 JSON
- `config defaults "xxx"` → 调用 `config.set_defaults_prompt("xxx")`

### 3. Sidebar.tsx — 重构 AddListenerModal

改为搜人式两步流程：

**Step 1 — 搜索**：
- 单一输入框，placeholder: "输入花名或工号搜索"
- 输入后防抖 500ms 调用 `api.searchPerson(q)`
- 展示搜索结果列表，每项显示：花名 + 姓名 + 部门（截断）
- 无结果时提示"未找到"

**Step 2 — 确认**：
- 点选某人后进入确认态
- 显示：花名(nick)、姓名(name)、部门(department)
- listener 名称默认 `nick + "单聊"`，可编辑
- 确认按钮 → 调用 `api.createListener({name, type:"user", target:userId, target_open_id:openDingTalkId})`
- 不暴露 userId / openDingTalkId

### 4. api.ts + types.ts

**types.ts** 新增：
```typescript
export interface SearchResult {
  name: string
  nick: string
  userId: string
  openDingTalkId: string
  department: string
}
```

**api.ts** 新增：
```typescript
searchPerson: (q: string) =>
  request<SearchResult[]>(`/search/person?q=${encodeURIComponent(q)}`),
```

## 文件列表

| 文件 | 操作 |
|------|------|
| `server.py` | 编辑：+搜人 API |
| `trigger.py` | 编辑：+add/list/remove/config 子命令（在 main() 的 argparse 部分和对应函数） |
| `web/src/components/Sidebar.tsx` | 编辑：重构 AddListenerModal |
| `web/src/api.ts` | 编辑：+searchPerson |
| `web/src/types.ts` | 编辑：+SearchResult |

## 验证

```bash
# CLI
cd /Users/zcf/VSProject/dws-message-trigger
source .venv/bin/activate
python3 trigger.py add 敬明          # 搜花名 → 选人 → 创建
python3 trigger.py add 089108        # 搜工号 → 选人 → 创建
python3 trigger.py list              # 列出所有 listener
python3 trigger.py remove 敬明单聊   # 删除
python3 trigger.py config            # 查看配置

# Web（需 server.py 和 vite dev server 运行中）
# 点侧边栏「+ 添加」→ 输入花名 → 搜到人 → 点选 → 确认 → 侧边栏出现新 listener
```
