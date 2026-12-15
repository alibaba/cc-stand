// No PR code or dependencies are needed. The write-enabled workflow uses only
// the copy on main. Keep these immutable GitHub user IDs aligned with MAINTAINERS.md.
const repo = { owner: 'alibaba', repo: 'cc-stand' }
const maintainers = new Set([33118163, 200794057]) // XinhhD, dark2momo
const ideas = 'https://github.com/alibaba/cc-stand/discussions/new?category=ideas'

function discussionNumber(body) {
  const lines = (body || '').replace(/<!--[\s\S]*?(?:-->|$)/g, '')
    .split(/\r?\n/).filter(line => /^Discussion:/i.test(line))
  if (lines.length !== 1) return null
  const match = /^Discussion: https:\/\/github\.com\/alibaba\/cc-stand\/discussions\/([1-9]\d*)$/.exec(lines[0].trimEnd())
  return match && Number(match[1]) <= 2147483647 ? Number(match[1]) : null
}

async function canWrite(github, login, id) {
  const { data } = await github.rest.repos.getCollaboratorPermissionLevel({ ...repo, username: login })
  return data.user?.id === id && ['write', 'maintain', 'admin'].includes(data.permission)
}

const query = `query Proposal($number: Int!, $cursor: String) {
  repository(owner: "alibaba", name: "cc-stand") {
    discussion(number: $number) {
      category { slug }
      author { ... on User { databaseId } }
      closed createdAt lastEditedAt
      comments(first: 100, after: $cursor) {
        nodes { body createdAt lastEditedAt isMinimized author { ... on User { databaseId login } } }
        pageInfo { hasNextPage endCursor }
      }
    }
  }
}`

// A denial is a message. A network or permission error must throw, never close.
async function decision(github, pr) {
  const user = pr.user
  if (user.id === 49699333 && pr.head.repo?.full_name === 'alibaba/cc-stand') return null
  if (await canWrite(github, user.login, user.id)) return null
  const number = discussionNumber(pr.body)
  if (!number) return 'Include one Discussion line linking your proposal, as shown in the PR template.'

  let cursor = null
  let latest
  let proposalTime
  do {
    let result
    try {
      result = await github.graphql(query, { number, cursor })
    } catch (error) {
      if (error.errors?.length && error.errors.every(e => e.type === 'NOT_FOUND' &&
          e.path?.join('.') === 'repository.discussion')) return 'The linked discussion was not found.'
      throw error
    }
    const discussion = result.repository.discussion
    if (!discussion || discussion.closed || discussion.category.slug !== 'ideas' ||
        discussion.author?.databaseId !== user.id) return 'Link your own open discussion in Ideas.'
    proposalTime = Date.parse(discussion.lastEditedAt || discussion.createdAt)
    for (const c of discussion.comments.nodes) {
      if (!maintainers.has(c.author?.databaseId) || c.isMinimized || c.lastEditedAt) continue
      const command = c.body.trim()
      if (!['/approve-pr', '/revoke-pr'].includes(command)) continue
      const time = Date.parse(c.createdAt)
      if (!latest || time > latest.time || (time === latest.time && command === '/revoke-pr')) {
        latest = { command, time, author: c.author }
      }
    }
    const page = discussion.comments.pageInfo
    cursor = page.hasNextPage ? page.endCursor : null
  } while (cursor)

  if (latest?.command !== '/approve-pr' || !(latest.time >= proposalTime && latest.time < Date.parse(pr.created_at)) ||
      !await canWrite(github, latest.author.login, latest.author.databaseId)) {
    return 'A maintainer must approve the current proposal before the PR is opened.'
  }
  return null
}

async function review(github, number) {
  const args = { ...repo, pull_number: number }
  const { data: pr } = await github.rest.pulls.get(args)
  if (pr.state !== 'open') return
  const reason = await decision(github, pr)
  if (!reason) return

  // Do not act on stale event data after a push, edit or close.
  const { data: current } = await github.rest.pulls.get(args)
  if (current.state !== 'open' || current.head.sha !== pr.head.sha || current.body !== pr.body) return
  // A locked thread or a comment rate limit must not leave a rejected PR open.
  await github.rest.pulls.update({ ...args, state: 'closed' })
  const issue = { ...repo, issue_number: number }
  const marker = '<!-- cc-stand:discussion-review -->'
  const body = [
    marker, reason,
    '谢谢参与！请先在 [Ideas](' + ideas + ') 讨论改动范围，等维护者发布 `/approve-pr` 后再提交 PR。',
    'Please open a PR after approval and follow the [contribution guide](https://github.com/alibaba/cc-stand/blob/main/CONTRIBUTING.md).',
  ].join('\n\n')
  const comments = await github.paginate(github.rest.issues.listComments, { ...issue, per_page: 100 })
  const old = comments.find(c => c.user?.id === 41898282 && c.body?.startsWith(marker))
  if (!old) await github.rest.issues.createComment({ ...issue, body })
  else if (old.body !== body) await github.rest.issues.updateComment({ ...repo, comment_id: old.id, body })
}

async function run(github, payload) {
  if (payload.pull_request) return review(github, payload.pull_request.number)
  // Recheck linked requests when the proposal or its comments change.
  const number = payload.discussion.number
  const pulls = await github.paginate(github.rest.pulls.list, { ...repo, state: 'open', per_page: 100 })
  for (const pr of pulls) {
    if (discussionNumber(pr.body) === number) await review(github, pr.number)
  }
}

module.exports = { decision, discussionNumber, run }
