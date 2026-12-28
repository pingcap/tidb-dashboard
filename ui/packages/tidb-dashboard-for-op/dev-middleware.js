const { STATUS_CODES } = require('node:http')
const { format } = require('node:url')
const { createProxyMiddleware } = require('http-proxy-middleware')

function createDevServerParams(isDev, env, root) {
  if (!isDev) return undefined

  const host = env.DASHBOARD_DEV_HOST || '127.0.0.1'
  const port = env.PORT
  const target = env.REACT_APP_DASHBOARD_API_URL || 'http://127.0.0.1:12333'
  // Serve /dashboard from the same live-server, even on a custom interface.
  const localUrl = format({
    protocol: 'http:',
    hostname: host === '0.0.0.0' ? '127.0.0.1' : host,
    port
  })
  return {
    host,
    port,
    root,
    open: '/dashboard',
    proxy: [['/dashboard', localUrl]],
    middleware: createDevMiddleware(target)
  }
}

function failResponse(res, status) {
  if (res.destroyed || res.writableEnded) return
  if (res.headersSent) {
    // Ending a partial download normally would mark it as complete.
    res.destroy()
    return
  }

  // http-proxy can copy upstream headers before the first body byte is sent.
  for (const name of res.getHeaderNames()) res.removeHeader(name)
  const message = STATUS_CODES[status]
  res.writeHead(status, message, {
    'Content-Type': 'text/plain; charset=utf-8',
    'Content-Length': Buffer.byteLength(message)
  })
  res.end(message)
}

function createDevMiddleware(target) {
  return [
    function (req, _res, next) {
      if (/\/dashboard\/api\/diagnose\/reports\/\S+\/detail/.test(req.url)) {
        req.url = '/diagnoseReport.html'
      }
      next()
    },
    createProxyMiddleware(
      (_pathname, req) =>
        req.url === '/dashboard/api' || req.url.startsWith('/dashboard/api/'),
      {
        target,
        changeOrigin: true,
        onProxyReq(proxyReq, _req, res) {
          // A client may disconnect after the full request has been sent.
          const cancel = () => {
            if (!res.writableFinished) proxyReq.destroy()
          }
          if (res.destroyed) cancel()
          else res.once('close', cancel)
        },
        onError(err, _req, res) {
          if (!res) throw err
          // Preserve the gateway errors returned by http-proxy-middleware.
          const unavailable = [
            'ECONNRESET',
            'ENOTFOUND',
            'ECONNREFUSED',
            'ETIMEDOUT'
          ]
          failResponse(res, unavailable.includes(err.code) ? 504 : 502)
        },
        onProxyRes(proxyRes, _req, res) {
          // Let the client connection use its own lifetime for chunked streams.
          if (proxyRes.headers['transfer-encoding'] === 'chunked') {
            delete proxyRes.headers.connection
          }
          proxyRes.once('close', () => {
            if (!proxyRes.complete) failResponse(res, 502)
          })
        }
      }
    )
  ]
}

module.exports = { createDevServerParams }
