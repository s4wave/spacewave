import React from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { page } from 'vitest/browser'
import { cleanup, render } from 'vitest-browser-react'

import '@s4wave/web/style/app.css'

import type { WatchOrganizationStateResponse } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'

import { OrganizationDashboard } from './OrganizationDashboard.js'
import { OrganizationDetails } from './OrganizationDetails.js'

const mocks = vi.hoisted(() => ({
  session: null as unknown,
  orgContainer: null as unknown,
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
    useContext: () => ({ value: mocks.session }),
  },
  useSessionNavigate: () => () => {},
}))
vi.mock('@s4wave/web/frame/bottom-bar-context.js', () => ({
  useBottomBarSetOpenMenu: () => () => {},
}))
vi.mock('@s4wave/app/quickstart/useQuickstartOptions.js', () => ({
  useVisibleQuickstartOptions: () => [
    {
      id: 'drive',
      name: 'Create a Drive',
      description: 'Files and folders synced between your devices',
      icon: () => null,
    },
  ],
}))
vi.mock('./org-container-context.js', () => ({
  useOrgContainerState: () => mocks.orgContainer,
}))
vi.mock('./OrgBillingSection.js', () => ({
  OrgBillingSection: () => null,
}))

// longName is an organization name with no break points, long enough to pass
// a phone-width pane unless it wraps.
const longName = 'Northwind-Research-and-Development-Collective-International'

// orgState is an owner's organization with long member names, account IDs
// and invite codes.
const orgState: WatchOrganizationStateResponse = {
  organization: {
    id: 'org-1',
    displayName: longName,
    role: 'org:owner',
  },
  members: [
    {
      id: 'm1',
      entityId: 'owner-with-a-very-long-username-that-keeps-going',
      subjectId: '01jz8k5x3m2v7q9w4e6r1t0y8u01jz8k5x3m2v7q9w4e6r1t0y8u',
      roleId: 'org:owner',
      createdAt: 0n,
    },
    {
      id: 'm2',
      entityId: 'member-with-a-very-long-username-that-keeps-going',
      subjectId: '01jz8k5x3m2v7q9w4e6r1t0y8v01jz8k5x3m2v7q9w4e6r1t0y8v',
      roleId: 'org:member',
      createdAt: 0n,
    },
  ],
  spaces: [],
  invites: [
    {
      id: 'i1',
      token: 'inv_' + 'K7pQ2xV9mL4tR8nW'.repeat(4),
      uses: 2,
      maxUses: 10,
    },
  ],
}

// expectNoOverflow checks that nothing inside root passes its right edge and
// that no element scrolls sideways. A truncation that clips its text on
// purpose, with an ellipsis or hidden overflow, is not a scroll.
function expectNoOverflow(root: HTMLElement) {
  const edge = root.getBoundingClientRect().right
  const over = [...root.querySelectorAll<HTMLElement>('*')]
    .filter((el) => el.getBoundingClientRect().right > edge + 1)
    .map((el) => `<${el.tagName}> ${(el.textContent ?? '').slice(0, 40)}`)
  expect(over).toEqual([])
  const sideways = [...root.querySelectorAll<HTMLElement>('*')]
    .filter((el) => {
      const style = getComputedStyle(el)
      const clipped =
        style.textOverflow === 'ellipsis' ||
        style.overflowX === 'hidden' ||
        style.overflowX === 'clip'
      return !clipped && el.scrollWidth - el.clientWidth > 1
    })
    .map(
      (el) =>
        `<${el.tagName} class="${el.className}"> ${el.scrollWidth}/${el.clientWidth}`,
    )
  expect(sideways).toEqual([])
}

describe('Organization at 360px', () => {
  beforeEach(async () => {
    await page.viewport(360, 720)
    mocks.session = null
  })
  afterEach(cleanup)

  it('wraps the dashboard notices and their presses', async () => {
    // Render a degraded organization without billing, as its owner sees it.
    mocks.orgContainer = {
      orgId: 'org-1',
      orgName: longName,
      orgState: { organization: { displayName: longName }, spaces: [] },
      degraded: true,
      isOwner: true,
      billingAccountId: '',
      spaces: [{ id: 'space-1', displayName: 'Roadmap' }],
    }
    const screen = await render(
      <div className="viewer-pane bg-background-primary h-180 w-90">
        <OrganizationDashboard />
      </div>,
    )

    // Both notices show their presses.
    await expect
      .element(page.getByRole('button', { name: 'Open recovery' }))
      .toBeVisible()
    await expect
      .element(page.getByRole('button', { name: 'Set up billing' }))
      .toBeVisible()

    // Nothing passes the pane edge or scrolls sideways.
    expectNoOverflow(screen.container.firstElementChild as HTMLElement)
    await page.screenshot({
      path: '__screenshots__/org/narrow-360-dashboard.png',
    })
  })

  it('wraps member rows, invite codes and a failed removal', async () => {
    // Render the owner's Members lens with a removal that fails.
    mocks.session = {
      spacewave: {
        removeOrgMember: async () => {
          throw new Error(
            'the organization service refused the request because the member still owns a billing account',
          )
        },
      },
    }
    const screen = await render(
      <div className="viewer-pane bg-background-primary h-180 w-90">
        <OrganizationDetails orgId="org-1" orgState={orgState} isOwner={true} />
      </div>,
    )

    // Remove fails and its reason reads in full under the member.
    await page.getByRole('button', { name: 'Remove' }).click()
    await expect
      .element(page.getByTestId('org-member-remove-error'))
      .toBeVisible()
    await expect
      .element(page.getByRole('button', { name: 'Revoke' }))
      .toBeVisible()
    await expect
      .element(page.getByRole('button', { name: 'Invite' }))
      .toBeVisible()

    // Nothing passes the pane edge or scrolls sideways.
    expectNoOverflow(screen.container.firstElementChild as HTMLElement)
    await page.screenshot({
      path: '__screenshots__/org/narrow-360-members.png',
    })
  })

  it('wraps the rename row and recovery presses', async () => {
    // Render a degraded owner's Settings lens while renaming.
    const screen = await render(
      <div className="viewer-pane bg-background-primary h-180 w-90">
        <OrganizationDetails
          orgId="org-1"
          orgState={orgState}
          degraded={true}
          isOwner={true}
        />
      </div>,
    )
    await expect
      .element(page.getByRole('button', { name: 'Reset…' }))
      .toBeVisible()
    expectNoOverflow(screen.container.firstElementChild as HTMLElement)
    await page.screenshot({
      path: '__screenshots__/org/narrow-360-recovery.png',
    })

    // Rename keeps Save and Cancel inside the pane.
    await page.getByRole('tab', { name: 'Settings' }).click()
    await page.getByRole('button', { name: 'Rename' }).click()
    await expect
      .element(page.getByRole('button', { name: 'Save' }))
      .toBeVisible()
    expectNoOverflow(screen.container.firstElementChild as HTMLElement)
    await page.screenshot({
      path: '__screenshots__/org/narrow-360-rename.png',
    })
  })
})
