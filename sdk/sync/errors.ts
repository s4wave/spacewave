export type SyncErrorCode =
  | 'VALIDATION'
  | 'AUTHENTICATION'
  | 'DENIED'
  | 'MISSING_COLLECTION'
  | 'SCHEMA_MISMATCH'
  | 'QUERY_LIMIT'
  | 'CONFLICT'
  | 'UNAVAILABLE'
  | 'UNCERTAIN'
  | 'STORAGE'
  | 'CLOSED'
  | 'EXECUTABLE_MISSING'

// refusalCodes are the SyncError codes a plugin operation decides from its
// input and the World it applies to, so every replica refuses it alike:
// UNAVAILABLE is the missing application instance object. Every other code
// reports that the device could not read, write or reach what the operation
// needs (STORAGE, UNCERTAIN, CLOSED, EXECUTABLE_MISSING), and replay must wait
// and retry rather than record a refusal.
const refusalCodes: ReadonlySet<SyncErrorCode> = new Set<SyncErrorCode>([
  'VALIDATION',
  'AUTHENTICATION',
  'DENIED',
  'MISSING_COLLECTION',
  'SCHEMA_MISMATCH',
  'QUERY_LIMIT',
  'CONFLICT',
  'UNAVAILABLE',
])

/** isRefusalCode reports whether a plugin operation's SyncError code is a deterministic refusal. */
export function isRefusalCode(code: SyncErrorCode): boolean {
  return refusalCodes.has(code)
}

// errorBrand identifies SyncError, which carries a stable code and the
// recovery identity of an uncertain write.
const errorBrand = Symbol.for('spacewave.SyncError')

export class SyncError extends Error {
  override readonly name = 'SyncError'
  readonly [errorBrand] = true

  // Client and server builds recognize the same public error across entry points.
  static [Symbol.hasInstance](value: unknown): boolean {
    return (
      value instanceof Error &&
      errorBrand in value &&
      value[errorBrand] === true
    )
  }

  constructor(
    readonly code: SyncErrorCode,
    message: string,
    readonly requestId?: string,
  ) {
    super(message)
  }
}

// publicError keeps internal failures out of application and transport responses.
export function publicError(error: unknown): SyncError {
  if (error instanceof SyncError) return error
  return new SyncError('STORAGE', 'The data operation could not complete')
}
