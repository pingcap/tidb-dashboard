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
