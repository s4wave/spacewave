import React from 'react'
import { describe, it, expect, beforeEach, vi } from 'vitest'
import {
  render,
  cleanup,
  fireEvent,
  screen,
  waitFor,
} from '@testing-library/react'
import { OrganizationDetails } from './OrganizationDetails.js'
import type { WatchOrganizationStateResponse } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'

type MockSession = {
  value: unknown
}

const mockSession = vi.hoisted<MockSession>(() => ({
  value: null,
}))

vi.mock('@s4wave/web/ui/tooltip.js', () => ({
  Tooltip: ({ children }: { children: React.ReactNode }) => <>{children}</>,
  TooltipTrigger: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
  TooltipContent: () => null,
}))
// useStateAtom keeps the lens in component state so lens tabs switch.
vi.mock('@s4wave/web/state/persist-store.js', async (importOriginal) => {
  const { useState } = await import('react')
  return {
    ...(await importOriginal<object>()),
    useStateNamespace: () => ['org-details'],
    useStateAtom: (_ns: unknown, _key: string, init: unknown) => useState(init),
  }
})
vi.mock('@s4wave/web/contexts/resource-contexts.js', () => ({
  SessionContext: {
    useContext: () => ({ value: mockSession.value }),
  },
  useSessionNavigate: () => vi.fn(),
}))
vi.mock('./OrgBillingSection.js', () => ({
  OrgBillingSection: ({ billingAccountId }: { billingAccountId?: string }) => (
    <section>
      <h2>Billing</h2>
      <span>{billingAccountId ?? 'no-ba'}</span>
    </section>
  ),
}))

// selectLens presses a lens tab, as Radix tabs select on mouse down.
function selectLens(label: string) {
  fireEvent.mouseDown(screen.getByRole('tab', { name: label }), {
    button: 0,
  })
}

// lensNames lists the lens tabs in order.
function lensNames(): string[] {
  return screen
    .getAllByRole('tab')
    .map((tab) => tab.getAttribute('aria-label') ?? '')
}

// heading finds a section heading by its text.
function heading(name: string) {
  return screen.queryByRole('heading', { name })
}
vi.mock('@s4wave/web/router/router-context.js', () => ({
  useNavigate: () => vi.fn(),
}))
vi.mock('@s4wave/web/ui/toast.js', () => ({
  toast: { info: vi.fn(), error: vi.fn() },
}))

function makeOrgState(
  role: string,
  overrides?: Partial<WatchOrganizationStateResponse>,
): WatchOrganizationStateResponse {
  return {
    organization: {
      id: 'org-1',
      displayName: 'Test Org',
      role,
      billingAccountId: 'billing-1',
    },
    members: [
      {
        id: 'm1',
        entityId: 'owner-user',
        subjectId: 'acct-owner',
        roleId: 'org:owner',
        createdAt: 0n,
      },
      {
        id: 'm2',
        entityId: 'member-user',
        subjectId: 'acct-member',
        roleId: 'org:member',
        createdAt: 0n,
      },
    ],
    spaces: [],
    invites: [],
    ...overrides,
  }
}

describe('OrganizationDetails', () => {
  beforeEach(() => {
    cleanup()
    mockSession.value = null
    vi.clearAllMocks()
  })

  describe('Owner view', () => {
    it('offers owners the Members, Billing, and Settings lenses', () => {
      render(
        <OrganizationDetails
          orgId="org-1"
          orgState={makeOrgState('org:owner')}
          isOwner={true}
        />,
      )
      expect(lensNames()).toEqual(['Members', 'Billing', 'Settings'])
      expect(screen.getAllByText('Test Org').length).toBeGreaterThanOrEqual(1)
      expect(heading('Members')).not.toBeNull()
      expect(heading('Invite by username')).not.toBeNull()
      expect(heading('Invite links')).not.toBeNull()
      expect(screen.getByText('2 members')).toBeDefined()

      selectLens('Settings')
      expect(heading('General')).not.toBeNull()
      expect(heading('Details')).not.toBeNull()
      expect(heading('Delete')).not.toBeNull()
      expect(screen.getByText('org-1')).toBeDefined()
      expect(heading('Membership')).toBeNull()
    })

    it('renders member labels with attested usernames first and raw ids second', () => {
      render(
        <OrganizationDetails
          orgId="org-1"
          orgState={makeOrgState('org:owner')}
          isOwner={true}
        />,
      )

      expect(screen.getByText('owner-user')).toBeDefined()
      expect(screen.getByText('acct-owner')).toBeDefined()
      expect(screen.getByText('member-user')).toBeDefined()
      expect(screen.getByText('acct-member')).toBeDefined()
      expect(screen.getByText('Owner')).toBeDefined()
      expect(screen.getByText('Member')).toBeDefined()
    })

    it('keeps the remove affordance clear for non-owner members', () => {
      render(
        <OrganizationDetails
          orgId="org-1"
          orgState={makeOrgState('org:owner')}
          isOwner={true}
        />,
      )

      expect(screen.getByText('Remove')).toBeDefined()
    })

    it('sends targeted organization invites by exact username', async () => {
      const createOrganizationTargetedInvitationByUsername = vi.fn(
        async () => {},
      )
      mockSession.value = {
        spacewave: {
          createOrganizationTargetedInvitationByUsername,
        },
      }
      render(
        <OrganizationDetails
          orgId="org-1"
          orgState={makeOrgState('org:owner')}
          isOwner={true}
        />,
      )

      fireEvent.change(screen.getByLabelText('Spacewave username'), {
        target: { value: 'casey' },
      })
      fireEvent.click(screen.getByRole('button', { name: 'Invite' }))

      await waitFor(() => {
        expect(
          createOrganizationTargetedInvitationByUsername,
        ).toHaveBeenCalledWith('casey', 'org-1', 'org:member')
      })
    })

    it('locks the username while its invite sends', async () => {
      const sent = Promise.withResolvers<void>()
      mockSession.value = {
        spacewave: {
          createOrganizationTargetedInvitationByUsername: () => sent.promise,
        },
      }
      render(
        <OrganizationDetails
          orgId="org-1"
          orgState={makeOrgState('org:owner')}
          isOwner={true}
        />,
      )

      const username =
        screen.getByLabelText<HTMLInputElement>('Spacewave username')
      fireEvent.change(username, { target: { value: 'casey' } })
      fireEvent.click(screen.getByRole('button', { name: 'Invite' }))
      expect(username.disabled).toBe(true)

      sent.resolve()
      await screen.findByTestId('org-invite-sent')
      expect(username.disabled).toBe(false)
    })

    it('leads a failed repair with what did not happen', async () => {
      const repairSharedObject = vi.fn(async () => {
        throw new Error('rpc stream closed')
      })
      mockSession.value = { spacewave: { repairSharedObject } }
      render(
        <OrganizationDetails
          orgId="org-1"
          orgName="Fallback Org"
          orgState={null}
          degraded={true}
          isOwner={true}
        />,
      )

      fireEvent.click(screen.getByRole('button', { name: 'Repair' }))

      const notice = await screen.findByTestId('org-recovery-error')
      expect(notice.getAttribute('role')).toBe('alert')
      expect(notice.textContent).toContain("Couldn't repair: rpc stream closed")
    })

    it('asks to unlock the account when repair needs credentials', async () => {
      const repairSharedObject = vi.fn(async () => ({
        credentialRequired: true,
      }))
      mockSession.value = { spacewave: { repairSharedObject } }
      render(
        <OrganizationDetails
          orgId="org-1"
          orgName="Fallback Org"
          orgState={null}
          degraded={true}
          isOwner={true}
        />,
      )

      fireEvent.click(screen.getByRole('button', { name: 'Repair' }))

      expect(
        (await screen.findByTestId('org-recovery-error')).textContent,
      ).toContain('Repair needs your account unlocked.')
    })

    it('confirms a sent invite and explains a failed one', async () => {
      const createOrganizationTargetedInvitationByUsername = vi
        .fn<() => Promise<void>>()
        .mockResolvedValueOnce(undefined)
        .mockRejectedValueOnce(new Error('user not found'))
      mockSession.value = {
        spacewave: { createOrganizationTargetedInvitationByUsername },
      }
      render(
        <OrganizationDetails
          orgId="org-1"
          orgState={makeOrgState('org:owner')}
          isOwner={true}
        />,
      )

      fireEvent.change(screen.getByLabelText('Spacewave username'), {
        target: { value: 'casey' },
      })
      fireEvent.click(screen.getByRole('button', { name: 'Invite' }))
      expect(
        (await screen.findByTestId('org-invite-sent')).textContent,
      ).toContain('Invite sent to casey.')

      fireEvent.change(screen.getByLabelText('Spacewave username'), {
        target: { value: 'nobody' },
      })
      expect(screen.queryByTestId('org-invite-sent')).toBeNull()
      fireEvent.click(screen.getByRole('button', { name: 'Invite' }))
      const notice = await screen.findByTestId('org-invite-error')
      expect(notice.getAttribute('role')).toBe('alert')
      expect(notice.textContent).toContain(
        "Couldn't invite nobody: user not found",
      )
    })

    it('explains a failed member removal under the member', async () => {
      const removeOrgMember = vi.fn(async () => {
        throw new Error('permission denied')
      })
      mockSession.value = { spacewave: { removeOrgMember } }
      render(
        <OrganizationDetails
          orgId="org-1"
          orgState={makeOrgState('org:owner')}
          isOwner={true}
        />,
      )

      fireEvent.click(screen.getByRole('button', { name: 'Remove' }))

      expect(
        (await screen.findByTestId('org-member-remove-error')).textContent,
      ).toContain("Couldn't remove member-user: permission denied")
      expect(removeOrgMember).toHaveBeenCalledWith('org-1', 'acct-member')
    })

    it('counts invite link uses in words', () => {
      render(
        <OrganizationDetails
          orgId="org-1"
          orgState={makeOrgState('org:owner', {
            invites: [
              { id: 'i1', token: 'code-one', uses: 0 },
              { id: 'i2', token: 'code-two', uses: 2, maxUses: 5 },
            ],
          })}
          isOwner={true}
        />,
      )

      expect(screen.getByText('Not used yet')).toBeDefined()
      expect(screen.getByText('Used 2 of 5 times')).toBeDefined()
    })

    it('keeps a failed rename open with the reason', async () => {
      const updateOrganization = vi.fn(async () => {
        throw new Error('name taken')
      })
      mockSession.value = { spacewave: { updateOrganization } }
      render(
        <OrganizationDetails
          orgId="org-1"
          orgState={makeOrgState('org:owner')}
          isOwner={true}
        />,
      )
      selectLens('Settings')

      fireEvent.click(screen.getByRole('button', { name: 'Rename' }))
      fireEvent.change(screen.getByLabelText('Display name'), {
        target: { value: 'New Org' },
      })
      fireEvent.click(screen.getByRole('button', { name: 'Save' }))

      expect(
        (await screen.findByTestId('org-rename-error')).textContent,
      ).toContain("Couldn't rename this organization: name taken")
      expect(screen.getByLabelText('Display name')).toBeDefined()
    })

    it('does not show Leave button for owners', () => {
      render(
        <OrganizationDetails
          orgId="org-1"
          orgState={makeOrgState('org:owner')}
          isOwner={true}
        />,
      )
      selectLens('Settings')
      expect(screen.queryByText('Leave')).toBeNull()
    })

    it('blocks Delete while the organization owns spaces', () => {
      render(
        <OrganizationDetails
          orgId="org-1"
          orgState={makeOrgState('org:owner', {
            spaces: [{ id: 's1' }, { id: 's2' }],
          })}
          isOwner={true}
        />,
      )
      selectLens('Settings')
      expect(
        screen.getByText('Remove or move its 2 spaces first.'),
      ).toBeDefined()
      expect(
        screen
          .getByRole('button', { name: 'Delete…' })
          .hasAttribute('disabled'),
      ).toBe(true)
    })

    it('shows Billing lens even when no billing account is assigned', () => {
      render(
        <OrganizationDetails
          orgId="org-1"
          orgState={makeOrgState('org:owner', {
            organization: {
              id: 'org-1',
              displayName: 'Test Org',
              role: 'org:owner',
            },
          })}
          isOwner={true}
        />,
      )
      selectLens('Billing')
      expect(screen.getByText('no-ba')).toBeDefined()
    })

    it('opens on the Recovery lens when the org dashboard is degraded', () => {
      render(
        <OrganizationDetails
          orgId="org-1"
          orgState={makeOrgState('org:owner')}
          degraded={true}
          isOwner={true}
        />,
      )

      expect(lensNames()).toEqual([
        'Recovery',
        'Members',
        'Billing',
        'Settings',
      ])
      expect(heading('Health')).not.toBeNull()
      expect(screen.getByText("Organization data didn't load")).toBeDefined()
      expect(screen.queryByText(/shared object|Alpha|reseed/)).toBeNull()
    })

    it('renders degraded recovery controls even when org state is unavailable', () => {
      render(
        <OrganizationDetails
          orgId="org-1"
          orgName="Fallback Org"
          orgState={null}
          degraded={true}
          isOwner={true}
        />,
      )

      expect(screen.queryByText('Loading organization')).toBeNull()
      expect(lensNames()).toEqual(['Recovery', 'Settings'])
      expect(screen.getByText('Fallback Org')).toBeDefined()
      expect(screen.getByRole('button', { name: 'Repair' })).toBeDefined()
      expect(screen.getByRole('button', { name: 'Reset…' })).toBeDefined()
      expect(screen.getByText('org-1')).toBeDefined()
    })

    it('confirms before resetting the org data', async () => {
      const reinitializeSharedObject = vi.fn(async () => {})
      mockSession.value = { spacewave: { reinitializeSharedObject } }
      render(
        <OrganizationDetails
          orgId="org-1"
          orgName="Fallback Org"
          orgState={null}
          degraded={true}
          isOwner={true}
        />,
      )

      fireEvent.click(screen.getByRole('button', { name: 'Reset…' }))
      expect(reinitializeSharedObject).not.toHaveBeenCalled()
      expect(screen.getByText("Reset this organization's data?")).toBeDefined()
      fireEvent.click(screen.getByRole('button', { name: 'Reset' }))
      await waitFor(() => {
        expect(reinitializeSharedObject).toHaveBeenCalledWith('org-1')
      })
    })
  })

  describe('Non-owner view', () => {
    it('shows the Member role and hides owner-only sections', () => {
      render(
        <OrganizationDetails
          orgId="org-1"
          orgState={makeOrgState('org:member')}
          isOwner={false}
        />,
      )
      expect(lensNames()).toEqual(['Members', 'Settings'])
      expect(heading('Members')).not.toBeNull()
      expect(heading('Invite by username')).toBeNull()
      expect(heading('Invite links')).toBeNull()
      expect(screen.queryByText('Remove')).toBeNull()

      selectLens('Settings')
      expect(heading('Details')).not.toBeNull()
      expect(heading('General')).toBeNull()
      expect(heading('Delete')).toBeNull()
    })

    it('explains a failed leave under the Leave row', async () => {
      const leaveOrganization = vi.fn(async () => {
        throw new Error('last owner')
      })
      mockSession.value = { spacewave: { leaveOrganization } }
      render(
        <OrganizationDetails
          orgId="org-1"
          orgState={makeOrgState('org:member')}
          isOwner={false}
        />,
      )
      selectLens('Settings')

      fireEvent.click(screen.getByRole('button', { name: 'Leave' }))

      expect(
        (await screen.findByTestId('org-leave-error')).textContent,
      ).toContain("Couldn't leave this organization: last owner")
    })

    it('shows Leave button for non-owners', () => {
      render(
        <OrganizationDetails
          orgId="org-1"
          orgState={makeOrgState('org:member')}
          isOwner={false}
        />,
      )
      selectLens('Settings')
      expect(screen.getByRole('button', { name: 'Leave' })).toBeDefined()
    })

    it('disables degraded recovery actions for non-owners without org metadata', () => {
      render(
        <OrganizationDetails
          orgId="org-1"
          orgName="Fallback Org"
          orgState={null}
          degraded={true}
          isOwner={false}
        />,
      )

      expect(
        screen.getByRole('button', { name: 'Repair' }).hasAttribute('disabled'),
      ).toBe(true)
      expect(
        screen.getByRole('button', { name: 'Reset…' }).hasAttribute('disabled'),
      ).toBe(true)
      expect(
        screen.getByText(
          'Only an owner of this organization can repair or reset its data.',
        ),
      ).toBeDefined()
    })

    it('shows an explicit empty member state', () => {
      render(
        <OrganizationDetails
          orgId="org-1"
          orgState={makeOrgState('org:member', { members: [] })}
          isOwner={false}
        />,
      )

      expect(screen.getByTestId('org-members-empty').textContent).toBe(
        'No members yet.',
      )
    })
  })

  describe('Loading state', () => {
    it('shows loading message when orgState is null', () => {
      render(
        <OrganizationDetails orgId="org-1" orgState={null} isOwner={false} />,
      )
      expect(screen.getByText('Loading organization')).toBeDefined()
    })
  })
})
