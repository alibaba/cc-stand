#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TEST_DIR="$(mktemp -d)"

cleanup() {
  rm -rf "$TEST_DIR"
}
trap cleanup EXIT

run_with_timeout() {
  local timeout_seconds="$1"
  local output_file="$2"
  shift 2

  "$@" >"$output_file" 2>&1 &
  local child_pid=$!
  (
    sleep "$timeout_seconds"
    if kill -0 "$child_pid" 2>/dev/null; then
      echo "test timed out after ${timeout_seconds}s" >>"$output_file"
      kill "$child_pid" 2>/dev/null || true
    fi
  ) &
  local watchdog_pid=$!
  local status=0
  wait "$child_pid" || status=$?
  kill "$watchdog_pid" 2>/dev/null || true
  wait "$watchdog_pid" 2>/dev/null || true
  return "$status"
}

AUTHORITATIVE_REMOTE="$TEST_DIR/authoritative.git"
STALE_MIRROR="$TEST_DIR/stale-mirror.git"
SEED_REPO="$TEST_DIR/seed"
CONCURRENT_REPO="$TEST_DIR/concurrent"
CHECKOUT="$TEST_DIR/checkout"
FAKE_BIN="$TEST_DIR/bin"
REAL_NODE="$(command -v node)"

git init --bare -q "$AUTHORITATIVE_REMOTE"
git --git-dir="$AUTHORITATIVE_REMOTE" config core.hooksPath /dev/null
git init -q "$SEED_REPO"
git -C "$SEED_REPO" config core.hooksPath /dev/null
git -C "$SEED_REPO" config user.name "cc-stand test"
git -C "$SEED_REPO" config user.email "cc-stand@example.test"
git -C "$SEED_REPO" checkout -q -b release-pages
mkdir -p "$SEED_REPO/site"
printf '{"available":true,"source":"old"}\n' > "$SEED_REPO/site/telemetry-stats.json"
printf '{"contributors":["initial"]}\n' > "$SEED_REPO/site/contributors.json"
git -C "$SEED_REPO" add site
git -C "$SEED_REPO" commit -q -m "seed release pages"
git -C "$SEED_REPO" remote add origin "$AUTHORITATIVE_REMOTE"
git -C "$SEED_REPO" push -q origin release-pages
git --git-dir="$AUTHORITATIVE_REMOTE" symbolic-ref HEAD refs/heads/release-pages

git -c core.hooksPath=/dev/null clone -q --bare "$AUTHORITATIVE_REMOTE" "$STALE_MIRROR"
printf '{"source":"authoritative-only"}\n' > "$SEED_REPO/site/authoritative-only.json"
git -C "$SEED_REPO" add site/authoritative-only.json
git -C "$SEED_REPO" commit -q -m "authoritative release pages update"
git -C "$SEED_REPO" push -q origin release-pages
git init -q "$CHECKOUT"
git -C "$CHECKOUT" config core.hooksPath /dev/null
git -C "$CHECKOUT" remote add origin "$STALE_MIRROR"
mkdir -p "$CHECKOUT/scripts"
if [ -n "${REFRESH_TELEMETRY_SCRIPT_REF:-}" ]; then
  git -C "$ROOT_DIR" show "$REFRESH_TELEMETRY_SCRIPT_REF:scripts/refresh-telemetry-stats.sh" > "$CHECKOUT/scripts/refresh-telemetry-stats.sh"
else
  cp "$ROOT_DIR/scripts/refresh-telemetry-stats.sh" "$CHECKOUT/scripts/refresh-telemetry-stats.sh"
fi
chmod +x "$CHECKOUT/scripts/refresh-telemetry-stats.sh"
git -c core.hooksPath=/dev/null clone -q "$AUTHORITATIVE_REMOTE" "$CONCURRENT_REPO"
git -C "$CONCURRENT_REPO" config core.hooksPath /dev/null
git -C "$CONCURRENT_REPO" config user.name "cc-stand test"
git -C "$CONCURRENT_REPO" config user.email "cc-stand@example.test"
git -C "$CONCURRENT_REPO" checkout -q release-pages

mkdir -p "$FAKE_BIN"
cat > "$FAKE_BIN/node" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

case "$1" in
  scripts/query-telemetry-stats.js)
    printf '{"contributors":["concurrent"]}\n' > "$TEST_CONCURRENT_REPO/site/contributors.json"
    git -C "$TEST_CONCURRENT_REPO" add site/contributors.json
    git -C "$TEST_CONCURRENT_REPO" commit -q -m "concurrent contributor refresh"
    git -C "$TEST_CONCURRENT_REPO" push -q origin release-pages
    printf '{"available":true,"source":"fresh"}\n' > "$2"
    exit 0
    ;;
  -e)
    exec "$TEST_REAL_NODE" "$@"
    ;;
  *)
    echo "unexpected node invocation: $1" >&2
    exit 64
    ;;
esac
EOF
chmod +x "$FAKE_BIN/node"

run_refresh() {
  (
    cd "$CHECKOUT"
    PATH="$FAKE_BIN:$PATH" \
    TEST_CONCURRENT_REPO="$CONCURRENT_REPO" \
    TEST_REAL_NODE="$REAL_NODE" \
    PUSH_RELEASE_PAGES=1 \
    RELEASE_PAGES_PUSH_REMOTE="$AUTHORITATIVE_REMOTE" \
    RELEASE_PAGES_OUT="$TEST_DIR/out" \
    GIT_AUTHOR_NAME="cc-stand test" \
    GIT_AUTHOR_EMAIL="cc-stand@example.test" \
    ./scripts/refresh-telemetry-stats.sh
  )
}

if ! run_with_timeout 20 "$TEST_DIR/script.out" run_refresh
then
  cat "$TEST_DIR/script.out" >&2
  echo "expected telemetry refresh to preserve the concurrent authoritative update" >&2
  exit 1
fi

git --git-dir="$AUTHORITATIVE_REMOTE" show release-pages:site/telemetry-stats.json > "$TEST_DIR/telemetry.json"
git --git-dir="$AUTHORITATIVE_REMOTE" show release-pages:site/contributors.json > "$TEST_DIR/contributors.json"
git --git-dir="$AUTHORITATIVE_REMOTE" show release-pages:site/authoritative-only.json > "$TEST_DIR/authoritative-only.json"
grep -Fq '"source":"fresh"' "$TEST_DIR/telemetry.json"
grep -Fq '"contributors":["concurrent"]' "$TEST_DIR/contributors.json"
grep -Fq '"source":"authoritative-only"' "$TEST_DIR/authoritative-only.json"

echo "PASS: refresh uses the authoritative remote and preserves existing and concurrent release-pages changes"
