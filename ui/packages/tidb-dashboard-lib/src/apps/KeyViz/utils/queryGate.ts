import type { IKeyVizDataSource } from '../context'

export async function loadKeyVizConfig(ds: IKeyVizDataSource) {
  try {
    const response = await ds.keyvisualConfigGet({ timeout: 5000 })
    return response.data
  } catch {
    // The client reports request errors. Keep the last known collection state.
    return undefined
  }
}

export interface ShouldFetchKeyVizHeatmapArgs {
  configLoaded: boolean
  autoCollectionDisabled?: boolean
}

export function shouldFetchKeyVizHeatmap({
  configLoaded,
  autoCollectionDisabled
}: ShouldFetchKeyVizHeatmapArgs): boolean {
  return configLoaded && autoCollectionDisabled !== true
}
