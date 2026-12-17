#!/bin/sh
# Gate for the public tree: internal-only endpoints, account identifiers, distribution
# IDs and removed internal artifacts must not come back.
# Ordinary personal names, nicknames, employee numbers, contribution and Owner attribution
# are allowed in the current tree; no name-denial pattern is used.
# This checks the current index only. Ordinary historical identity, addresses
# and business examples are allowed; check-high-risk-history.py is separate.
#
# Rules run over `git ls-files` (the committed public surface). Vendor, build
# output and installed dependencies are scanned only through the artifact rule,
# which looks for tracked files instead of grepping their contents.
#
# Each rule has an explicit allowlist. An allowlist entry names the file and the
# exact rule it exempts, so a new match in the same file still fails. Internal
# implementations live in the internal repository's overlay branch and are
# synced into internal build trees only; none of them may be tracked here.
set -eu

SCRIPT_DIR=$(CDPATH= cd "$(dirname "$0")" && pwd)
ROOT_DIR=$(CDPATH= cd "$SCRIPT_DIR/.." && pwd)
cd "$ROOT_DIR"

if ! git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
	printf '%s\n' "check-public-boundary: $ROOT_DIR is not a Git worktree" >&2
	exit 2
fi

TMP_ROOT=$(mktemp -d "${TMPDIR:-/tmp}/cc-stand-public-boundary.XXXXXX")
trap 'rm -rf "$TMP_ROOT"' EXIT HUP INT TERM

failures=0

pass() {
	printf 'check-public-boundary: ok: %s\n' "$1"
}

fail() {
	failures=$((failures + 1))
	printf 'check-public-boundary: ERROR: %s\n' "$1" >&2
}

print_indented() {
	sed 's/^/  /' "$1" >&2
}

# Rule table: name|pattern|hint. Keep patterns POSIX ERE, no backslash classes.
# `identity` files carry the injected internal value and are allowed by design;
# they are listed once below and every other hit is a finding.
rule_pattern() {
	case "$1" in
		corp) printf '%s' '(^|[^[:alnum:]_-])([[:alnum:]_-]+\.)*(alibaba-inc\.com|aliyun-inc\.com|antfin-inc\.com)([^[:alnum:]_-]|$)' ;;
		aone) printf '%s' 'open\.aone\.|a1 (ci|repo)( |$)|/a1 (repo|auth)|Aone (Pages|CI)|anpm' ;;
		npm-scope) printf '%s' '@ali/cc-stand' ;;
		account-id) printf '%s' 'xs0000[0-9]{4}|[a-z]+\.[a-z]+@alibaba' ;;
		telemetry) printf '%s' '__SLS_[A-Z]+__' ;;
		*) printf '' ;;
	esac
}

rule_hint() {
	case "$1" in
		corp) printf '%s' 'internal corp domain: use distribution.DefaultPublicSite or a placeholder' ;;
		aone) printf '%s' 'internal platform reference in the public tree: rewrite to CI-neutral wording' ;;
		npm-scope) printf '%s' 'internal npm scope: the public package is `cc-stand`' ;;
		account-id) printf '%s' 'internal account identity: remove the account username or mailbox; employee numbers are allowed' ;;
		telemetry) printf '%s' 'internal telemetry endpoint: the public hook must stay local-only' ;;
	esac
}

# file|rule exemptions. identity files are checked so that each one still holds
# the injected value exactly where the internal overlay expects it.
is_allowed() {
	file=$1
	rule=$2
	case "$rule:$file" in
		# The gate's own rule table names the domains it rejects.
		*:scripts/check-public-boundary.sh) return 0 ;;
		# Gate fixtures intentionally contain rejected hosts/configuration.
		corp:scripts/check-public-boundary.test.py|telemetry:scripts/check-public-boundary.test.py) return 0 ;;
		# Sanitized fixtures and specs keep the internal CLI *names* they
		# document (a1 auth/repo); real accounts and instance ids are gone and
		# the account-id/npm-scope/corp rules still apply to these files.
		aone:docs/agent-interaction-verification.md) return 0 ;;
	esac
	return 1
}

# NUL-terminated so `xargs -0` receives exact paths. Untracked leftovers on disk
# (e.g. a stale page/ copy) are invisible here by construction: only the index counts.
files="$TMP_ROOT/tracked-files"
git -c core.quotePath=false ls-files -z >"$files"

scan_rule() {
	rule=$1
	pattern=$(rule_pattern "$rule")
	findings="$TMP_ROOT/findings-$rule"
	err="$TMP_ROOT/error-$rule"
	: >"$findings"

	# GNU xargs maps both "no matches" and grep errors to 123. Normalize
	# only grep's no-match status inside each batch, before xargs sees it.
	if ! xargs -0 sh -c '
		pattern=$1
		shift
		[ "$#" -gt 0 ] || exit 0
		grep -I -n -H -E -e "$pattern" -- "$@" || [ "$?" -eq 1 ]
	' sh "$pattern" <"$files" >"$findings" 2>"$err"; then
		fail "cannot scan the public tree for rule $rule"
		print_indented "$err"
		return
	fi

	unexpected="$TMP_ROOT/unexpected-$rule"
	: >"$unexpected"
	while IFS=: read -r file line_number text; do
		[ -n "$file" ] || continue
		if ! is_allowed "$file" "$rule"; then
			printf '%s:%s:%s\n' "$file" "$line_number" "$text" >>"$unexpected"
		fi
	done <"$findings"

	if [ -s "$unexpected" ]; then
		fail "public tree contains internal $rule material"
		print_indented "$unexpected"
		printf '  rule: %s\n  fix:  %s\n' "$pattern" "$(rule_hint "$rule")" >&2
		printf '  If this file must keep the string on purpose, add a precise exemption to\n' \
		'  check-public-boundary.sh instead of weakening the pattern.\n' >&2
		return
	fi
	pass "no internal $rule material in tracked files"
}

check_removed_artifacts() {
	hits="$TMP_ROOT/removed-artifacts"
	err="$TMP_ROOT/removed-artifacts-error"
	cat >"$TMP_ROOT/removed-paths" <<'EOF'
page/aone-pages-skill
deploy/bootstrap.sh
.agents/skills/cc-stand-contributing
legacy/python-prototype
npm/telemetry-internal.js
internal-dist
internal/distribution/distribution_internal.go
internal/issue/issue_aone.go
internal/issue/issue_aone_test.go
dingconfig/testdata/review-invite-handoff-template.example.json
specs/epic-handoff-cli-ergonomics.md
scripts/fetch-telemetry-stats.mjs
scripts/refresh-telemetry-stats.sh
scripts/query-telemetry-stats.js
scripts/generate-contributors.js
scripts/fetch-telemetry-stats.test.mjs
scripts/refresh-telemetry-stats.test.sh
docs/reviews
docs/verification
EOF

	: >"$hits"
	while IFS= read -r removed; do
		[ -n "$removed" ] || continue
		git -c core.quotePath=false ls-files -- "$removed" >>"$hits"
	done <"$TMP_ROOT/removed-paths"

	if [ -s "$hits" ]; then
		sort -u "$hits" -o "$hits"
		fail "internal-only paths tracked again in the public tree"
		print_indented "$hits"
		printf '  These paths belong to the internal repository overlay branch. Keep them\n' \
		'  out of the public branch; sync copies them into internal build trees only.\n' >&2
		return
	fi
	pass "no internal-only page, deploy, agent skill, prototype, overlay or ops script is tracked"
}

# Overlay drop-in targets: an internal sync copies these files into a build
# tree. In the public worktree they must be untracked AND ignored, so a synced
# copy can never be committed by accident.
check_internal_overlay_ignored() {
	for dropin in \
		npm/telemetry-internal.js \
		internal/distribution/distribution_internal.go \
		internal/issue/issue_aone.go \
		internal/issue/issue_aone_test.go
	do
		if git ls-files --error-unmatch "$dropin" >/dev/null 2>&1; then
			fail "$dropin is tracked; it is an internal overlay drop-in and must stay untracked"
			return
		fi
		if ! git check-ignore -q "$dropin"; then
			fail "$dropin is not ignored; the internal sync copies it into build trees"
			return
		fi
	done
	pass "internal overlay drop-ins stay outside the public tree"
}

check_docs_links() {
	hits="$TMP_ROOT/dangling-links"
	err="$TMP_ROOT/dangling-links-error"
	pattern='\]\((\.\./)?(docs/)?(verification|reviews)/'
	status=0
	git -c core.quotePath=false grep -n -I -E -e "$pattern" -- '*.md' >"$hits" 2>"$err" || status=$?
	case "$status" in
		0)
			fail "Markdown still links to the removed internal review/verification records"
			print_indented "$hits"
			return
			;;
		1) pass "no Markdown link points at the removed internal records" ;;
		*)
			fail "cannot scan Markdown links"
			print_indented "$err"
			return
			;;
	esac
}

scan_rule corp
scan_rule aone
scan_rule npm-scope
scan_rule account-id
scan_rule telemetry
check_removed_artifacts
check_internal_overlay_ignored
check_docs_links

if [ "$failures" -ne 0 ]; then
	printf 'check-public-boundary: %d failure(s)\n' "$failures" >&2
	exit 1
fi
printf '%s\n' "check-public-boundary: public tree is clean"
