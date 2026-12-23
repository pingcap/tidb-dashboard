const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')
const { join } = require('node:path')
const test = require('node:test')
const { transformSync } = require('esbuild')

function loadContext(pkgDir) {
  const source = readFileSync(
    join(__dirname, `../../${pkgDir}/src/apps/KeyViz/context.ts`),
    'utf8'
  )
  let lastCall = null
  const mockClient = {
    getInstance() {
      return {
        keyvisualHeatmapsGet(params, options) {
          lastCall = { params, options }
          return Promise.resolve({ data: {} })
        },
        keyvisualConfigGet() {
          return Promise.resolve({ data: {} })
        },
        keyvisualConfigPut() {
          return Promise.resolve({ data: {} })
        }
      }
    }
  }
  const compiled = { exports: {} }
  const code = transformSync(source, { loader: 'ts', format: 'cjs' }).code
  new Function('require', 'module', 'exports', code)(
    (id) => {
      if (id === '~/client') {
        return { __esModule: true, default: mockClient }
      }
      if (id === '@pingcap/tidb-dashboard-lib') {
        return {}
      }
      throw new Error(`Unexpected require: ${id}`)
    },
    compiled,
    compiled.exports
  )
  const ctx =
    typeof compiled.exports.ctx === 'function'
      ? compiled.exports.ctx({})
      : compiled.exports.ctx
  return { ctx, getLastCall: () => lastCall }
}

for (const pkgDir of [
  'tidb-dashboard-for-clinic-cloud',
  'tidb-dashboard-for-op'
]) {
  test(`${pkgDir} forwards endtime and all heatmap parameters`, async () => {
    const { ctx, getLastCall } = loadContext(pkgDir)
    const options = { timeout: 5000 }
    await ctx.ds.keyvisualHeatmapsGet(
      'start-hex',
      'end-hex',
      1700000000,
      1700003600,
      'read_bytes',
      options
    )
    assert.deepEqual(getLastCall(), {
      params: {
        startkey: 'start-hex',
        endkey: 'end-hex',
        starttime: 1700000000,
        endtime: 1700003600,
        type: 'read_bytes'
      },
      options
    })
  })
}
