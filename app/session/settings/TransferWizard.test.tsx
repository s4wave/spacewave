import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

const getTransferStatus = vi.hoisted(() => vi.fn())
const startTransfer = vi.hoisted(() => vi.fn())
const getTransferInventory = vi.hoisted(() => vi.fn())
const sessionList = vi.hoisted(() => ({ sessions: [] as object[] }))
const session = vi.hoisted(() => ({
  getTransferStatus,
  startTransfer,
  getTransferInventory,
}))

vi.mock('@s4wave/web/contexts/resource-contexts.js', () => ({
  RootContext: { useContext: () => ({ value: null }) },
  SessionContext: { useContext: () => null },
  useSessionIndex: () => 1,
}))
vi.mock('@aptre/bldr-sdk/hooks/useResource.js', () => ({
  useResourceValue: () => session,
}))
vi.mock('@aptre/bldr-sdk/hooks/useStreamingResource.js', () => ({
  useStreamingResource: () => ({ value: null }),
}))
vi.mock('@s4wave/app/hooks/useSessionList.js', () => ({
  useSessionList: () => ({ value: sessionList }),
}))
vi.mock('@s4wave/web/router/router-context.js', () => ({
  useNavigate: () => vi.fn(),
}))

import { TransferWizard } from './TransferWizard.js'

describe('TransferWizard', () => {
  afterEach(cleanup)

  it('offers a retry, not a new transfer, when the check fails', async () => {
    getTransferStatus.mockRejectedValueOnce(new Error('disk read failed'))
    const retry = Promise.withResolvers<object>()
    getTransferStatus.mockReturnValueOnce(retry.promise)
    render(<TransferWizard />)

    // The failed check is shown and no transfer can start.
    expect((await screen.findByRole('alert')).textContent).toContain(
      'disk read failed',
    )
    expect(screen.queryByRole('button', { name: 'Next' })).toBeNull()

    // No transfer can start while the check runs again.
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }))
    expect(await screen.findByRole('status')).toBeDefined()
    expect(screen.queryByRole('button', { name: 'Next' })).toBeNull()

    // A check that finds nothing to resume opens the wizard.
    retry.resolve({})
    expect(await screen.findByRole('button', { name: 'Next' })).toBeDefined()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('opens the wizard with the reason when a transfer cannot resume', async () => {
    startTransfer.mockClear()
    getTransferStatus.mockResolvedValueOnce({
      hasCheckpoint: true,
      state: { sourceSessionIndex: 1, targetSessionIndex: 2, mode: 1 },
    })
    startTransfer.mockRejectedValueOnce(
      new Error(
        "the interrupted transfer's sessions changed since it started; start a new transfer",
      ),
    )
    render(<TransferWizard />)

    const alert = await screen.findByRole('alert')
    expect(alert.textContent).toContain('sessions changed')
    expect(startTransfer).toHaveBeenCalledTimes(1)
    const nextBtn = screen.getByRole('button', {
      name: 'Next',
    }) as HTMLButtonElement
    expect(nextBtn.disabled).toBe(true)
  })

  it('moves all Spaces with empty spaceIds after unchecking in Copy and switching to Merge', async () => {
    sessionList.sessions = [
      { sessionIndex: 1, name: 'Target', unlocked: true },
      { sessionIndex: 2, name: 'Source', unlocked: true },
    ]
    getTransferStatus.mockResolvedValueOnce({})
    getTransferInventory.mockResolvedValue({
      spaces: [
        {
          entry: {
            displayName: 'Work',
            ref: { providerResourceRef: { id: 'sp-1' } },
          },
        },
      ],
    })
    startTransfer.mockResolvedValueOnce({})
    render(<TransferWizard />)

    // Choose Source account in Copy mode and proceed to inventory.
    fireEvent.click(
      (await screen.findAllByRole('radio', { name: /Account 2/ }))[0],
    )
    fireEvent.click(screen.getByRole('button', { name: 'Next' }))

    // Uncheck the only Space in Copy mode, then go back and switch to Merge.
    fireEvent.click(await screen.findByRole('button', { name: 'sp-1' }))
    fireEvent.click(screen.getByRole('button', { name: /Back/ }))
    fireEvent.click(screen.getByText('Merge'))
    fireEvent.click(screen.getByRole('button', { name: 'Next' }))

    // Merge moves every Space: button is enabled and omits spaceIds.
    const moveBtn = await screen.findByRole('button', {
      name: /Move Spaces and delete account/,
    })
    expect((moveBtn as HTMLButtonElement).disabled).toBe(false)
    fireEvent.click(moveBtn)

    await vi.waitFor(() => {
      expect(startTransfer).toHaveBeenCalledWith(
        expect.objectContaining({
          sourceSessionIndex: 2,
          targetSessionIndex: 1,
          spaceIds: [],
        }),
      )
    })
    sessionList.sessions = []
  })
})
