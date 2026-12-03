// ng-monitoring aggregates over the requested window. Clinic Cloud routes to
// O11Y Delta Lake, which divides the range by 150 using integer seconds,
// then rounds up to whole minutes with a one-minute minimum.
export function getTopSQLBucketSeconds(
  requestedWindowSeconds: number,
  rangeSeconds: number,
  policy?: 'deltalake'
): number {
  if (policy === 'deltalake') {
    return Math.max(1, Math.ceil(Math.floor(rangeSeconds / 150) / 60)) * 60
  }
  return requestedWindowSeconds
}
