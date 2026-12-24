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
const {
  resolveTopSQLInstance,
  isSameTopSQLInstance,
  shouldManuallyFetchTopSQLOnRefresh,
  createLatestTopSQLInstanceRequest,
  createLatestTopSQLSummaryRequest
} = compiled.exports
const tikv = { instance_type: 'tikv', instance: 'store-1' }
const tidb = { instance_type: 'tidb', instance: 'tidb-1' }
const physical = { allowedInstanceTypes: ['tikv'], requireListedInstance: true }

test('a populated catalog never selects an instance on a plain URL', () => {
  for (const options of [{}, physical]) {
    assert.equal(resolveTopSQLInstance([tidb, tikv], '', '', options), null)
  }
})

test('explicit links respect instance type restrictions and catalog membership', () => {
  assert.equal(
    resolveTopSQLInstance([tidb, tikv], tidb.instance, 'tidb', physical),
    null
  )
  assert.equal(
    resolveTopSQLInstance([tikv], 'removed-store', 'tikv', physical),
    null
  )
  assert.equal(resolveTopSQLInstance([], tikv.instance, 'tikv', physical), null)
  assert.equal(resolveTopSQLInstance([tikv], tikv.instance, '', physical), tikv)
  assert.equal(
    resolveTopSQLInstance([tidb], tidb.instance, 'tidb', {
      requireListedInstance: true
    }),
    tidb
  )
  assert.deepEqual(resolveTopSQLInstance([], tidb.instance, 'tidb'), tidb)
})

test('the "*" all-instances pseudo instance is kept only while it is listed', () => {
  const allTidb = { instance_type: 'tidb', instance: '*' }
  assert.equal(resolveTopSQLInstance([allTidb, tidb], '*', 'tidb'), allTidb)
  // An unlisted "*" means aggregation is off, so it must not be kept like a
  // removed real instance is.
  assert.equal(resolveTopSQLInstance([tidb], '*', 'tidb'), null)
  assert.equal(resolveTopSQLInstance([], '*', 'tidb'), null)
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

test('isSameTopSQLInstance compares instance and instance_type by value', () => {
  assert.equal(
    isSameTopSQLInstance(
      { instance_type: 'tikv', instance: 'store-1' },
      { instance_type: 'tikv', instance: 'store-1' }
    ),
    true
  )
  assert.equal(
    isSameTopSQLInstance(
      { instance_type: 'tikv', instance: 'store-1' },
      { instance_type: 'tikv', instance: 'store-2' }
    ),
    false
  )
  assert.equal(
    isSameTopSQLInstance(
      { instance_type: 'tikv', instance: 'store-1' },
      { instance_type: 'tidb', instance: 'store-1' }
    ),
    false
  )
  assert.equal(isSameTopSQLInstance(null, tikv), false)
  assert.equal(isSameTopSQLInstance(null, undefined), true)
})

test('shouldManuallyFetchTopSQLOnRefresh avoids double fetch when instance selection changed', () => {
  const query = { instance: tikv }
  assert.equal(
    shouldManuallyFetchTopSQLOnRefresh(query, query, { ...tikv }),
    true
  )
  assert.equal(shouldManuallyFetchTopSQLOnRefresh(query, query, null), false)
  assert.equal(shouldManuallyFetchTopSQLOnRefresh(query, query, tidb), false)
})

test('a refresh waiting for instances cannot replace the newer limit request', async () => {
  const catalog = deferred()
  const initial = { instance: tikv, limit: 5 }
  let current = initial
  const requested = []
  const refresh = catalog.promise.then((instance) => {
    if (shouldManuallyFetchTopSQLOnRefresh(initial, current, instance)) {
      requested.push(initial.limit)
    }
  })
  current = { ...initial, limit: 20 }
  requested.push(current.limit)
  catalog.resolve(tikv)
  await refresh
  assert.deepEqual(requested, [20])
})

test('createLatestTopSQLSummaryRequest cancels superseded request and ignores late completion or cancel errors', async () => {
  const controller = createLatestTopSQLSummaryRequest()
  const first = deferred()
  const second = deferred()
  const canceled = []
  const started = []
  const applied = []
  let settled = 0

  const isCancel = (err) => Boolean(err && err.__CANCEL__)
  const cancelError = () =>
    Object.assign(new Error('canceled'), { __CANCEL__: true })

  const firstRun = controller.run(
    (onCancel) => {
      onCancel(() => {
        canceled.push('first')
        first.reject(cancelError())
      })
      return first.promise
    },
    {
      isCancel,
      onStart: () => started.push('first'),
      onResponse: (data) => applied.push(data),
      onSettled: () => {
        settled += 1
      }
    }
  )

  const secondRun = controller.run(
    (onCancel) => {
      onCancel(() => {
        canceled.push('second')
        second.reject(cancelError())
      })
      return second.promise
    },
    {
      isCancel,
      onStart: () => started.push('second'),
      onResponse: (data) => applied.push(data),
      onSettled: () => {
        settled += 1
      }
    }
  )

  assert.deepEqual(started, ['first', 'second'])
  assert.deepEqual(canceled, ['first'])
  assert.equal(await firstRun, undefined)
  // Loading must stay active until the latest request settles.
  assert.equal(settled, 0)
  assert.deepEqual(applied, [])

  second.resolve('latest-data')
  assert.equal(await secondRun, 'latest-data')
  assert.deepEqual(applied, ['latest-data'])
  assert.equal(settled, 1)
})

test('createLatestTopSQLSummaryRequest cancel aborts pending request and suppresses stale response', async () => {
  const controller = createLatestTopSQLSummaryRequest()
  const pending = deferred()
  const canceled = []
  const applied = []
  let settled = 0

  const runPromise = controller.run(
    (onCancel) => {
      onCancel(() => canceled.push('aborted'))
      return pending.promise
    },
    {
      onResponse: (data) => applied.push(data),
      onSettled: () => {
        settled += 1
      }
    }
  )

  controller.cancel()
  pending.resolve('stale-data')

  assert.equal(await runPromise, undefined)
  assert.deepEqual(canceled, ['aborted'])
  assert.deepEqual(applied, [])
  assert.equal(settled, 0)
})

test('createLatestTopSQLSummaryRequest propagates non-cancel errors on latest request after onSettled', async () => {
  const controller = createLatestTopSQLSummaryRequest()
  const pending = deferred()
  let settled = 0

  const runPromise = controller.run(() => pending.promise, {
    isCancel: (err) => Boolean(err && err.__CANCEL__),
    onResponse: () => {},
    onSettled: () => {
      settled += 1
    }
  })

  pending.reject(new Error('gateway timeout'))
  await assert.rejects(runPromise, /gateway timeout/)
  assert.equal(settled, 1)
})

test('createLatestTopSQLSummaryRequest keeps cancel reusable across invalid then valid selections', async () => {
  const controller = createLatestTopSQLSummaryRequest()
  const initial = deferred()
  const validFirst = deferred()
  const validSecond = deferred()
  const canceled = []
  const applied = []
  let settled = 0

  const isCancel = (err) => Boolean(err && err.__CANCEL__)
  const cancelError = () =>
    Object.assign(new Error('canceled'), { __CANCEL__: true })

  const initialRun = controller.run(
    (onCancel) => {
      onCancel(() => {
        canceled.push('initial')
        initial.reject(cancelError())
      })
      return initial.promise
    },
    {
      isCancel,
      onResponse: (data) => applied.push(data),
      onSettled: () => {
        settled += 1
      }
    }
  )

  // Selecting an invalid/disallowed instance cancels the pending request without disposing.
  controller.cancel()
  assert.equal(await initialRun, undefined)
  assert.deepEqual(canceled, ['initial'])

  const validFirstRun = controller.run(
    (onCancel) => {
      onCancel(() => {
        canceled.push('validFirst')
        validFirst.reject(cancelError())
      })
      return validFirst.promise
    },
    {
      isCancel,
      onResponse: (data) => applied.push(data),
      onSettled: () => {
        settled += 1
      }
    }
  )

  const validSecondRun = controller.run(
    (onCancel) => {
      onCancel(() => {
        canceled.push('validSecond')
        validSecond.reject(cancelError())
      })
      return validSecond.promise
    },
    {
      isCancel,
      onResponse: (data) => applied.push(data),
      onSettled: () => {
        settled += 1
      }
    }
  )

  assert.equal(await validFirstRun, undefined)
  assert.deepEqual(canceled, ['initial', 'validFirst'])

  validSecond.resolve('valid-latest')
  assert.equal(await validSecondRun, 'valid-latest')
  assert.deepEqual(applied, ['valid-latest'])
  assert.equal(settled, 1)
})

test('createLatestTopSQLSummaryRequest dispose blocks subsequent runs until reset', async () => {
  const controller = createLatestTopSQLSummaryRequest()
  const inFlight = deferred()
  const canceled = []
  const started = []
  const applied = []
  let settled = 0
  let postDisposeRequested = false

  const firstRun = controller.run(
    (onCancel) => {
      onCancel(() => canceled.push('inFlight'))
      return inFlight.promise
    },
    {
      onStart: () => started.push('first'),
      onResponse: (data) => applied.push(data),
      onSettled: () => {
        settled += 1
      }
    }
  )

  controller.dispose()
  assert.equal(controller.isDisposed(), true)
  inFlight.resolve('stale')
  assert.equal(await firstRun, undefined)
  assert.deepEqual(canceled, ['inFlight'])

  const skippedRun = await controller.run(
    () => {
      postDisposeRequested = true
      return Promise.resolve('should-not-run')
    },
    {
      onStart: () => started.push('skipped'),
      onResponse: (data) => applied.push(data),
      onSettled: () => {
        settled += 1
      }
    }
  )

  assert.equal(skippedRun, undefined)
  assert.equal(postDisposeRequested, false)
  assert.deepEqual(started, ['first'])
  assert.deepEqual(applied, [])
  assert.equal(settled, 0)

  // StrictMode remount resets disposed state.
  controller.reset()
  assert.equal(controller.isDisposed(), false)
  const remounted = await controller.run(() => Promise.resolve('remounted'), {
    onStart: () => started.push('remounted'),
    onResponse: (data) => applied.push(data),
    onSettled: () => {
      settled += 1
    }
  })
  assert.equal(remounted, 'remounted')
  assert.deepEqual(started, ['first', 'remounted'])
  assert.deepEqual(applied, ['remounted'])
  assert.equal(settled, 1)
})
