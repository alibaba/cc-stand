#!/bin/sh

set -eu

SCRIPT_DIR=$(CDPATH= cd "$(dirname "$0")" && pwd)
ROOT_DIR=$(CDPATH= cd "$SCRIPT_DIR/.." && pwd)
cd "$ROOT_DIR"

if ! git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
	printf '%s\n' "check-cc-stand-boundary: $ROOT_DIR is not a Git worktree" >&2
	exit 2
fi

TMP_ROOT=$(mktemp -d "${TMPDIR:-/tmp}/cc-stand-boundary.XXXXXX")
trap 'rm -rf "$TMP_ROOT"' EXIT HUP INT TERM

LEGACY_MODULE=github.com/chenhg5/cc-connect
failures=0

pass() {
	printf 'check-cc-stand-boundary: ok: %s\n' "$1"
}

fail() {
	failures=$((failures + 1))
	printf 'check-cc-stand-boundary: ERROR: %s\n' "$1" >&2
}

print_indented() {
	sed 's/^/  /' "$1" >&2
}

check_runtime_dependencies() {
	expected="$TMP_ROOT/runtime-expected"
	module_err="$TMP_ROOT/runtime-module-error"

	cat >"$expected" <<'EOF'
a2a
agent/acpsession
agent/antigravity
agent/claudecode
agent/codex
agent/cursor
agent/deepseek
agent/hermes
agent/kimi
agent/openclaw
agent/opencode
agent/pi
agent/qoder
agent/qwen
agent/qwenwork
agent/runtime
agent/traecli
bridge
bridge/checkpoint
bridge/dispatch
bridge/eventinbox
bridge/heartbeat
bridge/tree
cmd/cc-stand
cmd/cc-stand/tui
dingconfig
internal/bundledws
internal/cliresolve
internal/distribution
internal/issue
internal/oneshotcli
internal/procgroup
internal/semver
internal/textutil
internal/trigger
platform
platform/dingtalkdws
plugins/calendar
plugins/runtime
plugins/todos
plugins/workspace
EOF

	if ! module_path=$(go list -m -f '{{.Path}}' 2>"$module_err"); then
		fail "cannot resolve the main Go module; run 'go list -m' and fix the reported error"
		print_indented "$module_err"
		return
	fi

	target_failed=0
	for target in linux/amd64 darwin/amd64 windows/amd64; do
		goos=${target%/*}
		goarch=${target#*/}
		target_name="${goos}_${goarch}"
		actual="$TMP_ROOT/runtime-actual-$target_name"
		raw="$TMP_ROOT/runtime-raw-$target_name"
		err="$TMP_ROOT/runtime-error-$target_name"
		delta="$TMP_ROOT/runtime-diff-$target_name"

		if ! CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
			go list -deps -f '{{if .Module}}{{if .Module.Main}}{{.ImportPath}}{{end}}{{end}}' \
			./cmd/cc-stand >"$raw" 2>"$err"; then
			fail "cannot resolve ./cmd/cc-stand dependencies for $target; remove stale imports or fix package loading first"
			print_indented "$err"
			target_failed=1
			continue
		fi

		awk -v module="$module_path" '
			$0 == module {
				print "."
				next
			}
			index($0, module "/") == 1 {
				print substr($0, length(module) + 2)
			}
		' "$raw" | LC_ALL=C sort -u >"$actual"

		if ! diff -u "$expected" "$actual" >"$delta"; then
			fail "./cmd/cc-stand repository dependency graph for $target differs from the reviewed package boundary"
			print_indented "$delta"
			target_failed=1
		fi
	done

	if [ "$target_failed" -eq 0 ]; then
		pass "./cmd/cc-stand reaches only the approved repository packages on linux, darwin, and windows"
	else
		printf '%s\n' \
			"  Remove unintended imports. If a new product package is intentional, review the boundary" \
			"  and update this allowlist in the same change." >&2
	fi
}

check_repository_packages() {
	expected="$TMP_ROOT/repository-packages-expected"
	module_err="$TMP_ROOT/repository-packages-module-error"

	cat >"$expected" <<'EOF'
a2a
agent/acpsession
agent/antigravity
agent/claudecode
agent/codex
agent/cursor
agent/deepseek
agent/hermes
agent/kimi
agent/openclaw
agent/opencode
agent/pi
agent/qoder
agent/qwen
agent/qwenwork
agent/runtime
agent/traecli
bridge
bridge/checkpoint
bridge/dispatch
bridge/eventinbox
bridge/heartbeat
bridge/tree
cmd/cc-stand
cmd/cc-stand/tui
deploy
dingconfig
internal/acptest
internal/bundledws
internal/cliresolve
internal/distribution
internal/issue
internal/oneshotcli
internal/procgroup
internal/semver
internal/textutil
internal/trigger
platform
platform/dingtalkdws
plugins/calendar
plugins/runtime
plugins/todos
plugins/workspace
EOF

	if ! module_path=$(go list -m -f '{{.Path}}' 2>"$module_err"); then
		fail "cannot resolve the main Go module while checking the repository package surface"
		print_indented "$module_err"
		return
	fi

	target_failed=0
	for target in linux/amd64 darwin/amd64 windows/amd64; do
		goos=${target%/*}
		goarch=${target#*/}
		target_name="${goos}_${goarch}"
		actual="$TMP_ROOT/repository-packages-actual-$target_name"
		raw="$TMP_ROOT/repository-packages-raw-$target_name"
		err="$TMP_ROOT/repository-packages-error-$target_name"
		delta="$TMP_ROOT/repository-packages-diff-$target_name"

		if ! CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go list ./... >"$raw" 2>"$err"; then
			fail "cannot list repository Go packages for $target"
			print_indented "$err"
			target_failed=1
			continue
		fi

		awk -v module="$module_path" '
			$0 == module {
				print "."
				next
			}
			index($0, module "/") == 1 {
				print substr($0, length(module) + 2)
			}
		' "$raw" | LC_ALL=C sort -u >"$actual"

		if ! diff -u "$expected" "$actual" >"$delta"; then
			fail "repository package surface for $target differs from the reviewed package boundary"
			print_indented "$delta"
			target_failed=1
		fi
	done

	if [ "$target_failed" -eq 0 ]; then
		pass "repository contains only the reviewed Go packages on linux, darwin, and windows"
	else
		printf '%s\n' \
			"  The boundary includes the cc-stand runtime packages plus deploy and internal/acptest." \
			"  Delete hidden legacy packages or explicitly review any intended package addition." >&2
	fi
}

check_selected_surface_directories() {
	expected="$TMP_ROOT/selected-surface-expected"
	tracked="$TMP_ROOT/selected-surface-tracked"
	existing="$TMP_ROOT/selected-surface-existing"
	actual="$TMP_ROOT/selected-surface-actual"
	delta="$TMP_ROOT/selected-surface-diff"

	cat >"$expected" <<'EOF'
agent/acpsession
agent/antigravity
agent/claudecode
agent/codex
agent/cursor
agent/deepseek
agent/hermes
agent/kimi
agent/openclaw
agent/opencode
agent/pi
agent/qoder
agent/qwen
agent/qwenwork
agent/runtime
agent/traecli
platform/dingtalkdws
plugins/calendar
plugins/runtime
plugins/todos
plugins/workspace
EOF

	git ls-files --cached --others --exclude-standard -- agent platform plugins >"$tracked"
	: >"$existing"
	while IFS= read -r file; do
		[ -n "$file" ] || continue
		if [ -e "$file" ] || [ -L "$file" ]; then
			printf '%s\n' "$file" >>"$existing"
		fi
	done <"$tracked"

	awk -F/ 'NF >= 3 { print $1 "/" $2 }' "$existing" | LC_ALL=C sort -u >"$actual"
	if diff -u "$expected" "$actual" >"$delta"; then
		pass "agent, platform and plugins trees contain only the selected cc-stand adapters and plugins"
		return
	fi

	fail "agent, platform or plugins tree contains an unreviewed top-level directory"
	print_indented "$delta"
	printf '%s\n' \
		"  Register new adapters explicitly, then update the reviewed package and directory inventories. This also covers" \
		"  build-tagged or non-Go files that 'go list ./...' cannot see." >&2
}

check_legacy_tracked_paths() {
	all_tracked="$TMP_ROOT/all-tracked"
	legacy_paths="$TMP_ROOT/legacy-paths"
	hits="$TMP_ROOT/legacy-path-hits"

	# Include untracked, non-ignored files so the local pre-commit result matches
	# what CI will see after those files are added to the commit.
	git ls-files --cached --others --exclude-standard >"$all_tracked"
	cat >"$legacy_paths" <<'EOF'
core
cmd/cc-connect
config
daemon
embed.go
config.example.toml
INSTALL.md
provider-presets.json
assets/sponsors
assets/banners

EOF

	: >"$hits"
	while IFS= read -r legacy_path; do
		[ -n "$legacy_path" ] || continue
		awk -v path="$legacy_path" '
			$0 == path || index($0, path "/") == 1 { print }
		' "$all_tracked" | while IFS= read -r tracked_file; do
			# A deletion in the worktree is the state being checked even before it is
			# staged. In CI, the index and worktree naturally agree.
			if [ -e "$tracked_file" ] || [ -L "$tracked_file" ]; then
				printf '%s\n' "$tracked_file" >>"$hits"
			fi
		done
	done <"$legacy_paths"

	if [ ! -s "$hits" ]; then
		pass "legacy entrypoints, core, and TOML/daemon paths are absent"
		return
	fi

	LC_ALL=C sort -u "$hits" -o "$hits"
	fail "legacy tracked paths still exist in the worktree"
	print_indented "$hits"
	printf '%s\n' "  Delete these paths instead of retaining them as reference code." >&2
}

check_legacy_go_imports() {
	hits="$TMP_ROOT/legacy-import-hits"
	err="$TMP_ROOT/legacy-import-error"
	pattern='"github\.com/chenhg5/cc-connect(/[^"[:space:]]*)?"'

	if git -c core.quotePath=false grep --untracked -n -I -E "$pattern" -- '*.go' >"$hits" 2>"$err"; then
		fail "Go source still imports packages from the deleted legacy product surface"
		print_indented "$hits"
		printf '%s\n' "  Remove or rewrite these imports before deleting the legacy packages." >&2
		return
	else
		status=$?
		if [ "$status" -ne 1 ]; then
			fail "cannot scan Go imports with git grep"
			print_indented "$err"
			return
		fi
	fi

	pass "no Go source imports a deleted legacy package"
}

check_legacy_prompt_references() {
	hits="$TMP_ROOT/legacy-prompt-reference-hits"
	err="$TMP_ROOT/legacy-prompt-reference-error"
	pattern='(^|[^[:alnum:]_])AgentSystemPrompt([^[:alnum:]_]|$)'

	if git -c core.quotePath=false grep --untracked -n -I -E "$pattern" -- \
		cmd/cc-stand bridge dingconfig platform/dingtalkdws a2a internal \
		agent/acpsession agent/antigravity agent/claudecode agent/codex agent/cursor agent/deepseek agent/hermes agent/kimi agent/openclaw agent/opencode agent/pi agent/qoder agent/qwen agent/qwenwork agent/traecli \
		web desktop deploy \
		>"$hits" 2>"$err"; then
		fail "cc-stand product code still references the deferred core AgentSystemPrompt"
		print_indented "$hits"
		printf '%s\n' \
			"  The legacy prompt generator was removed; active paths" \
			"  must use their product-specific prompt construction instead." >&2
		return
	else
		status=$?
		if [ "$status" -ne 1 ]; then
			fail "cannot scan active cc-stand paths for legacy AgentSystemPrompt references"
			print_indented "$err"
			return
		fi
	fi

	pass "active cc-stand paths do not reference the deferred core AgentSystemPrompt"
}

check_plugin_selector_source() {
 if git grep --untracked -n 'FALLBACK_AGENT_TYPES' -- web/src/components web/src/routes; then
  fail "Web agent selectors must use the server's installed agent catalog"
 else
  pass "Web selectors use the installed agent catalog"
 fi
}

check_dependency_direction() {
	module_path=$(go list -m -f '{{.Path}}')
	if [ "$module_path" = "$LEGACY_MODULE" ]; then
		fail "main module must have its own identity instead of the legacy cc-connect identity"
	fi
	imports="$TMP_ROOT/adapter-imports"
	inverse="$TMP_ROOT/inverse-imports"
	runtime="$TMP_ROOT/runtime-adapter-imports"
	if ! go list -f '{{.ImportPath}}{{range .Imports}} {{.}}{{end}}' ./agent/... ./platform/... >"$imports"; then
		fail "cannot inspect adapter dependencies"
		return
	fi
	# Resolve the namespace from go.mod so moving the repository does not weaken
	# the package boundary. Compare paths literally, not as regular expressions.
	awk -v module="$module_path" '
		function under(path, root) { return path == root || index(path, root "/") == 1 }
		{ for (i = 2; i <= NF; i++)
			if (under($i, module "/bridge") || under($i, module "/dingconfig") || under($i, module "/cmd"))
				print $1 ": " $i
		}
	' "$imports" >"$inverse"
	if [ -s "$inverse" ]; then
		fail "agent/platform packages import product orchestration or configuration"
		print_indented "$inverse"
	else
		pass "agent/platform packages do not depend on bridge, dingconfig or cmd"
	fi
	awk -v module="$module_path" '
		function under(path, root) { return path == root || index(path, root "/") == 1 }
		under($1, module "/agent/runtime") {
			for (i = 2; i <= NF; i++)
				if (under($i, module "/platform") || (under($i, module "/agent") && !under($i, module "/agent/runtime")))
					print $1 ": " $i
		}
	' "$imports" >"$runtime"
	if [ -s "$runtime" ]; then
		fail "agent runtime depends on a concrete adapter"
		print_indented "$runtime"
	fi
	if grep -E 'github.com/(chenhg5/cc-connect|BurntSushi/toml)' go.mod; then
		fail "legacy module or TOML dependency remains"
	fi
}

# Built-in plugins (docs/plugin-system-design.md). The core finds them through
# the registry in plugins/runtime and never imports a concrete plugin; a plugin
# sees only that contract and the platform capabilities it is handed. The shared
# trigger contract lives in internal/trigger so non-plugin event sources in
# bridge (such as doc_triggers.go) never depend on plugins/runtime.
check_builtin_plugin_boundary() {
	module_path=$(go list -m -f '{{.Path}}')
	imports="$TMP_ROOT/builtin-plugin-imports"
	offenders="$TMP_ROOT/builtin-plugin-offenders"
	non_plugin_bridge="$TMP_ROOT/non-plugin-bridge-runtime-imports"
	if ! go list -f '{{.ImportPath}}{{range .Imports}} {{.}}{{end}}' ./internal/trigger ./plugins/... ./bridge/... >"$imports"; then
		fail "cannot inspect built-in plugin dependencies"
		return
	fi
	awk -v module="$module_path" '
		function under(path, root) { return path == root || index(path, root "/") == 1 }
		{
			if ($1 == module "/internal/trigger") {
				for (i = 2; i <= NF; i++) {
					if (under($i, module))
						print $1 ": " $i
				}
				next
			}
			plugin = under($1, module "/plugins")
			for (i = 2; i <= NF; i++) {
				if (!under($i, module)) continue
				if ($1 == module "/plugins/runtime") {
					if ($i != module "/platform" && $i != module "/internal/trigger")
						print $1 ": " $i
				} else if (plugin) {
					if ($i != module "/platform" && $i != module "/plugins/runtime")
						print $1 ": " $i
				} else if (under($i, module "/plugins") && $i != module "/plugins/runtime") {
					print $1 ": " $i
				}
			}
		}
	' "$imports" >"$offenders"
	if [ -s "$offenders" ]; then
		fail "bridge must not import a concrete plugin, internal/trigger must stay neutral, and plugins may import only platform and plugins/runtime"
		print_indented "$offenders"
	else
		pass "bridge, internal/trigger and the built-in plugins follow the layered contract boundary"
	fi

	status=0
	git grep --untracked -n -F "\"${module_path}/plugins/runtime\"" -- \
		'bridge/*.go' ':!bridge/plugins*.go' ':!bridge/*_test.go' >"$non_plugin_bridge" || status=$?
	if [ "$status" -gt 1 ]; then
		fail "cannot inspect non-plugin bridge imports of plugins/runtime"
	elif [ -s "$non_plugin_bridge" ]; then
		fail "non-plugin bridge files must depend on internal/trigger instead of plugins/runtime"
		print_indented "$non_plugin_bridge"
	else
		pass "non-plugin bridge files do not depend on plugins/runtime"
	fi
}

check_go_mod_tidy() {
	delta="$TMP_ROOT/go-mod-tidy-diff"
	err="$TMP_ROOT/go-mod-tidy-error"

	if go mod tidy -diff >"$delta" 2>"$err"; then
		pass "go.mod and go.sum match 'go mod tidy'"
		return
	else
		status=$?
	fi

	if [ -s "$delta" ]; then
		fail "go.mod or go.sum is not tidy"
		sed -n '1,160{s/^/  /;p;}' "$delta" >&2
		line_count=$(wc -l <"$delta" | tr -d ' ')
		if [ "$line_count" -gt 160 ]; then
			printf '  ... diff truncated (%s total lines)\n' "$line_count" >&2
		fi
		printf '%s\n' "  Run 'go mod tidy', review the dependency changes, and commit go.mod/go.sum." >&2
		return
	fi

	fail "'go mod tidy -diff' could not complete (exit $status)"
	print_indented "$err"
}

is_provenance_file() {
	case "$1" in
		THIRD_PARTY_NOTICES.md | UPSTREAM.md | CHANGELOG.md | \
			docs/cc-connect-decoupling.md | docs/agent-runtime-decoupling.md | docs/platform-plugin-design.md | docs/history/* | \
			'specs/Claude Code 钉钉消息代理架构说明.md' | \
			specs/cc-connect-architecture-reference.md | \
			'specs/我们方案与 Slock  cc-connect 类方案的架构对比.md')
			return 0
			;;
	esac
	return 1
}

is_explicit_issue_provenance() {
	file=$1
	text=$2
	case "$file" in
		*.go)
			# Provenance in Go is allowed only on a full-line comment. In
			# particular, a runtime string or ordinary expression mentioning an
			# upstream issue must not bypass the product-brand check.
			if printf '%s\n' "$text" | grep -E \
				'^[[:space:]]*(//|/\*|\*)' >/dev/null 2>&1 && \
				printf '%s\n' "$text" | grep -i -E \
				'(cc[-_ ]connect.*(issues?[/ #]*[0-9]+|#[[:space:]]*[0-9]+|port(ed)?)|port(ed)?.*cc[-_ ]connect)' \
				>/dev/null 2>&1; then
				return 0
			fi
			;;
		*.md)
			if printf '%s\n' "$text" | grep -i -E \
				'(cc[-_ ]connect.*(issues?[/ #]*[0-9]+|#[[:space:]]*[0-9]+|port(ed)?)|port(ed)?.*cc[-_ ]connect)' \
				>/dev/null 2>&1; then
				return 0
			fi
			;;
	esac
	return 1
}

is_legacy_read_only_exception() {
	file=$1
	text=$2

	case "$file" in
		.gitignore)
			# Keep ignoring an old local staging directory, but never write to or
			# migrate it. Other legacy binary/backup ignore rules are not allowed.
			[ "$text" = '.cc-connect/' ] && return 0
			;;
		bridge/subscription_fork.go)
			# Ignore, but never create or migrate, the old workspace directory.
			printf '%s\n' "$text" | grep -E \
				'^[[:space:]]*"\.cc-connect":[[:space:]]*\{\},[[:space:]]*$' \
				>/dev/null 2>&1
			return $?
			;;
		bridge/subscription_fork_test.go)
			# The fixture and assertion prove that the read-only legacy directory
			# is excluded instead of copied into a new subscription.
			case "$text" in
				*'filepath.Join(sourceProxyDir, ".cc-connect", "attachments", "legacy.txt")'* | \
				*'filepath.Join(targetProxyDir, ".cc-connect", "attachments", "legacy.txt")'*)
					return 0
					;;
			esac
			;;
		docs/proxy-workspace-design.md)
			case "$text" in
				*'`.cc-connect/`'*'`.proxy.pid`'*'不复制'*)
					return 0
					;;
			esac
			;;
		docs/user-guide/configuration.md)
			# User-facing documentation for the same fork exclusion.
			case "$text" in
				*'`memory/session-summary.md`'*'`memory/session-handoff.md`'*'`.cc-connect/`'*)
					return 0
					;;
				*'旧版 `.cc-connect/` staging 目录'*'防止历史附件泄漏'*)
					return 0
					;;
			esac
			;;
	esac

	return 1
}

is_namespace_negative_test() {
	file=$1
	text=$2

	case "$file" in
		agent/codex/appserver_session_test.go)
			case "$text" in
				*'if strings.Contains(strings.ToLower(value), "cc-connect") || strings.Contains(strings.ToLower(value), "cc connect") {'*)
					return 0
					;;
			esac
			;;
		agent/claudecode/session_attachment_test.go)
			# Dedicated negative assertion: the adapter must not recreate the old
			# workspace staging directory.
			case "$text" in
				*'os.Stat(filepath.Join(workDir, ".cc-connect"))'* | \
					*'t.Fatalf("legacy .cc-connect staging directory exists or stat failed: %v", err)'*)
					return 0
					;;
			esac
			;;
		agent/claudecode/session_prompt_test.go)
			# Dedicated negative argv assertion for removed legacy tool commands.
			case "$text" in
				*'[]string{"cc-connect send", "cc-connect cron", "cc-connect relay"}'*)
					return 0
					;;
			esac
			;;
		agent/runtime/message_test.go)
			case "$text" in
				*'if strings.Contains(got, ".cc-connect") {'*)
					return 0
					;;
			esac
			;;
	esac

	return 1
}

is_explicit_doc_provenance() {
	file=$1
	text=$2

	case "$file" in
		docs/*.md | docs/*/*.md)
			case "$text" in
				*'cc-connect-decoupling.md'*)
					return 0
					;;
				*'already vendored for the cc-connect sessions TUI'*)
					return 0
					;;
				'  cc-connect sessions TUI).')
					return 0
					;;
				*'不复用 cc-connect 的 project/session'*)
					return 0
					;;
				*'已知基线限制：'*'上游 `cmd/cc-connect`'*)
					return 0
					;;
			esac
			;;
	esac
	return 1
}

is_allowed_brand_hit() {
	file=$1
	text=$2

	# The guard necessarily names the legacy identifiers it rejects.
	[ "$file" = scripts/check-cc-stand-boundary.sh ] && return 0
	is_provenance_file "$file" && return 0
	is_explicit_issue_provenance "$file" "$text" && return 0
	is_legacy_read_only_exception "$file" "$text" && return 0
	is_namespace_negative_test "$file" "$text" && return 0
	is_explicit_doc_provenance "$file" "$text" && return 0
	return 1
}

check_forbidden_peer_product_naming() {
	hits="$TMP_ROOT/peer-product-naming-hits"
	unexpected="$TMP_ROOT/peer-product-naming-unexpected"
	err="$TMP_ROOT/peer-product-naming-error"
	# Runtime pattern is the seam :684 identifier forms; assembled so this
	# file itself does not contain the concatenated literals.
	pattern=$(printf '%s_%s|%s%s|%s%s' task intake Task Intake task intake)

	: >"$hits"
	if git -c core.quotePath=false grep --untracked -n -I -i -E "$pattern" -- \
		cmd bridge dingconfig web skills a2a agent platform desktop npm scripts \
		>"$hits" 2>"$err"; then
		:
	else
		status=$?
		if [ "$status" -ne 1 ]; then
			fail "cannot scan for forbidden peer-product naming with git grep"
			print_indented "$err"
			return
		fi
	fi

	: >"$unexpected"
	while IFS=: read -r file line_number text; do
		[ -n "$file" ] || continue
		printf '%s:%s:%s\n' "$file" "$line_number" "$text" >>"$unexpected"
	done <"$hits"

	if [ ! -s "$unexpected" ]; then
		pass "no forbidden peer-product identifier forms in production paths (docs excluded)"
		return
	fi

	fail "forbidden peer-product identifier forms reappeared in the production surface"
	print_indented "$unexpected"
	printf '%s\n' \
		"  Keep production identifiers generic. Hyphenated prose is allowed;" \
		"  underscore / camelCase / concatenated forms are not." \
		"  docs/ is excluded from this guard and reviewed manually." >&2
}

check_product_branding() {
	hits="$TMP_ROOT/branding-hits"
	unexpected="$TMP_ROOT/branding-unexpected"
	err="$TMP_ROOT/branding-error"

	: >"$hits"
	if git -c core.quotePath=false grep --untracked -n -I -i -E 'cc[-_ ]connect' -- \
		go.mod Makefile README.md README.en.md AGENTS.md CLAUDE.md CONTRIBUTING.md .gitignore \
		THIRD_PARTY_NOTICES.md UPSTREAM.md CHANGELOG.md \
		cmd/cc-stand bridge dingconfig platform/dingtalkdws \
		agent/acpsession agent/antigravity agent/claudecode agent/codex agent/cursor agent/deepseek agent/hermes agent/kimi agent/openclaw agent/opencode agent/pi agent/qoder agent/qwen agent/qwenwork agent/traecli \
		a2a internal agent/runtime \
		web desktop npm deploy scripts .github docs \
		specs \
		>"$hits" 2>"$err"; then
		:
	else
		status=$?
		if [ "$status" -ne 1 ]; then
			fail "cannot scan product branding with git grep"
			print_indented "$err"
			return
		fi
	fi

	: >"$unexpected"
	while IFS=: read -r file line_number text; do
		[ -n "$file" ] || continue
		if ! is_allowed_brand_hit "$file" "$text"; then
			printf '%s:%s:%s\n' "$file" "$line_number" "$text" >>"$unexpected"
		fi
	done <"$hits"

	if [ ! -s "$unexpected" ]; then
		pass "product surface uses only cc-stand identity, with provenance and read-only exclusions"
		return
	fi

	fail "product files still expose legacy branding or namespaces"
	print_indented "$unexpected"
	printf '%s\n' \
		"  Rename runtime paths, environment variables, client identities, docs, and package metadata." \
		"  Do not add broad exceptions: only dedicated provenance records," \
		"  namespace-negative tests, and the documented read-only fork exclusion are allowed." >&2
}

check_action_platform_boundary() {
	hits="$TMP_ROOT/action-platform-boundary"
	if git grep --untracked -n -E 'platform/dingtalkdws' -- 'bridge/action_plan*.go' ':!bridge/*_test.go' >"$hits"; then
		fail "common action plans must use platform contracts, not the DWS adapter"
		print_indented "$hits"
	else
		status=$?
		if [ "$status" -eq 1 ]; then
			pass "common action plans use platform contracts only"
		else
			fail "cannot inspect common action plan imports"
		fi
	fi
}

# The event pipeline (docs/event-pipeline-design.md). Event sources only write
# to the event inbox; the functions that open a new round from an outside
# trigger are reachable from the dispatcher's handlers only.
check_event_pipeline_boundary() {
	hits="$TMP_ROOT/event-pipeline-openers"
	status=0
	git grep --untracked -n -E '\.(acceptMessage|openConsoleRound|openStandChatRound|openProactiveRound|startStackedCCRound|openContinuationRound|openTimerRound)\(' -- \
		'bridge/*.go' ':!bridge/*_test.go' >"$hits" || status=$?
	if [ "$status" -gt 1 ]; then
		fail "cannot inspect round-opening call sites"
		return
	fi
	# Allowed: the handlers in events.go, and the two openers that delegate to
	# another opener (a stand chat opens a console round; an accepted message
	# opens its stacked CC rounds).
	offenders="$TMP_ROOT/event-pipeline-offenders"
	grep -v -E '^bridge/events\.go:' "$hits" |
		grep -v -E '^bridge/stand_chat\.go:[0-9]+:.*\.openConsoleRound\(' |
		grep -v -E '^bridge/(worker|cc_engine)\.go:[0-9]+:.*\.(dispatchStackedCCs|startStackedCCRound)\(' >"$offenders" || true
	if [ -s "$offenders" ]; then
		fail "event sources must submit to the event inbox instead of opening rounds directly"
		print_indented "$offenders"
		printf '%s\n' \
			"  Only the dispatcher's handlers in bridge/events.go may call these functions." \
			"  A new trigger submits an event (see submit* in bridge/events.go) and registers a handler." >&2
	else
		pass "rounds are opened from the dispatcher's handlers only"
	fi

	imports="$TMP_ROOT/event-pipeline-imports"
	status=0
	git grep --untracked -n -E '"github\.com/alibaba/cc-stand/(bridge"|bridge/tree"|dingconfig"|platform|agent/|cmd/)' -- \
		'bridge/eventinbox/*.go' 'bridge/dispatch/*.go' 'bridge/checkpoint/*.go' 'bridge/heartbeat/*.go' >"$imports" || status=$?
	if [ "$status" -gt 1 ]; then
		fail "cannot inspect event pipeline package imports"
	elif [ -s "$imports" ]; then
		fail "bridge/eventinbox, bridge/dispatch, bridge/checkpoint and bridge/heartbeat must not depend on bridge, config, platforms or agents"
		print_indented "$imports"
	else
		pass "event inbox, dispatcher, checkpoint and heartbeat stay independent of bridge, platforms and agents"
	fi

	manual="$TMP_ROOT/event-pipeline-manual-auth"
	status=0
	git grep --untracked -n -E 's\.authorizeManual(OrGlobal)?SubscriptionControl\(' -- \
		'bridge/*.go' ':!bridge/*_test.go' ':!bridge/server_checkpoint.go' >"$manual" || status=$?
	if [ "$status" -gt 1 ]; then
		fail "cannot inspect management authorization call sites"
	elif [ -s "$manual" ]; then
		fail "management endpoints must name their operation at the checkpoint (s.checkManagement)"
		print_indented "$manual"
	else
		pass "management endpoints are authorized at the checkpoint by operation name"
	fi
}

check_runtime_dependencies
check_repository_packages
check_event_pipeline_boundary
check_selected_surface_directories
check_legacy_tracked_paths
check_legacy_go_imports
check_legacy_prompt_references
check_plugin_selector_source
check_dependency_direction
check_builtin_plugin_boundary
check_action_platform_boundary
check_go_mod_tidy
check_product_branding
check_forbidden_peer_product_naming

if [ "$failures" -ne 0 ]; then
	printf 'check-cc-stand-boundary: FAILED: %s check(s) need attention\n' "$failures" >&2
	exit 1
fi

printf '%s\n' "check-cc-stand-boundary: PASS"
