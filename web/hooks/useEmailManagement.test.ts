import { act, cleanup, renderHook } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { useEmailManagement } from './useEmailManagement.js'

const spacewave = vi.hoisted(() => ({
  sendVerificationEmail: vi.fn(),
  removeEmail: vi.fn(),
  setPrimaryEmail: vi.fn(),
}))

vi.mock('@aptre/bldr-sdk/hooks/useResource.js', () => ({
  useResourceValue: (resource: { value: unknown }) => resource.value,
}))
vi.mock('@aptre/bldr-sdk/hooks/useStreamingResource.js', () => ({
  useStreamingResource: () => ({ value: null, loading: false }),
}))
vi.mock('@s4wave/web/contexts/resource-contexts.js', () => {
  const resource = { value: { spacewave } }
  return { SessionContext: { useContext: () => resource } }
})
vi.mock('@s4wave/web/ui/toast.js', () => ({
  toast: { success: vi.fn(), error: vi.fn() },
}))

describe('useEmailManagement', () => {
  afterEach(cleanup)

  it.each([
    ['sendCode', 'sendVerificationEmail', 'sendingCode'],
    ['removeEmail', 'removeEmail', 'removingEmail'],
    ['setPrimaryEmail', 'setPrimaryEmail', 'settingPrimary'],
  ] as const)(
    '%s of one address leaves another pending',
    async (press, rpc, pending) => {
      const first = Promise.withResolvers<object>()
      const second = Promise.withResolvers<object>()
      spacewave[rpc]
        .mockReturnValueOnce(first.promise)
        .mockReturnValueOnce(second.promise)
      const { result } = renderHook(() => useEmailManagement())

      act(() => void result.current[press]('a@example.com'))
      act(() => void result.current[press]('b@example.com'))
      await act(async () => first.resolve({}))
      expect(result.current[pending]).toBe('b@example.com')

      await act(async () => second.resolve({}))
      expect(result.current[pending]).toBeNull()
    },
  )
})
