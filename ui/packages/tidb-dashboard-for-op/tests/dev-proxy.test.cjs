const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')
const { once } = require('node:events')
const http = require('node:http')
const { join } = require('node:path')
const { finished } = require('node:stream/promises')
const test = require('node:test')
const { runInNewContext } = require('node:vm')
const { transformSync } = require('esbuild')
const liveServer = require('live-server')
const { createDevServerParams } = require('../dev-middleware')

function loadApiPath(prefix, mode) {
  const source = readFileSync(
    join(__dirname, '../src/client/apiBasePath.ts'),
    'utf8'
  )
  const compiled = transformSync(source, { loader: 'ts', format: 'cjs' }).code
  const module = { exports: {} }
  runInNewContext(compiled, {
    module,
    exports: module.exports,
    require: (name) => {
      assert.equal(name, '~/utils/publicPathPrefix')
      return prefix
    },
    process: {
      env: {
        NODE_ENV: mode,
        REACT_APP_DASHBOARD_API_URL: 'http://backend.example:12333'
      }
    }
  })
  return module.exports
}

test('API paths stay relative in development and production', () => {
  for (const mode of ['development', 'production']) {
    for (const prefix of ['/dashboard', '/custom/dashboard', '']) {
      const api = loadApiPath(prefix, mode)
      assert.equal(api.API_HOST, prefix)
      assert.equal(api.getApiBasePath(), `${prefix}/api`)
    }
  }
})

test('production does not install a development proxy', () => {
  assert.equal(createDevServerParams(false, {}, 'dist'), undefined)
})

test('development server accepts an explicit listen address', () => {
  const params = createDevServerParams(
    true,
    { PORT: '3001', DASHBOARD_DEV_HOST: '0.0.0.0' },
    'dist'
  )
  assert.equal(params.host, '0.0.0.0')
  assert.deepEqual(params.proxy, [['/dashboard', 'http://127.0.0.1:3001']])
})

async function serve(context, handler) {
  const server = http.createServer(handler)
  await new Promise((resolve, reject) => {
    server.once('error', reject)
    server.listen(0, '127.0.0.1', resolve)
  })
  context.after(() => {
    server.close()
    server.closeAllConnections()
  })
  return `http://127.0.0.1:${server.address().port}`
}

async function serveProxy(context, backend) {
  const params = createDevServerParams(
    true,
    { PORT: 0, REACT_APP_DASHBOARD_API_URL: backend },
    join(__dirname, '../public')
  )
  const server = liveServer.start({
    ...params,
    open: false,
    watch: [],
    logLevel: 0
  })
  context.after(() => {
    liveServer.shutdown()
    server.closeAllConnections()
  })
  await once(server, 'listening')
  assert.equal(server.address().address, '127.0.0.1')
  return `http://127.0.0.1:${server.address().port}`
}

function request(address, path, options = {}) {
  return new Promise((resolve, reject) => {
    const req = http.request(new URL(path, address), options, (response) => {
      const chunks = []
      response.on('data', (chunk) => chunks.push(chunk))
      response.on('end', () => {
        resolve({
          status: response.statusCode,
          headers: response.headers,
          body: Buffer.concat(chunks).toString()
        })
      })
      response.on('error', reject)
    })
    req.on('error', reject)
    req.end(options.body)
  })
}

test('development proxy preserves API requests and local report pages', async (context) => {
  const received = []
  const backend = await serve(context, (req, res) => {
    const chunks = []
    req.on('data', (chunk) => chunks.push(chunk))
    req.on('end', () => {
      received.push({
        method: req.method,
        url: req.url,
        authorization: req.headers.authorization,
        body: Buffer.concat(chunks).toString()
      })
      res.setHeader('Content-Type', 'application/json')
      res.end('{"ok":true}')
    })
  })
  const frontend = await serveProxy(context, backend)

  const response = await request(frontend, '/dashboard/api/test?limit=2', {
    method: 'POST',
    headers: {
      Authorization: 'Bearer development-test',
      'Content-Type': 'application/json'
    },
    body: '{"value":1}'
  })
  assert.equal(response.status, 200)
  assert.equal(response.body, '{"ok":true}')
  assert.deepEqual(received[0], {
    method: 'POST',
    url: '/dashboard/api/test?limit=2',
    authorization: 'Bearer development-test',
    body: '{"value":1}'
  })

  await request(
    frontend,
    '/dashboard/api/diagnose/reports/report-id/data.js?version=1'
  )
  assert.equal(
    received[1].url,
    '/dashboard/api/diagnose/reports/report-id/data.js?version=1'
  )
  const report = await request(
    frontend,
    '/dashboard/api/diagnose/reports/report-id/detail?token=test'
  )
  assert.equal(report.status, 200)
  assert.match(report.body, /diagnoseReport\.js/)
  const asset = await request(frontend, '/index.html')
  assert.equal(asset.status, 200)
  assert.match(asset.body, /dashboardApp\.js/)
  assert.equal(received.length, 2)
})

test(
  'disconnect while waiting for a response closes the upstream request',
  { timeout: 5000 },
  async (context) => {
    const received = Promise.withResolvers()
    const backend = await serve(context, (req, res) => {
      req.on('end', () => received.resolve(res))
      req.resume()
    })
    const frontend = await serveProxy(context, backend)
    const client = http.request(frontend + '/dashboard/api/test', {
      method: 'POST'
    })
    client.on('error', (err) => assert.equal(err.code, 'ECONNRESET'))
    client.end('request body')

    const upstream = await received.promise
    const closed = once(upstream, 'close')
    client.destroy()
    await closed
    assert.equal(upstream.writableFinished, false)
  }
)

test(
  'cancelling a download closes the upstream stream',
  { timeout: 5000 },
  async (context) => {
    const closed = Promise.withResolvers()
    const backend = await serve(context, (_req, res) => {
      res.once('close', () => closed.resolve(res.writableFinished))
      res.write('first chunk')
    })
    const frontend = await serveProxy(context, backend)
    const client = http.get(frontend + '/dashboard/api/logs/download')
    const [response] = await once(client, 'response')
    await once(response, 'data')
    response.destroy()
    assert.equal(await closed.promise, false)
  }
)

for (const framing of ['chunked', 'fixed-length']) {
  for (const disconnect of ['close', 'reset']) {
    test(
      `upstream ${disconnect} interrupts a partial ${framing} download`,
      { timeout: 5000 },
      async (context) => {
        let upstream
        const backend = await serve(context, (_req, res) => {
          upstream = res
          if (framing === 'fixed-length') res.setHeader('Content-Length', 1024)
          res.write('first chunk')
        })
        const frontend = await serveProxy(context, backend)
        const client = http.get(frontend + '/dashboard/api/logs/download')
        const [response] = await once(client, 'response')
        const chunks = []
        response.on('data', (chunk) => chunks.push(chunk))
        // Trigger the disconnect only after the proxy has forwarded data.
        await once(response, 'data')
        const done = finished(response)
        if (disconnect === 'reset') upstream.socket.resetAndDestroy()
        else upstream.destroy()

        await assert.rejects(done, { code: 'ECONNRESET' })
        assert.equal(response.complete, false)
        assert.equal(Buffer.concat(chunks).toString(), 'first chunk')
      }
    )
  }
}

test(
  'a reset before response headers returns a gateway error',
  { timeout: 5000 },
  async (context) => {
    const backend = await serve(context, (_req, res) =>
      res.socket.resetAndDestroy()
    )
    const frontend = await serveProxy(context, backend)
    const response = await request(frontend, '/dashboard/api/test')
    assert.equal(response.status, 504)
    assert.equal(response.body, 'Gateway Timeout')
  }
)

test(
  'a gateway error does not inherit the download headers',
  { timeout: 5000 },
  async (context) => {
    const backend = await serve(context, (_req, res) => {
      res.writeHead(200, {
        'Content-Disposition': 'attachment; filename="logs.zip"',
        'Content-Length': 1024,
        'Content-Encoding': 'gzip'
      })
      res.flushHeaders()
      res.socket.end()
    })
    const frontend = await serveProxy(context, backend)
    const response = await request(frontend, '/dashboard/api/logs/download')
    assert.equal(response.status, 502)
    assert.equal(response.headers['content-disposition'], undefined)
    assert.equal(response.headers['content-encoding'], undefined)
    assert.equal(response.body, 'Bad Gateway')
  }
)

test(
  'fetch rejects a truncated chunked response',
  { timeout: 5000 },
  async (context) => {
    let upstream
    const backend = await serve(context, (_req, res) => {
      upstream = res
      res.write('first chunk')
    })
    const frontend = await serveProxy(context, backend)
    const response = await fetch(frontend + '/dashboard/api/logs/download')
    const reader = response.body.getReader()
    const first = await reader.read()
    assert.equal(first.done, false)
    upstream.destroy()
    await assert.rejects(reader.read(), TypeError)
  }
)

test(
  'proxy delivers a complete streamed response',
  { timeout: 5000 },
  async (context) => {
    const backend = await serve(context, (_req, res) => {
      res.write('first chunk')
      res.end(' and last chunk')
    })
    const frontend = await serveProxy(context, backend)
    const response = await request(frontend, '/dashboard/api/logs/download')
    assert.equal(response.status, 200)
    assert.equal(response.body, 'first chunk and last chunk')
  }
)
