#!/usr/bin/env bash
# launch-daemon.sh — 在 tmux 中启动 dws-message-trigger daemon 并监控日志
#
# 用法:
#   ./launch-daemon.sh              # 水平分屏
#   ./launch-daemon.sh vertical     # 垂直分屏
#   ./launch-daemon.sh window       # 新窗口

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
LOG_FILE="$HOME/.dws/message-trigger/message-log/daemon.log"

# 获取当前 tmux session
SESSION=$(tmux display-message -p '#{session_name}' 2>/dev/null)
if [ -z "$SESSION" ]; then
    echo "ERROR: not running inside tmux"
    echo "Run daemon manually: cd $SCRIPT_DIR && python3 trigger.py start"
    exit 1
fi

# 检查必要的环境变量
if [ -z "${DWS_CHANNEL:-}" ] || [ -z "${DINGTALK_DWS_AGENTCODE:-}" ]; then
    echo "ERROR: DWS_CHANNEL and DINGTALK_DWS_AGENTCODE must be set"
    exit 1
fi

# 注入环境变量到 tmux session
tmux set-environment -t "$SESSION" DWS_CHANNEL "$DWS_CHANNEL"
tmux set-environment -t "$SESSION" DINGTALK_DWS_AGENTCODE "$DINGTALK_DWS_AGENTCODE"

# 启动 daemon（会写 PID 文件）
cd "$SCRIPT_DIR"
python3 trigger.py start

# 创建监控 pane
PANE_CMD="tail -f '$LOG_FILE'"
if [ "${1:-}" = "vertical" ]; then
    tmux split-window -v -t "$SESSION" "$PANE_CMD"
elif [ "${1:-}" = "window" ]; then
    tmux new-window -t "$SESSION" -n "dws-trigger" "$PANE_CMD"
else
    tmux split-window -h -t "$SESSION" "$PANE_CMD"
fi

echo "daemon started, log pane in session '$SESSION'"
