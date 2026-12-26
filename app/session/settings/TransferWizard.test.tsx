import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

const getTransferStatus = vi.hoisted(() => vi.fn())
const startTransfer = vi.hoisted(() => vi.fn())
const session = vi.hoisted(() => ({ getTransferStatus, startTransfer }))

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
  useSessionList: () => ({ value: { sessions: [] } }),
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
    getTransferStatus.mockResolvedValueOnce({
      hasCheckpoint: true,
      state: { sourceSessionIndex: 1, targetSessionIndex: 2, mode: 1 },
    })
    startTransfer.mockRejectedValueOnce(new Error('session 2 is gone'))
    render(<TransferWizard />)

    expect(await screen.findByText(/session 2 is gone/)).toBeDefined()
    expect(screen.getByRole('button', { name: 'Next' })).toBeDefined()
  })
})
