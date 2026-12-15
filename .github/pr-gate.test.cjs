const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')
const { join } = require('node:path')
const test = require('node:test')
const { discussionNumber, decision, run } = require('./pr-gate.cjs')

const link = 'Discussion: https://github.com/alibaba/cc-stand/discussions/42'
const time = minute => `2026-12-15T10:0${minute}:00Z`
const pr = {
  number: 45, body: link, user: { id: 100, login: 'contributor' },
  created_at: time(5), head: { repo: { full_name: 'contributor/cc-stand' } },
}
const owner = { login: 'XinhhD', databaseId: 33118163 }
const maintainer = { login: 'dark2momo', databaseId: 200794057 }
const approval = {
  author: owner, body: '/approve-pr', createdAt: time(2), lastEditedAt: null, isMinimized: false,
}

function api({ discussion = {}, pages = [[approval]], role = 'read', approverRole = 'write' } = {}) {
  return {
    rest: { repos: {
      async getCollaboratorPermissionLevel({ username }) {
        const reviewer = [owner, maintainer].find(u => u.login.toLowerCase() === username.toLowerCase())
        return { data: { permission: reviewer ? approverRole : role, user: { id: reviewer?.databaseId ?? pr.user.id } } }
      },
    } },
    async graphql(query, { number, cursor }) {
      assert.equal(number, 42)
      const index = Number(cursor ?? 0)
      assert.ok(index < pages.length)
      const pageInfo = { hasNextPage: index + 1 < pages.length, endCursor: String(index + 1) }
      return { repository: { discussion: {
        author: { databaseId: pr.user.id }, category: { slug: 'ideas' }, closed: false,
        createdAt: time(1), lastEditedAt: null, ...discussion,
        comments: { nodes: pages[index], pageInfo },
      } } }
    },
  }
}

async function denied(client, request = pr) {
  assert.match(await decision(client, request), /\S/)
}

test('require one explicit link from this repository and ignore the template example', () => {
  const template = readFileSync(join(__dirname, 'PULL_REQUEST_TEMPLATE.md'), 'utf8')
  assert.equal(discussionNumber(template), null)
  assert.equal(discussionNumber(`${template}\r\n${link}\r\n`), 42)
  for (const body of ['', `${link}\n${link}`, link.replace('alibaba', 'other'), link.replace('42', '0'),
    link + 'x', link + '0'.repeat(18), '> ' + link, '<!--\n' + link + '\n-->']) {
    assert.equal(discussionNumber(body), null, body)
  }
})

test('allow either maintainer, including approvals beyond the first page', async () => {
  assert.equal(await decision(api(), pr), null)
  assert.equal(await decision(api({ pages: [[], [{ ...approval, author: maintainer }]] }), pr), null)
})

test('require an open Ideas discussion by the PR author with the approved content', async () => {
  await denied(api(), { ...pr, body: '' })
  for (const discussion of [{ author: { databaseId: 101 } }, { author: null }, { closed: true },
    { category: { slug: 'general' } }, { lastEditedAt: time(3) }]) {
    await denied(api({ discussion }))
  }
})

test('reject missing, quoted, edited, hidden, late and impersonated approvals', async () => {
  await denied(api({ pages: [[]] }))
  await denied(api({ approverRole: 'read' }))
  for (const change of [{ body: '> /approve-pr' }, { body: '/approve-pr later' },
    { lastEditedAt: time(3) }, { isMinimized: true }, { createdAt: time(6) },
    { author: null }, { author: { ...owner, databaseId: 999 } }]) {
    await denied(api({ pages: [[{ ...approval, ...change }]] }))
  }
})

test('revocation on a later page invalidates a previous approval even after the PR opened', async () => {
  const revoked = { ...approval, body: '/revoke-pr', author: maintainer, createdAt: time(6) }
  await denied(api({ pages: [[approval], [revoked]] }))
})

test('only collaborators with write access and the repository Dependabot bypass intake', async () => {
  const direct = { ...pr, body: '' }
  for (const role of ['write', 'maintain', 'admin']) {
    assert.equal(await decision(api({ role }), direct), null)
  }
  await denied(api({ role: 'triage' }), direct)
  const bot = { ...direct, user: { id: 49699333, login: 'dependabot[bot]', type: 'Bot' } }
  await denied(api(), bot)
  assert.equal(await decision(api(), { ...bot, head: { repo: { full_name: 'alibaba/cc-stand' } } }), null)
})

test('surface transient API errors instead of treating them as a reason to close a PR', async () => {
  const failure = Object.assign(new Error('service unavailable'), { status: 503 })
  const client = api()
  client.graphql = async () => { throw failure }
  await assert.rejects(decision(client, pr), failure)
  client.rest.repos.getCollaboratorPermissionLevel = async () => { throw failure }
  await assert.rejects(decision(client, { ...pr, body: '' }), failure)
})

test('close an unapproved PR once, avoid duplicate comments and leave concurrent edits alone', async () => {
  for (const scenario of ['new', 'reopened', 'edited']) {
    const client = api()
    const pull = { ...pr, state: 'open', body: '' }
    const actions = []
    let reads = 0
    client.rest.pulls = {
      async get() {
        const edited = ++reads > 1 && scenario === 'edited'
        return { data: edited ? { ...pull, body: link } : pull }
      },
      async update({ state }) { actions.push(state) },
    }
    client.rest.issues = {
      async createComment() { actions.push('comment') },
      async updateComment() { actions.push('update') },
    }
    client.paginate = async () => scenario === 'reopened'
      ? [{ id: 9, user: { id: 41898282 }, body: '<!-- cc-stand:discussion-review -->' }] : []
    await run(client, { pull_request: { number: pr.number } })
    const expected = scenario === 'reopened' ? ['closed', 'update'] : ['closed', 'comment']
    assert.deepEqual(actions, scenario === 'edited' ? [] : expected)
  }
})

test('recheck only linked PRs on a discussion event, including revocation', async () => {
  const payload = { discussion: { number: 42 } }
  for (const revoked of [false, true]) {
    const pages = [[approval]]
    if (revoked) pages[0].push({ ...approval, body: '/revoke-pr', createdAt: time(6) })
    const client = api({ pages })
    const actions = []
    client.rest.pulls = {
      list() {},
      async get({ pull_number }) {
        assert.equal(pull_number, pr.number)
        return { data: { ...pr, state: 'open' } }
      },
      async update({ state }) { actions.push(state) },
    }
    client.rest.issues = {
      listComments() {},
      async createComment() { throw new Error('locked thread') },
    }
    client.paginate = async method => method === client.rest.pulls.list
      ? [{ number: 44, body: link + '1' }, pr] : []
    if (revoked) await assert.rejects(run(client, payload), /locked thread/)
    else await run(client, payload)
    assert.deepEqual(actions, revoked ? ['closed'] : [])
  }
})
