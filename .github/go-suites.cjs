const { execFileSync } = require('node:child_process')

const full = ['unit', 'race', 'coverage']

function contentOnly(path) {
  if (/[\r\n]/.test(path)) return false
  return path === 'README.md' || path === 'README.en.md' ||
    /^docs\/.+\.md$/.test(path) ||
    /^site\/.+\.(html|css|js|svg|png|jpe?g|webp|ico|woff2?)$/.test(path) ||
    /^web\/(src|public|scripts)\/.+\.(tsx?|mts|jsx?|mjs|css|html|json|svg|png|jpe?g|webp|ico|woff2?)$/.test(path)
}

function git(args) {
  return execFileSync('git', args, { encoding: 'utf8' })
}

function suites({ GITHUB_EVENT_NAME: event, BASE_SHA: base, HEAD_SHA: head }, run = git) {
  if (event !== 'pull_request' || ![base, head].every(sha => /^[0-9a-f]{40}$/.test(sha))) return full
  try {
    // Only narrow a verified PR merge checkout. Depth two includes both parents.
    const parents = run(['show', '-s', '--format=%P', 'HEAD']).trim()
    if (parents !== base + ' ' + head) return full
    // Include BOTH paths of a rename, even when the destination is a document.
    const names = run(['diff', '--no-renames', '--name-only', '-z', '--ignore-submodules=none', base, 'HEAD', '--'])
    if (names.endsWith('\0') && names.slice(0, -1).split('\0').every(contentOnly)) return ['contracts']
  } catch {
    console.error('Cannot verify changed paths. Running all Go suites.')
  }
  return full
}

if (require.main === module) console.log('suites=' + JSON.stringify(suites(process.env)))
module.exports = { suites }
