import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, render, screen } from '@testing-library/react'

import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import { toast } from '@s4wave/web/ui/toast.js'
import { CheckOutcome } from '@go/github.com/s4wave/spacewave/db/block/store/s3/s3.pb.js'

import { StorageBackendRow } from './StorageBackendRow.js'

vi.mock('@s4wave/web/ui/toast.js', () => ({ toast: { error: vi.fn() } }))

const checkStorageBackend = vi.fn()

function renderRow() {
  return render(
    <SessionContext.Provider
      resource={{
        value: { checkStorageBackend } as unknown as Session,
        loading: false,
        error: null,
        retry: vi.fn(),
      }}
    >
      <StorageBackendRow
        info={{ backend: { id: 'backend-1', displayName: 'Team bucket' } }}
        isDefault
      />
    </SessionContext.Provider>,
  )
}

describe('StorageBackendRow', () => {
  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
    checkStorageBackend.mockReset()
  })

  it('shows a failed first check in the row, not as a toast', async () => {
    checkStorageBackend.mockRejectedValue(new Error('session closed'))
    renderRow()

    expect(screen.getByText('Checking')).toBeDefined()
    expect((await screen.findByRole('alert')).textContent).toBe(
      "Couldn't check this bucket. session closed",
    )
    expect(toast.error).not.toHaveBeenCalled()
  })

  it('blames the connection while offline and checks again after it', async () => {
    const onLine = vi.spyOn(navigator, 'onLine', 'get').mockReturnValue(false)
    checkStorageBackend.mockResolvedValue({
      result: { outcome: CheckOutcome.UNREACHABLE },
    })
    renderRow()

    expect(await screen.findByText(/You're offline/)).toBeDefined()
    expect(screen.queryByText('Cannot reach the bucket')).toBeNull()

    onLine.mockReturnValue(true)
    checkStorageBackend.mockResolvedValue({
      result: { outcome: CheckOutcome.OK, usage: { objects: 2n } },
    })
    act(() => {
      window.dispatchEvent(new Event('online'))
    })
    expect(await screen.findByText('Connected')).toBeDefined()
    expect(screen.queryByText(/You're offline/)).toBeNull()
  })

  it('clears a prior error and disables Check while offline, then rechecks on reconnect', async () => {
    const onLine = vi.spyOn(navigator, 'onLine', 'get').mockReturnValue(true)
    checkStorageBackend.mockRejectedValueOnce(new Error('network lost'))
    renderRow()

    expect((await screen.findByRole('alert')).textContent).toBe(
      "Couldn't check this bucket. network lost",
    )

    onLine.mockReturnValue(false)
    act(() => {
      window.dispatchEvent(new Event('offline'))
    })
    expect(await screen.findByText(/You're offline/)).toBeDefined()
    expect(
      screen.getByRole('button', { name: 'Check' }).hasAttribute('disabled'),
    ).toBe(true)

    onLine.mockReturnValue(true)
    let resolveReconnect!: (v: unknown) => void
    checkStorageBackend.mockImplementationOnce(
      () =>
        new Promise((r) => {
          resolveReconnect = r
        }),
    )
    act(() => {
      window.dispatchEvent(new Event('online'))
    })
    expect(screen.queryByRole('alert')).toBeNull()
    expect(screen.getByText('Checking')).toBeDefined()

    resolveReconnect({
      result: { outcome: CheckOutcome.OK, usage: { objects: 1n } },
    })
    expect(await screen.findByText('Connected')).toBeDefined()
  })
})
