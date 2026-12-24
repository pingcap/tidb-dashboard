const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')
const { join } = require('node:path')
const test = require('node:test')
const { transformSync } = require('esbuild')

const compiled = { exports: {} }
const source = readFileSync(
  join(__dirname, '../src/apps/TopSQL/utils/instances.ts'),
  'utf8'
)
new Function(
  'module',
  'exports',
  transformSync(source, { loader: 'ts', format: 'cjs' }).code
)(compiled, compiled.exports)
const { resolveTopSQLInstance, createLatestTopSQLInstanceRequest } =
  compiled.exports
const tikv = { instance: 'store-1', instance_type: 'tikv' }
const tidb = { instance: 'tidb-1', instance_type: 'tidb' }
test('only selects the requested catalog entry', () => {
  const items = [tidb, tikv]
  assert.equal(resolveTopSQLInstance(items, null, null), null)
  assert.equal(resolveTopSQLInstance(items, 'store-1', 'tikv'), tikv)
  assert.equal(resolveTopSQLInstance(items, 'store-1', 'tidb'), null)
  assert.equal(resolveTopSQLInstance([], 'store-1', 'tikv'), null)
})

function deferred() {
  let resolve
  let reject
  const promise = new Promise((yes, no) => {
    resolve = yes
    reject = no
  })
  return { promise, resolve, reject }
}

test('late old catalog cannot override the current catalog or trigger URL normalization', async () => {
  const run = createLatestTopSQLInstanceRequest()
  const old = deferred()
  const latest = deferred()
  const applied = []
  const settled = []
  const oldRequest = run(
    () => old.promise,
    (rows) => applied.push(rows),
    () => settled.push('old')
  )
  const latestRequest = run(
    () => latest.promise,
    (rows) => applied.push(rows),
    () => settled.push('latest')
  )
  latest.resolve([tikv])
  assert.deepEqual(await latestRequest, [tikv])
  old.resolve([tidb])
  assert.equal(await oldRequest, null)
  assert.deepEqual(applied, [[tikv]])
  assert.deepEqual(settled, ['latest'])
})

test('older catalog cannot stop loading while a newer catalog is pending', async () => {
  const run = createLatestTopSQLInstanceRequest()
  const old = deferred()
  const latest = deferred()
  let settled = 0
  const applied = []
  const oldRequest = run(
    () => old.promise,
    (rows) => applied.push(rows),
    () => settled++
  )
  const latestRequest = run(
    () => latest.promise,
    (rows) => applied.push(rows),
    () => settled++
  )
  old.resolve([tidb])
  assert.equal(await oldRequest, null)
  assert.equal(settled, 0)
  assert.deepEqual(applied, [])
  latest.resolve([tikv])
  assert.deepEqual(await latestRequest, [tikv])
  assert.equal(settled, 1)
  assert.deepEqual(applied, [[tikv]])
})

test('a failed latest catalog does not revive an obsolete response', async () => {
  const run = createLatestTopSQLInstanceRequest()
  const old = deferred()
  const latest = deferred()
  const applied = []
  let settled = 0
  const oldRequest = run(
    () => old.promise,
    (rows) => applied.push(rows),
    () => settled++
  )
  const latestRequest = run(
    () => latest.promise,
    (rows) => applied.push(rows),
    () => settled++
  )
  latest.reject(new Error('catalog unavailable'))
  await assert.rejects(latestRequest, /catalog unavailable/)
  old.resolve([tidb])
  assert.equal(await oldRequest, null)
  assert.deepEqual(applied, [])
  assert.equal(settled, 1)
})
