"""配置管理 — 三级 prompt 分层、JSON 读写、listener/thread CRUD"""

import json
import uuid
from pathlib import Path
from typing import Optional

CONFIG_DIR = Path("/tmp/dws-message-trigger")
CONFIG_FILE = CONFIG_DIR / "config.json"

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
    },
}


def load_config() -> dict:
    if not CONFIG_FILE.exists():
        CONFIG_DIR.mkdir(parents=True, exist_ok=True)
        save_config(DEFAULT_CONFIG)
        return dict(DEFAULT_CONFIG)
    with open(CONFIG_FILE) as f:
        config = json.load(f)
    for key, val in DEFAULT_CONFIG.items():
        if key not in config:
            config[key] = val
    if "defaults" not in config:
        config["defaults"] = {"prompt": ""}
    return config


def save_config(config: dict):
    CONFIG_DIR.mkdir(parents=True, exist_ok=True)
    CONFIG_FILE.write_text(json.dumps(config, indent=2, ensure_ascii=False))


def get_defaults_prompt() -> str:
    return load_config().get("defaults", {}).get("prompt", "")


def set_defaults_prompt(prompt: str):
    config = load_config()
    config.setdefault("defaults", {})["prompt"] = prompt
    save_config(config)


def list_listeners() -> list[dict]:
    return load_config().get("listeners", [])


def get_listener(name: str) -> Optional[dict]:
    for l in list_listeners():
        if l["name"] == name:
            return l
    return None


def add_listener(listener: dict):
    config = load_config()
    for l in config["listeners"]:
        if l["name"] == listener["name"]:
            raise ValueError(f"listener '{listener['name']}' already exists")
    listener.setdefault("threads", [])
    listener.setdefault("interval", 10)
    listener.setdefault("prompt", "")
    config["listeners"].append(listener)
    save_config(config)


def update_listener(name: str, updates: dict):
    config = load_config()
    for i, l in enumerate(config["listeners"]):
        if l["name"] == name:
            config["listeners"][i].update(updates)
            save_config(config)
            return config["listeners"][i]
    raise ValueError(f"listener '{name}' not found")


def delete_listener(name: str):
    config = load_config()
    config["listeners"] = [l for l in config["listeners"] if l["name"] != name]
    save_config(config)


def add_thread(listener_name: str, topic: str, prompt: str, bypass_permission: bool = False) -> dict:
    config = load_config()
    for l in config["listeners"]:
        if l["name"] == listener_name:
            thread = {
                "id": str(uuid.uuid4())[:8],
                "topic": topic,
                "prompt": prompt,
                "bypass_permission": bypass_permission,
                "active": True,
            }
            l.setdefault("threads", []).append(thread)
            save_config(config)
            return thread
    raise ValueError(f"listener '{listener_name}' not found")


def update_thread(listener_name: str, thread_id: str, updates: dict) -> dict:
    config = load_config()
    for l in config["listeners"]:
        if l["name"] == listener_name:
            for t in l.get("threads", []):
                if t["id"] == thread_id:
                    t.update(updates)
                    save_config(config)
                    return t
            raise ValueError(f"thread '{thread_id}' not found")
    raise ValueError(f"listener '{listener_name}' not found")


def remove_thread(listener_name: str, thread_id: str):
    config = load_config()
    for l in config["listeners"]:
        if l["name"] == listener_name:
            l["threads"] = [t for t in l.get("threads", []) if t["id"] != thread_id]
            save_config(config)
            return
    raise ValueError(f"listener '{listener_name}' not found")


def update_notification(updates: dict):
    config = load_config()
    config.setdefault("notification", {}).update(updates)
    save_config(config)


def update_wakeup(updates: dict):
    config = load_config()
    config.setdefault("wakeup", {}).update(updates)
    save_config(config)


def resolve_prompt(listener: dict, threads: Optional[list[dict]] = None) -> str:
    """三级 prompt 合并：defaults → listener → threads（追加）

    支持多个活跃接管线程，每个线程的 prompt 作为独立话题指令追加。
    """
    parts = []

    defaults_prompt = get_defaults_prompt()
    if defaults_prompt:
        parts.append(defaults_prompt)

    listener_prompt = listener.get("prompt", "")
    if listener_prompt:
        if defaults_prompt:
            parts = [listener_prompt]
        else:
            parts.append(listener_prompt)

    if threads:
        for t in threads:
            if t.get("prompt"):
                topic = t.get("topic", "")
                header = f"--- 话题指令: {topic} ---" if topic else "--- 话题指令 ---"
                parts.append(f"\n{header}\n{t['prompt']}")

    return "\n\n".join(parts)
