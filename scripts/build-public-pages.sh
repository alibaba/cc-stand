#!/usr/bin/env bash
# Build the static release site: per-tag artifacts, latest.json, releases.json,
# the release history page and the user guides.
#
# Release builds consume local dist/ archives and curated notes. Pages sets
# PUBLISHED_RELEASE_DIR to mirror the uploaded artifacts and metadata verbatim.
# GLOBAL_SITE_DIR supplies the homepage independently of the release source.
set -euo pipefail

TAG="${RELEASE_TAG:-${GITHUB_REF_NAME:-}}"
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
if [ -z "${PUBLISHED_RELEASE_DIR:-}" ] && [ ! -s "$CURATED_RELEASE_NOTES" ]; then
  echo "missing curated release notes: $CURATED_RELEASE_NOTES" >&2
  echo "write user-facing release notes before publishing; git commit messages are not a release note" >&2
  exit 2
fi

# Fallback only for local runs; CI passes GITHUB_REPOSITORY.
# Must match internal/distribution.DefaultRepoSlug (checked by
# scripts/check-release-placeholders.sh).
REPO_SLUG="${GITHUB_REPOSITORY:-alibaba/cc-stand}"
SITE_URL="${RELEASE_PAGES_SITE_URL:-https://github.com/${REPO_SLUG}}"
DOWNLOAD_BASE="${RELEASE_DOWNLOAD_BASE_URL:-https://github.com/${REPO_SLUG}/releases/download}"
OUT_DIR="${RELEASE_PAGES_OUT:-build/release-pages}"
COMMIT_SHA=""
if [ -z "${PUBLISHED_RELEASE_DIR:-}" ]; then
  COMMIT_SHA="$(git rev-parse --short HEAD)"
fi

rm -rf "$OUT_DIR"
mkdir -p "$OUT_DIR"

if [ -n "${GLOBAL_SITE_DIR:-}" ] && [ -d "$GLOBAL_SITE_DIR" ]; then
  cp -R "$GLOBAL_SITE_DIR"/. "$OUT_DIR"/
fi

if [ -f web/public/favicon.svg ]; then
  cp web/public/favicon.svg "$OUT_DIR/favicon.svg"
fi
mkdir -p "$OUT_DIR/docs/user-guide"
cp docs/user-guide/*.md "$OUT_DIR/docs/user-guide/"
if [ -n "${GLOBAL_SITE_DIR:-}" ] || [ -n "${PUBLISHED_RELEASE_DIR:-}" ]; then
  node web/scripts/render-docs.mjs "$OUT_DIR/docs.html" --pages
else
  node web/scripts/render-docs.mjs "$OUT_DIR/docs.html"
fi

RELEASE_DIR="$OUT_DIR/releases/$TAG"
rm -rf "$RELEASE_DIR"
mkdir -p "$RELEASE_DIR"
if [ -n "${PUBLISHED_RELEASE_DIR:-}" ]; then
  node scripts/prepare-pages.mjs "$PUBLISHED_RELEASE_DIR" "$OUT_DIR" "$TAG" "$DOWNLOAD_BASE"
else
  cp dist/cc-stand-*.tar.gz dist/cc-stand-*.zip "$RELEASE_DIR"/
  awk '$2 ~ /\.(tar\.gz|zip)$/ { print }' dist/checksums.txt > "$RELEASE_DIR/checksums.txt"
  npm pack ./npm --pack-destination "$RELEASE_DIR"
  (cd "$RELEASE_DIR" && shasum -a 256 -- *.tgz >> checksums.txt)
fi

export TAG OUT_DIR SITE_URL DOWNLOAD_BASE COMMIT_SHA

node - <<'NODE'
const fs = require("fs");
const path = require("path");

const { TAG, OUT_DIR, SITE_URL, DOWNLOAD_BASE, COMMIT_SHA } = process.env;
const outDir = OUT_DIR;
const published = Boolean(process.env.PUBLISHED_RELEASE_DIR);
const siteUrl = published ? ".." : SITE_URL.replace(/\/+$/, "");
const downloadBase = DOWNLOAD_BASE.replace(/\/+$/, "");
const now = new Date().toISOString();

function readJson(file, fallback) {
  try {
    return JSON.parse(fs.readFileSync(file, "utf8"));
  } catch {
    return fallback;
  }
}

function readNotes(tag) {
  const file = path.join("docs", "releases", `${tag}.md`);
  if (!fs.existsSync(file)) return "";
  return fs.readFileSync(file, "utf8").trim();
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

function buildManifest() {
  const releaseDir = path.join(outDir, "releases", TAG);
  const sums = checksumMap(releaseDir);
  const names = fs.readdirSync(releaseDir)
    .filter((name) => fs.statSync(path.join(releaseDir, name)).isFile())
    .sort();

  const files = names.map((name) => ({
    name,
    size: fileSize(path.join(releaseDir, name)),
    sha256: sums.get(name) || null,
    url: `${downloadBase}/${TAG}/${encodeURIComponent(name)}`,
  }));

  const downloads = {};
  for (const file of files) {
    const key = platformKey(file.name, TAG);
    if (key) downloads[key] = file.url;
  }

  return {
    version: TAG,
    commit: COMMIT_SHA,
    pub_date: now,
    notes: readNotes(TAG) || `cc-stand ${TAG}`,
    downloads,
    files,
  };
}

const releasesFile = path.join(outDir, "releases.json");
const oldReleases = readJson(releasesFile, []);
const manifest = path.join(outDir, "latest.json");
const current = published ? JSON.parse(fs.readFileSync(manifest, "utf8")) : buildManifest();

const releases = [current, ...oldReleases.filter((release) => release.version !== TAG)];
for (const release of releases) {
  if (release === current) continue;
  const placeholder = `cc-stand ${release.version}`;
  if (!release.notes || release.notes === placeholder) {
    const notes = readNotes(release.version);
    if (notes) release.notes = notes;
  }
}
fs.writeFileSync(releasesFile, `${JSON.stringify(releases, null, 2)}\n`);
if (!published) fs.writeFileSync(manifest, `${JSON.stringify(current, null, 2)}\n`);

function escapeHtml(s) {
  return s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
}

const NOTES_FOLD = 5;

function notesHtml(release) {
  if (!release.notes || release.notes === `cc-stand ${release.version}`) return "";
  const lines = release.notes.split("\n").filter(Boolean);
  const li = (l) => `<li>${escapeHtml(l.replace(/^[-*] /, ""))}</li>`;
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
  return `<section class="release"><h2>${release.version}</h2><p>${escapeHtml(release.pub_date || "")} · ${escapeHtml(release.commit || "")}</p>${notesHtml(release)}<div class="files">${links}</div></section>`;
}).join("\n");

const tagURL = published ? `${downloadBase.replace(/\/download$/, "/tag")}/${TAG}` : `${siteUrl}/releases/${TAG}/`;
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
    <p class="lead">Latest: <a href="${tagURL}">${TAG}</a> · <a href="${siteUrl}/latest.json">latest.json</a> · <a href="${siteUrl}/releases.json">releases.json</a></p>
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

echo "release pages built: $OUT_DIR"
