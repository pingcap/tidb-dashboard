const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')
const http = require('node:http')
const { join } = require('node:path')
const test = require('node:test')
const { runInNewContext } = require('node:vm')
const { transformSync } = require('esbuild')
const { createDevMiddleware } = require('../dev-middleware')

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
  assert.deepEqual(createDevMiddleware(false, 'http://backend.example'), [])
})

async function serve(context, handler) {
  const server = http.createServer(handler)
  await new Promise((resolve, reject) => {
    server.once('error', reject)
    server.listen(0, '127.0.0.1', resolve)
  })
  context.after(() => new Promise((resolve) => server.close(resolve)))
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
  const middleware = createDevMiddleware(true, backend)
  const frontend = await serve(context, (req, res) => {
    req.originalUrl = req.url
    let index = 0
    function next() {
      if (index < middleware.length) {
        middleware[index++](req, res, next)
      } else {
        res.end(`local:${req.url}`)
      }
    }
    next()
  })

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
    '/dashboard/api/diagnose/reports/report-id/detail'
  )
  assert.equal(report.body, 'local:/diagnoseReport.html')
  const asset = await request(frontend, '/dashboardApp.js')
  assert.equal(asset.body, 'local:/dashboardApp.js')
  assert.equal(received.length, 2)
})
