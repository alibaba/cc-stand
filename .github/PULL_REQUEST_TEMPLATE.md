<!-- 中文或英文均可。Use Chinese or English. Remove sections that do not apply. -->

## 改动目的 · Summary

<!-- What problem does this solve? Describe the before and after behavior.
     Link the issue or discussion if available. Use “Closes #123” only if fully resolved. -->

## 影响范围 · Scope and risk

<!-- Which packages or user flows changed? Mention any configuration migration,
     approval or send-policy changes, compatibility concerns, and how to undo them. -->

## 验证结果 · Verification

<!-- List commands and observed results. Include reproduction steps or sanitized
     screenshots for visible changes. Note skipped checks and remaining risks.
     See CONTRIBUTING.md for the full list. Examples from the repository root:
     make test-boundary-ci test-public-boundary test-release-placeholders
     make test-unit-ci test-integration-ci
     (cd web && pnpm install --frozen-lockfile && pnpm build && pnpm test)
     npm --prefix npm test
-->

## 提交前检查 · Checklist

- [ ] I removed secrets, private messages, identities, and internal URLs from code, fixtures, screenshots, and logs.
- [ ] All outgoing messages still pass through `bridge` approval and `send_policy`.
- [ ] I updated relevant tests and documentation for behavior or configuration changes.

<!-- After opening this PR, check CLA Assistant's comment and the status of license/cla. -->
