#!/usr/bin/env bash
set -euo pipefail

TAG="${RELEASE_TAG:-${CI_COMMIT_TAG:-${AONE_CI_TAG:-${CODEUP_CI_TAG:-}}}}"
if [ -z "$TAG" ]; then
  TAG="$(git describe --tags --exact-match 2>/dev/null || true)"
fi
if [ -z "$TAG" ]; then
  echo "release tag is required; set RELEASE_TAG or run from a tag checkout" >&2
  exit 2
fi
if [[ ! "$TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+([-.+][0-9A-Za-z.-]+)?$ ]]; then
  echo "invalid release tag: $TAG" >&2
  echo "expected semver tag like v2.0.1" >&2
  exit 2
fi
CURATED_RELEASE_NOTES="docs/releases/$TAG.md"
if [ ! -s "$CURATED_RELEASE_NOTES" ]; then
  echo "missing curated release notes: $CURATED_RELEASE_NOTES" >&2
  echo "write user-facing release notes before publishing; git commit messages are not a release note" >&2
  exit 2
fi

SITE_URL="${RELEASE_PAGES_SITE_URL:-https://cc-stand.io.alibaba-inc.com}"
OUT_DIR="${RELEASE_PAGES_OUT:-build/release-pages}"
HISTORY_BRANCH="${RELEASE_PAGES_BRANCH:-release-pages}"
HISTORY_DIR="${RELEASE_PAGES_BRANCH_DIR:-site}"
COMMIT_SHA="$(git rev-parse --short HEAD)"
WORK_DIR="$(mktemp -d)"

cleanup() {
  rm -rf "$WORK_DIR"
}
trap cleanup EXIT

push_history_branch() {
  local repo_dir="$1"
  local push_remote="$2"
  local target_branch="$3"
  local push_url="$push_remote"
  local max_attempts="${RELEASE_PAGES_PUSH_ATTEMPTS:-3}"

  if [[ "$push_remote" =~ ^https?://[^/@]+:[^/@]+@[^/]+(/.*)?$ ]]; then
    local scheme="${push_remote%%://*}"
    local without_scheme="${push_remote#*://}"
    local userinfo="${without_scheme%%@*}"
    local hostpath="${without_scheme#*@}"
    local host="${hostpath%%/*}"
    local git_dir
    git_dir="$(git -C "$repo_dir" rev-parse --git-dir)"
    case "$git_dir" in
      /*) ;;
      *) git_dir="$repo_dir/$git_dir" ;;
    esac
    local credential_file="$git_dir/cc-stand-credentials"

    push_url="${scheme}://${hostpath}"
    printf '%s://%s@%s\n' "$scheme" "$userinfo" "$host" > "$credential_file"
    chmod 600 "$credential_file"
    git -C "$repo_dir" config credential.helper "store --file=$credential_file"
    git -C "$repo_dir" config credential.useHttpPath false
  fi

  local attempt
  for attempt in $(seq 1 "$max_attempts"); do
    if git -C "$repo_dir" push "$push_url" "HEAD:$target_branch"; then
      return
    fi

    if [ "$attempt" -ge "$max_attempts" ]; then
      break
    fi

    echo "release-pages push failed; fetching latest $target_branch and rebasing before retry $((attempt + 1))/$max_attempts" >&2
    git -C "$repo_dir" fetch "$push_url" "$target_branch"
    git -C "$repo_dir" rebase FETCH_HEAD
  done

  echo "failed to push $target_branch after $max_attempts attempts" >&2
  exit 1
}

ensure_go() {
  if command -v go >/dev/null 2>&1; then
    return
  fi
  local go_version="${GO_VERSION:-1.25.0}"
  local os_name arch_name archive install_dir url
  os_name="$(uname -s | tr '[:upper:]' '[:lower:]')"
  case "$(uname -m)" in
    x86_64|amd64) arch_name="amd64" ;;
    aarch64|arm64) arch_name="arm64" ;;
    *)
      echo "unsupported Go bootstrap arch: $(uname -m)" >&2
      exit 2
      ;;
  esac
  archive="go${go_version}.${os_name}-${arch_name}.tar.gz"
  install_dir="${GO_BOOTSTRAP_DIR:-$WORK_DIR/go-bootstrap}"
  mkdir -p "$install_dir"
  echo "go not found; bootstrapping Go ${go_version} for ${os_name}/${arch_name}"
  for url in \
    "https://mirrors.aliyun.com/golang/$archive" \
    "https://go.dev/dl/$archive" \
    "https://dl.google.com/go/$archive"
  do
    if curl --connect-timeout 15 --max-time 240 -fSL "$url" -o "$WORK_DIR/$archive"; then
      tar -C "$install_dir" -xzf "$WORK_DIR/$archive"
      export PATH="$install_dir/go/bin:$PATH"
      go version
      return
    fi
  done
  echo "failed to download $archive" >&2
  exit 1
}

ensure_git_history() {
  if ! git rev-parse --is-shallow-repository >/dev/null 2>&1; then
    return
  fi
  if [ "$(git rev-parse --is-shallow-repository)" != "true" ]; then
    return
  fi

  local depth="${CONTRIBUTORS_GIT_DEPTH:-1000}"
  echo "repository is shallow; fetching history for release notes and contributors"
  if [ "$depth" = "full" ]; then
    git fetch --unshallow --tags --prune || echo "warning: full git history fetch failed; continuing with current checkout" >&2
  else
    git fetch --tags --prune --depth="$depth" || echo "warning: git history fetch failed; continuing with current checkout" >&2
  fi
}

ensure_git_history

if [ "${SKIP_RELEASE_BUILD:-0}" != "1" ]; then
  ensure_go
  export GOPROXY="${GOPROXY:-https://mirrors.aliyun.com/goproxy/,https://goproxy.cn,direct}"
  export GOSUMDB="${GOSUMDB:-off}"
  make release-all
fi

rm -rf "$OUT_DIR"
mkdir -p "$OUT_DIR"

if git ls-remote --exit-code --heads origin "$HISTORY_BRANCH" >/dev/null 2>&1; then
  git fetch origin "$HISTORY_BRANCH:refs/remotes/origin/$HISTORY_BRANCH"
  git archive --format=tar "origin/$HISTORY_BRANCH" "$HISTORY_DIR" | tar -x -C "$WORK_DIR"
  if [ -d "$WORK_DIR/$HISTORY_DIR" ]; then
    cp -R "$WORK_DIR/$HISTORY_DIR"/. "$OUT_DIR"/
  fi
fi

find page/aone-pages-skill -maxdepth 1 -type f -name '*.html' -exec cp {} "$OUT_DIR"/ \;
cp page/aone-pages-skill/telemetry.mjs "$OUT_DIR/telemetry.mjs"
if [ -f page/aone-pages-skill/contributors.json ]; then
  cp page/aone-pages-skill/contributors.json "$OUT_DIR/contributors.json"
fi
if [ -f web/public/favicon.svg ]; then
  cp web/public/favicon.svg "$OUT_DIR/favicon.svg"
fi
mkdir -p "$OUT_DIR/docs/user-guide"
cp docs/user-guide/*.md "$OUT_DIR/docs/user-guide/"
node web/scripts/render-docs.mjs "$OUT_DIR/docs.html"
if [ -f page/aone-pages-skill/contributors.overrides.json ]; then
  cp page/aone-pages-skill/contributors.overrides.json "$OUT_DIR/contributors.overrides.json"
fi
node scripts/generate-contributors.js --output "$OUT_DIR/contributors.json"

RELEASE_DIR="$OUT_DIR/releases/$TAG"
rm -rf "$RELEASE_DIR"
mkdir -p "$RELEASE_DIR"
cp dist/cc-stand-*.tar.gz dist/cc-stand-*.zip "$RELEASE_DIR"/
awk '$2 ~ /\.(tar\.gz|zip)$/ { print }' dist/checksums.txt > "$RELEASE_DIR/checksums.txt"
npm pack ./npm --pack-destination "$RELEASE_DIR"
(cd "$RELEASE_DIR" && shasum -a 256 *.tgz >> checksums.txt)

release_notes_file() {
  printf 'docs/releases/%s.md\n' "$1"
}

read_release_notes() {
  local tag="$1" notes_file
  notes_file="$(release_notes_file "$tag")"
  if [ -s "$notes_file" ]; then
    cat "$notes_file"
    return
  fi

  echo "missing curated release notes: $notes_file" >&2
  echo "write user-facing release notes before publishing; git commit messages are not a release note" >&2
  return 1
}

read_historical_notes() {
  local tag="$1" notes_file prev
  notes_file="$(release_notes_file "$tag")"
  if [ -s "$notes_file" ]; then
    cat "$notes_file"
    return
  fi

  # Older releases predate curated notes. Keep their existing generated
  # history available without allowing a new release to skip human-written notes.
  prev="$(git describe --tags --abbrev=0 "${tag}^" 2>/dev/null || true)"
  if [ -n "$prev" ]; then
    git log --oneline --no-merges "${prev}..${tag}" | sed 's/^[0-9a-f]* /- /'
  else
    git log --oneline --no-merges "${tag}" | sed 's/^[0-9a-f]* /- /'
  fi
}

NOTES_FILE="$WORK_DIR/release-notes.txt"
read_release_notes "$TAG" > "$NOTES_FILE"

TELEMETRY_STATS_FILE="$WORK_DIR/telemetry-stats.json"
node scripts/query-telemetry-stats.js "$TELEMETRY_STATS_FILE"

ALL_NOTES_FILE="$WORK_DIR/all-notes.json"
printf '{' > "$ALL_NOTES_FILE"
first=true
for t in $(git tag --sort=-v:refname | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+'); do
  body="$(read_historical_notes "$t")"
  if [ -z "$body" ]; then continue; fi
  escaped="$(printf '%s' "$body" | python3 -c 'import sys,json; print(json.dumps(sys.stdin.read()))')"
  if [ "$first" = true ]; then first=false; else printf ','; fi >> "$ALL_NOTES_FILE"
  printf '%s:%s' "$(printf '%s' "$t" | python3 -c 'import sys,json; print(json.dumps(sys.stdin.read()))')" "$escaped" >> "$ALL_NOTES_FILE"
done
printf '}' >> "$ALL_NOTES_FILE"

node - "$OUT_DIR" "$TAG" "$SITE_URL" "$COMMIT_SHA" "$NOTES_FILE" "$ALL_NOTES_FILE" "$TELEMETRY_STATS_FILE" <<'NODE'
const fs = require("fs");
const path = require("path");

const [outDir, tag, siteUrlRaw, commit, notesFile, allNotesFile, telemetryStatsFile] = process.argv.slice(2);
const siteUrl = siteUrlRaw.replace(/\/+$/, "");
const now = new Date().toISOString();
const notes = notesFile ? fs.readFileSync(notesFile, "utf8").trim() : "";
const allNotes = allNotesFile ? readJson(allNotesFile, {}) : {};

function readJson(file, fallback) {
  try {
    return JSON.parse(fs.readFileSync(file, "utf8"));
  } catch {
    return fallback;
  }
}

function fileSize(file) {
  return fs.statSync(file).size;
}

function checksumMap(releaseDir) {
  const map = new Map();
  const file = path.join(releaseDir, "checksums.txt");
  if (!fs.existsSync(file)) return map;
  for (const line of fs.readFileSync(file, "utf8").split(/\r?\n/)) {
    const m = line.match(/^([a-f0-9]{64})\s+(.+)$/i);
    if (m) map.set(m[2], m[1]);
  }
  return map;
}

function platformKey(name, version) {
  const prefix = `cc-stand-${version}-`;
  if (!name.startsWith(prefix)) return null;
  if (name.endsWith(".tar.gz")) return name.slice(prefix.length, -".tar.gz".length);
  if (name.endsWith(".zip")) return name.slice(prefix.length, -".zip".length);
  return null;
}

const releasesFile = path.join(outDir, "releases.json");
const oldReleases = readJson(releasesFile, []);
const telemetryStats = readJson(telemetryStatsFile, { available: false, reason: "not_generated" });
const releaseDir = path.join(outDir, "releases", tag);
const sums = checksumMap(releaseDir);
const names = fs.readdirSync(releaseDir)
  .filter((name) => fs.statSync(path.join(releaseDir, name)).isFile())
  .sort();

const files = names.map((name) => ({
  name,
  size: fileSize(path.join(releaseDir, name)),
  sha256: sums.get(name) || null,
  url: `${siteUrl}/releases/${tag}/${encodeURIComponent(name)}`,
}));

const downloads = {};
for (const file of files) {
  const key = platformKey(file.name, tag);
  if (key) downloads[key] = file.url;
}

const current = {
  version: tag,
  commit,
  pub_date: now,
  notes: notes || `cc-stand ${tag}`,
  downloads,
  files,
};

const releases = [current, ...oldReleases.filter((release) => release.version !== tag)];
for (const release of releases) {
  if (release === current) continue;
  const placeholder = `cc-stand ${release.version}`;
  if ((!release.notes || release.notes === placeholder) && allNotes[release.version]) {
    release.notes = allNotes[release.version].trim();
  }
}
fs.writeFileSync(releasesFile, `${JSON.stringify(releases, null, 2)}\n`);
fs.writeFileSync(path.join(outDir, "latest.json"), `${JSON.stringify(current, null, 2)}\n`);
fs.writeFileSync(path.join(outDir, "telemetry-stats.json"), `${JSON.stringify(telemetryStats, null, 2)}\n`);

function humanSize(bytes) {
  if (!Number.isFinite(bytes)) return "";
  const mb = bytes / 1024 / 1024;
  return `${mb.toFixed(mb >= 10 ? 0 : 1)} MB`;
}

function fileFor(key) {
  return current.files.find((file) => platformKey(file.name, tag) === key);
}

function downloadButton(key, label, sub, recommended = false) {
  const file = fileFor(key);
  const cls = recommended ? "dl-btn recommended" : "dl-btn";
  const icon = key.startsWith("windows")
    ? '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><rect x="2" y="3" width="20" height="14" rx="2" ry="2"/><line x1="8" y1="21" x2="16" y2="21"/><line x1="12" y1="17" x2="12" y2="21"/></svg>'
    : '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M18 3a3 3 0 0 0-3 3v12a3 3 0 0 0 3 3 3 3 0 0 0 3-3 3 3 0 0 0-3-3H6a3 3 0 0 0-3 3 3 3 0 0 0 3 3 3 3 0 0 0 3-3V6a3 3 0 0 0-3-3 3 3 0 0 0-3 3 3 3 0 0 0 3 3h12a3 3 0 0 0 3-3 3 3 0 0 0-3-3z"/></svg>';
  if (!file) {
    return `<span class="dl-btn disabled">${icon}<span class="dl-btn-text"><span class="label">${label}</span><span class="sub">暂未提供</span></span></span>`;
  }
  return `<a href="${file.url}" download class="${cls}">${icon}<span class="dl-btn-text"><span class="label">${label}</span><span class="sub">${sub} · ${humanSize(file.size)}</span></span></a>`;
}

function injectLatestDownloads() {
  const landingPath = path.join(outDir, "index.html");
  if (!fs.existsSync(landingPath)) return;
  let html = fs.readFileSync(landingPath, "utf8");
  const section = `<!-- Download -->
<section class="download" id="download">
  <div class="container">
    <div class="download-card">
      <h2 class="section-title" style="margin-bottom:8px;">Skills &amp; CLI</h2>
      <p>根据使用场景选择入口：由 Agent 代为安装并配置 WebUI，或在本地终端通过 CLI 启动 cc-stand。</p>
      <div class="install-options">
        <div class="install-option-card skill">
          <div>
            <span class="install-kicker">面向 Agent</span>
            <h3>cc-stand Skill</h3>
            <p>适用于已接入 AOne Agent 的环境。将下方指令发送给 Agent，由其通过 a1 获取 cc-stand skill，并完成 WebUI 可访问配置。</p>
            <div class="install-note">前提：Agent 运行环境已安装并登录 a1 CLI。<a class="install-card-link" href="https://open.aone.alibaba-inc.com/console/platform/cc-stand/skill/cc-stand" target="_blank" rel="noopener">查看 skill 页面</a></div>
          </div>
          <div class="send-agent-callout">
            <div class="send-agent-label">发送给 Agent</div>
            <div class="download-cli install-command send-agent-command">
              <code id="skill-agent-command">安装cc-stand skill并配置webui给我访问</code>
              <button class="command-copy" type="button" data-copy-command="#skill-agent-command">复制指令</button>
            </div>
          </div>
        </div>
        <div class="install-option-card cli">
          <div>
            <span class="install-kicker">面向本地终端</span>
            <h3>cc-stand CLI</h3>
            <p>适用于本机手动启动。npx 会从 Ali NPM 拉取启动器，检测并下载 cc-stand、按需自举 DWS CLI，然后启动 WebUI 和 daemon。</p>
            <div class="install-note">Claude Code 等本机 AI Agent 使用用户已安装的 CLI；登录授权在 WebUI 中完成，其他本机 AI Agent 可在设置中切换。已全局配置 Ali NPM registry 时，可运行 <code>npx @ali/cc-stand</code>。</div>
          </div>
          <div class="download-cli install-command">
            <code id="install-command">npx --registry=https://registry.anpm.alibaba-inc.com @ali/cc-stand</code>
            <button class="command-copy" type="button" data-copy-command="#install-command">复制</button>
          </div>
        </div>
      </div>
      <div class="group-links">
        <a class="group-link secondary" href="https://qr.dingtalk.com/action/joingroup?code=v1,k1,+UDkCrL0byZPqxwHA4BNElJGL1d2lNRDR1tBd2YPUME=&amp;_dt_no_comment=1&amp;origin=11" target="_blank" rel="noopener"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round"><path d="M7.9 20A9 9 0 1 0 4 16.1L2 22Z"/></svg>交流群一（已满）</a>
        <a class="group-link secondary" href="https://qr.dingtalk.com/action/joingroup?code=v1,k1,jm2EImUdaj9MhxG3i26g+EhE2D/6MM1QCwAvwnxU9Co=&amp;_dt_no_comment=1&amp;origin=11" target="_blank" rel="noopener"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round"><path d="M7.9 20A9 9 0 1 0 4 16.1L2 22Z"/></svg>交流群二（已满）</a>
        <a class="group-link" href="https://qr.dingtalk.com/action/joingroup?code=v1,k1,zH4zoqtzpBtcwzOU2xc6gEhE2D/6MM1QzTFT6aYWtKc=&amp;_dt_no_comment=1&amp;origin=11" target="_blank" rel="noopener"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round"><path d="M7.9 20A9 9 0 1 0 4 16.1L2 22Z"/></svg>交流群三</a>
      </div>
      <div class="download-cli-label">裸二进制仍保留给 CI、手动部署和高级用户，不作为普通入口。</div>
      <div style="display:flex;gap:14px;justify-content:center;flex-wrap:wrap;align-items:center;font-size:13px;">
        <a href="${siteUrl}/releases/" style="color:var(--text-muted);text-decoration:none;">发布历史 / 裸二进制</a>
        <a href="${siteUrl}/latest.json" style="color:var(--text-muted);text-decoration:none;">latest.json</a>
      </div>
    </div>
  </div>
</section>`;
  html = html.replace(/<!-- Download -->\s*<section(?:\s+class="download")?\s+id="download">[\s\S]*?<\/section>/, section);
  fs.writeFileSync(landingPath, html);
}

injectLatestDownloads();

if (notes) {
  fs.writeFileSync(path.join(releaseDir, "RELEASE.md"), `# ${tag}\n\n${notes}\n`);
}

function escapeHtml(s) {
  return s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
}

const NOTES_FOLD = 5;

function notesHtml(release) {
  if (!release.notes || release.notes === `cc-stand ${release.version}`) return "";
  const lines = release.notes.split("\n").filter(Boolean);
  const li = (l) => `<li>${escapeHtml(l.replace(/^- /, ""))}</li>`;
  if (lines.length <= NOTES_FOLD) {
    return `<ul class="notes">${lines.map(li).join("")}</ul>`;
  }
  const visible = lines.slice(0, NOTES_FOLD).map(li).join("");
  const hidden = lines.slice(NOTES_FOLD).map(li).join("");
  return `<ul class="notes">${visible}</ul><ul class="notes notes-hidden">${hidden}</ul><button class="notes-toggle" onclick="this.previousElementSibling.classList.toggle('notes-hidden');this.textContent=this.textContent.startsWith('展开')?'收起':'展开全部 ${lines.length} 条'">展开全部 ${lines.length} 条</button>`;
}

const rows = releases.map((release) => {
  const links = (release.files || [])
    .filter((file) => file.name.endsWith(".tar.gz") || file.name.endsWith(".zip") || file.name.endsWith(".tgz") || file.name === "checksums.txt")
    .map((file) => `<a href="${file.url}">${file.name}</a>`)
    .join("");
  return `<section class="release"><h2>${release.version}</h2><p>${release.pub_date || ""} · ${release.commit || ""}</p>${notesHtml(release)}<div class="files">${links}</div></section>`;
}).join("\n");

const releaseIndexHtml = `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>cc-stand Releases</title>
  <style>
    body{font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif;margin:0;background:#f8fafc;color:#111827}
    main{max-width:960px;margin:0 auto;padding:48px 24px}
    h1{font-size:40px;margin:0 0 8px}
    .lead{color:#4b5563;margin:0 0 32px}
    .release{background:white;border:1px solid #e5e7eb;border-radius:8px;padding:20px;margin:16px 0}
    .release h2{margin:0 0 6px;font-size:22px}
    .release p{margin:0 0 14px;color:#6b7280;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:13px}
    .notes{list-style:disc;padding-left:20px;margin:0 0 8px;font-size:12px;color:#6b7280}
    .notes li{margin:2px 0}
    .notes-hidden{display:none}
    .notes-toggle{background:none;border:none;color:#2563eb;cursor:pointer;font-size:12px;padding:0 0 0 20px;margin:0 0 14px}
    .files{display:grid;gap:8px}
    a{color:#2563eb;text-decoration:none;overflow-wrap:anywhere}
    a:hover{text-decoration:underline}
  </style>
</head>
<body>
  <main>
    <h1>cc-stand Releases</h1>
    <p class="lead">Latest: <a href="${siteUrl}/releases/${tag}/">${tag}</a> · <a href="${siteUrl}/latest.json">latest.json</a> · <a href="${siteUrl}/releases.json">releases.json</a></p>
    ${rows}
  </main>
</body>
</html>
`;
fs.mkdirSync(path.join(outDir, "releases"), { recursive: true });
fs.writeFileSync(path.join(outDir, "releases", "index.html"), releaseIndexHtml);

if (!fs.existsSync(path.join(outDir, "index.html"))) {
  fs.writeFileSync(path.join(outDir, "index.html"), releaseIndexHtml);
}
NODE

if [ "${PUSH_RELEASE_PAGES:-0}" = "1" ]; then
  AUTHOR_NAME="${GIT_AUTHOR_NAME:-$(git log -1 --format=%an)}"
  AUTHOR_EMAIL="${GIT_AUTHOR_EMAIL:-$(git log -1 --format=%ae)}"
  if git ls-remote --exit-code --heads origin "$HISTORY_BRANCH" >/dev/null 2>&1; then
    git worktree add "$WORK_DIR/history" "origin/$HISTORY_BRANCH"
  else
    git worktree add --detach "$WORK_DIR/history" HEAD
    git -C "$WORK_DIR/history" checkout --orphan "$HISTORY_BRANCH"
    git -C "$WORK_DIR/history" rm -rf . >/dev/null 2>&1 || true
  fi
  mkdir -p "$WORK_DIR/history/$HISTORY_DIR"
  rm -rf "$WORK_DIR/history/$HISTORY_DIR"
  mkdir -p "$WORK_DIR/history/$HISTORY_DIR"
  cp -R "$OUT_DIR"/. "$WORK_DIR/history/$HISTORY_DIR"/
  cat > "$WORK_DIR/history/README.md" <<EOF
# cc-stand release pages

This branch is generated by scripts/build-release-pages.sh.
Do not edit release artifacts here by hand.
EOF
  git -C "$WORK_DIR/history" config user.name "$AUTHOR_NAME"
  git -C "$WORK_DIR/history" config user.email "$AUTHOR_EMAIL"
  git -C "$WORK_DIR/history" add -A
  if git -C "$WORK_DIR/history" diff --cached --quiet; then
    echo "release-pages history unchanged"
  else
    git -C "$WORK_DIR/history" commit -m "release pages $TAG"
    PUSH_REMOTE="${RELEASE_PAGES_PUSH_REMOTE:-${CI_REPOSITORY_URL:-origin}}"
    push_history_branch "$WORK_DIR/history" "$PUSH_REMOTE" "$HISTORY_BRANCH"
  fi
fi

echo "release pages built: $OUT_DIR"
