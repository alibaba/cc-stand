#!/usr/bin/env bash
# start.sh — 启动钉钉消息触发器
#
# 功能:
#   1. 在 tmux 中创建水平分屏（左侧 daemon 日志，右侧 Claude 配置引导）
#   2. Claude 自动开始配置引导（检测已有配置时询问是否复用）
#   3. 配置完成后自动开启监听
#   4. 不在 tmux 时自动创建 session，在 tmux 时自动切换到新窗口
#
# 用法:
#   ./start.sh              # 配置引导模式
#   ./start.sh --resume     # 跳过引导，直接恢复已有配置

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
CONFIG_DIR="/tmp/dws-message-trigger"
CONFIG_FILE="${CONFIG_DIR}/listeners.json"
LOG_DIR="${CONFIG_DIR}/message-log"

# 检查环境变量
if [ -z "${DWS_CHANNEL:-}" ] || [ -z "${DINGTALK_DWS_AGENTCODE:-}" ]; then
    echo "ERROR: DWS_CHANNEL 和 DINGTALK_DWS_AGENTCODE 未设置"
    exit 1
fi

# 检查/创建 tmux session
CURRENT_SESSION="${TMUX_DWS_SESSION:-main}"
IN_TMUX=false
if [ -n "${TMUX:-}" ]; then
    CURRENT_SESSION=$(tmux display-message -p '#{session_name}')
    IN_TMUX=true
fi

if [ "$IN_TMUX" = false ]; then
    # 不在 tmux 内：创建新 session
    echo "不在 tmux 内，创建 session '$CURRENT_SESSION'..."
    tmux new-session -d -s "$CURRENT_SESSION" -n "zsh"
fi

SESSION="$CURRENT_SESSION"

# 注入环境变量
tmux set-environment -t "$SESSION" DWS_CHANNEL "$DWS_CHANNEL"
tmux set-environment -t "$SESSION" DINGTALK_DWS_AGENTCODE "$DINGTALK_DWS_AGENTCODE"

# 确保目录存在
mkdir -p "$CONFIG_DIR" "$LOG_DIR"

# 检查是否已有 dws-log 窗口
if tmux list-windows -t "$SESSION" -F '#{window_name}' 2>/dev/null | grep -q "^dws-log$"; then
    echo "dws-log 窗口已存在，切换到它"
    tmux select-window -t "${SESSION}:dws-log"
    tmux select-window -t "${SESSION}:dws-log"  # switch if attached
    exit 0
fi

# 创建水平分屏窗口
tmux rename-window -t "$SESSION" "dws-log"
tmux send-keys -t "${SESSION}:dws-log" "tail -f ${LOG_DIR}/daemon.log" Enter
tmux split-window -h -t "${SESSION}:dws-log"

# 在右侧启动 Claude
PERM_MODE="skip"
if [ "$PERM_MODE" = "skip" ]; then
    CLAUDE_CMD="claude --dangerously-skip-permissions"
else
    CLAUDE_CMD="claude"
fi

tmux send-keys -t "${SESSION}:dws-log" "$CLAUDE_CMD" Enter

# 等待 Claude 启动
sleep 5

# 注入初始提示
if [ "${1:-}" = "--resume" ]; then
    INIT_PROMPT="钉钉消息触发器 handler 已就绪。监听 /tmp/dws-message-trigger/pending-messages/ 目录，当有新消息文件出现时，读取它，根据 /tmp/dws-message-trigger/listeners.json 的 handler_prompt 决定回复策略，使用 dws chat message send-direct --open-dingtalk-id 回复目标用户。处理完成后告诉我结果。"
else
    INIT_PROMPT="你是钉钉消息触发器配置助手。配置文件在 /tmp/dws-message-trigger/listeners.json，daemon 脚本在 ${SCRIPT_DIR}/trigger.py。

第一步：检查配置是否存在。运行: cat /tmp/dws-message-trigger/listeners.json 2>/dev/null

第二步：根据情况引导用户：
- 如果已有配置，展示给用户看，问是否直接使用现有配置开启监听。
- 如果没有配置或用户要重新配置，按以下流程引导：
  1. 监听谁？用 dws aisearch search --keyword 搜索联系人/群，提取 userId 和 openDingtalkId
  2. 单聊还是群？type: user 或 group
  3. handler prompt：回复策略（例如\"你是敬明的专属助手，收到他的消息后友好回复\"）
  4. 通知渠道：处理结果通知给谁，用 dws aisearch search 搜索接收人
  5. 生成配置 JSON，写入 /tmp/dws-message-trigger/listeners.json

第三步：配置完成后，启动 daemon 开始监听。运行: python3 ${SCRIPT_DIR}/trigger.py start
Daemon 启动后会自动创建这个分屏（左侧日志，右侧 Claude handler），开始监控钉钉消息。

注意事项：
- 单聊回复用 dws chat message send-direct --open-dingtalk-id
- 群消息用 dws chat message send-by-bot --group
- 环境变量 DWS_CHANNEL 和 DINGTALK_DWS_AGENTCODE 已设置，daemon 需要它们
- wakeup 模式固定为 tmux-inject，permission_mode 为 skip（跳过权限确认）
- 配置 JSON 格式参考:
  {\"listeners\":[{\"name\":\"敬明单聊\",\"type\":\"user\",\"target\":\"089108\",\"target_open_id\":\"DLTGxSUsgqiPJiSnZjjiPCIvtB100bsiSujjl\",\"interval\":10,\"handler_prompt\":\"你是敬明的专属助手\"}],\"wakeup\":{\"mode\":\"tmux-inject\",\"tmux_session\":\"main\",\"permission_mode\":\"skip\"},\"notification\":{\"channel\":\"dingtalk\",\"target_open_id\":\"DBBnnFsRhPKnndPGiSokMZmX9r9orxqMqb\",\"summary_interval\":\"daily\"}}

现在开始第一步，检查现有配置。"
fi

tmux send-keys -t "${SESSION}:dws-log" "$INIT_PROMPT" Enter

# 保存 handler pane 标识
HANDLER_PANE=$(tmux list-panes -t "${SESSION}:dws-log" -F '#{pane_id}' | tail -1)
echo "$HANDLER_PANE" > "${CONFIG_DIR}/handler-pane"

# 启动 daemon
cd "$SCRIPT_DIR"
python3 trigger.py start-setup

# 切换到新窗口并 attach（如果用户在 tmux 内）
if [ "$IN_TMUX" = true ]; then
    tmux select-window -t "${SESSION}:dws-log"
else
    # 不在 tmux 内：创建 session 后自动 attach
    tmux select-window -t "${SESSION}:dws-log"
    echo "正在 attach 到 tmux session '$SESSION'..."
    exec tmux attach-session -t "$SESSION"
fi
