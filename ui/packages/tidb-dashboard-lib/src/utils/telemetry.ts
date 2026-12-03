// Preserve the shared library's legacy API without collecting or sending data.
function noop() {
  // Analytics collection has been removed.
}

export const mixpanel: {
  track(eventName: string, properties?: unknown): void
} = { track: noop }

const telemetry: {
  init(apiHost?: string, token?: string): void
  enable(dashboardVersion: string, extraData?: Record<string, unknown>): void
  identifyUser(userId: string): void
  trackRouteChange(curRoute: string): void
} = {
  init: noop,
  enable: noop,
  identifyUser: noop,
  trackRouteChange: noop
}

export default telemetry
