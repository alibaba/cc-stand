#!/usr/bin/env bash
set -euo pipefail

make_version="$(sed -n 's/^VERSION[[:space:]]*:=[[:space:]]*//p' Makefile | head -n 1)"

if [ -z "$make_version" ]; then
  echo "Makefile VERSION is missing" >&2
  exit 1
fi

if [[ ! "$make_version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+([-.+][0-9A-Za-z.-]+)?$ ]]; then
  echo "Makefile VERSION must look like v1.4.0-beta.3, got: $make_version" >&2
  exit 1
fi

package_version="${make_version#v}"
failed=0

check_equals() {
  local label="$1"
  local got="$2"
  local want="$3"
  if [ "$got" != "$want" ]; then
    echo "$label version mismatch: got '$got', want '$want'" >&2
    failed=1
  fi
}

json_version() {
  node -e 'const fs=require("fs"); const p=process.argv[1]; console.log(JSON.parse(fs.readFileSync(p, "utf8")).version || "")' "$1"
}

cargo_toml_version="$(sed -n 's/^version[[:space:]]*=[[:space:]]*"\([^"]*\)".*/\1/p' desktop/src-tauri/Cargo.toml | head -n 1)"
cargo_lock_version="$(perl -0ne 'print "$1\n" if /name = "cc-stand-desktop"\nversion = "([^"]+)"/' desktop/src-tauri/Cargo.lock)"

check_equals "desktop/src-tauri/tauri.conf.json" "$(json_version desktop/src-tauri/tauri.conf.json)" "$package_version"
check_equals "desktop/package.json" "$(json_version desktop/package.json)" "$package_version"
check_equals "desktop/src-tauri/Cargo.toml" "$cargo_toml_version" "$package_version"
check_equals "desktop/src-tauri/Cargo.lock" "$cargo_lock_version" "$package_version"
check_equals "web/package.json" "$(json_version web/package.json)" "$package_version"
check_equals "npm/package.json" "$(json_version npm/package.json)" "$package_version"

if [ "$failed" -ne 0 ]; then
  echo "run: scripts/sync-version.sh $make_version" >&2
  exit 1
fi

echo "versions are consistent: $make_version"
