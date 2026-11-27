#!/usr/bin/env bash
set -euo pipefail

REGISTRY="${NPM_REGISTRY:-https://registry.anpm.alibaba-inc.com}"
PACKAGE_DIR="${NPM_PACKAGE_DIR:-npm}"
PACKAGE_NAME="$(node -p "require('./${PACKAGE_DIR}/package.json').name")"
PACKAGE_VERSION="$(node -p "require('./${PACKAGE_DIR}/package.json').version")"
USERCONFIG=""

cleanup() {
  if [ -n "$USERCONFIG" ]; then
    rm -f "$USERCONFIG"
  fi
}
trap cleanup EXIT

if npm view "${PACKAGE_NAME}@${PACKAGE_VERSION}" version --registry="$REGISTRY" >/dev/null 2>&1; then
  echo "${PACKAGE_NAME}@${PACKAGE_VERSION} already published; skip npm publish"
  exit 0
fi

if [ -n "${NPM_PUBLISH_TOKEN:-}" ]; then
  USERCONFIG="$(mktemp)"
  registry_host="${REGISTRY#http://}"
  registry_host="${registry_host#https://}"
  registry_host="${registry_host%/}"
  printf '//%s/:_authToken=%s\n' "$registry_host" "$NPM_PUBLISH_TOKEN" > "$USERCONFIG"
  npm publish "./${PACKAGE_DIR}" --registry="$REGISTRY" --userconfig "$USERCONFIG"
else
  npm publish "./${PACKAGE_DIR}" --registry="$REGISTRY"
fi
