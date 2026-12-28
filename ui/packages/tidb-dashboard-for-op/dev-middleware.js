const { createProxyMiddleware } = require('http-proxy-middleware')

function createDevMiddleware(isDev, target) {
  if (!isDev) return []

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
        changeOrigin: true
      }
    )
  ]
}

module.exports = { createDevMiddleware }
