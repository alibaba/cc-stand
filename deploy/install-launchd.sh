#!/bin/bash
#
# install-launchd.sh — 把 cc-stand 装成 macOS launchd 用户服务：
#   • 开机/登录自启（RunAtLoad）
#   • 崩溃自动重拉（KeepAlive）
#   • 自动开启消息轮询（in-process daemon，不再依赖浏览器开着控制台）
#   • 把完整 PATH 烤进服务环境（否则 launchd 找不到 dws/qodercli/claude/codex/opencode/hermes）
#
# 用法：
#   deploy/install-launchd.sh [install|uninstall|status|restart]
#
# 环境变量（可选）：
#   CC_STAND_ADDR   服务监听地址，默认读 ~/.cc-stand/config.yaml 的 server_addr，再退回 :8420
#   CC_STAND_BIN    cc-stand 二进制路径，默认 <repo>/cc-stand（缺失则自动 make build）
#   CC_STAND_WEB_DIST Web 静态资源目录，默认 <repo>/web/dist
#   CC_STAND_RUNTIME_OWNER 由脚本固定写为 source-launchd，声明源码部署归属
#   DWS_DISABLE_KEYCHAIN / DWS_KEYCHAIN_DIR / DWS_CHANNEL / DINGTALK_DWS_AGENTCODE
#                  当前终端如已设置，会写入 LaunchAgent，保证后台服务使用同一套 DWS 登录态
#
set -euo pipefail

LABEL="com.cc-stand.server"
LEGACY_LABELS=("com.projectstand.local.server")
LAUNCHD_NOFILE_LIMIT=65536
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PLIST="$HOME/Library/LaunchAgents/$LABEL.plist"
WRAPPER="$HOME/.cc-stand/cc-stand-launchd.sh"
LOG="$HOME/Library/Logs/cc-stand.log"
CONFIG="$HOME/.cc-stand/config.yaml"
UID_NUM="$(id -u)"
DOMAIN="gui/$UID_NUM"

die() { echo "错误: $*" >&2; exit 1; }

if [ "${1:-install}" != "__test_render_plist" ] && [ "${1:-install}" != "__test_render_wrapper" ]; then
  [ "$(uname -s)" = "Darwin" ] || die "本脚本仅支持 macOS（launchd）。Linux 请用 systemd。"
fi

sign_binary() {
  local bin="$1"
  xattr -d com.apple.quarantine "$bin" 2>/dev/null || true
  xattr -d com.apple.provenance "$bin" 2>/dev/null || true
  codesign --force --sign - "$bin" >/dev/null
}

bootout_label() {
  local label="$1"
  launchctl bootout "$DOMAIN/$label" 2>/dev/null || true
}

wait_for_service_stop() {
  local label="$1"
  local base="$2"
  local attempt
  for attempt in $(seq 1 80); do
    if ! launchctl print "$DOMAIN/$label" >/dev/null 2>&1 &&
       ! curl -sf --max-time 0.1 -o /dev/null "$base/api/status" 2>/dev/null; then
      return 0
    fi
    sleep 0.25
  done
  die "等待旧服务优雅退出超时（${label}，${base}）；请检查进程和日志后重试"
}

stop_legacy_services() {
  local legacy
  for legacy in "${LEGACY_LABELS[@]}"; do
    bootout_label "$legacy"
  done
}

xml_escape() {
  local value="$1"
  value="${value//&/&amp;}"
  value="${value//</&lt;}"
  value="${value//>/&gt;}"
  value="${value//\"/&quot;}"
  echo "$value"
}

launchd_dws_env_entries() {
  local name value
  for name in DWS_DISABLE_KEYCHAIN DWS_KEYCHAIN_DIR DWS_CHANNEL DINGTALK_DWS_AGENTCODE DWS_REAL_BIN; do
    value="${!name:-}"
    [ -n "$value" ] || continue
    printf '        <key>%s</key>\n' "$name"
    printf '        <string>%s</string>\n' "$(xml_escape "$value")"
  done
}

write_launchd_plist() {
  local target="$1"
  local web_dist="$2"
  local dws_env_entries
  dws_env_entries="$(launchd_dws_env_entries)"

  cat > "$target" <<PLISTEOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>$(xml_escape "$LABEL")</string>
    <key>ProgramArguments</key>
    <array>
        <string>/bin/bash</string>
        <string>$(xml_escape "$WRAPPER")</string>
    </array>
    <key>WorkingDirectory</key>
    <string>$(xml_escape "$HOME/.cc-stand")</string>
    <key>EnvironmentVariables</key>
    <dict>
        <key>PATH</key>
        <string>$(xml_escape "$PATH")</string>
        <key>HOME</key>
        <string>$(xml_escape "$HOME")</string>
        <key>CC_STAND_WEB_DIST</key>
        <string>$(xml_escape "$web_dist")</string>
        <key>CC_STAND_RUNTIME_OWNER</key>
        <string>source-launchd</string>
        <key>DISABLE_AUTO_UPDATE</key>
        <string>1</string>
${dws_env_entries}
    </dict>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <true/>
    <key>ThrottleInterval</key>
    <integer>10</integer>
    <key>StandardOutPath</key>
    <string>$(xml_escape "$LOG")</string>
    <key>StandardErrorPath</key>
    <string>$(xml_escape "$LOG")</string>
</dict>
</plist>
PLISTEOF
}

write_launchd_wrapper() {
  local target="$1"
  local bin="$2"
  local base="$3"
  cat > "$target" <<WRAP
#!/bin/bash
# 由 deploy/install-launchd.sh 生成；勿手改（重装会覆盖）。
set -u
if ! ulimit -n ${LAUNCHD_NOFILE_LIMIT} 2>/dev/null; then
  echo "WARN: 无法把 launchd 文件描述符上限提升到 ${LAUNCHD_NOFILE_LIMIT}；Qoder/Codex 会话发现可能失败" >&2
fi
export DISABLE_AUTO_UPDATE=1
STAND="$bin"
BASE="$base"
(
  for _ in \$(seq 1 30); do
    if curl -sf -o /dev/null "\$BASE/api/status" 2>/dev/null; then
      curl -s -X POST "\$BASE/api/daemon/start" >/dev/null 2>&1
      break
    fi
    sleep 1
  done
) &
exec "\$STAND" server
WRAP
}

resolve_bin() {
  if [ -n "${CC_STAND_BIN:-}" ]; then echo "$CC_STAND_BIN"; return; fi
  echo "$REPO_ROOT/cc-stand"
}

resolve_web_dist() {
  if [ -n "${CC_STAND_WEB_DIST:-}" ]; then echo "$CC_STAND_WEB_DIST"; return; fi
  echo "$REPO_ROOT/web/dist"
}

resolve_addr() {
  if [ -n "${CC_STAND_ADDR:-}" ]; then echo "$CC_STAND_ADDR"; return; fi
  if [ -f "$CONFIG" ]; then
    local a
    a="$(grep -E '^[[:space:]]*server_addr:' "$CONFIG" | head -1 | sed -E 's/.*server_addr:[[:space:]]*"?([^"#]*)"?.*/\1/' | tr -d '[:space:]')"
    if [ -n "$a" ]; then echo "$a"; return; fi
  fi
  echo ":8420"
}

http_base() {
  local addr="${1:-:8420}"
  local host="$addr"
  case "$addr" in
    :*) host="localhost$addr" ;;
  esac
  echo "http://$host"
}

cmd_install() {
  local bin web_dist addr base
  bin="$(resolve_bin)"
  web_dist="$(resolve_web_dist)"
  addr="$(resolve_addr)"
  base="$(http_base "$addr")"

  if [ ! -x "$bin" ]; then
    echo "未找到 cc-stand 二进制（$bin），尝试构建…"
    if [ -f "$REPO_ROOT/Makefile" ]; then
      ( cd "$REPO_ROOT" && make build )
    else
      ( cd "$REPO_ROOT" && go build -o cc-stand ./cmd/cc-stand )
    fi
  fi
  [ -x "$bin" ] || die "cc-stand 二进制仍不存在：$bin"
  sign_binary "$bin"

  mkdir -p "$HOME/.cc-stand" "$HOME/Library/LaunchAgents" "$HOME/Library/Logs"

  # 启动包装：提高后台资源上限、禁止 provider 自更新，拉起 server，
  # 并在就绪后自动开启消息轮询（幂等）。
  write_launchd_wrapper "$WRAPPER" "$bin" "$base"
  chmod +x "$WRAPPER"

  # LaunchAgent plist —— 把当前 PATH 和 DWS 凭据环境烤进去，保证后台进程
  # 能找到 dws/qodercli/claude/codex/opencode/hermes，并与交互式终端使用同一套 DWS 登录态配置。
  write_launchd_plist "$PLIST" "$web_dist"

  # （重）加载。先停旧 label，避免两个服务抢同一个 data_dir 锁。
  stop_legacy_services
  bootout_label "$LABEL"
  wait_for_service_stop "$LABEL" "$base"
  launchctl bootstrap "$DOMAIN" "$PLIST"
  launchctl kickstart "$DOMAIN/$LABEL" 2>/dev/null || true

  echo "✅ 已安装并启动：$LABEL"
  echo "   二进制 : $bin"
  echo "   Web    : $web_dist"
  echo "   监听   : $base"
  echo "   日志   : $LOG"
  echo "   轮询   : 服务就绪后自动开启（in-process daemon）"
  echo
  echo "查看状态: deploy/install-launchd.sh status"
}

cmd_uninstall() {
  local base
  base="$(http_base "$(resolve_addr)")"
  bootout_label "$LABEL"
  stop_legacy_services
  wait_for_service_stop "$LABEL" "$base"
  rm -f "$PLIST" "$WRAPPER"
  echo "✅ 已卸载 ${LABEL}（保留 ~/.cc-stand/config.yaml 与日志）"
}

cmd_status() {
  echo "== launchd =="
  launchctl print "$DOMAIN/$LABEL" 2>/dev/null | grep -E "state =|pid =|last exit" || echo "未加载"
  local base; base="$(http_base "$(resolve_addr)")"
  echo "== HTTP ($base) =="
  echo "  status : $(curl -s -m5 -o /dev/null -w '%{http_code}' "$base/api/status" 2>/dev/null || echo down)"
  echo "  daemon : $(curl -s -m5 "$base/api/daemon/status" 2>/dev/null || echo down)"
}

cmd_restart() {
  cmd_install
}

case "${1:-install}" in
  install)   cmd_install ;;
  uninstall) cmd_uninstall ;;
  status)    cmd_status ;;
  restart)   cmd_restart ;;
  __test_render_plist) write_launchd_plist /dev/stdout "$(resolve_web_dist)" ;;
  __test_render_wrapper) write_launchd_wrapper /dev/stdout "$(resolve_bin)" "$(http_base "$(resolve_addr)")" ;;
  *) die "未知命令: $1（可用: install|uninstall|status|restart）" ;;
esac
