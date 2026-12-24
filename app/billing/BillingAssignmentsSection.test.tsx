import {
  act,
  cleanup,
  fireEvent,
  render,
  renderHook,
  screen,
} from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { BillingAssignmentsSection } from './BillingAssignmentsSection.js'
import { useBillingAssignments } from './useBillingAssignments.js'

const spacewave = vi.hoisted(() => ({
  assignBillingAccount: vi.fn(),
  detachBillingAccount: vi.fn(),
}))
const session = vi.hoisted(() => ({ value: null as unknown }))

vi.mock('@s4wave/web/contexts/resource-contexts.js', () => ({
  SessionContext: { useContext: () => null },
}))
vi.mock('@aptre/bldr-sdk/hooks/useResource.js', () => ({
  useResourceValue: () => session.value,
}))
vi.mock('@s4wave/web/hooks/useSessionInfo.js', () => ({
  useSessionInfo: () => ({ accountId: 'me' }),
}))
vi.mock('@s4wave/web/contexts/spacewave-org-list-context.js', () => {
  const organizations = [
    { id: 'owned', displayName: 'Owned', role: 'org:owner' },
    { id: 'joined', displayName: 'Joined', role: 'org:member' },
  ]
  return {
    SpacewaveOrgListContext: { useContext: () => ({ organizations }) },
  }
})

describe('billing assignments', () => {
  beforeEach(() => {
    session.value = { spacewave }
    spacewave.assignBillingAccount.mockReset().mockResolvedValue({})
    spacewave.detachBillingAccount.mockReset().mockResolvedValue({})
  })
  afterEach(cleanup)

  // renderSection shows a billing account that pays for the caller's account.
  function renderSection() {
    const onChanged = vi.fn()
    render(
      <BillingAssignmentsSection
        baId="ba1"
        managedBillingAccount={{
          id: 'ba1',
          assignees: [{ ownerType: 'account', ownerId: 'me' }],
        }}
        onChanged={onChanged}
      />,
    )
    return onChanged
  }

  it('offers the account and owned organizations, and reports a change', async () => {
    const onChanged = vi.fn()
    const { result } = renderHook(() => useBillingAssignments(onChanged))
    expect(result.current.targets.map((t) => t.ownerId)).toEqual([
      'me',
      'owned',
    ])

    await act(async () =>
      result.current.assign('ba1', result.current.targets[1]),
    )
    expect(spacewave.assignBillingAccount).toHaveBeenCalledExactlyOnceWith(
      'ba1',
      'organization',
      'owned',
    )
    expect(onChanged).toHaveBeenCalledOnce()
    expect(result.current.assigningId).toBe('')
  })

  it('offers nothing before the session is ready', () => {
    session.value = null
    const { result } = renderHook(() => useBillingAssignments())
    expect(result.current.targets).toEqual([])
  })

  it('detaches only after the person confirms', async () => {
    const onChanged = renderSection()
    fireEvent.click(screen.getByRole('button', { name: 'Detach Personal' }))
    expect(spacewave.detachBillingAccount).not.toHaveBeenCalled()

    await act(async () =>
      fireEvent.click(screen.getByRole('button', { name: 'Detach' })),
    )
    expect(spacewave.detachBillingAccount).toHaveBeenCalledExactlyOnceWith(
      'account',
      'me',
    )
    expect(onChanged).toHaveBeenCalledOnce()
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('closes the dialog and names the action when a detach fails', async () => {
    spacewave.detachBillingAccount.mockRejectedValue(new Error('offline'))
    const onChanged = renderSection()
    fireEvent.click(screen.getByRole('button', { name: 'Detach Personal' }))
    await act(async () =>
      fireEvent.click(screen.getByRole('button', { name: 'Detach' })),
    )
    expect(screen.getByRole('alert').textContent).toBe(
      "Couldn't detach the billing account. offline.",
    )
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(onChanged).not.toHaveBeenCalled()
  })
})
