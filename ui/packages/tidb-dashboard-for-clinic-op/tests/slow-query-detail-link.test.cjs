// Copyright 2026 PingCAP, Inc.

const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')
const { createRequire } = require('node:module')
const { resolve } = require('node:path')
const test = require('node:test')
const { compileFunction } = require('node:vm')
const { transformSync } = require('esbuild')
const React = require('react')
const { renderToStaticMarkup } = require('react-dom/server')
const { StaticRouter } = require('react-router-dom/server')

function loadSource(path, overrides = {}) {
  const filename = resolve(__dirname, path)
  const localRequire = createRequire(filename)
  const compiled = { exports: {} }
  const source = readFileSync(filename, 'utf8')
  compileFunction(transformSync(source, { loader: 'ts', format: 'cjs' }).code, [
    'require',
    'module',
    'exports'
  ])(
    (name) => overrides[name] || localRequire(name),
    compiled,
    compiled.exports
  )
  return compiled.exports
}

const { getSlowQueryDetailPath, useSlowQueryDetailUrlState } = loadSource(
  '../../tidb-dashboard-lib/src/apps/SlowQuery/utils/detail-url-state.ts'
)
const row = { digest: 'abc123', connection_id: 42, timestamp: 1700000000 }
const extra = { oid: 'org', cid: 'cluster', itemID: 'upload' }
const options = { handleError: 'custom' }

function openLink(path) {
  let params
  function ReadDetailParams() {
    params = useSlowQueryDetailUrlState()
    return null
  }
  renderToStaticMarkup(
    React.createElement(
      StaticRouter,
      { location: path },
      React.createElement(ReadDetailParams)
    )
  )
  return params
}

function createDataSource(t, rows = []) {
  const list = t.mock.fn(async () => ({ data: rows }))
  const detail = t.mock.fn(async ({ queryid }) => ({ data: { id: queryid } }))
  const { ctx } = loadSource('../src/apps/SlowQuery/context.ts', {
    i18next: { t: (key) => key },
    '~/client': {
      getBasePath: () => '/api',
      getToken: () => 'csrf',
      getInstance: () => ({
        orgsOidClustersCidSlowqueriesGet: list,
        orgsOidClustersCidSlowqueriesQueryidGet: detail
      })
    }
  })
  return { ds: ctx(extra).ds, list, detail }
}

test('a fresh Clinic OP detail page fetches the record ID from the shared URL', async (t) => {
  const id = 'record/+?&=%#'
  const { digest, connectionId, timestamp, queryId } = openLink(
    getSlowQueryDetailPath({ ...row, id })
  )
  assert.equal(queryId, id)
  const { ds, list, detail } = createDataSource(t)
  await ds.slowQueryDetailGet(connectionId, digest, timestamp, options, queryId)
  assert.equal(list.mock.callCount(), 0)
  assert.deepEqual(detail.mock.calls[0].arguments, [
    { ...extra, xCsrfToken: 'csrf', queryid: id },
    options
  ])
})

test('ordinary Dashboard links preserve the digest, connection ID and fractional timestamp', () => {
  const timestamp = row.timestamp + 0.125
  const path = getSlowQueryDetailPath({ ...row, timestamp })
  assert.equal(
    path,
    `/slow_query/detail?digest=abc123&connection_id=42&timestamp=${timestamp}`
  )
  assert.deepEqual(openLink(path), {
    digest: row.digest,
    connectionId: '42',
    timestamp,
    queryId: undefined
  })
})

test('a legacy Clinic OP link fetches the unique matching list record', async (t) => {
  const { ds, list, detail } = createDataSource(t, [
    { ...row, id: 'other-connection', connection_id: 7 },
    { ...row, id: 'other-digest', digest: 'def456' },
    { ...row, id: 'next-second', timestamp: row.timestamp + 1 },
    { ...row, id: 'match' }
  ])
  await ds.slowQueryDetailGet('42', row.digest, row.timestamp, options)
  assert.deepEqual(list.mock.calls[0].arguments, [
    {
      ...extra,
      xCsrfToken: 'csrf',
      digest: row.digest,
      beginTime: row.timestamp,
      endTime: row.timestamp + 1,
      limit: 100
    },
    options
  ])
  assert.deepEqual(detail.mock.calls[0].arguments, [
    { ...extra, xCsrfToken: 'csrf', queryid: 'match' },
    options
  ])
})

test('an ambiguous legacy Clinic OP link does not fetch either record', async (t) => {
  const { ds, detail } = createDataSource(t, [
    { ...row, id: 'first' },
    { ...row, id: 'second' }
  ])
  await assert.rejects(
    ds.slowQueryDetailGet('42', row.digest, row.timestamp, options),
    { message: 'error.api.slow_query.legacy_link' }
  )
  assert.equal(detail.mock.callCount(), 0)
})

test('a full page of legacy candidates cannot establish uniqueness', async (t) => {
  const rows = Array.from({ length: 99 }, () => ({ ...row, connection_id: 7 }))
  const { ds, detail } = createDataSource(t, [...rows, { ...row, id: 'match' }])
  await assert.rejects(
    ds.slowQueryDetailGet('42', row.digest, row.timestamp, options)
  )
  assert.equal(detail.mock.callCount(), 0)
})
