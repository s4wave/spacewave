import React from 'react'
import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { render, cleanup, fireEvent, screen } from '@testing-library/react'
import { SharedObjectDetails } from './SharedObjectDetails.js'
import { SharedObjectContext } from '@s4wave/web/contexts/resource-contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { MountSharedObjectResponse } from '@s4wave/sdk/session/session.pb.js'
import { SharedObject } from '@s4wave/sdk/sobject/sobject.js'

// Mock tooltip components to simplify testing
vi.mock('@s4wave/web/ui/tooltip.js', () => ({
  Tooltip: ({ children }: { children: React.ReactNode }) => <>{children}</>,
  TooltipTrigger: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
  TooltipContent: () => null,
}))
// useStateAtom keeps the lens in component state so lens tabs switch.
vi.mock('@s4wave/web/state/persist.js', async () => {
  const { useState } = await import('react')
  return {
    useStateNamespace: () => ['details'],
    useStateAtom: (_ns: unknown, _key: string, init: unknown) => useState(init),
  }
})

// observedWidth is the inline width the mocked ResizeObserver reports, letting
// each density test place the overlay in a small or large container.
let observedWidth = 0

class DensityResizeObserver {
  private callback: ResizeObserverCallback

  constructor(callback: ResizeObserverCallback) {
    this.callback = callback
  }

  observe(el: Element) {
    const entry = {
      target: el,
      contentRect: new DOMRect(0, 0, observedWidth, 100),
      borderBoxSize: [],
      contentBoxSize: [{ inlineSize: observedWidth, blockSize: 100 }],
      devicePixelContentBoxSize: [],
    } as unknown as ResizeObserverEntry
    this.callback([entry], this)
  }

  unobserve() {}

  disconnect() {}
}

describe('SharedObjectDetails', () => {
  const mockMeta: MountSharedObjectResponse = {
    sharedObjectId: 'test-object-id',
    blockStoreId: 'test-blockstore-id',
    peerId: 'test-peer-id',
    sharedObjectMeta: {
      bodyType: 'counter',
    },
  }

  const mockSharedObject = {
    meta: mockMeta,
    resourceRef: {
      resourceId: 1,
      released: false,
    },
    id: 1,
    client: {},
    service: {},
    mountSharedObjectBody: vi.fn(),
  } as unknown as SharedObject

  const mockClipboard = {
    writeText: vi.fn().mockResolvedValue(undefined),
  }

  const mockRetry = vi.fn()

  beforeEach(() => {
    cleanup()
    Object.defineProperty(navigator, 'clipboard', {
      value: mockClipboard,
      writable: true,
      configurable: true,
    })
    mockClipboard.writeText.mockClear()
    mockRetry.mockClear()
  })

  function createMockSharedObject(
    meta: MountSharedObjectResponse,
  ): SharedObject {
    return {
      meta,
      resourceRef: {
        resourceId: 1,
        released: false,
      },
      id: 1,
      client: {},
      service: {},
      mountSharedObjectBody: vi.fn(),
    } as unknown as SharedObject
  }

  function renderWithContext(
    component: React.ReactElement,
    resourceValue: SharedObject = mockSharedObject,
  ) {
    return render(
      <SpaceContainerContext.Provider
        spaceId="test-space"
        spaceState={{ ready: true }}
        spaceSharingState={{}}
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
            value: resourceValue,
            loading: false,
            error: null,
            retry: mockRetry,
          }}
        >
          {component}
        </SharedObjectContext.Provider>
      </SpaceContainerContext.Provider>,
    )
  }

  // selectLens presses a lens tab, as Radix tabs select on mouse down.
  function selectLens(label: string) {
    fireEvent.mouseDown(screen.getByRole('tab', { name: label }), {
      button: 0,
    })
  }

  describe('Rendering', () => {
    it('displays the object name and body type', () => {
      renderWithContext(<SharedObjectDetails />)
      expect(screen.getByText('Untitled')).toBeDefined()
      expect(screen.getByText(/counter/)).toBeDefined()
    })

    it('handles unknown body type', () => {
      const unknownTypeMeta: MountSharedObjectResponse = {
        ...mockMeta,
        sharedObjectMeta: {
          bodyType: 'unknown-type',
        },
      }
      const unknownTypeObj = createMockSharedObject(unknownTypeMeta)
      renderWithContext(<SharedObjectDetails />, unknownTypeObj)
      expect(screen.getByText(/unknown-type/)).toBeDefined()
    })

    it('handles missing metadata gracefully', () => {
      const emptyMeta = {} as MountSharedObjectResponse
      const emptyObj = createMockSharedObject(emptyMeta)
      renderWithContext(<SharedObjectDetails />, emptyObj)
      expect(screen.getByText(/unknown/)).toBeDefined()
    })

    it('starts rename mode when the title is double-clicked', () => {
      const onRenameStart = vi.fn()
      renderWithContext(
        <SharedObjectDetails
          displayName="Test Space"
          canRename={true}
          onRenameStart={onRenameStart}
        />,
      )
      fireEvent.doubleClick(screen.getByText('Test Space'))
      expect(onRenameStart).toHaveBeenCalledTimes(1)
    })

    it('renders a Rename button that triggers onRenameStart when clicked', () => {
      const onRenameStart = vi.fn()
      renderWithContext(
        <SharedObjectDetails
          displayName="Test Space"
          canRename={true}
          onRenameStart={onRenameStart}
        />,
      )
      fireEvent.click(screen.getByRole('button', { name: 'Rename' }))
      expect(onRenameStart).toHaveBeenCalledTimes(1)
    })
  })

  describe('Close Button', () => {
    it('calls onCloseClick when close button is clicked', () => {
      const onCloseClick = vi.fn()
      renderWithContext(<SharedObjectDetails onCloseClick={onCloseClick} />)
      fireEvent.click(screen.getByRole('button', { name: /close/i }))
      expect(onCloseClick).toHaveBeenCalledTimes(1)
    })
  })

  describe('Lenses', () => {
    it('opens on Members without an objects list', () => {
      renderWithContext(<SharedObjectDetails />)
      expect(screen.queryByRole('tab', { name: 'Objects' })).toBeNull()
      expect(screen.getByRole('heading', { name: 'Members' })).toBeDefined()
      expect(screen.getByText('No users added yet')).toBeDefined()
    })

    it('opens on Objects with the browser alone, without a second title', () => {
      renderWithContext(
        <SharedObjectDetails objectsSection={<div>Tree</div>} />,
      )
      expect(screen.getByText('Tree')).toBeDefined()
      expect(screen.queryByRole('heading', { name: 'Objects' })).toBeNull()
      expect(screen.queryByRole('button', { name: 'New object' })).toBeNull()
    })

    it('mounts the Settings lens only once selected', () => {
      renderWithContext(
        <SharedObjectDetails settingsSection={<div>Space settings</div>} />,
      )
      expect(screen.queryByText('Space settings')).toBeNull()
      selectLens('Settings')
      expect(screen.getByText('Space settings')).toBeDefined()
    })

    it('has no Settings lens without settings', () => {
      renderWithContext(<SharedObjectDetails />)
      expect(screen.queryByRole('tab', { name: 'Settings' })).toBeNull()
    })
  })

  describe('Invite', () => {
    it('calls onSharingClick when Invite is pressed', () => {
      const onSharingClick = vi.fn()
      renderWithContext(<SharedObjectDetails onSharingClick={onSharingClick} />)
      fireEvent.click(screen.getByRole('button', { name: 'Invite' }))
      expect(onSharingClick).toHaveBeenCalledTimes(1)
    })

    it('hides Invite when sharing is disabled', () => {
      renderWithContext(
        <SharedObjectDetails canShare={false} onSharingClick={vi.fn()} />,
      )
      expect(screen.queryByRole('button', { name: 'Invite' })).toBeNull()
    })

    it('hides Invite without a handler', () => {
      renderWithContext(<SharedObjectDetails />)
      expect(screen.queryByRole('button', { name: 'Invite' })).toBeNull()
    })
  })

  describe('Org Context', () => {
    it('renders org indicator in header when provided', () => {
      renderWithContext(
        <SharedObjectDetails
          orgIndicator={
            <button type="button">
              <span>Test Org</span>
            </button>
          }
        />,
      )
      expect(screen.getByText('Test Org')).toBeDefined()
    })

    it('does not render org indicator when not provided', () => {
      renderWithContext(<SharedObjectDetails />)
      expect(screen.queryByText('Test Org')).toBeNull()
    })
  })

  describe('Responsive density', () => {
    beforeEach(() => {
      observedWidth = 0
      vi.stubGlobal('ResizeObserver', DensityResizeObserver)
    })

    afterEach(() => {
      vi.unstubAllGlobals()
    })

    it('keeps the type beside the title in a comfortable container', () => {
      observedWidth = 640
      renderWithContext(<SharedObjectDetails />)
      expect(screen.getByText('Untitled')).toBeDefined()
      expect(screen.getByText(/counter/)).toBeDefined()
    })

    it('keeps the title and the settings in a compact container', () => {
      observedWidth = 240
      renderWithContext(
        <SharedObjectDetails settingsSection={<div>Space settings</div>} />,
      )
      expect(screen.getByText('Untitled')).toBeDefined()
      expect(screen.queryByText(/counter/)).toBeNull()
      selectLens('Settings')
      expect(screen.getByText('Space settings')).toBeDefined()
    })
  })
})
