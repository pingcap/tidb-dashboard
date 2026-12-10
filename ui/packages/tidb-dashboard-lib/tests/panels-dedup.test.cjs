const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')
const { join } = require('node:path')
const test = require('node:test')
const { transformSync } = require('esbuild')

function loadTs(relativePath) {
  const compiled = { exports: {} }
  const source = readFileSync(join(__dirname, relativePath), 'utf8')
  new Function(
    'module',
    'exports',
    transformSync(source, { loader: 'ts', format: 'cjs' }).code
  )(compiled, compiled.exports)
  return compiled.exports
}

const { shouldFetchStatementList, getEffectiveStatementWindowSize } = loadTs(
  '../src/apps/Statement/utils/queryGate.ts'
)
const { shouldRefetchSlowQueryOnSubmit } = loadTs(
  '../src/apps/SlowQuery/utils/submit.ts'
)
const { loadKeyVizConfig, shouldFetchKeyVizHeatmap } = loadTs(
  '../src/apps/KeyViz/utils/queryGate.ts'
)

test('Statement waits for backend mode probe before fetching list', () => {
  assert.equal(
    shouldFetchStatementList({
      backendMode: 'checking',
      fetchConfig: false,
      configLoaded: true
    }),
    false
  )
  assert.equal(
    shouldFetchStatementList({
      backendMode: 'checking',
      fetchConfig: true,
      configLoaded: true
    }),
    false
  )
  assert.equal(
    shouldFetchStatementList({
      backendMode: 'new',
      fetchConfig: false,
      configLoaded: true
    }),
    true
  )
  assert.equal(
    shouldFetchStatementList({
      backendMode: 'new',
      fetchConfig: true,
      configLoaded: false
    }),
    true
  )
  assert.equal(
    shouldFetchStatementList({
      backendMode: 'old',
      fetchConfig: true,
      configLoaded: false
    }),
    false
  )
  assert.equal(
    shouldFetchStatementList({
      backendMode: 'old',
      fetchConfig: true,
      configLoaded: true
    }),
    true
  )
})

test('Statement ignores windowSize changes on modern backends', () => {
  assert.equal(getEffectiveStatementWindowSize('checking', 1800), 0)
  assert.equal(getEffectiveStatementWindowSize('new', 1800), 0)
  assert.equal(getEffectiveStatementWindowSize('old', 1800), 1800)
})

test('SlowQuery only forces manual refetch when submit values are unchanged', () => {
  assert.equal(
    shouldRefetchSlowQueryOnSubmit(
      { term: '', digest: '' },
      { term: undefined, digest: undefined }
    ),
    true
  )
  assert.equal(
    shouldRefetchSlowQueryOnSubmit(
      { term: 'select 1', digest: 'abc' },
      { term: 'select 1', digest: 'abc' }
    ),
    true
  )
  assert.equal(
    shouldRefetchSlowQueryOnSubmit(
      { term: '', digest: '' },
      { term: 'orders', digest: '' }
    ),
    false
  )
  assert.equal(
    shouldRefetchSlowQueryOnSubmit(
      { term: 'orders', digest: '' },
      { term: 'orders', digest: 'd123' }
    ),
    false
  )
})

test('KeyViz gates initial heatmap fetch until config status settles', () => {
  assert.equal(
    shouldFetchKeyVizHeatmap({
      configLoaded: false,
      autoCollectionDisabled: undefined
    }),
    false
  )
  assert.equal(
    shouldFetchKeyVizHeatmap({
      configLoaded: true,
      autoCollectionDisabled: true
    }),
    false
  )
  assert.equal(
    shouldFetchKeyVizHeatmap({
      configLoaded: true,
      autoCollectionDisabled: false
    }),
    true
  )
  assert.equal(
    shouldFetchKeyVizHeatmap({
      configLoaded: true,
      autoCollectionDisabled: undefined
    }),
    true
  )
})

test('a pending KeyViz config request times out and releases the initial heatmap gate', async (t) => {
  const http = require('node:http')
  const axios = require('axios')
  let received
  const pending = new Promise((resolve) => {
    received = resolve
  })
  const server = http.createServer((_, res) => {
    received()
    // A missing client timeout would accept this late disabled response.
    const late = setTimeout(
      () => res.end('{"auto_collection_disabled":true}'),
      8000
    )
    res.on('close', () => clearTimeout(late))
  })
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))
  t.after(() => server.close())

  let configLoaded = false
  const request = loadKeyVizConfig({
    keyvisualConfigGet: (options) =>
      axios.get(`http://127.0.0.1:${server.address().port}/config`, {
        ...options,
        proxy: false
      })
  }).finally(() => {
    configLoaded = true
  })

  await pending
  assert.equal(shouldFetchKeyVizHeatmap({ configLoaded }), false)
  const config = await request
  assert.equal(config, undefined)
  assert.equal(
    shouldFetchKeyVizHeatmap({
      configLoaded,
      autoCollectionDisabled: config?.auto_collection_disabled
    }),
    true
  )
})
