const test = require('node:test')
const assert = require('node:assert/strict')
const { run, decision, parseUserList } = require('./pr-gate.cjs')

const maintainer = { login: 'XinhhD', id: 33118163 }
const visitor = { login: 'Visitor', id: 100 }
const pr = { number: 42, user: visitor, state: 'open', head: { sha: 'abc' } }
const payload = { pull_request: { number: pr.number } }
const policy = { maintainers: new Set(['xinhhd', 'dark2momo']), approved: new Set(['trusted']) }
const marker = '<!-- cc-stand:pr-gate -->'
const reopen = actor => ({ event: 'reopened', actor })
const closed = { event: 'closed', actor: visitor }

function api({ permission = 'write', id = maintainer.id, events = [], comments = [], current = pr } = {}) {
  const calls = []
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
    async getCollaboratorPermissionLevel() { return { data: { permission, user: { id } } } },
  }
  const issues = {
    listEventsForTimeline() {},
    listComments() {},
    async createComment({ issue_number, body }) {
      assert.equal(issue_number, pr.number)
      assert.ok(body.startsWith(marker))
      calls.push('create')
      comments.push({ id: 3, user: { id: 41898282 }, body })
    },
    async updateComment({ comment_id, body }) {
      assert.ok(body.startsWith(marker))
      calls.push('update ' + comment_id)
    },
  }
  return {
    calls, rest: { pulls, repos, issues },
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

test('maintainers need a matching identity and current write access', async () => {
  const request = { ...pr, user: maintainer }
  for (const permission of ['write', 'maintain', 'admin']) {
    assert.equal(await decision(api({ permission }), request, policy), null)
  }
  await refused(api({ permission: 'read' }), request)
  await refused(api({ id: visitor.id }), request)
  await refused(api({ id: visitor.id }), { ...pr, body: 'Discussion: https://github.com/alibaba/cc-stand/discussions/1' })
})

test('approved contributors and known bot IDs can submit without write access', async () => {
  for (const user of [{ login: 'Trusted', id: 101 }, { login: 'dependabot[bot]', id: 49699333 },
    { login: 'github-actions[bot]', id: 41898282 }]) {
    assert.equal(await decision(api({ permission: 'none' }), { ...pr, user }, policy), null)
  }
  await refused(api(), { ...pr, user: { ...visitor, login: 'github-actions[bot]' } })
})

test('only the latest reopen by a verified maintainer exempts this PR', async () => {
  const events = [closed, reopen(visitor), closed, reopen(maintainer), { event: 'commented', actor: visitor }]
  assert.equal(await decision(api({ events }), pr, policy), null)
  await refused(api({ events, permission: 'read' }))
  await refused(api({ events, id: visitor.id }))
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
})
