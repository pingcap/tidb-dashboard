export interface SlowQuerySubmitValues {
  term?: string
  digest?: string
}

function normalizeSubmitField(value?: string): string {
  return value ?? ''
}

export function shouldRefetchSlowQueryOnSubmit(
  current: SlowQuerySubmitValues,
  next: SlowQuerySubmitValues
): boolean {
  return (
    normalizeSubmitField(current.term) === normalizeSubmitField(next.term) &&
    normalizeSubmitField(current.digest) === normalizeSubmitField(next.digest)
  )
}
