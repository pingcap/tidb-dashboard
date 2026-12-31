import type { TopsqlInstanceItem } from '@lib/client'

// ng-monitoring stores cross-instance sums under this pseudo instance and lists it
// in /topsql/instances only when the aggregation feature is enabled server-side.
export const AGGREGATE_INSTANCE = '*'

export interface TopSQLInstanceOptions {
  allowedInstanceTypes?: Array<'tidb' | 'tikv'>
  requireListedInstance?: boolean
}

export function isSameTopSQLInstance(
  prev: TopsqlInstanceItem | null | undefined,
  next: TopsqlInstanceItem | null | undefined
): boolean {
  return (
    prev?.instance === next?.instance &&
    prev?.instance_type === next?.instance_type
  )
}

export function shouldManuallyFetchTopSQLOnRefresh(
  initialQuery: { instance: TopsqlInstanceItem | null },
  currentQuery: { instance: TopsqlInstanceItem | null },
  nextInstance: TopsqlInstanceItem | null | undefined
): boolean {
  return Boolean(
    initialQuery === currentQuery &&
      nextInstance &&
      isSameTopSQLInstance(initialQuery.instance, nextInstance)
  )
}

export interface LatestTopSQLSummaryRequestOptions<T> {
  isCancel?: (err: unknown) => boolean
  onStart?: () => void
  onResponse: (data: T) => void
  onSettled?: () => void
}

// Cancel superseded summary requests and ignore stale completions or rejections.
export function createLatestTopSQLSummaryRequest() {
  let sequence = 0
  let cancelCurrent: (() => void) | null = null
  let disposed = false

  const cancel = () => {
    sequence += 1
    const cancelPending = cancelCurrent
    cancelCurrent = null
    cancelPending?.()
  }

  const dispose = () => {
    disposed = true
    cancel()
  }

  const reset = () => {
    disposed = false
  }

  const isDisposed = () => disposed

  const run = async <T>(
    request: (onCancel: (cancelFn: () => void) => void) => Promise<T>,
    options: LatestTopSQLSummaryRequestOptions<T>
  ): Promise<T | undefined> => {
    if (disposed) {
      return undefined
    }
    const requestId = ++sequence
    const cancelPending = cancelCurrent
    cancelCurrent = null
    cancelPending?.()

    options.onStart?.()

    try {
      const data = await request((cancelFn) => {
        if (!disposed && requestId === sequence) {
          cancelCurrent = cancelFn
        } else {
          cancelFn()
        }
      })
      if (disposed || requestId !== sequence) {
        return undefined
      }
      options.onResponse(data)
      return data
    } catch (err) {
      if (disposed || options.isCancel?.(err) || requestId !== sequence) {
        return undefined
      }
      throw err
    } finally {
      if (requestId === sequence) {
        cancelCurrent = null
        if (!disposed) {
          options.onSettled?.()
        }
      }
    }
  }

  return { run, cancel, dispose, reset, isDisposed }
}

// A stale catalog must neither change the selected instance nor stop the spinner.
export function createLatestTopSQLInstanceRequest() {
  let sequence = 0
  return async function <T>(
    request: () => Promise<T>,
    onResponse: (data: T) => void,
    onSettled: () => void
  ): Promise<T | null> {
    const requestId = ++sequence
    try {
      const data = await request()
      if (requestId !== sequence) return null
      onResponse(data)
      return data
    } finally {
      if (requestId === sequence) onSettled()
    }
  }
}

export function isTopSQLInstanceAllowed(
  instance: TopsqlInstanceItem,
  options: TopSQLInstanceOptions
) {
  return (
    !options.allowedInstanceTypes ||
    options.allowedInstanceTypes.some((type) => type === instance.instance_type)
  )
}

export function resolveTopSQLInstance(
  instances: TopsqlInstanceItem[],
  instanceName: string,
  instanceType: string,
  options: TopSQLInstanceOptions = {}
) {
  if (!instanceName) return null

  const fromUrl = instances.find(
    (item) =>
      item.instance === instanceName &&
      (!instanceType || item.instance_type === instanceType) &&
      isTopSQLInstanceAllowed(item, options)
  )
  if (fromUrl) return fromUrl
  const requestedInstance = {
    instance: instanceName,
    instance_type: instanceType
  }
  // The "*" pseudo instance only exists while ng-monitoring aggregation is on, so an
  // unlisted "*" must not be kept: it would keep fetching empty data.
  if (
    !options.requireListedInstance &&
    instanceName !== AGGREGATE_INSTANCE &&
    instanceType &&
    isTopSQLInstanceAllowed(requestedInstance, options)
  ) {
    return requestedInstance
  }
  return null
}
