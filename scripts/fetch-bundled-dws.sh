#!/usr/bin/env bash
# 按 internal/bundledws/pinned.json 下载钉住版本的 DWS 官方二进制到
# internal/bundledws/assets/<platform>/dws（gitignore，不入库）。
#
# 校验：归档 SHA256 与钉住值一致（值取自 DWS release 的 checksums.txt），
# 解出的裸二进制 SHA256 再与 binary_sha256 比对，任何不符立即失败。
#
# 幂等：目标文件已存在且 SHA256 匹配时直接跳过；归档按内容缓存在
# internal/bundledws/assets/downloads/。
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
MANIFEST="$ROOT/internal/bundledws/pinned.json"
ASSETS_DIR="$ROOT/internal/bundledws/assets"
DOWNLOADS_DIR="$ASSETS_DIR/downloads"

command -v python3 >/dev/null 2>&1 || {
  echo "fetch-bundled-dws: 需要 python3 解析 pinned.json" >&2
  exit 1
}
command -v curl >/dev/null 2>&1 || {
  echo "fetch-bundled-dws: 需要 curl 下载 DWS release 资产" >&2
  exit 1
}

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

mkdir -p "$DOWNLOADS_DIR"

while IFS=$'\t' read -r platform version release_base archive archive_sha binary_sha; do
  binary_name="dws"
  if [[ "$platform" == windows_* ]]; then
    binary_name="dws.exe"
  fi
  dest="$ASSETS_DIR/$platform/$binary_name"
  if [ -f "$dest" ] && [ "$(sha256_of "$dest")" = "$binary_sha" ]; then
    echo "fetch-bundled-dws: $platform dws v$version 已就绪，跳过"
    continue
  fi

  tarball="$DOWNLOADS_DIR/$archive"
  if [ ! -f "$tarball" ] || [ "$(sha256_of "$tarball")" != "$archive_sha" ]; then
    # GitHub release tag 带 v 前缀（v1.0.57），pinned.json 里存裸版本号。
    url="$release_base/v$version/$archive"
    echo "fetch-bundled-dws: 下载 $url"
    tmp="$tarball.tmp.$$"
    trap 'rm -f "$tmp"' EXIT
    curl -fsSL --retry 3 -o "$tmp" "$url"
    actual="$(sha256_of "$tmp")"
    if [ "$actual" != "$archive_sha" ]; then
      echo "fetch-bundled-dws: $archive sha256 不符: 期望 $archive_sha，实际 $actual" >&2
      exit 1
    fi
    mv "$tmp" "$tarball"
    trap - EXIT
  fi

  mkdir -p "$ASSETS_DIR/$platform"
  staging="$dest.tmp.$$"
  if [[ "$archive" == *.zip ]]; then
    # Windows 归档为 dws-windows-<arch>.zip，根目录含 dws.exe。
    python3 - "$tarball" "$staging" <<'PY'
import sys, zipfile

with zipfile.ZipFile(sys.argv[1]) as z:
    data = z.read("dws.exe")
with open(sys.argv[2], "wb") as f:
    f.write(data)
PY
  else
    # linux 归档条目为裸 dws，darwin 归档为 ./dws；GNU tar 不做名称规范化，需兼容两种布局。
    if ! tar -xzOf "$tarball" dws > "$staging" 2>/dev/null; then
      tar -xzOf "$tarball" ./dws > "$staging"
    fi
  fi
  actual="$(sha256_of "$staging")"
  if [ "$actual" != "$binary_sha" ]; then
    rm -f "$staging"
    echo "fetch-bundled-dws: $platform 裸二进制 sha256 不符: 期望 $binary_sha，实际 $actual" >&2
    exit 1
  fi
  chmod 755 "$staging"
  mv "$staging" "$dest"
  echo "fetch-bundled-dws: $platform dws v$version 已安装到 $dest"
done < <(python3 - "$MANIFEST" <<'PY'
import json, sys
with open(sys.argv[1], encoding="utf-8") as f:
    m = json.load(f)
for key, a in m["assets"].items():
    print("\t".join([key, m["version"], m["release_base"],
                     a["archive"], a["archive_sha256"], a["binary_sha256"]]))
PY
)

echo "fetch-bundled-dws: done"
