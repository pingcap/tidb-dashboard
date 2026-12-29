export type StatementBackendMode = 'checking' | 'old' | 'new'

export interface ShouldFetchStatementListArgs {
  backendMode: StatementBackendMode
  fetchConfig: boolean
  configLoaded: boolean
}

export function shouldFetchStatementList({
  backendMode,
  fetchConfig,
  configLoaded
}: ShouldFetchStatementListArgs): boolean {
  if (backendMode === 'checking') {
    return false
  }
  if (backendMode === 'old' && fetchConfig && !configLoaded) {
    return false
  }
  return true
}

export function getEffectiveStatementWindowSize(
  backendMode: StatementBackendMode,
  windowSize: number
): number {
  return backendMode === 'old' ? windowSize : 0
}
