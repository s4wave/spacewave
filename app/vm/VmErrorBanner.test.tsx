import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import { VmState } from '@s4wave/sdk/vm/v86.pb.js'

import { VmErrorBanner } from './VmErrorBanner.js'
import { VmStateBadge } from './VmStateBadge.js'
import { vmErrorLead, vmStateLabel } from './vm-copy.js'

describe('VmErrorBanner', () => {
  afterEach(() => {
    cleanup()
  })

  it('leads a failed run in plain words before the error', () => {
    // Render a runtime failure with the runner's own message.
    render(<VmErrorBanner kind="runtime" message="missing V86 BIOS image" />)

    // Expect an alert notice that names the stop, then keeps the message.
    const notice = screen.getByRole('alert')
    expect(notice.getAttribute('data-tone')).toBe('alert')
    expect(
      screen.getByText('The virtual machine stopped with an error.'),
    ).toBeDefined()
    expect(screen.getByText('missing V86 BIOS image')).toBeDefined()
  })

  it('draws only the lead-in when the error has no words', () => {
    // Render a runtime failure the runner gave no message for.
    render(<VmErrorBanner kind="runtime" message="" />)

    // Expect the notice text to be the lead-in alone.
    expect(screen.getByRole('alert').textContent).toBe(vmErrorLead('runtime'))
  })

  it('names a refused change without engineering words', () => {
    // Render a request failure.
    render(<VmErrorBanner kind="request" message="state request failed" />)

    // Expect the plain lead-in and no Operation error title.
    expect(
      screen.getByText("Your change to the virtual machine didn't go through."),
    ).toBeDefined()
    expect(screen.queryByText(/Operation error/)).toBeNull()
  })
})

describe('VmStateBadge', () => {
  afterEach(() => {
    cleanup()
  })

  it('words every state in plain English', () => {
    // Expect each observed state to read as a plain word.
    expect(vmStateLabel(VmState.VmState_STOPPED)).toBe('Stopped')
    expect(vmStateLabel(VmState.VmState_STARTING)).toBe('Starting')
    expect(vmStateLabel(VmState.VmState_RUNNING)).toBe('Running')
    expect(vmStateLabel(VmState.VmState_STOPPING)).toBe('Stopping')
    expect(vmStateLabel(VmState.VmState_ERROR)).toBe('Failed')
  })

  it('keeps a failed badge on one line', () => {
    // Render the badge of a failed VM.
    render(<VmStateBadge state={VmState.VmState_ERROR} />)

    // Expect the plain label on a badge that neither wraps nor shrinks.
    const badge = screen.getByText('Failed')
    expect(badge.getAttribute('data-state')).toBe('Failed')
    expect(badge.className).toContain('whitespace-nowrap')
    expect(badge.className).toContain('shrink-0')
  })
})
