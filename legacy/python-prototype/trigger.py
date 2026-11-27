#!/usr/bin/env python3
"""
dws-message-trigger — 钉钉消息触发器守护进程

通过轮询 dws CLI 监听指定用户/群的钉钉消息，新消息到达时唤醒 agent 处理。

用法:
    python trigger.py start          # 启动守护进程
    python trigger.py stop           # 停止守护进程
    python trigger.py status         # 查看状态
    python trigger.py init           # 从 stdin JSON 初始化配置
    python trigger.py poll-once      # 单次轮询（调试用）
    python trigger.py process-pending  # 处理 pending 消息（调试用）
"""

import argparse
import json
import logging
import os
import signal
import subprocess
import sys
import time
from datetime import datetime, timedelta, timezone
from pathlib import Path

# ── Paths ──────────────────────────────────────────────────────────────
# 使用 ~/.local/bin/dws（standalone CLI，有独立认证）
DWS_BIN = os.environ.get("DWS_BIN", os.path.expanduser("~/.local/bin/dws"))
CONFIG_DIR = Path(os.environ.get("DWS_CONFIG_DIR", "/tmp/dws-message-trigger"))
CONFIG_FILE = CONFIG_DIR / "config.json"
LEGACY_CONFIG_FILE = CONFIG_DIR / "listeners.json"
PENDING_DIR = CONFIG_DIR / "pending-messages"
PROCESSED_DIR = CONFIG_DIR / "processed"
LOG_DIR = CONFIG_DIR / "message-log"
PID_FILE = CONFIG_DIR / "trigger.pid"

logger = logging.getLogger("dws-trigger")


# ── Config ─────────────────────────────────────────────────────────────
DEFAULT_CONFIG = {
    "defaults": {
        "prompt": "",
    },
    "listeners": [],
    "wakeup": {
        "mode": "api",
    },
    "notification": {
        "channel": "dingtalk",
        "target_open_id": None,
        "summary_interval": "daily",
    },
}


def load_config():
    """加载配置，不存在时创建默认。支持从旧 listeners.json 迁移。"""
    if not CONFIG_FILE.exists():
        if LEGACY_CONFIG_FILE.exists():
            logger.info("migrating from legacy %s", LEGACY_CONFIG_FILE)
            CONFIG_FILE.write_text(LEGACY_CONFIG_FILE.read_text())
        else:
            CONFIG_DIR.mkdir(parents=True, exist_ok=True)
            CONFIG_FILE.write_text(json.dumps(DEFAULT_CONFIG, indent=2, ensure_ascii=False))
            logger.warning("config not found, created default: %s", CONFIG_FILE)
            return dict(DEFAULT_CONFIG)

    with open(CONFIG_FILE) as f:
        config = json.load(f)

    for key, val in DEFAULT_CONFIG.items():
        if key not in config:
            config[key] = dict(val) if isinstance(val, dict) else val

    if "defaults" not in config:
        config["defaults"] = {"prompt": ""}

    return config


def save_config(config):
    """保存配置。"""
    CONFIG_DIR.mkdir(parents=True, exist_ok=True)
    CONFIG_FILE.write_text(json.dumps(config, indent=2, ensure_ascii=False))
    logger.info("config saved to %s", CONFIG_FILE)


def init_config():
    """从 stdin 读取 JSON 配置并保存。"""
    try:
        data = json.load(sys.stdin)
    except json.JSONDecodeError as e:
        logger.error("invalid JSON from stdin: %s", e)
        sys.exit(1)

    if "listeners" not in data:
        logger.error("config must have 'listeners' array")
        sys.exit(1)

    for i, listener in enumerate(data["listeners"]):
        if "name" not in listener:
            logger.error("listener[%d] missing 'name'", i)
            sys.exit(1)
        if "type" not in listener or listener["type"] not in ("user", "group"):
            logger.error("listener[%d] 'type' must be 'user' or 'group'", i)
            sys.exit(1)
        if listener.get("interval", 0) < 5:
            listener["interval"] = 10

    config = dict(DEFAULT_CONFIG)
    config.update(data)
    for key in DEFAULT_CONFIG:
        if key not in config:
            config[key] = dict(DEFAULT_CONFIG[key])

    save_config(config)
    print(json.dumps({"status": "ok", "config_file": str(CONFIG_FILE)}, ensure_ascii=False))


# ── dws CLI wrappers ───────────────────────────────────────────────────
def dws_env():
    """返回 dws CLI 所需的环境变量副本。"""
    return os.environ.copy()


def get_user_messages(sender_user_id, start_time, end_time, limit=50):
    """通过 dws 拉取指定用户发送的消息。"""
    cmd = [
        DWS_BIN, "chat", "message", "list-by-sender",
        "--sender-user-id", sender_user_id,
        "--start", start_time.isoformat(),
        "--end", end_time.isoformat(),
        "--limit", str(limit),
        "--format", "json",
    ]
    result = subprocess.run(cmd, capture_output=True, text=True, env=dws_env(), timeout=30)
    if result.returncode != 0:
        logger.error("dws list-by-sender failed: %s", result.stderr.strip()[:200])
        return []

    try:
        data = json.loads(result.stdout)
    except json.JSONDecodeError:
        logger.error("dws list-by-sender invalid JSON: %s", result.stdout[:200])
        return []

    if not data.get("success"):
        return []

    messages = []
    for conv in data.get("result", {}).get("conversationMessagesList", []):
        for msg in conv.get("messages", []):
            messages.append(msg)
    return messages


def get_group_messages(open_conversation_id, start_time, end_time, limit=50):
    """通过 dws 拉取群消息。"""
    cmd = [
        DWS_BIN, "chat", "message", "list",
        "--group", open_conversation_id,
        "--start", start_time.isoformat(),
        "--end", end_time.isoformat(),
        "--limit", str(limit),
        "--format", "json",
    ]
    result = subprocess.run(cmd, capture_output=True, text=True, env=dws_env(), timeout=30)
    if result.returncode != 0:
        logger.error("dws chat message list failed: %s", result.stderr.strip()[:200])
        return []

    try:
        data = json.loads(result.stdout)
    except json.JSONDecodeError:
        return []

    if not data.get("success"):
        return []

    return data.get("result", {}).get("messages", [])


def send_reply(text, title="自动回复", open_dingtalk_id=None, open_conversation_id=None):
    """发送回复消息。"""
    if open_dingtalk_id:
        cmd = [
            DWS_BIN, "chat", "message", "send-direct",
            "--open-dingtalk-id", open_dingtalk_id,
            "--title", title,
            "--text", text,
        ]
    elif open_conversation_id:
        # 群消息通过 bot 发送
        cmd = [
            DWS_BIN, "chat", "message", "send-by-bot",
            "--group", open_conversation_id,
            "--text", text,
        ]
    else:
        logger.error("no target for reply")
        return False

    result = subprocess.run(cmd, capture_output=True, text=True, env=dws_env(), timeout=30)
    if result.returncode != 0:
        logger.error("dws send failed: %s", result.stderr.strip()[:200])
        return False
    return True


def send_notification(text, target_open_id):
    """发送通知给使用者。"""
    if not target_open_id:
        logger.warning("no notification target configured")
        return False
    return send_reply(text, title="消息触发通知", open_dingtalk_id=target_open_id)


# ── Pending queue ──────────────────────────────────────────────────────
def write_pending(listener_name, message, listener_config):
    """将新消息写入 pending-messages/ 目录。"""
    PENDING_DIR.mkdir(parents=True, exist_ok=True)
    ts = datetime.now().strftime("%Y%m%d%H%M%S%f")
    filepath = PENDING_DIR / f"{listener_name}-{ts}.json"

    data = {
        "listener": listener_name,
        "message": message,
        "config": listener_config,
        "queued_at": datetime.now().isoformat(),
    }
    filepath.write_text(json.dumps(data, indent=2, ensure_ascii=False))
    logger.info("pending written: [%s] %s",
                message.get("sender", "?"), message.get("content", "")[:60])
    return filepath


# ── Agent wakeup ───────────────────────────────────────────────────────
def wakeup_agent():
    """根据配置唤醒 agent。"""
    config = load_config()
    mode = config.get("wakeup", {}).get("mode", "api")

    if mode == "api":
        wakeup_api()
    elif mode == "claude-print":
        wakeup_claude_print()
    elif mode == "tmux-inject":
        wakeup_tmux_inject(config)
    else:
        logger.warning("unknown wakeup mode: %s, fallback to api", mode)
        wakeup_api()


def wakeup_api():
    """API 模式：server.py 通过文件监控自动检测新消息，这里仅记录日志。"""
    logger.info("api mode: new messages written to pending, server will detect via file watcher")


def wakeup_claude_print():
    """通过 claude -p 启动新 session 处理 pending 消息。"""
    handler_script = Path(__file__).parent / "handler.sh"
    if not handler_script.exists():
        logger.error("handler.sh not found at %s", handler_script)
        return

    cmd = ["bash", str(handler_script)]
    env = dws_env()
    try:
        result = subprocess.run(cmd, capture_output=True, text=True, env=env, timeout=180)
        if result.returncode != 0:
            logger.error("handler.sh failed: %s", result.stderr.strip()[:300])
        else:
            logger.info("handler.sh completed: %s", result.stdout.strip()[:300])
    except subprocess.TimeoutExpired:
        logger.error("handler.sh timed out after 180s")
    except Exception as e:
        logger.error("wakeup_claude_print error: %s", e)


def wakeup_tmux_inject(config):
    """注入消息到已存在的 Claude handler pane。"""
    tmux_session = config.get("wakeup", {}).get("tmux_session")

    if tmux_session:
        session = tmux_session
    else:
        try:
            result = subprocess.run(
                ["tmux", "display-message", "-p", "#{session_name}"],
                capture_output=True, text=True, timeout=5,
            )
            session = result.stdout.strip()
        except Exception:
            session = None

    if not session:
        logger.warning("no tmux session found, fallback to claude-print")
        wakeup_claude_print()
        return

    # 读取保存的 handler pane 标识
    handler_pane_file = CONFIG_DIR / "handler-pane"
    if handler_pane_file.exists():
        target = handler_pane_file.read_text().strip()
    else:
        # 找 dws-log 窗口的 pane 1（右侧是 Claude）
        try:
            result = subprocess.run(
                ["tmux", "list-panes", "-t", f"{session}:dws-log", "-F", "#{pane_id}"],
                capture_output=True, text=True, timeout=5,
            )
            panes = result.stdout.strip().split("\n")
            if len(panes) >= 2:
                target = panes[1]  # 右侧 pane
            else:
                logger.warning("dws-log window not found or no panes, fallback to claude-print")
                wakeup_claude_print()
                return
        except Exception as e:
            logger.error("failed to find handler pane: %s", e)
            wakeup_claude_print()
            return

    prompt = (
        "有新钉钉消息需要处理。"
        "读取 /tmp/dws-message-trigger/pending-messages/ 下最新的消息文件，"
        "根据 /tmp/dws-message-trigger/listeners.json 中对应 listener 的 handler_prompt 决定回复策略，"
        "使用 dws chat message send-direct --open-dingtalk-id 回复目标用户。"
        "处理完成后告诉我结果。"
    )
    try:
        subprocess.run(
            ["tmux", "send-keys", "-t", target, prompt],
            timeout=5,
        )
        subprocess.run(
            ["tmux", "send-keys", "-t", target, "Enter"],
            timeout=5,
        )
        logger.info("prompt injected to pane '%s'", target)
    except Exception as e:
        logger.error("tmux send-keys failed: %s", e)
        wakeup_claude_print()


def spawn_handler_window(config=None, setup_mode=False):
    """创建水平分屏：左侧 daemon 日志，右侧 Claude。

    setup_mode=True 时注入配置引导提示，否则注入 handler 就绪提示。
    """
    if config is None:
        config = load_config()

    tmux_session = config.get("wakeup", {}).get("tmux_session")

    if tmux_session:
        session = tmux_session
    else:
        try:
            result = subprocess.run(
                ["tmux", "display-message", "-p", "#{session_name}"],
                capture_output=True, text=True, timeout=5,
            )
            session = result.stdout.strip()
        except Exception:
            session = None

    if not session:
        logger.warning("no tmux session found, cannot spawn handler window")
        return False

    perm_mode = config.get("wakeup", {}).get("permission_mode", "interactive")
    if perm_mode == "skip":
        claude_cmd = "claude --dangerously-skip-permissions"
    else:
        claude_cmd = "claude"

    # 检查是否已有 dws-log 窗口
    try:
        result = subprocess.run(
            ["tmux", "list-windows", "-t", session, "-F", "#{window_name}"],
            capture_output=True, text=True, timeout=5,
        )
        for line in result.stdout.strip().split("\n"):
            if line == "dws-log":
                logger.info("dws-log window already exists in session '%s'", session)
                return True
    except Exception:
        pass

    try:
        # 左侧：重命名当前窗口为 dws-log，启动日志
        subprocess.run(
            ["tmux", "rename-window", "-t", session, "dws-log"],
            timeout=5,
        )
        subprocess.run(
            ["tmux", "send-keys", "-t", f"{session}:dws-log",
             f'tail -f {LOG_DIR}/daemon.log', "Enter"],
            timeout=5,
        )

        # 右侧：水平分屏，放 Claude handler
        subprocess.run(
            ["tmux", "split-window", "-h", "-t", f"{session}:dws-log"],
            timeout=10,
        )

        # 获取右侧 pane 的标识（Claude 所在位置）
        result = subprocess.run(
            ["tmux", "list-panes", "-t", f"{session}:dws-log", "-F", "#{pane_id}"],
            capture_output=True, text=True, timeout=5,
        )
        panes = result.stdout.strip().split("\n")
        if len(panes) >= 2:
            handler_pane = panes[1]
            CONFIG_DIR.mkdir(parents=True, exist_ok=True)
            (CONFIG_DIR / "handler-pane").write_text(handler_pane)
            target = handler_pane
        else:
            target = f"{session}:dws-log"

        # 启动 Claude
        subprocess.run(
            ["tmux", "send-keys", "-t", target, claude_cmd, "Enter"],
            timeout=10,
        )
        # 等 Claude 启动
        time.sleep(5)

        # 注入初始提示
        if setup_mode:
            init_prompt = (
                "你是钉钉消息触发器配置助手。"
                "配置文件在 /tmp/dws-message-trigger/listeners.json，daemon 脚本在 /Users/zcf/VSProject/dws-message-trigger/trigger.py。"
                ""
                "第一步：检查配置是否存在。运行: cat /tmp/dws-message-trigger/listeners.json 2>/dev/null"
                ""
                "第二步：根据情况引导用户："
                "- 如果已有配置，展示给户看，问是否直接使用现有配置开启监听。"
                "- 如果没有配置或用户要重新配置，按以下流程引导：\n"
                "  1. 监听谁？用 dws aisearch search --keyword 搜索联系人/群，提取 userId 和 openDingtalkId\n"
                "  2. 单聊还是群？type: user 或 group\n"
                "  3. handler prompt：回复策略（例如\"你是敬明的专属助手，收到他的消息后友好回复\"）\n"
                "  4. 通知渠道：处理结果通知给谁，用 dws aisearch search 搜索接收人\n"
                "  5. 生成配置 JSON，写入 /tmp/dws-message-trigger/listeners.json\n"
                ""
                "第三步：配置完成后，启动 daemon 开始监听。运行: python3 /Users/zcf/VSProject/dws-message-trigger/trigger.py start\n"
                "Daemon 启动后会自动创建这个分屏（左侧日志，右侧 Claude handler），开始监控钉钉消息。\n"
                ""
                "注意事项：\n"
                "- 单聊回复用 dws chat message send-direct --open-dingtalk-id\n"
                "- 群消息用 dws chat message send-by-bot --group\n"
                "- 环境变量 DWS_CHANNEL 和 DINGTALK_DWS_AGENTCODE 已设置，daemon 需要它们\n"
                "- wakeup 模式固定为 tmux-inject，permission_mode 为 skip（跳过权限确认）\n"
                "- 配置 JSON 格式参考:\n"
                "  {\"listeners\":[{\"name\":\"敬明单聊\",\"type\":\"user\",\"target\":\"089108\",\"target_open_id\":\"DLTGxSUsgqiPJiSnZjjiPCIvtB100bsiSujjl\",\"interval\":10,\"handler_prompt\":\"你是敬明的专属助手\"}],\"wakeup\":{\"mode\":\"tmux-inject\",\"tmux_session\":\"main\",\"permission_mode\":\"skip\"},\"notification\":{\"channel\":\"dingtalk\",\"target_open_id\":\"DBBnnFsRhPKnndPGiSokMZmX9r9orxqMqb\",\"summary_interval\":\"daily\"}}\n"
                ""
                "现在开始第一步，检查现有配置。"
            )
        else:
            init_prompt = (
                "钉钉消息触发器 handler 已就绪。"
                "监听 /tmp/dws-message-trigger/pending-messages/ 目录，"
                "当有新消息文件出现时，读取它，根据 /tmp/dws-message-trigger/listeners.json 的 handler_prompt 决定回复策略，"
                "使用 dws chat message send-direct --open-dingtalk-id 回复目标用户。"
                "处理完成后告诉我结果。"
            )
        subprocess.run(
            ["tmux", "send-keys", "-t", target, init_prompt],
            timeout=5,
        )
        subprocess.run(
            ["tmux", "send-keys", "-t", target, "Enter"],
            timeout=5,
        )
        logger.info("dws-handler window created in session '%s'", session)
        return True
    except Exception as e:
        logger.error("failed to spawn handler window: %s", e)
        return False


# ── Message log ────────────────────────────────────────────────────────
def log_message_result(listener_name, message, status, reply_content=None, error=None):
    """记录处理结果到 message-log/。"""
    LOG_DIR.mkdir(parents=True, exist_ok=True)
    ts = datetime.now().strftime("%Y%m%d%H%M%S%f")
    filepath = LOG_DIR / f"{ts}.json"

    data = {
        "timestamp": datetime.now().isoformat(),
        "listener": listener_name,
        "message_id": message.get("openMessageId", ""),
        "sender": message.get("sender", ""),
        "content": message.get("content", "")[:200],
        "status": status,
        "reply_content": reply_content,
        "handler": load_config().get("wakeup", {}).get("mode", "claude-print"),
        "error": error,
    }
    filepath.write_text(json.dumps(data, indent=2, ensure_ascii=False))


# ── Poll logic ─────────────────────────────────────────────────────────
def poll_once(config, cursor_state, first_run=False):
    """执行一次完整轮询，返回新消息数。"""
    tz8 = timezone(timedelta(hours=8))
    now = datetime.now(tz8)
    new_count = 0

    for listener in config.get("listeners", []):
        name = listener["name"]
        ltype = listener["type"]
        interval = listener.get("interval", 10)

        lookback = 3600 if first_run else interval * 1.5
        start_time = now - timedelta(seconds=lookback)

        seen_ids = cursor_state.get(name, [])
        if len(seen_ids) > 1000:
            seen_ids = seen_ids[-1000:]

        messages = []
        if ltype == "user":
            messages = get_user_messages(listener["target"], start_time, now, limit=50)
        elif ltype == "group":
            messages = get_group_messages(listener["target"], start_time, now, limit=50)

        for msg in messages:
            msg_id = msg.get("openMessageId", "")
            if msg_id and msg_id not in seen_ids:
                seen_ids.append(msg_id)
                write_pending(name, msg, {
                    "type": ltype,
                    "target": listener["target"],
                    "target_open_id": listener.get("target_open_id"),
                    "prompt": listener.get("prompt", ""),
                })
                new_count += 1

        cursor_state[name] = seen_ids

    return new_count


def load_cursor():
    """加载去重游标状态。"""
    cursor_file = CONFIG_DIR / "cursor.json"
    if cursor_file.exists():
        try:
            return json.loads(cursor_file.read_text())
        except json.JSONDecodeError:
            return {}
    return {}


def save_cursor(cursor_state):
    """保存去重游标状态。"""
    cursor_file = CONFIG_DIR / "cursor.json"
    cursor_file.write_text(json.dumps(cursor_state, ensure_ascii=False))


# ── Daemon management ──────────────────────────────────────────────────
def daemon_start(setup_mode=False, skip_window=False):
    """启动守护进程。

    setup_mode: 设置配置为 tmux-inject 模式
    skip_window: 不创建窗口（由 start.sh 已创建）
    """
    if is_daemon_running():
        pid = PID_FILE.read_text().strip()
        logger.info("daemon already running (PID %s)", pid)
        return False

    for d in [CONFIG_DIR, PENDING_DIR, PROCESSED_DIR, LOG_DIR]:
        d.mkdir(parents=True, exist_ok=True)

    cmd = [sys.executable, str(Path(__file__).resolve()), "run-daemon"]
    proc = subprocess.Popen(
        cmd,
        stdout=open(LOG_DIR / "daemon.log", "a"),
        stderr=subprocess.STDOUT,
        start_new_session=True,
        env=dws_env(),
    )
    PID_FILE.write_text(str(proc.pid))

    config = load_config()

    # setup_mode: 强制 tmux-inject
    if setup_mode:
        config["wakeup"] = {"mode": "tmux-inject", "tmux_session": None, "permission_mode": "skip"}
        save_config(config)

    if not skip_window and config.get("wakeup", {}).get("mode") == "tmux-inject":
        spawn_handler_window(config, setup_mode=setup_mode)

    logger.info("daemon started (PID %d)", proc.pid)
    return True


def daemon_stop():
    """停止守护进程。"""
    if not is_daemon_running():
        logger.info("daemon not running")
        return

    pid = int(PID_FILE.read_text().strip())
    try:
        os.kill(pid, signal.SIGTERM)
        for _ in range(50):
            try:
                os.kill(pid, 0)
                time.sleep(0.1)
            except ProcessLookupError:
                break
        else:
            os.kill(pid, signal.SIGKILL)
    except ProcessLookupError:
        pass

    PID_FILE.unlink(missing_ok=True)
    logger.info("daemon stopped (PID %d)", pid)


def daemon_status():
    """查看守护进程状态。"""
    if is_daemon_running():
        pid = PID_FILE.read_text().strip()
        config = load_config()
        listeners = config.get("listeners", [])
        mode = config.get("wakeup", {}).get("mode", "claude-print")
        pending_count = len(list(PENDING_DIR.glob("*.json"))) if PENDING_DIR.exists() else 0

        print(json.dumps({
            "status": "running",
            "pid": int(pid),
            "listeners": len(listeners),
            "wakeup_mode": mode,
            "pending_messages": pending_count,
        }, ensure_ascii=False, indent=2))
    else:
        print(json.dumps({"status": "stopped"}, ensure_ascii=False, indent=2))


def is_daemon_running():
    """检查守护进程是否运行中。"""
    if not PID_FILE.exists():
        return False
    try:
        pid = int(PID_FILE.read_text().strip())
        os.kill(pid, 0)
        return True
    except (ValueError, ProcessLookupError, PermissionError):
        return False


def run_daemon():
    """守护进程主循环。"""
    logger.info("daemon starting, config: %s", CONFIG_FILE)

    last_notification = datetime.now()
    first_run = True

    while True:
        try:
            config = load_config()
            cursor_state = load_cursor()
            new_count = poll_once(config, cursor_state, first_run=first_run)
            first_run = False
            save_cursor(cursor_state)

            if new_count > 0:
                logger.info("%d new message(s) detected, waking agent...", new_count)
                wakeup_agent()

            summary_interval = config.get("notification", {}).get("summary_interval", "daily")
            interval_secs = 3600 if summary_interval == "hourly" else 86400

            now = datetime.now()
            if (now - last_notification).total_seconds() >= interval_secs:
                send_summary_notification(config)
                last_notification = now

        except Exception as e:
            logger.error("daemon loop error: %s", e, exc_info=True)

        time.sleep(10)


def send_summary_notification(config):
    """发送汇总通知。"""
    target_open_id = config.get("notification", {}).get("target_open_id")
    if not target_open_id:
        return

    tz8 = timezone(timedelta(hours=8))
    today_start = datetime.now(tz8).replace(hour=0, minute=0, second=0, microsecond=0)

    log_files = sorted(LOG_DIR.glob("*.json")) if LOG_DIR.exists() else []
    recent_logs = []
    for f in log_files:
        try:
            data = json.loads(f.read_text())
            if datetime.fromisoformat(data.get("timestamp", "")) >= today_start:
                recent_logs.append(data)
        except (json.JSONDecodeError, ValueError):
            pass

    if not recent_logs:
        return

    total = len(recent_logs)
    replied = sum(1 for l in recent_logs if l.get("status") == "replied")
    failed = sum(1 for l in recent_logs if l.get("status") == "failed")

    listener_counts = {}
    for l in recent_logs:
        name = l.get("listener", "unknown")
        listener_counts[name] = listener_counts.get(name, 0) + 1

    lines = [f"消息触发日报 {today_start.strftime('%Y-%m-%d')}"]
    for name, count in sorted(listener_counts.items()):
        lines.append(f"  {name}: {count} 条")
    lines.append(f"已回复: {replied} 条")
    if failed > 0:
        lines.append(f"失败: {failed} 条")

    text = "\n".join(lines)
    send_notification(text, target_open_id)


# ── Process pending (for handler.sh / claude -p) ──────────────────────
def process_pending():
    """处理所有 pending 消息，输出 JSON 供 handler 使用。"""
    if not PENDING_DIR.exists():
        print(json.dumps({"processed": 0, "messages": []}))
        return

    files = sorted(PENDING_DIR.glob("*.json"))
    if not files:
        print(json.dumps({"processed": 0, "messages": []}))
        return

    results = []
    for filepath in files:
        try:
            data = json.loads(filepath.read_text())
            msg = data.get("message", {})
            results.append({
                "file": filepath.name,
                "sender": msg.get("sender", ""),
                "content": msg.get("content", ""),
                "open_dingtalk_id": msg.get("senderOpenDingtalkId") or msg.get("senderOpenDingTalkId"),
                "open_conversation_id": msg.get("openConversationId", ""),
                "listener_config": data.get("config", {}),
            })
        except Exception as e:
            logger.error("failed to read %s: %s", filepath.name, e)

    print(json.dumps({"processed": len(results), "messages": results}, ensure_ascii=False))


# ── CLI commands ──────────────────────────────────────────────────────
def dws_search_person(keyword: str) -> list:
    dimension = "jobNumber" if keyword.strip().isdigit() else "all"
    cmd = [DWS_BIN, "aisearch", "search", "--keyword", keyword.strip(),
           "--dimension", dimension, "--format", "json"]
    result = subprocess.run(cmd, capture_output=True, text=True, env=dws_env(), timeout=15)
    if result.returncode != 0:
        logger.error("dws aisearch failed: %s", result.stderr.strip()[:200])
        return []
    try:
        data = json.loads(result.stdout)
    except json.JSONDecodeError:
        return []
    return data.get("result", [])


def cmd_add(keyword: str):
    import config as cfg

    results = dws_search_person(keyword)
    if not results:
        print("未找到匹配的人")
        return

    print(f"\n{'序号':>4} | {'花名':<8} | {'姓名':<8} | 部门")
    print("-" * 60)
    for i, item in enumerate(results, 1):
        meta = item.get("meta", {})
        nick = item.get("title", "") or meta.get("nick", "")
        name = meta.get("name", "")
        dept = meta.get("department", "")
        if len(dept) > 30:
            dept = dept[:30] + "…"
        print(f"{i:>4} | {nick:<8} | {name:<8} | {dept}")

    try:
        choice = input("\n选择序号: ").strip()
        idx = int(choice) - 1
        if idx < 0 or idx >= len(results):
            print("无效序号")
            return
    except (ValueError, EOFError):
        print("已取消")
        return

    selected = results[idx]
    meta = selected.get("meta", {})
    nick = selected.get("title", "") or meta.get("nick", "")
    user_id = selected.get("userId", "")
    open_id = selected.get("openDingTalkId", "")
    listener_name = nick + "单聊"

    prompt_text = ""
    try:
        prompt_text = input("输入 prompt (回车跳过): ").strip()
    except EOFError:
        pass

    listener = {
        "name": listener_name,
        "type": "user",
        "target": user_id,
        "target_open_id": open_id,
    }
    if prompt_text:
        listener["prompt"] = prompt_text

    try:
        cfg.add_listener(listener)
        print(f"✓ 已添加监听: {listener_name}")
    except ValueError as e:
        print(f"添加失败: {e}")


def cmd_list():
    import config as cfg

    listeners = cfg.list_listeners()
    if not listeners:
        print("暂无监听")
        return

    pending_counts = {}
    if PENDING_DIR.exists():
        for f in PENDING_DIR.glob("*.json"):
            try:
                data = json.loads(f.read_text())
                ln = data.get("listener", "")
                pending_counts[ln] = pending_counts.get(ln, 0) + 1
            except (json.JSONDecodeError, OSError):
                pass

    print(f"\n{'名称':<12} | {'类型':<6} | {'目标':<8} | {'prompt':<40} | 待处理")
    print("-" * 90)
    for l in listeners:
        prompt = l.get("prompt", "")
        if len(prompt) > 40:
            prompt = prompt[:37] + "…"
        pending = pending_counts.get(l["name"], 0)
        print(f"{l['name']:<12} | {l['type']:<6} | {l['target']:<8} | {prompt:<40} | {pending}")


def cmd_remove(name: str):
    import config as cfg

    if not cfg.get_listener(name):
        print(f"监听 '{name}' 不存在")
        return
    cfg.delete_listener(name)
    print(f"✓ 已删除监听: {name}")


def cmd_config(key: str = None, value: str = None):
    import config as cfg

    if key is None:
        config = cfg.load_config()
        print(json.dumps(config, indent=2, ensure_ascii=False))
    elif key == "defaults" and value is not None:
        cfg.set_defaults_prompt(value)
        print(f"✓ defaults.prompt 已更新")
    elif key == "defaults":
        print(f"defaults.prompt = {cfg.get_defaults_prompt()!r}")
    else:
        config = cfg.load_config()
        if key in config:
            print(json.dumps(config[key], indent=2, ensure_ascii=False))
        else:
            print(f"未知配置项: {key}")


# ── CLI ────────────────────────────────────────────────────────────────
def main():
    parser = argparse.ArgumentParser(description="钉钉消息触发器")
    sub = parser.add_subparsers(dest="command")

    sub.add_parser("start", help="启动守护进程")
    sub.add_parser("start-setup", help="启动配置引导（水平分屏 + Claude 引导）")
    sub.add_parser("stop", help="停止守护进程")
    sub.add_parser("status", help="查看状态")
    sub.add_parser("init", help="从 stdin JSON 初始化配置")
    sub.add_parser("poll-once", help="单次轮询（调试）")
    sub.add_parser("process-pending", help="处理 pending 消息（JSON 输出）")
    sub.add_parser("run-daemon", help="运行守护进程循环（内部使用）")

    add_p = sub.add_parser("add", help="添加监听（花名/工号搜索）")
    add_p.add_argument("keyword", help="花名或工号")

    sub.add_parser("list", help="列出所有监听")

    rm_p = sub.add_parser("remove", help="删除监听")
    rm_p.add_argument("name", help="监听名称")

    cfg_p = sub.add_parser("config", help="查看/修改配置")
    cfg_p.add_argument("key", nargs="?", help="配置项 (如 defaults)")
    cfg_p.add_argument("value", nargs="?", help="新值")

    args = parser.parse_args()

    logging.basicConfig(
        level=logging.INFO,
        format="%(asctime)s [%(levelname)s] %(message)s",
    )

    if args.command == "start":
        daemon_start()
    elif args.command == "start-setup":
        # start-setup: 由外部脚本（start.sh）已创建窗口，只启动 daemon
        daemon_start(setup_mode=True, skip_window=True)
    elif args.command == "stop":
        daemon_stop()
    elif args.command == "status":
        daemon_status()
    elif args.command == "init":
        init_config()
    elif args.command == "poll-once":
        config = load_config()
        cursor = load_cursor()
        new_count = poll_once(config, cursor)
        save_cursor(cursor)
        print(json.dumps({"new_messages": new_count}, ensure_ascii=False))
    elif args.command == "process-pending":
        process_pending()
    elif args.command == "run-daemon":
        run_daemon()
    elif args.command == "add":
        cmd_add(args.keyword)
    elif args.command == "list":
        cmd_list()
    elif args.command == "remove":
        cmd_remove(args.name)
    elif args.command == "config":
        cmd_config(args.key, args.value)
    else:
        parser.print_help()


if __name__ == "__main__":
    main()
