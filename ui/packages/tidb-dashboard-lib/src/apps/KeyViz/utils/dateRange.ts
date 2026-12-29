export const DEFAULT_DATE_RANGE_OPTIONS = [1, 6, 12, 24, 24 * 7]
export const DEFAULT_DATE_RANGE_HOURS = 6

export function normalizeDateRangeOptions(options?: number[]): number[] {
  if (!options) {
    return DEFAULT_DATE_RANGE_OPTIONS
  }
  const seen = new Set<number>()
  const normalized: number[] = []
  for (const hour of options) {
    if (Number.isFinite(hour) && hour > 0 && !seen.has(hour)) {
      seen.add(hour)
      normalized.push(hour)
    }
  }
  return normalized.length > 0 ? normalized : DEFAULT_DATE_RANGE_OPTIONS
}

export function getInitialDateRangeSeconds(options?: number[]): number {
  const normalized = normalizeDateRangeOptions(options)
  const initialHours = normalized.includes(DEFAULT_DATE_RANGE_HOURS)
    ? DEFAULT_DATE_RANGE_HOURS
    : normalized[0]
  return initialHours * 3600
}
