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
        onProxyRes(proxyRes, _req, res) {
          // Propagate an incomplete download without signaling a successful end.
          proxyRes.once('close', () => {
            if (!proxyRes.complete) res.destroy()
          })
        }
      }
    )
  ]
}

module.exports = { createDevServerParams }
