<!--
外部贡献者提交任何 PR（含文档和草稿）前须先获批。请保持本人发起的 Ideas 讨论开放。
Before opening a PR, start an Ideas discussion under the same account. Keep it open and wait
for a maintainer to post /approve-pr as a top-level comment. This includes docs and drafts.
https://github.com/alibaba/cc-stand/discussions/new?category=ideas

请把下面一行复制到注释外，把 123 换成自己的讨论编号。请勿添加列表符或反引号。
Copy the next line outside this comment. Replace 123 with your discussion number.
Discussion: https://github.com/alibaba/cc-stand/discussions/123

未通过讨论检查的外部 PR 会自动关闭。请在获批后用正确链接新建 PR。
External PRs that fail this check are closed automatically. Open a new PR with the correct link after approval.
-->

<!-- 中文或英文均可。Use Chinese or English. Remove sections that do not apply. -->

## 改动目的 · Summary

<!-- What problem does this solve? Describe the before and after behavior.
     Link any related issue on a separate line. Use “Closes #123” only if fully resolved. -->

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
