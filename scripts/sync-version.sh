#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: scripts/sync-version.sh vX.Y.Z[-prerelease]

Updates the repository release version in every package metadata file.
The Makefile keeps the leading "v"; package metadata uses the bare semver.
EOF
}

if [ "${1:-}" = "-h" ] || [ "${1:-}" = "--help" ]; then
  usage
  exit 0
fi

if [ "$#" -ne 1 ]; then
  usage >&2
  exit 2
fi

TAG_VERSION="$1"
if [[ ! "$TAG_VERSION" =~ ^v?[0-9]+\.[0-9]+\.[0-9]+([-.+][0-9A-Za-z.-]+)?$ ]]; then
  echo "invalid version: $TAG_VERSION" >&2
  echo "expected semver like v1.4.0-beta.3" >&2
  exit 2
fi

case "$TAG_VERSION" in
  v*) ;;
  *) TAG_VERSION="v$TAG_VERSION" ;;
esac
PACKAGE_VERSION="${TAG_VERSION#v}"

export TAG_VERSION PACKAGE_VERSION

perl -0pi -e 's/^(VERSION\s*:=\s*)v?[0-9]+\.[0-9]+\.[0-9]+(?:[-.+][0-9A-Za-z.-]+)?$/$1$ENV{TAG_VERSION}/m' Makefile

for file in \
  desktop/src-tauri/tauri.conf.json \
  desktop/package.json \
  web/package.json \
  npm/package.json
do
  perl -0pi -e 's/("version"\s*:\s*")[^"]+(")/$1$ENV{PACKAGE_VERSION}$2/' "$file"
done

perl -0pi -e 's/^version\s*=\s*"[^"]+"/version = "$ENV{PACKAGE_VERSION}"/m' desktop/src-tauri/Cargo.toml
perl -0pi -e 's/(name = "cc-stand-desktop"\nversion = ")[^"]+(")/$1$ENV{PACKAGE_VERSION}$2/' desktop/src-tauri/Cargo.lock

echo "synced release version: $TAG_VERSION"
