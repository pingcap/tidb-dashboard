const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')
const { join } = require('node:path')
const test = require('node:test')
const { transformSync } = require('esbuild')

// Use the existing compiler and Node runner; no browser or test dependency.
const source = readFileSync(
  join(__dirname, '../src/apps/TopSQL/utils/response.ts'),
  'utf8'
)
const compiled = { exports: {} }
new Function(
  'module',
  'exports',
  transformSync(source, { loader: 'ts', format: 'cjs' }).code
)(compiled, compiled.exports)
const { getTopSQLBucketSeconds } = compiled.exports

test('ng-monitoring uses its requested window regardless of gaps between records', () => {
  assert.equal(getTopSQLBucketSeconds(60, 7200), 60)
  assert.equal(getTopSQLBucketSeconds(37, 7200), 37)
})

test('Delta Lake buckets follow integer division and whole-minute boundaries', () => {
  for (const [range, expected] of [
    [9000, 60],
    [9149, 60],
    [9150, 120],
    [18000, 120],
    [18150, 180]
  ]) {
    assert.equal(getTopSQLBucketSeconds(17, range, 'deltalake'), expected)
    assert.equal(getTopSQLBucketSeconds(17, range), 17)
  }
})
