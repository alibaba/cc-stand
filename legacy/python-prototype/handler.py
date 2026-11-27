"""Claude Code Handler — 消息处理引擎

通过 claude -p (stream-json 模式) 调用 Claude Code CLI 决定处理策略，
返回结构化结果：reply（直接回复）/ notify（通知主人）/ ignore（忽略）。
"""

import json
import logging
import os
import re
import subprocess
from typing import Optional

from config import resolve_prompt

logger = logging.getLogger("handler")

DWS_BIN = os.environ.get("DWS_BIN", os.path.expanduser("~/.local/bin/dws"))
HANDLER_MODEL = os.environ.get("HANDLER_MODEL", "")


def _build_env():
    """构建子进程环境变量，过滤掉 CLAUDECODE* / CLAUDE_CODE_* 防止嵌套干扰。"""
    env = {}
    for k, v in os.environ.items():
        if k == "CLAUDECODE" or k.startswith("CLAUDECODE_") or k.startswith("CLAUDE_CODE_"):
            continue
        env[k] = v
    return env


def _build_claude_args() -> list[str]:
    args = [
        "claude",
        "-p",
        "--output-format", "stream-json",
        "--input-format", "stream-json",
        "--verbose",
        "--permission-mode", "bypassPermissions",
        "--max-turns", "3",
    ]
    if HANDLER_MODEL:
        args += ["--model", HANDLER_MODEL]
    return args


def _build_claude_input(prompt: str) -> bytes:
    payload = {
        "type": "user",
        "message": {
            "role": "user",
            "content": [{"type": "text", "text": prompt}],
        },
    }
    return json.dumps(payload, ensure_ascii=False).encode() + b"\n"


def _parse_stream_result(stdout: str) -> tuple[str, bool]:
    """解析 stream-json 输出，返回 (result_text, is_error)。

    逐行扫描 JSON 事件流，优先取 result 事件的 result 字段，
    fallback 到累积所有 assistant text block。
    """
    result_text = ""
    is_error = False
    text_parts: list[str] = []

    for line in stdout.splitlines():
        line = line.strip()
        if not line:
            continue
        try:
            msg = json.loads(line)
        except json.JSONDecodeError:
            continue

        msg_type = msg.get("type", "")

        if msg_type == "result":
            result_text = msg.get("result", "")
            is_error = msg.get("is_error", False)

        elif msg_type == "assistant":
            message = msg.get("message", {})
            if isinstance(message, dict):
                for block in message.get("content", []):
                    if isinstance(block, dict) and block.get("type") == "text":
                        text_parts.append(block.get("text", ""))

    if result_text:
        return result_text, is_error

    if text_parts:
        return "".join(text_parts), False

    return "", True


def handle_message(
    message: dict,
    listener: dict,
    threads: Optional[list[dict]] = None,
) -> dict:
    """处理单条消息，返回 {action, content, reasoning}。

    通过 claude -p (stream-json) 调用 Claude Code CLI，走认证通道。
    """
    system_prompt = resolve_prompt(listener, threads)
    if not system_prompt:
        system_prompt = "你是一个钉钉消息助手。分析收到的消息，决定如何处理。"

    sender = message.get("sender", "未知")
    content = message.get("content", "")
    create_time = message.get("createTime", "")

    prompt = (
        f"{system_prompt}\n\n"
        f"收到来自 {sender} 的消息（{create_time}）：\n\n{content}\n\n"
        "请分析这条消息并决定处理方式。你的回复必须是一个 JSON 对象，格式如下：\n"
        '{"action": "reply|notify|ignore", "content": "回复内容/通知摘要/忽略原因", "reasoning": "你的判断依据"}\n\n'
        "action 说明：\n"
        "- reply: 你认为可以直接回复对方，content 填写回复内容\n"
        "- notify: 你认为需要通知主人来决定，content 填写给主人的通知摘要\n"
        "- ignore: 你认为可以忽略这条消息，content 填写忽略原因\n\n"
        "只输出 JSON，不要添加其他内容。"
    )

    args = _build_claude_args()
    stdin_data = _build_claude_input(prompt)

    try:
        proc = subprocess.run(
            args,
            input=stdin_data,
            capture_output=True,
            timeout=120,
            env=_build_env(),
        )

        if proc.returncode != 0:
            stderr = proc.stderr.decode(errors="replace")[:500]
            logger.error("claude -p failed (rc=%d): %s", proc.returncode, stderr)
            return {
                "action": "notify",
                "content": f"Claude Code 调用失败: {stderr[:200]}",
                "reasoning": "claude -p 返回非零退出码",
            }

        stdout = proc.stdout.decode(errors="replace")
        text, is_error = _parse_stream_result(stdout)

        if is_error:
            logger.error("claude -p returned error: %s", text[:300])
            return {
                "action": "notify",
                "content": f"Claude Code 处理出错: {text[:200]}",
                "reasoning": "claude -p is_error=true",
            }

        return _parse_agent_response(text)

    except subprocess.TimeoutExpired:
        logger.error("claude -p timed out")
        return {
            "action": "notify",
            "content": "Claude Code 处理超时",
            "reasoning": "claude -p 超过 120 秒未返回",
        }
    except Exception as e:
        logger.error("claude -p error: %s", e)
        return {
            "action": "notify",
            "content": f"处理失败: {e}",
            "reasoning": "调用异常",
        }


def _parse_agent_response(text: str) -> dict:
    """从 claude 输出中提取 {action, content, reasoning}。"""
    text = text.strip()

    try:
        result = json.loads(text)
        if isinstance(result, dict) and "action" in result:
            return result
    except json.JSONDecodeError:
        pass

    match = re.search(r'\{[^{}]*"action"\s*:\s*"[^"]*"[^{}]*\}', text)
    if match:
        try:
            result = json.loads(match.group())
            return result
        except json.JSONDecodeError:
            pass

    return {
        "action": "notify",
        "content": text[:500] if text else "无输出",
        "reasoning": "claude 返回非 JSON 格式，转为通知",
    }


def send_reply(text: str, listener: dict, message: dict) -> bool:
    """通过 dws 发送回复。"""
    ltype = listener.get("type", "user")
    if ltype == "user":
        open_id = (
            message.get("senderOpenDingtalkId")
            or message.get("senderOpenDingTalkId")
            or listener.get("target_open_id")
        )
        if not open_id:
            logger.error("no open_dingtalk_id for reply")
            return False
        cmd = [
            DWS_BIN, "chat", "message", "send",
            "--open-dingtalk-id", open_id,
            "--title", "回复",
            "--text", text,
        ]
    elif ltype == "group":
        group_id = listener.get("target")
        if not group_id:
            logger.error("no group id for reply")
            return False
        cmd = [
            DWS_BIN, "chat", "message", "send",
            "--group", group_id,
            "--text", text,
            "--title", "回复",
        ]
    else:
        return False

    result = subprocess.run(cmd, capture_output=True, text=True, timeout=30)
    if result.returncode != 0:
        logger.error("dws send failed: %s", result.stderr[:200])
        return False
    return True
