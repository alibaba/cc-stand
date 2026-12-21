// Read only the trusted copy on main. This workflow never needs a PR checkout.
const { readFileSync } = require('node:fs')
const { join } = require('node:path')
const repo = { owner: 'alibaba', repo: 'cc-stand' }
const automation = new Set([49699333, 41898282]) // Dependabot and GitHub Actions

function parseUserList(text) {
  return new Set(text.split(/\r?\n/).map(line => line.trim().toLowerCase())
    .filter(line => line && !line.startsWith('#')))
}

function loadPolicy() {
  const users = file => parseUserList(readFileSync(join(__dirname, file), 'utf8'))
  const maintainers = users('MAINTAINERS')
  if (!maintainers.size) throw new Error('Missing maintainers on main')
  return { maintainers, approved: users('APPROVED_CONTRIBUTORS') }
}

async function hasWriteAccess(github, user) {
  if (!user?.login) return false
  const { data } = await github.rest.repos.getCollaboratorPermissionLevel({
    ...repo, username: user.login,
  })
  return data.user?.id === user.id && ['write', 'maintain', 'admin'].includes(data.permission)
}

async function isMaintainer(github, user, policy) {
  if (!user?.login || !policy.maintainers.has(user.login.toLowerCase())) return false
  return hasWriteAccess(github, user)
}

// A denial returns a message. An API error must be visible and must not close a PR.
async function decision(github, pr, policy = loadPolicy()) {
  if (automation.has(pr.user.id)) return null
  if (policy.approved.has(pr.user.login.toLowerCase())) return null
  if (await hasWriteAccess(github, pr.user)) return null

  // Only the most recent close/reopen cycle can authorize this specific PR.
  const events = await github.paginate(github.rest.issues.listEventsForTimeline, {
    ...repo, issue_number: pr.number, per_page: 100,
  })
  const last = events.findLast(e => e.event === 'closed' || e.event === 'reopened')
  if (last?.event === 'reopened' && await isMaintainer(github, last.actor, policy)) return null
  return 'This PR needs repository write access or an approved contributor.'
}

async function run(github, payload, policy = loadPolicy()) {
  const number = payload.pull_request.number
  const args = { ...repo, pull_number: number }
  const { data: pr } = await github.rest.pulls.get(args)
  if (pr.state !== 'open' || !await decision(github, pr, policy)) return

  // Recheck the timeline in case a maintainer reopened the PR during this run.
  const { data: current } = await github.rest.pulls.get(args)
  if (current.state !== 'open' || current.head.sha !== pr.head.sha ||
      !await decision(github, current, policy)) return

  // A locked conversation must not prevent closing an unapproved PR.
  await github.rest.pulls.update({ ...args, state: 'closed' })
  const marker = '<!-- cc-stand:pr-gate -->'
  const body = [
    marker,
    '谢谢参与！目前仅接受仓库协作者（含维护者）和受邀贡献者的 PR。请在 [Issues](https://github.com/alibaba/cc-stand/issues/new/choose) 报告可复现的问题，在 [Ideas](https://github.com/alibaba/cc-stand/discussions/categories/ideas) 讨论功能建议。',
    'PRs are limited to repository collaborators with write access and approved contributors. Reporting a bug or discussing a proposal does not grant permission to submit a PR. A verified maintainer can reopen this PR as a one-time exception.',
    '[贡献指南 · Contributing guide](https://github.com/alibaba/cc-stand/blob/main/CONTRIBUTING.md)',
  ].join('\n\n')
  const issue = { ...repo, issue_number: number }
  const comments = await github.paginate(github.rest.issues.listComments, { ...issue, per_page: 100 })
  const old = comments.find(c => c.user?.id === 41898282 && c.body?.startsWith(marker))
  if (!old) await github.rest.issues.createComment({ ...issue, body })
  else if (old.body !== body) await github.rest.issues.updateComment({ ...repo, comment_id: old.id, body })
}

module.exports = { parseUserList, decision, run }
