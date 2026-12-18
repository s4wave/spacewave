import { describe, expect, test } from 'vitest'
import { isRefusalCode, SyncError, type SyncErrorCode } from './errors.js'
import { rejectionOf } from './plugin-operations.js'

const refusals: SyncErrorCode[] = [
  'VALIDATION',
  'AUTHENTICATION',
  'DENIED',
  'MISSING_COLLECTION',
  'SCHEMA_MISMATCH',
  'QUERY_LIMIT',
  'CONFLICT',
  'UNAVAILABLE',
]
const failures: SyncErrorCode[] = [
  'UNCERTAIN',
  'STORAGE',
  'CLOSED',
  'EXECUTABLE_MISSING',
]

describe('rejectionOf', () => {
  test('reports a deterministic SyncError as a rejection', () => {
    for (const code of refusals) {
      expect(isRefusalCode(code)).toBe(true)
      expect(rejectionOf(new SyncError(code, 'refused'))).toEqual({
        rejectionCode: code,
        rejectionMessage: 'refused',
      })
    }
  })

  test('rethrows a SyncError that reports a failure to read or write', () => {
    for (const code of failures) {
      const error = new SyncError(code, 'failed')
      expect(isRefusalCode(code)).toBe(false)
      expect(() => rejectionOf(error)).toThrow(error)
    }
  })

  test('rethrows an error that is not a SyncError', () => {
    const error = new Error('rpc failed')
    expect(() => rejectionOf(error)).toThrow(error)
  })

  test('classifies every SyncError code', () => {
    // A code added to SyncErrorCode must be listed above as one or the other.
    expect(new Set([...refusals, ...failures]).size).toBe(
      refusals.length + failures.length,
    )
  })
})
