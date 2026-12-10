## Summary

<!-- Describe what this PR changes and why. Link related issues (`Closes #...`) if any. -->

## Affected Packages / Surfaces

- [ ] `cmd/cc-stand` (CLI / entrypoint)
- [ ] `dingconfig` (YAML config / defaults / validation)
- [ ] `bridge` (state machine / polling / approval / send policy / HTTP API)
- [ ] `agent/*` (agent runtime / ACP / CLI adapters)
- [ ] `platform/*` (messaging platform contract / DWS adapter)
- [ ] `web` (React Web console)
- [ ] `desktop` / `deploy` (Tauri shell / launchd)
- [ ] `docs` / `.github` (documentation / workflows)

## Verification

<!-- List the exact commands you ran locally and their outcomes. Note any skipped checks and why. -->

- [ ] `make test-boundary-ci test-public-boundary test-release-placeholders`
- [ ] `make test-unit-ci`
- [ ] `make test-integration-ci`
- [ ] `cd web && pnpm install --frozen-lockfile && pnpm build && pnpm test` (if `web/` or cross-language status changed)
- [ ] `gofmt` applied

## Safety & Hygiene Checklist

- [ ] No DWS tokens, cookies, private message payloads, API keys, or internal corp URLs/identities are included in code, fixtures, screenshots, or logs.
- [ ] Execution paths still cannot send IM messages directly without passing through `bridge` approval and `send_policy`.
- [ ] User-facing docs (`README.md`, `README.en.md`, `docs/user-guide/*`) and design docs (`docs/*-design.md`) are updated if behavior or configuration changed.
