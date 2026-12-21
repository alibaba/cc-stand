// Read only the trusted copy on main. This workflow never needs a PR checkout.
const { readFileSync } = require('node:fs')
const { join } = require('node:path')
const repo = { owner: 'alibaba', repo: 'cc-stand' }
const automation = new Set([49699333, 41898282]) // Dependabot and GitHub Actions
const ALLOWLIST_BRANCH = 'pr-gate-allowlist'
const ALLOWLIST_PATH = 'APPROVED_CONTRIBUTORS'
const ALLOWLIST_HEADER = '# Dynamic approved contributors managed by PR Gate Allowlist workflow.\n# Do not edit manually; use /approve or /revoke in Discussions or Issues.\n'
const GITHUB_LOGIN_RE = /^[a-z0-9](?:[a-z0-9]|-(?=[a-z0-9])){0,38}$/i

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

async function readAllowlistFile(github) {
  try {
    const { data } = await github.rest.repos.getContent({
      ...repo, path: ALLOWLIST_PATH, ref: ALLOWLIST_BRANCH,
    })
    if (!('content' in data) || typeof data.content !== 'string') {
      throw new Error(`Expected file content for ${ALLOWLIST_BRANCH}:${ALLOWLIST_PATH}`)
    }
    return { text: Buffer.from(data.content, 'base64').toString('utf8'), sha: data.sha }
  } catch (err) {
    if (err?.status === 404) return { text: '', sha: null }
    throw err
  }
}

async function loadDynamicApproved(github) {
  const { text } = await readAllowlistFile(github)
  return parseUserList(text)
}

// A denial returns a message. An API error must be visible and must not close a PR.
async function decision(github, pr, policy = loadPolicy()) {
  if (automation.has(pr.user.id)) return null
  if (policy.approved.has(pr.user.login.toLowerCase())) return null
  if (await hasWriteAccess(github, pr.user)) return null
  if ((await loadDynamicApproved(github)).has(pr.user.login.toLowerCase())) return null

  // Only the most recent close/reopen cycle can authorize this specific PR.
  const events = await github.paginate(github.rest.issues.listEventsForTimeline, {
    ...repo, issue_number: pr.number, per_page: 100,
  })
  const last = events.findLast(e => e.event === 'closed' || e.event === 'reopened')
  if (last?.event === 'reopened' && await isMaintainer(github, last.actor, policy)) return null
  return 'This PR needs repository write access or an approved contributor.'
}

function parseCommand(body) {
  if (typeof body !== 'string') return null
  let inFence = false
  for (const line of body.split(/\r?\n/)) {
    if (/^\s*(```|~~~)/.test(line)) {
      inFence = !inFence
      continue
    }
    if (inFence || /^\s*>/.test(line)) continue
    const match = line.match(/^\s*\/(approve|revoke)(?:\s+@?([a-z0-9](?:[a-z0-9]|-(?=[a-z0-9])){0,38}))?\s*$/i)
    if (match) return { action: match[1].toLowerCase(), target: match[2] || null }
  }
  return null
}

function updateAllowlistContent(existingText, action, login) {
  const current = existingText || ''
  const target = login.toLowerCase()
  if (action === 'approve') {
    if (parseUserList(current).has(target)) return { changed: false, content: current }
    const base = current.trim() ? current.replace(/\r?\n?$/, '\n') : ALLOWLIST_HEADER
    return { changed: true, content: `${base}${login}\n` }
  }
  if (action === 'revoke') {
    const lines = current ? current.split(/\r?\n/) : []
    const kept = lines.filter(line => line.trim().toLowerCase() !== target)
    if (kept.length === lines.length) return { changed: false, content: current }
    const joined = kept.join('\n').replace(/\n+$/, '\n')
    const content = joined.trim() ? joined : ALLOWLIST_HEADER
    return { changed: true, content }
  }
  throw new Error(`Unsupported allowlist action: ${action}`)
}

async function writeAllowlist(github, content, message, sha) {
  if (sha) {
    await github.rest.repos.createOrUpdateFileContents({
      ...repo,
      branch: ALLOWLIST_BRANCH,
      path: ALLOWLIST_PATH,
      message,
      content: Buffer.from(content, 'utf8').toString('base64'),
      sha,
    })
    return
  }
  const { data: blob } = await github.rest.git.createBlob({
    ...repo, content, encoding: 'utf-8',
  })
  const { data: tree } = await github.rest.git.createTree({
    ...repo, tree: [{ path: ALLOWLIST_PATH, mode: '100644', type: 'blob', sha: blob.sha }],
  })
  const { data: commit } = await github.rest.git.createCommit({
    ...repo, message, tree: tree.sha, parents: [],
  })
  await github.rest.git.createRef({
    ...repo, ref: `refs/heads/${ALLOWLIST_BRANCH}`, sha: commit.sha,
  })
}

async function replyToComment(github, eventName, payload, body) {
  if (eventName === 'discussion_comment') {
    const input = { discussionId: payload.discussion.node_id, body }
    if (!payload.comment?.parent_id && payload.comment?.node_id) {
      input.replyToId = payload.comment.node_id
    }
    await github.graphql(
      `mutation($input: AddDiscussionCommentInput!) {
        addDiscussionComment(input: $input) { comment { id } }
      }`,
      { input },
    )
    return
  }
  await github.rest.issues.createComment({
    ...repo, issue_number: payload.issue.number, body,
  })
}

async function handleComment(github, eventName, payload, policy = loadPolicy()) {
  const cmd = parseCommand(payload.comment?.body)
  if (!cmd) return { status: 'ignored', reason: 'no-command' }

  const actor = payload.comment?.user
  if (!await isMaintainer(github, actor, policy)) {
    return { status: 'ignored', reason: 'not-maintainer' }
  }

  const rawTarget = cmd.target || (eventName === 'discussion_comment'
    ? payload.discussion?.user?.login
    : payload.issue?.user?.login)
  if (!rawTarget || !GITHUB_LOGIN_RE.test(rawTarget)) {
    await replyToComment(
      github, eventName, payload,
      `无法识别目标 GitHub 用户名 \`${rawTarget || ''}\`，请使用 \`/${cmd.action} @username\` 指定有效账号。`,
    )
    return { status: 'invalid-target' }
  }

  const sourceRef = eventName === 'discussion_comment'
    ? `discussion #${payload.discussion.number}`
    : `issue #${payload.issue.number}`

  if (cmd.action === 'approve') {
    let userData
    try {
      const res = await github.rest.users.getByUsername({ username: rawTarget })
      userData = res.data
    } catch (err) {
      if (err?.status === 404) {
        await replyToComment(github, eventName, payload, `未找到 GitHub 用户 \`@${rawTarget}\`，请核对用户名后重试。`)
        return { status: 'user-not-found' }
      }
      throw err
    }

    const canonical = userData.login
    const { text, sha } = await readAllowlistFile(github)
    if (policy.approved.has(canonical.toLowerCase()) || parseUserList(text).has(canonical.toLowerCase())) {
      await replyToComment(github, eventName, payload, `@${canonical} 已在受邀贡献者名单中，无需重复添加。`)
      return { status: 'noop', target: canonical }
    }

    const { content } = updateAllowlistContent(text, 'approve', canonical)
    await writeAllowlist(
      github, content,
      `chore(pr-gate): approve @${canonical} via ${sourceRef} (by @${actor.login})`,
      sha,
    )
    await replyToComment(
      github, eventName, payload,
      `已将 @${canonical} 加入受邀贡献者名单（由 @${actor.login} 授权，写入 \`${ALLOWLIST_BRANCH}\` 分支），现在可以直接提交 PR。如需撤回，可由维护者回复 \`/revoke @${canonical}\`。`,
    )
    return { status: 'approved', target: canonical }
  }

  const { text, sha } = await readAllowlistFile(github)
  const inStatic = policy.approved.has(rawTarget.toLowerCase())
  const { changed, content } = updateAllowlistContent(text, 'revoke', rawTarget)
  if (changed) {
    await writeAllowlist(
      github, content,
      `chore(pr-gate): revoke @${rawTarget} via ${sourceRef} (by @${actor.login})`,
      sha,
    )
  }
  let reply
  if (changed && !inStatic) {
    reply = `已将 @${rawTarget} 从动态受邀贡献者名单移除（由 @${actor.login} 操作）。`
  } else if (changed && inStatic) {
    reply = `已将 @${rawTarget} 从动态受邀贡献者名单移除，但该账号同时列在 \`main\` 分支的 \`.github/APPROVED_CONTRIBUTORS\` 中，需通过 PR 移除静态名单。`
  } else if (!changed && inStatic) {
    reply = `@${rawTarget} 不在动态名单中，但列在 \`main\` 分支的 \`.github/APPROVED_CONTRIBUTORS\` 中，需通过 PR 移除。`
  } else {
    reply = `@${rawTarget} 不在受邀贡献者名单中。`
  }
  await replyToComment(github, eventName, payload, reply)
  return { status: changed ? 'revoked' : 'noop', target: rawTarget }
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

module.exports = {
  ALLOWLIST_BRANCH,
  ALLOWLIST_PATH,
  parseUserList,
  parseCommand,
  updateAllowlistContent,
  decision,
  run,
  handleComment,
}
