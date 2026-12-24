import { act, renderHook, waitFor } from '@testing-library/react'
import { expect, it } from 'vitest'

import { useGetValueRpc } from './hooks.js'

it('ignores a superseded response that resolves after a newer one', async () => {
  const resolvers = new Map<string, (value: string) => void>()
  // The RPC deliberately ignores cancellation to exercise the consumer.
  const getValue = (req: string) =>
    new Promise<string>((resolve) => {
      resolvers.set(req, resolve)
    })
  const hook = renderHook(
    ({ req }) => useGetValueRpc(getValue, req, Object.is),
    { initialProps: { req: 'old' } },
  )
  await waitFor(() => expect(resolvers.has('old')).toBe(true))

  hook.rerender({ req: 'new' })
  await waitFor(() => expect(resolvers.has('new')).toBe(true))

  await act(async () => resolvers.get('new')?.('new value'))
  await waitFor(() => expect(hook.result.current).toBe('new value'))
  await act(async () => resolvers.get('old')?.('old value'))
  expect(hook.result.current).toBe('new value')

  hook.unmount()
})
