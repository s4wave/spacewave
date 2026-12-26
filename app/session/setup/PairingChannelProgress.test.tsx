import { act, cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { PairingStatus } from '@s4wave/sdk/session/session.pb.js'

import { PairingChannelProgress } from './PairingChannelProgress.js'

describe('PairingChannelProgress', () => {
  afterEach(() => {
    cleanup()
    vi.useRealTimers()
  })

  it('marks each phase as the status stream reaches it', () => {
    const { rerender } = render(<PairingChannelProgress />)
    expect(screen.getByLabelText('Step 1, running')).toBeDefined()

    rerender(
      <PairingChannelProgress
        status={PairingStatus.PairingStatus_PEER_CONNECTED}
      />,
    )
    expect(screen.getByLabelText('Step 2, running')).toBeDefined()
    expect(screen.getAllByText('Done')).toHaveLength(1)
  })

  it('says when the active step does not advance', () => {
    vi.useFakeTimers()
    render(<PairingChannelProgress stallTimeoutMs={500} />)
    const status = screen.getByRole('status')
    expect(status.textContent).toBe('Keep Spacewave open on both.')

    act(() => {
      vi.advanceTimersByTime(500)
    })

    expect(status.textContent).toBe('This is taking longer than usual.')
  })
})
