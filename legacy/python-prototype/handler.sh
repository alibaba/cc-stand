#!/usr/bin/env bash
# handler.sh — claude -p 唤醒后的处理入口
#
# 被 trigger.py 的 wakeup_claude_print() 调用，运行在 claude -p session 内。
# 职责: 读取 pending 消息，逐条决定回复并发送，记录日志，移至 processed。
#
# 环境变量:
#   DWS_CHANNEL, DINGTALK_DWS_AGENTCODE — dws 认证（使用者环境自带）

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
TRIGGER="${SCRIPT_DIR}/trigger.py"
CONFIG_DIR="${DWS_CONFIG_DIR:-/tmp/dws-message-trigger}"
CONFIG_FILE="${CONFIG_DIR}/listeners.json"
PENDING_DIR="${CONFIG_DIR}/pending-messages"
PROCESSED_DIR="${CONFIG_DIR}/processed"
LOG_DIR="${CONFIG_DIR}/message-log"

mkdir -p "$PROCESSED_DIR" "$LOG_DIR"

echo "=== dws-message-trigger handler ==="

if [ ! -f "$CONFIG_FILE" ]; then
    echo "ERROR: config not found at $CONFIG_FILE"
    exit 1
fi

if [ ! -d "$PENDING_DIR" ]; then
    echo "no pending messages directory"
    exit 0
fi

# 列出 pending 消息
MSG_FILES=("$PENDING_DIR"/*.json)
if [ ! -e "${MSG_FILES[0]}" ]; then
    echo "no pending messages"
    exit 0
fi

echo "found ${#MSG_FILES[@]} pending message(s):"
for f in "${MSG_FILES[@]}"; do
    echo "  - $(basename "$f")"
done
echo ""

# 逐条处理
PROCESSED=0
FAILED=0

for msg_file in "${MSG_FILES[@]}"; do
    [ -f "$msg_file" ] || continue

    BASENAME=$(basename "$msg_file")
    echo "--- processing: $BASENAME ---"

    # 提取关键信息
    SENDER=$(python3 -c "import sys,json; d=json.load(open(sys.argv[1])); print(d.get('message',{}).get('sender',''))" "$msg_file")
    CONTENT=$(python3 -c "import sys,json; d=json.load(open(sys.argv[1])); print(d.get('message',{}).get('content',''))" "$msg_file")
    OPEN_ID=$(python3 -c "import sys,json; d=json.load(open(sys.argv[1])); m=d.get('message',{}); print(m.get('senderOpenDingtalkId') or m.get('senderOpenDingTalkId') or '')" "$msg_file")
    CONV_ID=$(python3 -c "import sys,json; d=json.load(open(sys.argv[1])); print(d.get('message',{}).get('openConversationId',''))" "$msg_file")
    LTYPE=$(python3 -c "import sys,json; d=json.load(open(sys.argv[1])); print(d.get('config',{}).get('type',''))" "$msg_file")
    HPROMPT=$(python3 -c "import sys,json; d=json.load(open(sys.argv[1])); print(d.get('config',{}).get('handler_prompt',''))" "$msg_file")
    MSG_ID=$(python3 -c "import sys,json; d=json.load(open(sys.argv[1])); print(d.get('message',{}).get('openMessageId',''))" "$msg_file")

    echo "from: $SENDER"
    echo "content: $CONTENT"
    echo "type: $LTYPE"
    if [ -n "$HPROMPT" ]; then
        echo "handler_prompt: $HPROMPT"
    fi

    # 构建回复（根据 handler_prompt 决定策略）
    # handler_prompt 为空时用默认回复
    if [ -n "$HPROMPT" ]; then
        # 有自定义 prompt 时，根据内容生成回复
        REPLY="$CONTENT"  # placeholder — 在有 claude 参与时可动态生成
    else
        REPLY="收到: $CONTENT"
    fi

    # 发送回复
    STATUS="replied"
    if [ "$LTYPE" = "user" ] && [ -n "$OPEN_ID" ]; then
        echo "replying to user (open_id=$OPEN_ID)..."
        dws chat message send-direct \
            --open-dingtalk-id "$OPEN_ID" \
            --title "自动回复" \
            --text "$REPLY" 2>/dev/null || STATUS="failed"
    elif [ "$LTYPE" = "group" ] && [ -n "$CONV_ID" ]; then
        echo "replying to group (conv_id=$CONV_ID)..."
        dws chat message send-by-bot \
            --group "$CONV_ID" \
            --text "$REPLY" 2>/dev/null || STATUS="failed"
    else
        echo "no valid reply target, skipping"
        STATUS="skipped"
    fi

    # 记录处理结果
    TIMESTAMP=$(date -Iseconds 2>/dev/null || python3 -c "from datetime import datetime; print(datetime.now().isoformat())")
    LOG_FILE="${LOG_DIR}/${TIMESTAMP//:/_}.json"

    python3 -c "
import json, sys
data = {
    'timestamp': sys.argv[1],
    'listener': sys.argv[2],
    'message_id': sys.argv[3],
    'sender': sys.argv[4],
    'content': sys.argv[5][:200],
    'status': sys.argv[6],
    'reply_content': sys.argv[7],
    'handler': 'handler.sh'
}
with open(sys.argv[8], 'w') as f:
    json.dump(data, f, indent=2, ensure_ascii=False)
" "$TIMESTAMP" "$BASENAME" "$MSG_ID" "$SENDER" "$CONTENT" "$STATUS" "$REPLY" "$LOG_FILE"

    # 移至 processed
    mv "$msg_file" "$PROCESSED_DIR/$BASENAME"

    if [ "$STATUS" = "replied" ]; then
        echo "=> replied successfully"
        PROCESSED=$((PROCESSED + 1))
    else
        echo "=> $STATUS"
        FAILED=$((FAILED + 1))
    fi
    echo ""
done

echo "=== handler done: $PROCESSED replied, $FAILED failed ==="
