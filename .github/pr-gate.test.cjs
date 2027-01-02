const test = require('node:test')
const assert = require('node:assert/strict')
const {
  ALLOWLIST_BRANCH,
  ALLOWLIST_PATH,
  run,
  decision,
  parseUserList,
  parseCommand,
  updateAllowlistContent,
  handleComment,
} = require('./pr-gate.cjs')

const maintainer = { login: 'XinhhD', id: 33118163 }
const writer = { login: 'Writer', id: 200 }
const visitor = { login: 'Visitor', id: 100 }
const pr = { number: 42, user: visitor, state: 'open', head: { sha: 'abc' } }
const payload = { pull_request: { number: pr.number } }
const policy = { maintainers: new Set(['xinhhd', 'dark2momo']), approved: new Set(['trusted']) }
const marker = '<!-- cc-stand:pr-gate -->'
const reopen = actor => ({ event: 'reopened', actor })
const closed = { event: 'closed', actor: visitor }

function notFoundError() {
  const err = new Error('Not Found')
  err.status = 404
  return err
}

function api({
  permissions = {},
  events = [],
  comments = [],
  current = pr,
  dynamicApproved = null,
  dynamicError = null,
  users = {},
} = {}) {
  const table = new Map([
    [maintainer.login.toLowerCase(), { permission: 'write', user: { id: maintainer.id } }],
    [writer.login.toLowerCase(), { permission: 'write', user: { id: writer.id } }],
    [visitor.login.toLowerCase(), { permission: 'none', user: { id: visitor.id } }],
  ])
  for (const [login, entry] of Object.entries(permissions)) {
    table.set(login.toLowerCase(), entry)
  }
  const userTable = new Map([
    [visitor.login.toLowerCase(), { login: visitor.login, id: visitor.id }],
    [writer.login.toLowerCase(), { login: writer.login, id: writer.id }],
    [maintainer.login.toLowerCase(), { login: maintainer.login, id: maintainer.id }],
  ])
  for (const [login, entry] of Object.entries(users)) {
    userTable.set(login.toLowerCase(), entry)
  }
  const calls = []
  const writes = []
  const replies = []
  let reads = 0
  const pulls = {
    async get({ pull_number }) {
      assert.equal(pull_number, pr.number)
      return { data: reads++ ? current : pr }
    },
    async update({ pull_number, state }) {
      assert.equal(pull_number, pr.number)
      calls.push(state)
    },
  }
  const repos = {
    async getCollaboratorPermissionLevel({ username }) {
      const entry = table.get(username.toLowerCase()) ?? { permission: 'none', user: { id: 999 } }
      return { data: entry }
    },
    async getContent({ path, ref }) {
      assert.equal(path, ALLOWLIST_PATH)
      assert.equal(ref, ALLOWLIST_BRANCH)
      if (dynamicError) throw dynamicError
      if (!dynamicApproved) throw notFoundError()
      return {
        data: {
          content: Buffer.from(dynamicApproved.text, 'utf8').toString('base64'),
          sha: dynamicApproved.sha,
        },
      }
    },
    async createOrUpdateFileContents({ branch, path, message, content, sha }) {
      assert.equal(branch, ALLOWLIST_BRANCH)
      assert.equal(path, ALLOWLIST_PATH)
      const decoded = Buffer.from(content, 'base64').toString('utf8')
      writes.push({ mode: 'update', message, content: decoded, sha })
    },
  }
  const git = {
    async createBlob({ content }) {
      writes.push({ mode: 'blob', content })
      return { data: { sha: 'blob-sha' } }
    },
    async createTree({ tree }) {
      assert.deepEqual(tree, [{ path: ALLOWLIST_PATH, mode: '100644', type: 'blob', sha: 'blob-sha' }])
      return { data: { sha: 'tree-sha' } }
    },
    async createCommit({ message, tree, parents }) {
      assert.equal(tree, 'tree-sha')
      assert.deepEqual(parents, [])
      writes.push({ mode: 'commit', message })
      return { data: { sha: 'commit-sha' } }
    },
    async createRef({ ref, sha }) {
      assert.equal(ref, `refs/heads/${ALLOWLIST_BRANCH}`)
      assert.equal(sha, 'commit-sha')
      writes.push({ mode: 'ref', ref, sha })
    },
  }
  const userApi = {
    async getByUsername({ username }) {
      const entry = userTable.get(username.toLowerCase())
      if (!entry) throw notFoundError()
      return { data: entry }
    },
  }
  const issues = {
    listEventsForTimeline() {},
    listComments() {},
    async createComment({ issue_number, body }) {
      if (body.startsWith(marker)) {
        assert.equal(issue_number, pr.number)
        calls.push('create')
        comments.push({ id: 3, user: { id: 41898282 }, body })
        return
      }
      replies.push({ via: 'issue', issue_number, body })
    },
    async updateComment({ comment_id, body }) {
      assert.ok(body.startsWith(marker))
      calls.push('update ' + comment_id)
    },
  }
  return {
    calls, writes, replies, rest: { pulls, repos, issues, git, users: userApi },
    async graphql(query, variables) {
      assert.match(query, /addDiscussionComment/)
      replies.push({ via: 'discussion', input: variables.input })
    },
    async paginate(method, { issue_number }) {
      assert.equal(issue_number, pr.number)
      if (method === issues.listEventsForTimeline) return typeof events === 'function' ? events() : events
      assert.equal(method, issues.listComments)
      return comments
    },
  }
}

async function refused(github, request = pr) {
  assert.match(await decision(github, request, policy), /\S/)
}

test('lists ignore blank lines and comments and normalize login case', () => {
  assert.deepEqual(parseUserList('# team\r\nXinhhD\r\n\r\nxinhhd\ndark2momo\n'), policy.maintainers)
})

test('collaborators with write access can submit without being listed', async () => {
  const request = { ...pr, user: writer }
  for (const permission of ['write', 'maintain', 'admin']) {
    const github = api({ permissions: { [writer.login]: { permission, user: { id: writer.id } } } })
    assert.equal(await decision(github, request, policy), null)
  }
  for (const permission of ['read', 'triage', 'none']) {
    const github = api({ permissions: { [writer.login]: { permission, user: { id: writer.id } } } })
    await refused(github, request)
  }
  await refused(api({ permissions: { [writer.login]: { permission: 'write', user: { id: visitor.id } } } }), request)
  await refused(api(), { ...pr, body: 'Discussion: https://github.com/alibaba/cc-stand/discussions/1' })
})

test('maintainers need a matching identity and current write access', async () => {
  const request = { ...pr, user: maintainer }
  for (const permission of ['write', 'maintain', 'admin']) {
    const github = api({ permissions: { [maintainer.login]: { permission, user: { id: maintainer.id } } } })
    assert.equal(await decision(github, request, policy), null)
  }
  await refused(api({ permissions: { [maintainer.login]: { permission: 'read', user: { id: maintainer.id } } } }), request)
  await refused(api({ permissions: { [maintainer.login]: { permission: 'write', user: { id: visitor.id } } } }), request)
})

test('approved contributors and known bot IDs can submit without write access', async () => {
  for (const user of [{ login: 'Trusted', id: 101 }, { login: 'dependabot[bot]', id: 49699333 },
    { login: 'github-actions[bot]', id: 41898282 }]) {
    assert.equal(await decision(api(), { ...pr, user }, policy), null)
  }
  await refused(api(), { ...pr, user: { ...visitor, login: 'github-actions[bot]' } })
})

test('only the latest reopen by a verified maintainer exempts this PR', async () => {
  const events = [closed, reopen(visitor), closed, reopen(maintainer), { event: 'commented', actor: visitor }]
  assert.equal(await decision(api({ events }), pr, policy), null)
  await refused(api({ events: [closed, reopen(writer)] }))
  await refused(api({ events, permissions: { [maintainer.login]: { permission: 'read', user: { id: maintainer.id } } } }))
  await refused(api({ events, permissions: { [maintainer.login]: { permission: 'write', user: { id: visitor.id } } } }))
  await refused(api({ events: [...events, closed, reopen(visitor)] }))
  await refused(api({ events: [...events, closed] }))
})

test('close before notifying and update only the genuine bot comment', async () => {
  const forged = { id: 1, user: visitor, body: marker }
  const fresh = api({ comments: [forged] })
  await run(fresh, payload, policy)
  assert.deepEqual(fresh.calls, ['closed', 'create'])
  await run(fresh, payload, policy)
  assert.deepEqual(fresh.calls, ['closed', 'create', 'closed'])
  const repeat = api({ comments: [forged, { id: 2, user: { id: 41898282 }, body: marker }] })
  await run(repeat, payload, policy)
  assert.deepEqual(repeat.calls, ['closed', 'update 2'])
})

test('recheck PR state, head and reopen history before closing', async () => {
  const snapshots = [[], [closed, reopen(maintainer)]]
  const events = () => snapshots.shift()
  for (const github of [api({ current: { ...pr, state: 'closed' } }),
    api({ current: { ...pr, head: { sha: 'new' } } }), api({ events })]) {
    await run(github, payload, policy)
    assert.deepEqual(github.calls, [])
  }
})

test('API failures surface without closing or posting a rejection', async () => {
  const failed = async () => { throw new Error('unavailable') }
  const github = api()
  github.paginate = failed
  await assert.rejects(run(github, payload, policy), /unavailable/)
  assert.deepEqual(github.calls, [])
  const permissions = api()
  permissions.rest.repos.getCollaboratorPermissionLevel = failed
  await assert.rejects(decision(permissions, { ...pr, user: maintainer }, policy), /unavailable/)
  await assert.rejects(decision(permissions, { ...pr, user: writer }, policy), /unavailable/)
  const allowlistDown = api({ dynamicError: new Error('github 502') })
  await assert.rejects(decision(allowlistDown, pr, policy), /github 502/)
})

test('dynamic allowlist branch allows contributors and treats 404 as empty', async () => {
  const allowed = api({ dynamicApproved: { text: '# dynamic\nVisitor\n', sha: 'sha-1' } })
  assert.equal(await decision(allowed, pr, policy), null)
  await refused(api({ dynamicApproved: null }), pr)
})

test('parseCommand recognizes valid commands and skips quotes, code fences, and invalid syntax', () => {
  assert.deepEqual(parseCommand('/approve'), { action: 'approve', target: null })
  assert.deepEqual(parseCommand('Looks good!\n/approve @Octo-Cat\n'), { action: 'approve', target: 'Octo-Cat' })
  assert.deepEqual(parseCommand('/APPROVE octocat'), { action: 'approve', target: 'octocat' })
  assert.deepEqual(parseCommand('/revoke @Octo-Cat'), { action: 'revoke', target: 'Octo-Cat' })
  assert.equal(parseCommand('```md\n/approve @Visitor\n```'), null)
  assert.equal(parseCommand('~~~\n/revoke @Visitor\n~~~'), null)
  assert.equal(parseCommand('> /approve @Visitor'), null)
  assert.equal(parseCommand('/approve @Visitor extra'), null)
  assert.equal(parseCommand('/approve @dependabot[bot]'), null)
  assert.equal(parseCommand('/approve -badname'), null)
})

test('updateAllowlistContent appends and revokes idempotently while preserving comments', () => {
  const added = updateAllowlistContent('', 'approve', 'Visitor')
  assert.equal(added.changed, true)
  assert.match(added.content, /Visitor\n$/)
  assert.deepEqual(updateAllowlistContent(added.content, 'approve', 'visitor'), { changed: false, content: added.content })
  const removed = updateAllowlistContent(added.content, 'revoke', 'VISITOR')
  assert.equal(removed.changed, true)
  assert.equal(parseUserList(removed.content).size, 0)
  assert.deepEqual(updateAllowlistContent(removed.content, 'revoke', 'Visitor'), { changed: false, content: removed.content })
})

test('handleComment silently ignores non-maintainers including non-maintainer writers', async () => {
  const payload = {
    discussion: { number: 15, node_id: 'D_15', user: visitor },
    comment: { body: '/approve', user: writer, node_id: 'DC_1', parent_id: null },
  }
  const github = api()
  const res = await handleComment(github, 'discussion_comment', payload, policy)
  assert.deepEqual(res, { status: 'ignored', reason: 'not-maintainer' })
  assert.deepEqual(github.writes, [])
  assert.deepEqual(github.replies, [])
})

test('handleComment bootstraps orphan branch on Discussion /approve and handles nested replyToId', async () => {
  const top = {
    discussion: { number: 15, node_id: 'D_15', user: visitor },
    comment: { body: '/approve', user: maintainer, node_id: 'DC_1', parent_id: null },
  }
  const g1 = api()
  const r1 = await handleComment(g1, 'discussion_comment', top, policy)
  assert.deepEqual(r1, { status: 'approved', target: visitor.login })
  assert.equal(g1.writes.some(w => w.mode === 'blob' && /Visitor\n$/.test(w.content)), true)
  assert.equal(g1.writes.some(w => w.mode === 'ref' && w.ref === `refs/heads/${ALLOWLIST_BRANCH}`), true)
  assert.equal(g1.replies[0].via, 'discussion')
  assert.equal(g1.replies[0].input.replyToId, 'DC_1')

  const nested = {
    discussion: { number: 15, node_id: 'D_15', user: visitor },
    comment: { body: '/approve @Visitor', user: maintainer, node_id: 'DC_2', parent_id: 123 },
  }
  const g2 = api()
  await handleComment(g2, 'discussion_comment', nested, policy)
  assert.equal(g2.replies[0].via, 'discussion')
  assert.equal('replyToId' in g2.replies[0].input, false)
})

test('handleComment updates existing allowlist on Issue /approve with canonical login', async () => {
  const payload = {
    issue: { number: 88, user: visitor },
    comment: { body: '/approve @newuser', user: maintainer },
  }
  const github = api({
    dynamicApproved: { text: '# dynamic\nVisitor\n', sha: 'sha-1' },
    users: { newuser: { login: 'NewUser', id: 300 } },
  })
  const res = await handleComment(github, 'issue_comment', payload, policy)
  assert.deepEqual(res, { status: 'approved', target: 'NewUser' })
  assert.equal(github.writes.length, 1)
  assert.equal(github.writes[0].mode, 'update')
  assert.equal(github.writes[0].sha, 'sha-1')
  assert.equal(github.writes[0].content, '# dynamic\nVisitor\nNewUser\n')
  assert.match(github.writes[0].message, /approve @NewUser via issue #88/)
  assert.equal(github.replies[0].via, 'issue')
  assert.match(github.replies[0].body, /@NewUser/)
})

test('handleComment handles duplicate approve and missing GitHub user without writing', async () => {
  const issue = { number: 89, user: visitor }
  const dupDyn = api({ dynamicApproved: { text: '# dynamic\nVisitor\n', sha: 'sha-1' } })
  const rDyn = await handleComment(dupDyn, 'issue_comment', { issue, comment: { body: '/approve', user: maintainer } }, policy)
  assert.deepEqual(rDyn, { status: 'noop', target: 'Visitor' })
  assert.deepEqual(dupDyn.writes, [])

  const dupStatic = api({ users: { trusted: { login: 'Trusted', id: 101 } } })
  const rStatic = await handleComment(dupStatic, 'issue_comment', { issue, comment: { body: '/approve @trusted', user: maintainer } }, policy)
  assert.deepEqual(rStatic, { status: 'noop', target: 'Trusted' })
  assert.deepEqual(dupStatic.writes, [])

  const missing = api()
  const rMissing = await handleComment(missing, 'issue_comment', { issue, comment: { body: '/approve @nobody', user: maintainer } }, policy)
  assert.deepEqual(rMissing, { status: 'user-not-found' })
  assert.deepEqual(missing.writes, [])
  assert.match(missing.replies[0].body, /未找到/)
})

test('handleComment /revoke removes from dynamic list and warns on static entries', async () => {
  const issue = { number: 90, user: visitor }
  const g1 = api({ dynamicApproved: { text: '# dynamic\nVisitor\n', sha: 'sha-1' } })
  const r1 = await handleComment(g1, 'issue_comment', { issue, comment: { body: '/revoke @visitor', user: maintainer } }, policy)
  assert.deepEqual(r1, { status: 'revoked', target: 'visitor' })
  assert.equal(g1.writes.length, 1)
  assert.equal(parseUserList(g1.writes[0].content).size, 0)
  assert.match(g1.replies[0].body, /移除/)

  const g2 = api({ dynamicApproved: { text: '# dynamic\nTrusted\n', sha: 'sha-2' } })
  const r2 = await handleComment(g2, 'issue_comment', { issue, comment: { body: '/revoke @Trusted', user: maintainer } }, policy)
  assert.deepEqual(r2, { status: 'revoked', target: 'Trusted' })
  assert.match(g2.replies[0].body, /APPROVED_CONTRIBUTORS/)

  const g3 = api()
  const r3 = await handleComment(g3, 'issue_comment', { issue, comment: { body: '/revoke @Visitor', user: maintainer } }, policy)
  assert.deepEqual(r3, { status: 'noop', target: 'Visitor' })
  assert.deepEqual(g3.writes, [])
})
