#!/usr/bin/env bash
set -euo pipefail

OUT_DIR="${RELEASE_PAGES_OUT:-build/release-pages}"
HISTORY_BRANCH="${RELEASE_PAGES_BRANCH:-release-pages}"
HISTORY_DIR="${RELEASE_PAGES_BRANCH_DIR:-site}"
WORK_DIR="$(mktemp -d)"
PUSH_CREDENTIAL_FILE=""
PREPARED_PUSH_REMOTE=""

cleanup() {
  rm -rf "$WORK_DIR"
}
trap cleanup EXIT

prepare_push_remote() {
  local raw_push_remote="$1"

  if [[ "$raw_push_remote" =~ ^https?://[^/@]+:[^/@]+@[^/]+(/.*)?$ ]]; then
    local scheme="${raw_push_remote%%://*}"
    local without_scheme="${raw_push_remote#*://}"
    local userinfo="${without_scheme%%@*}"
    local hostpath="${without_scheme#*@}"
    local host="${hostpath%%/*}"

    PUSH_CREDENTIAL_FILE="$WORK_DIR/cc-stand-credentials"
    printf '%s://%s@%s\n' "$scheme" "$userinfo" "$host" > "$PUSH_CREDENTIAL_FILE"
    chmod 600 "$PUSH_CREDENTIAL_FILE"
    PREPARED_PUSH_REMOTE="${scheme}://${hostpath}"
    return
  fi

  PREPARED_PUSH_REMOTE="$raw_push_remote"
}

git_with_push_credentials() {
  if [ -n "$PUSH_CREDENTIAL_FILE" ]; then
    git -c "credential.helper=store --file=$PUSH_CREDENTIAL_FILE" -c credential.useHttpPath=false "$@"
  else
    git "$@"
  fi
}

fetch_history_branch() {
  local remote="$1"
  local target_branch="$2"
  local remote_ref="$3"

  git_with_push_credentials fetch "$remote" "$target_branch:$remote_ref"
}

push_history_branch() {
  local repo_dir="$1"
  local push_remote="$2"
  local target_branch="$3"
  local remote_ref="$4"
  local telemetry_snapshot="$5"
  local max_attempts="${RELEASE_PAGES_PUSH_ATTEMPTS:-3}"
  local attempt

  for attempt in $(seq 1 "$max_attempts"); do
    if git_with_push_credentials -C "$repo_dir" push "$push_remote" "HEAD:$target_branch"; then
      return
    fi

    if [ "$attempt" -ge "$max_attempts" ]; then
      break
    fi

    echo "release-pages push failed; fetching latest $target_branch and retrying $((attempt + 1))/$max_attempts" >&2
    fetch_history_branch "$push_remote" "$target_branch" "$remote_ref"
    git -C "$repo_dir" reset --hard "$remote_ref" >/dev/null
    cp "$telemetry_snapshot" "$repo_dir/$HISTORY_DIR/telemetry-stats.json"
    git -C "$repo_dir" add "$HISTORY_DIR/telemetry-stats.json"

    if git -C "$repo_dir" diff --cached --quiet; then
      echo "telemetry stats already present on latest $target_branch"
      return
    fi

    git -C "$repo_dir" commit -m "refresh telemetry stats"
  done

  echo "failed to push $target_branch after $max_attempts attempts" >&2
  exit 1
}

PUSH_ENABLED="${PUSH_RELEASE_PAGES:-0}"
if [ "$PUSH_ENABLED" = "1" ]; then
  RAW_PUSH_REMOTE="${RELEASE_PAGES_PUSH_REMOTE:-${CI_REPOSITORY_URL:-origin}}"
  prepare_push_remote "$RAW_PUSH_REMOTE"
  HISTORY_REMOTE="$PREPARED_PUSH_REMOTE"
  HISTORY_REMOTE_REF="refs/remotes/release-pages-source/$HISTORY_BRANCH"
else
  HISTORY_REMOTE="origin"
  HISTORY_REMOTE_REF="refs/remotes/origin/$HISTORY_BRANCH"
fi

if ! git_with_push_credentials ls-remote --exit-code --heads "$HISTORY_REMOTE" "$HISTORY_BRANCH" >/dev/null 2>&1; then
  echo "release pages branch not found: $HISTORY_BRANCH" >&2
  exit 2
fi

fetch_history_branch "$HISTORY_REMOTE" "$HISTORY_BRANCH" "$HISTORY_REMOTE_REF"
git worktree add "$WORK_DIR/history" "$HISTORY_REMOTE_REF" >/dev/null

SITE_DIR="$WORK_DIR/history/$HISTORY_DIR"
if [ ! -d "$SITE_DIR" ]; then
  echo "release pages site dir not found: $HISTORY_BRANCH:$HISTORY_DIR" >&2
  exit 2
fi

node scripts/query-telemetry-stats.js "$SITE_DIR/telemetry-stats.json"

if [ "${TELEMETRY_REFRESH_ALLOW_UNAVAILABLE:-0}" != "1" ]; then
  if ! node -e 'const fs=require("fs"); const file=process.argv[1]; const stats=JSON.parse(fs.readFileSync(file,"utf8")); if (!stats.available) { const detail=String(stats.detail || "").replace(/[\r\n]+/g, " ").slice(0, 240); console.error(`telemetry stats unavailable: ${stats.reason || "unknown"}${detail ? `: ${detail}` : ""}`); process.exit(1); }' "$SITE_DIR/telemetry-stats.json"; then
    echo "keep existing release-pages telemetry-stats.json unchanged" >&2
    exit 1
  fi
fi

TELEMETRY_SNAPSHOT="$WORK_DIR/telemetry-stats.json"
cp "$SITE_DIR/telemetry-stats.json" "$TELEMETRY_SNAPSHOT"

rm -rf "$OUT_DIR"
mkdir -p "$OUT_DIR"
cp -R "$SITE_DIR"/. "$OUT_DIR"/

AUTHOR_NAME="${GIT_AUTHOR_NAME:-$(git log -1 --format=%an)}"
AUTHOR_EMAIL="${GIT_AUTHOR_EMAIL:-$(git log -1 --format=%ae)}"
git -C "$WORK_DIR/history" config user.name "$AUTHOR_NAME"
git -C "$WORK_DIR/history" config user.email "$AUTHOR_EMAIL"
git -C "$WORK_DIR/history" add "$HISTORY_DIR/telemetry-stats.json"

if git -C "$WORK_DIR/history" diff --cached --quiet; then
  echo "telemetry stats unchanged"
  exit 0
fi

git -C "$WORK_DIR/history" commit -m "refresh telemetry stats"

if [ "$PUSH_ENABLED" = "1" ]; then
  push_history_branch "$WORK_DIR/history" "$HISTORY_REMOTE" "$HISTORY_BRANCH" "$HISTORY_REMOTE_REF" "$TELEMETRY_SNAPSHOT"
else
  echo "telemetry stats refreshed locally: $OUT_DIR/telemetry-stats.json"
  echo "set PUSH_RELEASE_PAGES=1 to push $HISTORY_BRANCH"
fi
