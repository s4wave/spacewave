import React from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'

import { OrganizationDashboard } from './OrganizationDashboard.js'

const mockNavigateSession = vi.fn()
const mockUseOrgContainerState = vi.hoisted(() => vi.fn())
const mockSetOpenMenu = vi.hoisted(() => vi.fn())
const mockSetOpenSection = vi.hoisted(() => vi.fn())
const mockUseVisibleQuickstartOptions = vi.hoisted(() => vi.fn())

vi.mock('@s4wave/web/contexts/resource-contexts.js', () => ({
  useSessionNavigate: () => mockNavigateSession,
}))

vi.mock('@s4wave/app/quickstart/useQuickstartOptions.js', () => ({
  useVisibleQuickstartOptions: mockUseVisibleQuickstartOptions,
}))

vi.mock('@s4wave/web/frame/bottom-bar-context.js', () => ({
  useBottomBarSetOpenMenu: () => mockSetOpenMenu,
}))

vi.mock('@s4wave/web/state/persist-store.js', () => ({
  useStateNamespace: () => ['org-details'],
  useStateAtom: () => ['members', mockSetOpenSection] as const,
}))

vi.mock('./org-container-context.js', () => ({
  useOrgContainerState: mockUseOrgContainerState,
}))

vi.mock('@s4wave/web/style/utils.js', () => ({
  cn: (...values: Array<string | false | null | undefined>) =>
    values.filter(Boolean).join(' '),
}))

vi.mock('@s4wave/web/ui/command.js', () => ({
  Command: ({ children }: { children: React.ReactNode }) => (
    <div>{children}</div>
  ),
  CommandEmpty: ({ children }: { children: React.ReactNode }) => (
    <div>{children}</div>
  ),
  CommandGroup: ({
    heading,
    children,
  }: {
    heading?: React.ReactNode
    children: React.ReactNode
  }) => (
    <section>
      {heading}
      {children}
    </section>
  ),
  CommandInput: ({ placeholder }: { placeholder?: string }) => (
    <input placeholder={placeholder} />
  ),
  CommandItem: ({
    children,
    onSelect,
  }: {
    children: React.ReactNode
    onSelect?: () => void
  }) => (
    <button type="button" onClick={() => onSelect?.()}>
      {children}
    </button>
  ),
  CommandList: ({ children }: { children: React.ReactNode }) => (
    <div>{children}</div>
  ),
}))

describe('OrganizationDashboard', () => {
  beforeEach(() => {
    cleanup()
    mockNavigateSession.mockReset()
    mockSetOpenMenu.mockReset()
    mockSetOpenSection.mockReset()
    mockUseVisibleQuickstartOptions.mockReset()
    mockUseVisibleQuickstartOptions.mockReturnValue([
      {
        id: 'drive',
        name: 'Create a Drive',
        description: 'Drive workspace',
        category: 'storage',
        icon: () => null,
      },
    ])
    mockUseOrgContainerState.mockReset()
    mockUseOrgContainerState.mockReturnValue({
      orgId: 'org-1',
      orgName: 'Studio',
      degraded: false,
      spaces: [{ id: 'space-1', displayName: 'Roadmap', objectType: 'space' }],
      orgState: {
        organization: {
          displayName: 'Studio',
        },
        spaces: [{ id: 'space-1', displayName: 'Roadmap' }],
      },
    })
  })

  it('opens org quickstarts through an explicit org route', () => {
    render(<OrganizationDashboard />)

    fireEvent.click(screen.getByText('Create a Drive'))

    expect(mockNavigateSession).toHaveBeenCalledWith({
      path: 'org/org-1/new/drive',
    })
  })

  it('opens the new-space action through the org route', () => {
    render(<OrganizationDashboard />)

    fireEvent.click(screen.getByText('+ New space'))

    expect(mockNavigateSession).toHaveBeenCalledWith({
      path: 'org/org-1/new/drive',
    })
  })

  it('opens existing spaces within the session route root', () => {
    render(<OrganizationDashboard />)

    fireEvent.click(screen.getByText('Roadmap'))

    expect(mockNavigateSession).toHaveBeenCalledWith({
      path: 'org/org-1/so/space-1',
    })
  })

  it('renders an in-place degraded org shell when the org root is unavailable', () => {
    mockUseOrgContainerState.mockReturnValue({
      orgId: 'org-1',
      orgName: 'Studio',
      degraded: true,
      spaces: [{ id: 'space-1', displayName: 'Roadmap', objectType: 'space' }],
      orgState: null,
    })

    render(<OrganizationDashboard />)

    const notice = screen.getByTestId('org-degraded')
    expect(notice.getAttribute('role')).toBe('alert')
    expect(notice.textContent).toContain(
      "This organization's data didn't load. Its spaces still open below while you repair it.",
    )
    expect(notice.textContent).not.toMatch(/root|inventory|remediation/)
    expect(screen.getByText('Roadmap')).toBeDefined()
  })

  it('keeps degraded org spaces usable through the canonical org route', () => {
    mockUseOrgContainerState.mockReturnValue({
      orgId: 'org-1',
      orgName: 'Studio',
      degraded: true,
      spaces: [{ id: 'space-1', displayName: 'Roadmap', objectType: 'space' }],
      orgState: null,
    })

    render(<OrganizationDashboard />)

    fireEvent.click(screen.getByText('Roadmap'))

    expect(mockNavigateSession).toHaveBeenCalledWith({
      path: 'org/org-1/so/space-1',
    })
  })

  it('routes the degraded issue banner into the organization recovery overlay section', () => {
    mockUseOrgContainerState.mockReturnValue({
      orgId: 'org-1',
      orgName: 'Studio',
      degraded: true,
      spaces: [{ id: 'space-1', displayName: 'Roadmap', objectType: 'space' }],
      orgState: null,
    })

    render(<OrganizationDashboard />)

    fireEvent.click(screen.getByRole('button', { name: 'Open recovery' }))

    expect(mockSetOpenSection).toHaveBeenCalledWith('recovery')
    expect(mockSetOpenMenu).toHaveBeenCalledWith('organization')
  })

  it('offers owners Set up billing when no billing account is assigned', () => {
    mockUseOrgContainerState.mockReturnValue({
      orgId: 'org-1',
      orgName: 'Studio',
      degraded: false,
      isOwner: true,
      billingAccountId: '',
      spaces: [],
      orgState: { organization: { displayName: 'Studio' }, spaces: [] },
    })

    render(<OrganizationDashboard />)

    const notice = screen.getByTestId('org-missing-billing')
    expect(notice.getAttribute('data-tone')).toBe('warning')
    expect(notice.textContent).toContain(
      'This organization has no billing account, so no one can create spaces in it yet.',
    )
    fireEvent.click(screen.getByRole('button', { name: 'Set up billing' }))
    expect(mockNavigateSession).toHaveBeenCalledWith({ path: 'billing' })
  })

  it('asks members to have an owner set up billing', () => {
    mockUseOrgContainerState.mockReturnValue({
      orgId: 'org-1',
      orgName: 'Studio',
      degraded: false,
      isOwner: false,
      billingAccountId: '',
      spaces: [],
      orgState: { organization: { displayName: 'Studio' }, spaces: [] },
    })

    render(<OrganizationDashboard />)

    expect(screen.getByTestId('org-missing-billing').textContent).toContain(
      'Ask an owner to set up billing.',
    )
    expect(screen.queryByRole('button', { name: 'Set up billing' })).toBeNull()
  })
})
