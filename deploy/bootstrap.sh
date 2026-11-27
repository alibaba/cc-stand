#!/usr/bin/env bash
#
# bootstrap.sh — cc-stand + loopat 一键安装（macOS）
#
#   curl-able / clone-able 引导脚本，把本机从零装成：
#     • podman 沙箱（loopat 跑 AI loop 需要）
#     • loopat 本地常驻服务（launchd，:10001，含 SSE idleTimeout 补丁自愈）
#     • cc-stand 常驻服务（launchd，:8420）+ A2A 指向本地 loopat
#     • loopat provider（idealab Anthropic 网关）+ knowledge/notes + vault key
#
# 用法：
#   git clone <cc-stand repo> && cd cc-stand && ./deploy/bootstrap.sh
#   或：  curl -fsSL <bootstrap.sh url> | bash
#
# 全自动部分：podman / loopat 服务 / cc-stand 构建+服务。
# 交互部分（每人的私密信息，脚本会逐项问，或用下面环境变量预置免交互）：
#   IDEALAB_API_KEY     idealab Anthropic 网关 key（必填）
#   GITLAB_SSH_KEY      能访问 gitlab 的私钥路径（默认 ~/.ssh/id_ed25519_gitlab）
#   LOOPAT_API_TOKEN    loopat 的 la_ 开头 token（在 loopat UI → 设置 里生成）
#   LOOPAT_USER         loopat 用户名（默认从 users.json 自动识别）
#
set -euo pipefail

# ───────────── 可配置项（环境变量覆盖） ─────────────
LOOPAT_VERSION="${LOOPAT_VERSION:-0.1.43}"
LOOPAT_PORT="${LOOPAT_PORT:-10001}"
LOOPAT_HOME="${LOOPAT_HOME:-$HOME/.loopat}"
IDEALAB_BASE="${IDEALAB_BASE:-https://idealab.alibaba-inc.com/api/anthropic}"
IDEALAB_MODEL="${IDEALAB_MODEL:-claude-opus-4-7}"
KNOWLEDGE_GIT="${KNOWLEDGE_GIT:-git@gitlab.alibaba-inc.com:dashscope/knowledge.git}"
CC_STAND_REPO="${CC_STAND_REPO:-git@code.alibaba-inc.com:alidingtalk-dws/cc-stand.git}"
CC_STAND_DIR="${CC_STAND_DIR:-$HOME/Projects/cc-stand}"
GITLAB_SSH_KEY="${GITLAB_SSH_KEY:-$HOME/.ssh/id_ed25519_gitlab}"

BREW_BIN="/opt/homebrew/bin"
UID_NUM="$(id -u)"
DOMAIN="gui/$UID_NUM"
LOOPAT_LABEL="com.loopat.server"

log()  { printf '\033[1;36m▸ %s\033[0m\n' "$*"; }
ok()   { printf '\033[1;32m  ✓ %s\033[0m\n' "$*"; }
warn() { printf '\033[1;33m  ! %s\033[0m\n' "$*"; }
die()  { printf '\033[1;31m✗ %s\033[0m\n' "$*" >&2; exit 1; }

# ───────────── 0. 前置检查 ─────────────
preflight() {
  log "前置检查"
  [ "$(uname -s)" = "Darwin" ] || die "本脚本仅支持 macOS。"
  command -v brew >/dev/null 2>&1 || die "需要 Homebrew，先装：https://brew.sh"
  export PATH="$BREW_BIN:$PATH"
  ok "macOS + Homebrew 就绪"
}

# ───────────── 1. node ─────────────
ensure_node() {
  log "node"
  command -v node >/dev/null 2>&1 || { warn "未装 node，brew install node…"; brew install node; }
  ok "node $(node -v 2>/dev/null)"
}

# ───────────── 2. podman（沙箱） ─────────────
ensure_podman() {
  log "podman 沙箱"
  command -v podman >/dev/null 2>&1 || { warn "未装 podman，brew install podman…"; brew install podman; }
  if ! podman machine inspect >/dev/null 2>&1; then
    warn "初始化 podman Linux 虚机（首次会下载镜像，几分钟）…"
    podman machine init
  fi
  if ! podman machine inspect --format '{{.State}}' 2>/dev/null | grep -qi running; then
    warn "启动 podman 虚机…"
    podman machine start
  fi
  ok "podman $(podman --version 2>/dev/null | awk '{print $3}') (虚机 running)"
}

# ───────────── 3. loopat 常驻服务 ─────────────
ensure_loopat_service() {
  log "loopat 常驻服务 (launchd)"
  mkdir -p "$LOOPAT_HOME"

  # 启动包装：含 SSE idleTimeout 补丁（每次启动幂等重打，升级也不丢）。
  {
    printf '#!/bin/bash\n'
    printf '# 由 cc-stand bootstrap 生成；勿手改（重装会覆盖）。\n'
    printf 'set -u\n'
    printf 'export PATH="%s:/usr/bin:/bin:/usr/sbin:/sbin:${PATH:-}"\n' "$BREW_BIN"
    printf 'export LOOPAT_HOME="$HOME/.loopat"\n'
    printf 'export PORT=%s\n' "$LOOPAT_PORT"
    printf 'export HOST=127.0.0.1\n'
    printf 'LOOPAT_VERSION=%s\n' "$LOOPAT_VERSION"
    cat <<'WRAP_BODY'

# loopat 的 Bun.serve 默认 10s SSE idle 超时，会在慢冷启动时掐断 turn 流；
# 这里幂等地把它设为 0。升级重装会覆盖该 npm 包，所以每次启动重打。
for _f in "$HOME"/.npm/_npx/*/node_modules/loopat/server/src/index.ts; do
  [ -f "$_f" ] || continue
  grep -q 'idleTimeout' "$_f" 2>/dev/null && continue
  perl -0pi -e 's/(const server = Bun\.serve\(\{\n)/${1}  idleTimeout: 0,\n/' "$_f" 2>/dev/null || true
done

exec "$(command -v npx || echo /opt/homebrew/bin/npx)" -y loopat@"$LOOPAT_VERSION"
WRAP_BODY
  } > "$LOOPAT_HOME/loopat-launchd.sh"
  chmod +x "$LOOPAT_HOME/loopat-launchd.sh"

  cat > "$HOME/Library/LaunchAgents/$LOOPAT_LABEL.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key><string>$LOOPAT_LABEL</string>
    <key>ProgramArguments</key>
    <array><string>/bin/bash</string><string>$LOOPAT_HOME/loopat-launchd.sh</string></array>
    <key>WorkingDirectory</key><string>$LOOPAT_HOME</string>
    <key>EnvironmentVariables</key>
    <dict>
        <key>PATH</key><string>$BREW_BIN:/usr/bin:/bin:/usr/sbin:/sbin</string>
        <key>HOME</key><string>$HOME</string>
        <key>LOOPAT_HOME</key><string>$LOOPAT_HOME</string>
        <key>PORT</key><string>$LOOPAT_PORT</string>
        <key>HOST</key><string>127.0.0.1</string>
    </dict>
    <key>RunAtLoad</key><true/>
    <key>KeepAlive</key><true/>
    <key>ThrottleInterval</key><integer>10</integer>
    <key>StandardOutPath</key><string>$LOOPAT_HOME/loopat-server.log</string>
    <key>StandardErrorPath</key><string>$LOOPAT_HOME/loopat-server.log</string>
</dict>
</plist>
PLIST

  launchctl bootout "$DOMAIN/$LOOPAT_LABEL" 2>/dev/null || true
  launchctl bootstrap "$DOMAIN" "$HOME/Library/LaunchAgents/$LOOPAT_LABEL.plist"
  launchctl kickstart -k "$DOMAIN/$LOOPAT_LABEL" 2>/dev/null || true

  printf '  等待 loopat 就绪'
  for _ in $(seq 1 60); do
    if curl -sf -o /dev/null "http://127.0.0.1:$LOOPAT_PORT/" 2>/dev/null; then
      printf '\n'; ok "loopat 在 :$LOOPAT_PORT"; return 0
    fi
    printf '.'; sleep 2
  done
  printf '\n'; warn "loopat 暂未就绪，可能在拉沙箱镜像，稍后看 $LOOPAT_HOME/loopat-server.log"
}

# ───────────── 4. loopat 配置（provider / knowledge / vault） ─────────────
configure_loopat() {
  log "loopat 配置（provider + knowledge + vault key）"

  # 4a. 账号：需要先在 UI 注册
  local user="${LOOPAT_USER:-}"
  if [ -z "$user" ] && [ -f "$LOOPAT_HOME/users.json" ]; then
    user="$(node -e 'try{const u=require(process.argv[1]);console.log((u.users&&u.users[0]&&u.users[0].id)||"")}catch{console.log("")}' "$LOOPAT_HOME/users.json" 2>/dev/null || true)"
  fi
  if [ -z "$user" ]; then
    warn "loopat 还没有账号。请在浏览器打开 http://localhost:$LOOPAT_PORT 注册一个账号。"
    read -r -p "  注册完成后回车继续… " _ || true
    user="$(node -e 'try{const u=require(process.argv[1]);console.log((u.users&&u.users[0]&&u.users[0].id)||"")}catch{console.log("")}' "$LOOPAT_HOME/users.json" 2>/dev/null || true)"
  fi
  [ -n "$user" ] || die "仍未识别到 loopat 账号，注册后重跑本脚本。"
  ok "loopat 账号：$user"

  # 4b. idealab provider key
  local key="${IDEALAB_API_KEY:-}"
  if [ -z "$key" ]; then
    read -r -s -p "  输入 idealab Anthropic 网关 API key: " key; echo
  fi
  [ -n "$key" ] || die "缺少 idealab API key。"

  # 4c. 写 workspace + personal 配置（personal 优先，workspace 兜底）
  node -e '
    const fs=require("fs"),p=require("path");
    const [home,kg,base,model,key]=process.argv.slice(1);
    const prov={models:[{id:model,enabled:true}],baseUrl:base,apiKey:key,enabled:true};
    const ws={knowledge:{git:kg},default:`Anthropic/${model}`,providers:{Anthropic:prov}};
    fs.writeFileSync(p.join(home,"config.json"),JSON.stringify(ws,null,2)+"\n");
  ' "$LOOPAT_HOME" "$KNOWLEDGE_GIT" "$IDEALAB_BASE" "$IDEALAB_MODEL" "$key"

  local pdir="$LOOPAT_HOME/personal/$user/.loopat"
  mkdir -p "$pdir"
  node -e '
    const fs=require("fs"),p=require("path");
    const [pdir,kg,base,model,key]=process.argv.slice(1);
    const cfg={knowledge:{git:kg},providers:{default:`Anthropic/${model}`,Anthropic:{models:[{id:model,enabled:true}],baseUrl:base,apiKey:key,enabled:true}}};
    fs.writeFileSync(p.join(pdir,"config.json"),JSON.stringify(cfg,null,2)+"\n");
  ' "$pdir" "$KNOWLEDGE_GIT" "$IDEALAB_BASE" "$IDEALAB_MODEL" "$key"
  ok "provider 已配（idealab / $IDEALAB_MODEL）"

  # 4d. vault ssh key（沙箱内 loop 用它访问 gitlab 拉 knowledge/notes 与各仓库）
  if [ -f "$GITLAB_SSH_KEY" ]; then
    local vssh="$pdir/vaults/default/mounts/home/.ssh"
    mkdir -p "$vssh"; chmod 700 "$vssh"
    cp "$GITLAB_SSH_KEY" "$vssh/id"; chmod 600 "$vssh/id"
    [ -f "$GITLAB_SSH_KEY.pub" ] && cp "$GITLAB_SSH_KEY.pub" "$vssh/id.pub"
    ok "vault key 就位（$(basename "$GITLAB_SSH_KEY")）"
  else
    warn "未找到 gitlab 私钥 $GITLAB_SSH_KEY —— knowledge/notes 在 UI 里会是空的；配好 key 后重跑本脚本即可。"
  fi

  launchctl kickstart -k "$DOMAIN/$LOOPAT_LABEL" 2>/dev/null || true
}

# ───────────── 5. cc-stand（构建 + 服务） ─────────────
ensure_cc_stand() {
  log "cc-stand 构建 + 常驻服务"
  if [ ! -d "$CC_STAND_DIR/.git" ]; then
    warn "克隆 cc-stand 到 $CC_STAND_DIR …"
    mkdir -p "$(dirname "$CC_STAND_DIR")"
    git clone "$CC_STAND_REPO" "$CC_STAND_DIR"
  fi
  ( cd "$CC_STAND_DIR" && command -v make >/dev/null 2>&1 && make build || go build -o cc-stand ./cmd/cc-stand )
  ok "cc-stand 已构建"

  # loopat token：cc-stand → loopat 的 Bearer 鉴权
  local token="${LOOPAT_API_TOKEN:-}"
  if [ -z "$token" ]; then
    warn "cc-stand 需要一个 loopat token（在 loopat UI → 设置 → API tokens 生成，la_ 开头）。"
    read -r -p "  粘贴 loopat token: " token || true
  fi

  # 写最小 config.yaml（仅在不存在时），三个 agent 指向本地 loopat
  mkdir -p "$HOME/.cc-stand"
  if [ ! -f "$HOME/.cc-stand/config.yaml" ]; then
    cat > "$HOME/.cc-stand/config.yaml" <<YAML
runtime:
    data_dir: $HOME/.cc-stand
    listen_interval: 1s
    server_addr: :8420
    reply_disclaimer: true
    reply_disclaimer_text: ——赛博小陟
agents:
    custom_agent:
        type: loopat
        permission_mode: bypassPermissions
        options: {api_key: $token, base_url: http://localhost:$LOOPAT_PORT}
    execution:
        type: loopat
        permission_mode: bypassPermissions
        options: {api_key: $token, base_url: http://localhost:$LOOPAT_PORT}
    subscription_proxy:
        type: loopat
        permission_mode: bypassPermissions
        options: {api_key: $token, base_url: http://localhost:$LOOPAT_PORT}
platforms:
    dingtalkdws:
        type: dingtalkdws
        options: {dws_bin: $HOME/.qoderwork/bin/dws}
subscriptions: []
YAML
    ok "已写最小 config.yaml（订阅请在 UI 里加）"
  else
    ok "已有 config.yaml，保留不动"
  fi

  ( cd "$CC_STAND_DIR" && ./deploy/install-launchd.sh install )
}

# ───────────── 收尾自检 ─────────────
healthcheck() {
  log "自检"
  curl -sf -o /dev/null -w '  loopat :%s -> http_%{http_code}\n' "$LOOPAT_PORT" "http://127.0.0.1:$LOOPAT_PORT/" || warn "loopat 未响应"
  curl -sf -o /dev/null -w '  cc-stand :8420 -> http_%{http_code}\n' "http://127.0.0.1:8420/api/status" 2>/dev/null || warn "cc-stand 未响应（首启可能还在拉起）"
  echo
  ok "完成！打开 cc-stand 控制台加订阅；loopat UI 在 http://localhost:$LOOPAT_PORT"
}

main() {
  preflight
  ensure_node
  ensure_podman
  ensure_loopat_service
  configure_loopat
  ensure_cc_stand
  healthcheck
}

main "$@"
