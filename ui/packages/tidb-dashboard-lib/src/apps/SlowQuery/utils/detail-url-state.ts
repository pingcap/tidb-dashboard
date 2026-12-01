import useUrlState from '@ahooksjs/use-url-state'
import type { SlowqueryModel } from '@lib/client'

type DetailUrlState = Partial<
  Record<'digest' | 'connection_id' | 'timestamp' | 'queryid', string>
>

export function getSlowQueryDetailPath(
  row: SlowqueryModel & { id?: string },
  path = '/slow_query/detail'
) {
  const params = new URLSearchParams({
    digest: row.digest ?? '',
    connection_id: String(row.connection_id ?? ''),
    timestamp: String(row.timestamp ?? '')
  })
  if (row.id) {
    params.set('queryid', row.id)
  }
  return `${path}?${params}`
}

export function useSlowQueryDetailUrlState() {
  const [queryParams] = useUrlState<DetailUrlState>()

  // digest
  const digest = queryParams.digest ?? ''
  // connect_id
  const connectionId = queryParams.connection_id ?? ''
  // timestamp, timestamp is float type number
  const timestamp = parseFloat(queryParams.timestamp)

  return {
    digest,
    connectionId,
    timestamp,
    queryId: queryParams.queryid
  }
}
