const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')
const { join } = require('node:path')
const test = require('node:test')
const { transformSync } = require('esbuild')

const source = readFileSync(
  join(__dirname, '../src/apps/KeyViz/utils/dateRange.ts'),
  'utf8'
)
const compiled = { exports: {} }
new Function(
  'module',
  'exports',
  transformSync(source, { loader: 'ts', format: 'cjs' }).code
)(compiled, compiled.exports)

const {
  DEFAULT_DATE_RANGE_OPTIONS,
  normalizeDateRangeOptions,
  getInitialDateRangeSeconds
} = compiled.exports

test('defaults to standard KeyViz date range options and 6h initial window', () => {
  assert.deepEqual(normalizeDateRangeOptions(), [1, 6, 12, 24, 168])
  assert.deepEqual(DEFAULT_DATE_RANGE_OPTIONS, [1, 6, 12, 24, 168])
  assert.equal(getInitialDateRangeSeconds(), 6 * 3600)
})

test('preserves valid custom options order and deduplicates entries', () => {
  assert.deepEqual(
    normalizeDateRangeOptions([1, 6, 12, 24, 6, 1]),
    [1, 6, 12, 24]
  )
  assert.equal(getInitialDateRangeSeconds([1, 6, 12, 24]), 6 * 3600)
})

test('selects first valid option when 6h is excluded', () => {
  assert.deepEqual(normalizeDateRangeOptions([2, 12]), [2, 12])
  assert.equal(getInitialDateRangeSeconds([2, 12]), 2 * 3600)
})

test('filters invalid values and falls back to defaults when empty', () => {
  assert.deepEqual(
    normalizeDateRangeOptions([0, -1, Number.NaN, Number.POSITIVE_INFINITY, 3]),
    [3]
  )
  assert.equal(getInitialDateRangeSeconds([0, -1, 3]), 3 * 3600)
  assert.deepEqual(normalizeDateRangeOptions([]), [1, 6, 12, 24, 168])
  assert.deepEqual(normalizeDateRangeOptions([0, -5]), [1, 6, 12, 24, 168])
  assert.equal(getInitialDateRangeSeconds([]), 6 * 3600)
})
