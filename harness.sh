#!/bin/bash
# harness.sh — 验证 delivered cursor + trigger/context 分离的修复效果
# 用法: bash harness.sh [test_name]
#
# 测试项:
#   1. cursor_isolation    — 验证游标只投递未读消息
#   2. instruction_isolation — 验证引导不重复投递
#   3. trigger_no_drop     — 验证 owner 消息入上下文但不触发
#   4. end_to_end          — 完整流程：入队 → batch → agent turn → 中断 → 重入

set -euo pipefail

BRIDGE_DIR="$(cd "$(dirname "$0")/bridge" && pwd)"
PASS=0
FAIL=0

green() { printf "\033[32m%s\033[0m\n" "$*"; }
red()   { printf "\033[31m%s\033[0m\n" "$*"; }
bold()  { printf "\033[1m%s\033[0m\n" "$*"; }

run_test() {
    local name="$1"
    local filter="${2:-}"
    if [[ -n "$filter" && "$name" != *"$filter"* ]]; then
        return
    fi
    bold "── $name ──"
    if go test ./bridge/ -run "$name" -v -count=1 2>&1; then
        green "✓ PASS"
        ((PASS++))
    else
        red "✗ FAIL"
        ((FAIL++))
    fi
    echo
}

cd "$(dirname "$0")"

FILTER="${1:-}"

bold "═══════════════════════════════════════"
bold "  Bridge Harness: Delivered Cursor Fix"
bold "═══════════════════════════════════════"
echo

# 1. 游标隔离测试
run_test "TestBuildIncomingUserMessageOnlyUndeliveredMessages" "$FILTER"
run_test "TestBuildIncomingUserMessageEmptyWhenAllDelivered" "$FILTER"

# 2. 引导隔离测试
run_test "TestBuildIncomingUserMessageOnlyUndeliveredInstructions" "$FILTER"
run_test "TestBuildIncomingUserMessageInstructionsOnlyNoNewMessages" "$FILTER"

# 3. 触发/上下文分离测试
run_test "TestTriggerScopeDoesNotDropOwnerMessages" "$FILTER"

# 4. 重入场景测试
run_test "TestInstructionInterruptsProxy" "$FILTER"
run_test "TestRoundInterruptsProxyOnNewMessage" "$FILTER"
run_test "TestNewMessageMergesIntoRunningProxy" "$FILTER"

# 5. 回归测试：原有测试不应被破坏
run_test "TestBuildIncomingUserMessageContainsMessages" "$FILTER"
run_test "TestBuildIncomingUserMessageContainsInstructions" "$FILTER"
run_test "TestRoundBatchesMessagesInWindow" "$FILTER"
run_test "TestUserInterruptStopsRerun" "$FILTER"

bold "═══════════════════════════════════════"
bold "  Results: $PASS passed, $FAIL failed"
bold "═══════════════════════════════════════"

if [[ $FAIL -gt 0 ]]; then
    exit 1
fi
