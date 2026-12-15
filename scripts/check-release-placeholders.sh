#!/usr/bin/env bash
# The public repo slug is a placeholder until the owner confirms it. Go reads it
# from internal/distribution.DefaultRepoSlug; JS/TS/shell cannot import that, so
# each copy is pinned here. One line to change everywhere, and drift fails CI.
set -euo pipefail

cd "$(dirname "$0")/.."

slug=$(sed -n 's/^const DefaultRepoSlug = "\([^"]*\)".*/\1/p' internal/distribution/distribution.go)
if [ -z "$slug" ]; then
	echo "check-release-placeholders: cannot read DefaultRepoSlug from internal/distribution/distribution.go" >&2
	exit 2
fi

failures=0
check() {
	file=$1
	if grep -qF "$slug" "$file"; then
		printf 'check-release-placeholders: ok: %s carries %s\n' "$file" "$slug"
	else
		printf 'check-release-placeholders: ERROR: %s does not carry the placeholder %s\n' "$file" "$slug" >&2
		failures=$((failures + 1))
	fi
}

check npm/install.js
check web/src/lib/reply-disclaimer.ts
check scripts/build-public-pages.sh

if [ "$failures" -ne 0 ]; then
	echo "check-release-placeholders: $failures failure(s); keep every copy equal to DefaultRepoSlug" >&2
	exit 1
fi
