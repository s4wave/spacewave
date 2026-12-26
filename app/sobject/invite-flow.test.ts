import { act, cleanup, renderHook } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import type { Session } from '@s4wave/sdk/session/session.js'

import { useInviteFlow } from './invite-flow.js'

vi.mock('@s4wave/app/provider/spacewave/useSpacewaveAuth.js', () => ({
  useCloudProviderConfig: () => null,
}))

function renderFlow() {
  const send = vi.fn<(username: string) => Promise<void>>()
  const session = {
    spacewave: { createSpaceTargetedInvitationByUsername: send },
  } as unknown as Session
  const { result } = renderHook(() => useInviteFlow(session, 'space-1', true))
  return { result, send }
}

describe('useInviteFlow', () => {
  afterEach(cleanup)

  it('marks the username it sent, not the one typed since', async () => {
    const alice = Promise.withResolvers<void>()
    const { result, send } = renderFlow()
    send.mockReturnValueOnce(alice.promise)

    act(() => result.current.setUsername('alice'))
    act(() => void result.current.sendUsernameInvite())
    act(() => result.current.setUsername('bob'))
    await act(async () => alice.resolve())

    expect(result.current.sentTo).toBe('alice')
    expect(result.current.usernameSent).toBe(false)
    expect(result.current.creating).toBe(false)
  })

  it.each(['sent', 'refused'])(
    'keeps an invite started after a reset when the old one is %s',
    async (answer) => {
      const alice = Promise.withResolvers<void>()
      const bob = Promise.withResolvers<void>()
      const { result, send } = renderFlow()
      send.mockReturnValueOnce(alice.promise).mockReturnValueOnce(bob.promise)

      act(() => result.current.setUsername('alice'))
      act(() => void result.current.sendUsernameInvite())
      act(() => result.current.reset())
      act(() => result.current.setUsername('bob'))
      act(() => void result.current.sendUsernameInvite())
      await act(async () => {
        if (answer === 'sent') alice.resolve()
        else alice.reject(new Error('No account is named alice'))
      })
      expect(result.current).toMatchObject({
        creating: true,
        error: undefined,
        usernameSent: false,
      })

      await act(async () => bob.resolve())
      expect(result.current).toMatchObject({
        creating: false,
        sentTo: 'bob',
        usernameSent: true,
      })
    },
  )
})
