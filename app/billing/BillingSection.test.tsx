import type { ReactNode } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'

import { BillingSection } from './BillingSection.js'

const mockBillingStateContextSafe = vi.hoisted(() => vi.fn())
const mockNavigateSession = vi.hoisted(() => vi.fn())

vi.mock('@s4wave/web/contexts/resource-contexts.js', () => ({
  useSessionNavigate: () => mockNavigateSession,
}))

vi.mock('@s4wave/web/ui/CollapsibleSection.js', () => ({
  CollapsibleSection: ({ children }: { children?: ReactNode }) => (
    <div>{children}</div>
  ),
}))

vi.mock('@s4wave/web/state/persist-store.js', () => ({
  useStateNamespace: () => ['session-settings'],
  useStateAtom: () => [true, vi.fn()],
}))

const mockOrgList = vi.hoisted(() => ({
  value: null as {
    organizations: Array<{
      id: string
      displayName?: string
      billingAccountId?: string
    }>
  } | null,
}))

vi.mock('@s4wave/web/contexts/spacewave-org-list-context.js', () => ({
  SpacewaveOrgListContext: {
    useContextSafe: () => mockOrgList.value,
  },
}))

vi.mock('@s4wave/web/ui/SettingsSection.js', () => ({
  SettingsSection: ({ children }: { children?: ReactNode }) => (
    <div>{children}</div>
  ),
}))

vi.mock('@s4wave/sdk/provider/spacewave/spacewave.pb.js', () => ({
  BillingStatus: { BillingStatus_NONE: 0, BillingStatus_ACTIVE: 2 },
}))

vi.mock('./billing-state-context.js', () => ({
  useBillingStateContextSafe: mockBillingStateContextSafe,
}))

vi.mock('./BillingAccountCard.js', () => ({
  BillingAccountCard: () => null,
}))

describe('BillingSection', () => {
  afterEach(() => {
    cleanup()
    mockBillingStateContextSafe.mockReset()
    mockNavigateSession.mockReset()
    mockOrgList.value = null
  })

  it('returns null for local sessions without requiring billing context', () => {
    mockBillingStateContextSafe.mockReturnValue(null)

    const view = render(<BillingSection isLocal={true} />)

    expect(view.container.firstChild).toBeNull()
    expect(mockBillingStateContextSafe).toHaveBeenCalledTimes(1)
  })

  it('invites an account without a subscription to upgrade in plain words', () => {
    mockBillingStateContextSafe.mockReturnValue({
      response: { billingAccount: { status: 0 } },
    })

    render(<BillingSection isLocal={false} />)
    fireEvent.click(screen.getByRole('button', { name: /Upgrade to Cloud/ }))

    expect(
      screen.getByText('Sync and back up your Spaces with Spacewave Cloud.'),
    ).toBeDefined()
    expect(mockNavigateSession).toHaveBeenCalledWith({ path: 'plan' })
  })

  it('lists organization billing with a Manage press that stays in view', () => {
    mockBillingStateContextSafe.mockReturnValue({ response: null })
    mockOrgList.value = {
      organizations: [
        {
          id: 'org1',
          displayName: 'A very long organization name',
          billingAccountId: 'ba1',
        },
        { id: 'org2', displayName: 'No billing' },
      ],
    }

    render(<BillingSection isLocal={false} />)

    expect(screen.getByText('Loading billing')).toBeDefined()
    expect(screen.queryByText('No billing')).toBeNull()
    const manage = screen.getByText('Manage')
    expect(manage.className).toContain('shrink-0')
    fireEvent.click(screen.getByRole('button', { name: /A very long/ }))
    expect(mockNavigateSession).toHaveBeenCalledWith({
      path: 'org/org1/billing',
    })
  })
})
