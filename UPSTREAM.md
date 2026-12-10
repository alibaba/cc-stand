# Upstream Lineage and Porting Notes

cc-stand contains code and design lineage from `chenhg5/cc-connect`, but it is an independent
product tree rather than a routine source mirror. The old executable, TOML configuration, generic
daemon, broad bot-platform surface, and unselected adapters were removed in the Phase 3 cleanup
recorded in `docs/cc-connect-decoupling.md`. Phase 4–5 removed the entire old `core/` package and
changed all Go imports to the local `cc-stand` module namespace. Derived primitives live in
`agent/runtime`; there is no upstream module dependency or compatibility core package.

The local module name is independent of the Git remote and repository name. Binary, npm, desktop,
and in-repository plugin builds use this namespace. Choose a fetchable canonical module path before
publishing a public Go SDK, independently imported Go plugins, or remote `go install ...@version` support.

Upstream reference:

- Repository: `git@github.com:chenhg5/cc-connect.git`
- Branch: `main`

## Default policy

Do not merge the upstream branch directly into `main`, and do not restore deleted product-surface
directories as a shortcut. When an upstream fix is useful, prefer one of these approaches:

1. Manually port the smallest relevant hunk into the current cc-stand owner package.
2. Cherry-pick a narrowly scoped adapter/runtime commit on a dedicated review branch, then remove
   unrelated bot/config behavior from the result.
3. Reimplement the invariant locally when the upstream shape conflicts with bridge-owned approval,
   session, or sending semantics.

Reasonable candidates are fixes to one of the seven selected Agent adapters, or a minimal runtime
primitive actually imported by `cmd/cc-stand`. Generic bot delivery, TOML configuration, platform
engines, daemon management, and cron/relay commands are not candidates. New platforms and Agents
use the typed cc-stand registries in `docs/platform-plugin-design.md`; port only behavior needed by
those contracts.

Every port must preserve these boundaries:

- All platform chat writes go through `bridge` approval and send policy.
- Execution cannot send chat messages directly.
- DWS authentication material remains outside cc-stand.
- The package graph still passes `scripts/check-cc-stand-boundary.sh`.
- Derived code keeps the required notice in `THIRD_PARTY_NOTICES.md`.

## Inspecting an upstream change

Use a dedicated branch and remote:

```bash
git checkout -b xinhhd/port/upstream-YYYYMMDD
git remote add upstream-reference git@github.com:chenhg5/cc-connect.git
git fetch upstream-reference
git log --oneline --no-merges main..upstream-reference/main
git diff --stat main..upstream-reference/main
```

For a narrow commit, either inspect and port the exact files or cherry-pick with provenance:

```bash
git show <upstream-commit> -- <relevant-path>
git cherry-pick -x <upstream-commit>
```

If the cherry-pick pulls deleted product areas back into the tree, abort it and port the minimal hunk:

```bash
git cherry-pick --abort
```

The repositories do not share a normal fork history. Creating an unrelated-history anchor merge is a
repository-owner decision and is not part of ordinary contribution work.

## Required verification

At minimum run:

```bash
make test-boundary-ci
make test-unit-ci
make test-integration-ci
```

Prompt, tool-protocol, routing, session, or model-visible changes also follow
`docs/agent-interaction-verification.md`. Record the upstream commit and the local behavioral tests in
the change description; do not claim the entire upstream feature was imported when only a fix was ported.
