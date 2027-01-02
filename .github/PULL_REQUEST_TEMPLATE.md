<!--
仅拥有本仓库写权限的协作者（含经核验的维护者）和已列入 .github/APPROVED_CONTRIBUTORS 的贡献者可提交 PR。
未列名的外部 PR 会自动关闭。Issue 和讨论无法授予提交资格，名单不接受申请。
功能改动和新 Agent 请先在 Ideas 讨论。

Only repository collaborators with write access (including verified maintainers) and contributors listed in .github/APPROVED_CONTRIBUTORS may open PRs.
PRs from unlisted contributors close automatically. Issues and discussions cannot authorize a PR.
The list is invitation-only. Discuss feature changes and new Agent integrations in Ideas first.
https://github.com/alibaba/cc-stand/blob/main/CONTRIBUTING.md#pr-policy
-->

<!-- 中文或英文均可。Use Chinese or English. Remove sections that do not apply. -->

## 改动目的 · Summary

<!-- What problem does this solve? Describe the before and after behavior.
     Link related issues or discussions, if any. Use “Closes #123” only if fully resolved. -->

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
