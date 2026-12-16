const test = require('node:test')
const assert = require('node:assert/strict')
const { suites } = require('./go-suites.cjs')

const base = 'a'.repeat(40)
const head = 'b'.repeat(40)
const pr = { GITHUB_EVENT_NAME: 'pull_request', BASE_SHA: base, HEAD_SHA: head }
const full = ['unit', 'race', 'coverage']

function checkout(names, parents = base + ' ' + head) {
  return args => args[0] === 'show' ? parents + '\n' : names
}

test('content-only PRs still run the Go contracts', () => {
  const files = [
    'README.md', 'README.en.md', 'docs/user-guide/使用 指南.md', 'site/index.html',
    'site/showcase/ui.webp', 'web/src/demo/Document.tsx', 'web/src/lib/labels.ts',
    'web/public/favicon.svg', 'web/scripts/render-docs.mjs', 'web/scripts/docs-pages.json',
  ]
  assert.deepEqual(suites(pr, checkout(files.join('\0') + '\0')), ['contracts'])
})

test('any other path in a mixed PR keeps all suites', () => {
  for (const path of [
    'bridge/types.go', 'go.mod', 'Makefile', '.github/workflows/ci.yml', 'web/pnpm-lock.yaml',
    'web/package.json', 'web/vite.config.ts', 'scripts/build.sh', 'cmd/cc-stand/webdist/app.js',
    'web/src/main.go', 'site/readme.md', 'docs/example.go', 'docs/a\n.go.md', 'x/README.md',
  ]) {
    assert.deepEqual(suites(pr, checkout('README.md\0' + path + '\0')), full, path)
  }
})

test('renaming Go code to a document includes the removed source', () => {
  let diff
  const result = suites(pr, args => {
    if (args[0] === 'show') return base + ' ' + head
    diff = args
    return 'bridge/types.go\0docs/notes.md\0'
  })
  assert.deepEqual(diff, ['diff', '--no-renames', '--name-only', '-z', '--ignore-submodules=none', base, 'HEAD', '--'])
  assert.deepEqual(result, full)
})

test('pushes, unverified checkouts, empty or incomplete diffs and git failures run all suites', () => {
  const doc = 'docs/testing.md\0'
  assert.deepEqual(suites({ ...pr, GITHUB_EVENT_NAME: 'push' }, checkout(doc)), full)
  assert.deepEqual(suites({ ...pr, BASE_SHA: '' }, checkout(doc)), full)
  for (const parents of ['', base, head + ' ' + base, base + ' ' + head + ' ' + head]) {
    assert.deepEqual(suites(pr, checkout(doc, parents)), full)
  }
  for (const names of ['', 'docs/testing.md', '\0']) {
    assert.deepEqual(suites(pr, checkout(names)), full)
  }
  assert.deepEqual(suites(pr, () => { throw new Error('git failed') }), full)
})
