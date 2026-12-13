import React from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'

import { MountSharedObjectResponse } from '@s4wave/sdk/session/session.pb.js'
import { SharedObject } from '@s4wave/sdk/sobject/sobject.js'
import type { WatchOrganizationStateResponse } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import { SharedObjectContext } from '@s4wave/web/contexts/resource-contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'

import { SpaceSettings } from './SpaceSettings.js'

// The sections with their own tests render nothing here, so this test reads
// only the lens's own rows.
vi.mock('./SpaceSettingsEditor.js', () => ({ SpaceSettingsEditor: () => null }))
vi.mock('./SpaceSyncSection.js', () => ({ SpaceSyncSection: () => null }))
vi.mock('./SpaceControlSection.js', () => ({
  SpaceControlSection: () => null,
}))
vi.mock('./SpaceRecoverySection.js', () => ({
  SpaceRecoverySection: () => null,
}))
vi.mock('./SpaceBackfillSection.js', () => ({
  SpaceBackfillSection: () => null,
}))
vi.mock('./SpaceTransformSection.js', () => ({ SpaceDataSection: () => null }))
vi.mock('./SpacePlugins.js', () => ({ SpacePlugins: () => null }))
vi.mock('@s4wave/web/ui/tooltip.js', () => ({
  Tooltip: ({ children }: { children: React.ReactNode }) => <>{children}</>,
  TooltipTrigger: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
  TooltipContent: () => null,
}))
vi.mock('@s4wave/web/state/index.js', async () => {
  const { useState } = await import('react')
  return {
    useStateAtom: (_ns: unknown, _key: string, init: unknown) => useState(init),
  }
})

describe('SpaceSettings', () => {
  const meta: MountSharedObjectResponse = {
    sharedObjectId: 'test-object-id',
    blockStoreId: 'test-blockstore-id',
    peerId: 'test-peer-id',
  }
  const clipboard = { writeText: vi.fn().mockResolvedValue(undefined) }

  beforeEach(() => {
    Object.defineProperty(navigator, 'clipboard', {
      value: clipboard,
      writable: true,
      configurable: true,
    })
  })

  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
  })

  function renderSettings(
    component: React.ReactElement,
    objectMeta: MountSharedObjectResponse = meta,
    orgState?: WatchOrganizationStateResponse,
  ) {
    return render(
      <SpaceContainerContext.Provider
        spaceId="test-space"
        spaceState={{ ready: true }}
        spaceSharingState={{}}
        orgState={orgState}
        spaceWorldResource={{
          value: {} as never,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
        spaceWorld={{} as never}
        navigateToRoot={vi.fn()}
        navigateToObjects={vi.fn()}
        openObjectInNewTab={vi.fn()}
        navigateToSubPath={vi.fn()}
      >
        <SharedObjectContext.Provider
          resource={{
            value: { meta: objectMeta } as unknown as SharedObject,
            loading: false,
            error: null,
            retry: vi.fn(),
          }}
        >
          {component}
        </SharedObjectContext.Provider>
      </SpaceContainerContext.Provider>,
    )
  }

  it.each(['test-object-id', 'test-blockstore-id', 'test-peer-id'])(
    'copies %s to the clipboard when clicked',
    (id) => {
      renderSettings(<SpaceSettings />)
      const field = screen
        .getByTitle(id)
        .closest('[data-fact]')
        ?.querySelector('button')
      expect(field).not.toBeNull()
      fireEvent.click(field!)
      expect(clipboard.writeText).toHaveBeenCalledWith(id)
    },
  )

  it('says identifiers that have not arrived are not loaded yet', () => {
    renderSettings(<SpaceSettings />, {})
    expect(screen.getAllByText('Not loaded yet')).toHaveLength(3)
    expect(screen.queryByText('Unknown')).toBeNull()
  })

  it('names the identifiers in plain words', () => {
    renderSettings(<SpaceSettings />)
    for (const label of ['Space ID', 'Storage ID', 'Peer ID']) {
      expect(screen.getByTitle(label)).toBeDefined()
    }
    expect(screen.queryByText('Object ID')).toBeNull()
    expect(screen.queryByText('Block store')).toBeNull()
  })

  it('names the owning organization and the role in it', () => {
    renderSettings(<SpaceSettings orgId="org-1" />, meta, {
      organization: { displayName: 'My Organization', role: 'org:owner' },
    })
    expect(screen.getByText('My Organization (Owner)')).toBeDefined()
  })

  it('leaves the organization out of a personal Space', () => {
    renderSettings(<SpaceSettings />)
    expect(screen.queryByText('Organization')).toBeNull()
  })

  it('offers one technical details control', () => {
    renderSettings(<SpaceSettings />)
    const show = screen.getByRole('button', { name: 'Show technical details' })
    expect(show.getAttribute('aria-pressed')).toBe('false')
    fireEvent.click(show)
    expect(
      screen
        .getByRole('button', { name: 'Hide technical details' })
        .getAttribute('aria-pressed'),
    ).toBe('true')
  })

  describe.each([
    { label: 'Export', title: 'Export Space', prop: 'onExport' },
    { label: 'Delete…', title: 'Delete Space', prop: 'onDelete' },
  ] as const)('$title row', ({ label, title, prop }) => {
    it('is hidden without a handler', () => {
      renderSettings(<SpaceSettings />)
      expect(screen.queryByText(title)).toBeNull()
      expect(screen.queryByText('Export and delete')).toBeNull()
    })

    it('calls its handler when pressed', () => {
      const handler = vi.fn()
      renderSettings(<SpaceSettings {...{ [prop]: handler }} />)
      fireEvent.click(screen.getByRole('button', { name: label }))
      expect(handler).toHaveBeenCalledTimes(1)
    })
  })
})
