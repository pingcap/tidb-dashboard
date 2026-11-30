import type { TopsqlInstanceItem } from '@lib/client'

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
  storedInstance: TopsqlInstanceItem | null | undefined,
  options: TopSQLInstanceOptions = {}
) {
  const candidates = instances.filter((item) =>
    isTopSQLInstanceAllowed(item, options)
  )
  const findInstance = (name?: string, type?: string) =>
    name
      ? candidates.find(
          (item) =>
            item.instance === name && (!type || item.instance_type === type)
        )
      : undefined
  const fromUrl = findInstance(instanceName, instanceType)
  if (fromUrl) return fromUrl
  const requestedInstance = {
    instance: instanceName,
    instance_type: instanceType
  }
  if (
    !options.requireListedInstance &&
    instanceName &&
    instanceType &&
    isTopSQLInstanceAllowed(requestedInstance, options)
  ) {
    return requestedInstance
  }
  const fromStorage = findInstance(
    storedInstance?.instance,
    storedInstance?.instance_type
  )
  if (fromStorage) return fromStorage
  if (
    !options.requireListedInstance &&
    storedInstance &&
    isTopSQLInstanceAllowed(storedInstance, options)
  ) {
    return storedInstance
  }
  return candidates[0] || null
}
