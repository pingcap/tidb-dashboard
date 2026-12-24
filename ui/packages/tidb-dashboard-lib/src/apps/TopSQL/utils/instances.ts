import type { TopsqlInstanceItem } from '@lib/client'

export function resolveTopSQLInstance(
  instances: TopsqlInstanceItem[],
  name?: string | null,
  type?: string | null
) {
  if (!name) return null
  return (
    instances.find(
      (item) => item.instance === name && (!type || item.instance_type === type)
    ) || null
  )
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
