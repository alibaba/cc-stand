"""FastAPI 管理面板后端

提供配置管理、消息获取、回复审批、daemon 控制的 API。
消息数据直接通过 dws CLI 从钉钉拉取，不做本地镜像。
"""

import asyncio
import json
import logging
import os
import subprocess
from contextlib import asynccontextmanager
from datetime import datetime, timedelta, timezone
from pathlib import Path
from typing import Optional

from fastapi import FastAPI, HTTPException
from fastapi.middleware.cors import CORSMiddleware
from fastapi.staticfiles import StaticFiles
from pydantic import BaseModel
from sse_starlette.sse import EventSourceResponse

import config as cfg
from handler import handle_message, send_reply

logger = logging.getLogger("server")
logging.basicConfig(level=logging.INFO, format="%(asctime)s [%(levelname)s] %(message)s")

DWS_BIN = os.environ.get("DWS_BIN", os.path.expanduser("~/.local/bin/dws"))
CONFIG_DIR = Path("/tmp/dws-message-trigger")
PENDING_DIR = CONFIG_DIR / "pending-messages"

sse_clients: list[asyncio.Queue] = []


def broadcast_event(event_type: str, data: dict):
    for q in sse_clients:
        q.put_nowait({"event": event_type, "data": json.dumps(data, ensure_ascii=False)})


@asynccontextmanager
async def lifespan(app: FastAPI):
    asyncio.create_task(_watch_pending())
    yield


app = FastAPI(title="dws-message-trigger", lifespan=lifespan)
app.add_middleware(
    CORSMiddleware,
    allow_origins=["*"],
    allow_methods=["*"],
    allow_headers=["*"],
)


# ── SSE ───────────────────────────────────────────────────────────────

@app.get("/api/events")
async def events():
    q: asyncio.Queue = asyncio.Queue()
    sse_clients.append(q)

    async def stream():
        try:
            while True:
                msg = await q.get()
                yield msg
        except asyncio.CancelledError:
            pass
        finally:
            sse_clients.remove(q)

    return EventSourceResponse(stream())


async def _watch_pending():
    """监控 pending-messages 目录，新消息到达时调用 handler 处理。

    对每条新 pending 消息：
    1. 调用 handle_message() 生成 agent_result（AI 建议）
    2. 写回 pending 文件供前端展示
    3. 如果 listener 有 active + bypass_permission 的接管线程，自动发送回复
    """
    seen = set()
    while True:
        try:
            if PENDING_DIR.exists():
                for f in PENDING_DIR.glob("*.json"):
                    if f.name not in seen:
                        seen.add(f.name)
                        try:
                            data = json.loads(f.read_text())
                            broadcast_event("new_message", {
                                "file": f.name,
                                "listener": data.get("listener", ""),
                                "sender": data.get("message", {}).get("sender", ""),
                                "content": data.get("message", {}).get("content", "")[:100],
                            })
                            asyncio.get_event_loop().run_in_executor(
                                None, _auto_process_pending, f, data
                            )
                        except (json.JSONDecodeError, OSError):
                            pass
        except Exception as e:
            logger.error("watch_pending error: %s", e)
        await asyncio.sleep(2)


def _auto_process_pending(filepath: Path, data: dict):
    """在线程池中处理单条 pending 消息：调用 handler + 按需自动回复。

    收集 listener 下所有活跃接管线程的 prompt 一起传给 handler，
    只要有任一活跃线程开启了 bypass_permission 且 action=reply，就自动发送。
    """
    listener_name = data.get("listener", "")
    listener = cfg.get_listener(listener_name)
    if not listener:
        logger.warning("auto_process: listener '%s' not found, skipping", listener_name)
        return

    active_threads = [t for t in listener.get("threads", []) if t.get("active")]

    try:
        result = handle_message(
            data.get("message", {}),
            listener,
            active_threads if active_threads else None,
        )
    except Exception as e:
        logger.error("auto_process handle_message failed: %s", e)
        return

    data["agent_result"] = result
    try:
        filepath.write_text(json.dumps(data, ensure_ascii=False, indent=2))
    except OSError:
        return

    broadcast_event("message_processed", {
        "file": filepath.name,
        "action": "agent_result_ready",
        "result": result,
    })

    any_bypass = any(t.get("bypass_permission") for t in active_threads)
    should_auto_reply = (
        any_bypass
        and result.get("action") == "reply"
        and result.get("content")
    )

    if should_auto_reply:
        logger.info("auto-reply [%s]: %s", listener_name, result["content"][:60])
        ok = send_reply(result["content"], listener, data.get("message", {}))
        if ok:
            _move_to_processed(filepath)
            broadcast_event("message_processed", {
                "file": filepath.name,
                "action": "auto_replied",
            })
        else:
            logger.error("auto-reply send failed for %s", filepath.name)


# ── Search ───────────────────────────────────────────────────────────

@app.get("/api/search/person")
def search_person(q: str):
    if not q.strip():
        return []
    dimension = "jobNumber" if q.strip().isdigit() else "all"
    cmd = [DWS_BIN, "aisearch", "search", "--keyword", q.strip(), "--dimension", dimension, "--format", "json"]
    try:
        result = subprocess.run(cmd, capture_output=True, text=True, timeout=15)
    except subprocess.TimeoutExpired:
        raise HTTPException(504, "search timeout")
    if result.returncode != 0:
        logger.error("dws aisearch failed: %s", result.stderr[:200])
        raise HTTPException(502, "search failed")
    try:
        data = json.loads(result.stdout)
    except json.JSONDecodeError:
        raise HTTPException(502, "invalid search response")
    items = data.get("result", [])
    return [
        {
            "name": item.get("meta", {}).get("name", ""),
            "nick": item.get("title", "") or item.get("meta", {}).get("nick", ""),
            "userId": item.get("userId", ""),
            "openDingTalkId": item.get("openDingTalkId", ""),
            "department": item.get("meta", {}).get("department", ""),
        }
        for item in items
    ]


# ── Config ────────────────────────────────────────────────────────────

@app.get("/api/config")
def get_config():
    return cfg.load_config()


class DefaultsUpdate(BaseModel):
    prompt: str

@app.put("/api/config/defaults")
def update_defaults(body: DefaultsUpdate):
    cfg.set_defaults_prompt(body.prompt)
    return {"status": "ok"}


# ── Listeners ─────────────────────────────────────────────────────────

@app.get("/api/listeners")
def list_listeners():
    listeners = cfg.list_listeners()
    for l in listeners:
        l["pending_count"] = _count_pending(l["name"])
    return listeners


class ListenerCreate(BaseModel):
    name: str
    type: str
    target: str
    target_open_id: Optional[str] = None
    interval: int = 10
    prompt: str = ""

@app.post("/api/listeners")
def create_listener(body: ListenerCreate):
    try:
        cfg.add_listener(body.model_dump())
        return {"status": "ok"}
    except ValueError as e:
        raise HTTPException(400, str(e))


class ListenerUpdate(BaseModel):
    prompt: Optional[str] = None
    interval: Optional[int] = None
    target_open_id: Optional[str] = None

@app.put("/api/listeners/{name}")
def update_listener(name: str, body: ListenerUpdate):
    updates = {k: v for k, v in body.model_dump().items() if v is not None}
    try:
        return cfg.update_listener(name, updates)
    except ValueError as e:
        raise HTTPException(404, str(e))


@app.delete("/api/listeners/{name}")
def delete_listener(name: str):
    cfg.delete_listener(name)
    return {"status": "ok"}


# ── Messages ──────────────────────────────────────────────────────────

@app.get("/api/listeners/{name}/messages")
def get_messages(name: str, limit: int = 20, before: Optional[str] = None):
    """通过 dws CLI 拉取指定 listener 的消息。"""
    listener = cfg.get_listener(name)
    if not listener:
        raise HTTPException(404, f"listener '{name}' not found")

    tz8 = timezone(timedelta(hours=8))
    if before:
        end_time = datetime.fromisoformat(before)
    else:
        end_time = datetime.now(tz8)

    start_time = end_time - timedelta(hours=24)

    ltype = listener["type"]
    target = listener["target"]

    if ltype == "user":
        messages = _dws_list_direct(target, listener.get("target_open_id"), start_time, limit)
    elif ltype == "group":
        messages = _dws_list_group(target, start_time, end_time, limit)
    else:
        messages = []

    pending = _get_pending_for_listener(name)

    return {"messages": messages, "pending": pending}


def _dws_list_direct(user_target: str, open_dingtalk_id: Optional[str], start_time, limit: int) -> list:
    time_str = start_time.strftime("%Y-%m-%d %H:%M:%S")
    cmd = [DWS_BIN, "chat", "message", "list-direct"]
    if open_dingtalk_id:
        cmd += ["--open-dingtalk-id", open_dingtalk_id]
    else:
        cmd += ["--user", user_target]
    cmd += ["--time", time_str, "--forward", "false", "--limit", str(limit), "--format", "json"]

    result = subprocess.run(cmd, capture_output=True, text=True, timeout=30)
    if result.returncode != 0:
        logger.error("dws list-direct failed: %s", result.stderr[:200])
        return []
    try:
        data = json.loads(result.stdout)
        return data.get("result", {}).get("messages", data.get("messages", []))
    except json.JSONDecodeError:
        return []


def _dws_list_group(group_id: str, start_time, end_time, limit: int) -> list:
    cmd = [
        DWS_BIN, "chat", "message", "list",
        "--group", group_id,
        "--start", start_time.isoformat(),
        "--end", end_time.isoformat(),
        "--limit", str(limit),
        "--format", "json",
    ]
    result = subprocess.run(cmd, capture_output=True, text=True, timeout=30)
    if result.returncode != 0:
        return []
    try:
        data = json.loads(result.stdout)
        if data.get("success"):
            return data.get("result", {}).get("messages", [])
        return data.get("messages", [])
    except json.JSONDecodeError:
        return []


def _get_pending_for_listener(name: str) -> list:
    if not PENDING_DIR.exists():
        return []
    pending = []
    for f in sorted(PENDING_DIR.glob("*.json")):
        try:
            data = json.loads(f.read_text())
            if data.get("listener") == name:
                msg = data.get("message", {})
                agent_result = data.get("agent_result")
                pending.append({
                    "file": f.name,
                    "sender": msg.get("sender", ""),
                    "content": msg.get("content", ""),
                    "create_time": msg.get("createTime", ""),
                    "open_message_id": msg.get("openMessageId", ""),
                    "agent_result": agent_result,
                })
        except (json.JSONDecodeError, OSError):
            pass
    return pending


def _count_pending(name: str) -> int:
    if not PENDING_DIR.exists():
        return 0
    count = 0
    for f in PENDING_DIR.glob("*.json"):
        try:
            data = json.loads(f.read_text())
            if data.get("listener") == name:
                count += 1
        except (json.JSONDecodeError, OSError):
            pass
    return count


# ── Actions ───────────────────────────────────────────────────────────

class ApproveAction(BaseModel):
    file: str
    content: str

@app.post("/api/actions/approve")
def approve_message(body: ApproveAction):
    """通过 agent 草稿，直接发送。"""
    filepath = PENDING_DIR / body.file
    if not filepath.exists():
        raise HTTPException(404, "pending file not found")

    data = json.loads(filepath.read_text())
    listener = cfg.get_listener(data.get("listener", ""))
    if not listener:
        raise HTTPException(404, "listener not found")

    ok = send_reply(body.content, listener, data.get("message", {}))
    if ok:
        _move_to_processed(filepath)
        broadcast_event("message_processed", {"file": body.file, "action": "approved"})
    return {"status": "ok" if ok else "failed"}


class ReplyAction(BaseModel):
    file: str
    content: str

@app.post("/api/actions/reply")
def reply_message(body: ReplyAction):
    """主人自己写回复。"""
    filepath = PENDING_DIR / body.file
    if not filepath.exists():
        raise HTTPException(404, "pending file not found")

    data = json.loads(filepath.read_text())
    listener = cfg.get_listener(data.get("listener", ""))
    if not listener:
        raise HTTPException(404, "listener not found")

    ok = send_reply(body.content, listener, data.get("message", {}))
    if ok:
        _move_to_processed(filepath)
        broadcast_event("message_processed", {"file": body.file, "action": "replied"})
    return {"status": "ok" if ok else "failed"}


class IgnoreAction(BaseModel):
    file: str

@app.post("/api/actions/ignore")
def ignore_message(body: IgnoreAction):
    filepath = PENDING_DIR / body.file
    if not filepath.exists():
        raise HTTPException(404, "pending file not found")
    _move_to_processed(filepath)
    broadcast_event("message_processed", {"file": body.file, "action": "ignored"})
    return {"status": "ok"}


class ReprocessAction(BaseModel):
    file: str
    prompt: str

@app.post("/api/actions/reprocess")
def reprocess_message(body: ReprocessAction):
    """用临时 prompt 重新让 agent 处理一条 pending 消息。"""
    filepath = PENDING_DIR / body.file
    if not filepath.exists():
        raise HTTPException(404, "pending file not found")

    data = json.loads(filepath.read_text())
    listener = cfg.get_listener(data.get("listener", ""))
    if not listener:
        raise HTTPException(404, "listener not found")

    temp_thread = [{"prompt": body.prompt, "active": True}]
    result = handle_message(data.get("message", {}), listener, temp_thread)

    data["agent_result"] = result
    filepath.write_text(json.dumps(data, ensure_ascii=False, indent=2))
    broadcast_event("message_processed", {"file": body.file, "action": "reprocessed", "result": result})
    return result


def _move_to_processed(filepath: Path):
    processed = CONFIG_DIR / "processed"
    processed.mkdir(parents=True, exist_ok=True)
    filepath.rename(processed / filepath.name)


# ── Threads ───────────────────────────────────────────────────────────

class ThreadCreate(BaseModel):
    topic: str
    prompt: str
    bypass_permission: bool = False

@app.post("/api/listeners/{name}/threads")
def create_thread(name: str, body: ThreadCreate):
    try:
        thread = cfg.add_thread(name, body.topic, body.prompt, body.bypass_permission)
        return thread
    except ValueError as e:
        raise HTTPException(404, str(e))


class ThreadUpdate(BaseModel):
    prompt: Optional[str] = None
    bypass_permission: Optional[bool] = None
    active: Optional[bool] = None

@app.put("/api/listeners/{name}/threads/{thread_id}")
def update_thread(name: str, thread_id: str, body: ThreadUpdate):
    updates = {k: v for k, v in body.model_dump().items() if v is not None}
    try:
        return cfg.update_thread(name, thread_id, updates)
    except ValueError as e:
        raise HTTPException(404, str(e))


@app.delete("/api/listeners/{name}/threads/{thread_id}")
def delete_thread(name: str, thread_id: str):
    try:
        cfg.remove_thread(name, thread_id)
        return {"status": "ok"}
    except ValueError as e:
        raise HTTPException(404, str(e))


# ── Message Log ──────────────────────────────────────────────────────

@app.get("/api/message-log")
def get_message_log(limit: int = 50):
    """读取 processed 目录中的已处理消息日志。"""
    processed_dir = CONFIG_DIR / "processed"
    if not processed_dir.exists():
        return []
    files = sorted(processed_dir.glob("*.json"), reverse=True)[:limit]
    logs = []
    for f in files:
        try:
            data = json.loads(f.read_text())
            msg = data.get("message", {})
            agent_result = data.get("agent_result")
            logs.append({
                "file": f.name,
                "listener": data.get("listener", ""),
                "sender": msg.get("sender", ""),
                "content": msg.get("content", ""),
                "create_time": msg.get("createTime", ""),
                "agent_result": agent_result,
            })
        except (json.JSONDecodeError, OSError):
            pass
    return logs


# ── Config Updates ───────────────────────────────────────────────────

class NotificationUpdate(BaseModel):
    channel: Optional[str] = None
    target_open_id: Optional[str] = None

@app.put("/api/config/notification")
def update_notification(body: NotificationUpdate):
    updates = {k: v for k, v in body.model_dump().items() if v is not None}
    cfg.update_notification(updates)
    return {"status": "ok"}


class WakeupUpdate(BaseModel):
    mode: str

@app.put("/api/config/wakeup")
def update_wakeup(body: WakeupUpdate):
    cfg.update_wakeup(body.model_dump())
    return {"status": "ok"}


# ── Daemon ────────────────────────────────────────────────────────────

PID_FILE = CONFIG_DIR / "trigger.pid"

@app.get("/api/daemon/status")
def daemon_status():
    running = False
    pid = None
    if PID_FILE.exists():
        try:
            pid = int(PID_FILE.read_text().strip())
            os.kill(pid, 0)
            running = True
        except (ValueError, ProcessLookupError, PermissionError):
            pass

    return {
        "running": running,
        "pid": pid,
        "listeners": len(cfg.list_listeners()),
        "pending_count": sum(_count_pending(l["name"]) for l in cfg.list_listeners()),
    }


@app.post("/api/daemon/start")
def daemon_start():
    if PID_FILE.exists():
        try:
            pid = int(PID_FILE.read_text().strip())
            os.kill(pid, 0)
            return {"status": "already_running", "pid": pid}
        except (ValueError, ProcessLookupError, PermissionError):
            pass

    import sys
    trigger_path = Path(__file__).parent / "trigger.py"
    log_dir = CONFIG_DIR / "message-log"
    log_dir.mkdir(parents=True, exist_ok=True)

    proc = subprocess.Popen(
        [sys.executable, str(trigger_path), "run-daemon"],
        stdout=open(log_dir / "daemon.log", "a"),
        stderr=subprocess.STDOUT,
        start_new_session=True,
    )
    PID_FILE.parent.mkdir(parents=True, exist_ok=True)
    PID_FILE.write_text(str(proc.pid))
    return {"status": "started", "pid": proc.pid}


@app.post("/api/daemon/stop")
def daemon_stop():
    if not PID_FILE.exists():
        return {"status": "not_running"}
    try:
        pid = int(PID_FILE.read_text().strip())
        os.kill(pid, 15)
        PID_FILE.unlink(missing_ok=True)
        return {"status": "stopped", "pid": pid}
    except ProcessLookupError:
        PID_FILE.unlink(missing_ok=True)
        return {"status": "not_running"}


# ── Static files (React build) ───────────────────────────────────────

web_dist = Path(__file__).parent / "web" / "dist"
if web_dist.exists():
    from fastapi.responses import FileResponse

    @app.get("/{full_path:path}")
    async def spa_fallback(full_path: str):
        file_path = web_dist / full_path
        if full_path and file_path.is_file():
            return FileResponse(file_path)
        return FileResponse(web_dist / "index.html")


if __name__ == "__main__":
    import uvicorn
    uvicorn.run(app, host="0.0.0.0", port=8420)
