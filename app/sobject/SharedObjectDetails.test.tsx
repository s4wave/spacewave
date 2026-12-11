import React from 'react'
import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { render, cleanup, fireEvent, screen } from '@testing-library/react'
import { SharedObjectDetails } from './SharedObjectDetails.js'
import { SharedObjectContext } from '@s4wave/web/contexts/contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/SpaceContainerContext.js'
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
        buildObjectUrls={vi.fn()}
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
    it('displays the object name, body type, and identifiers', () => {
      renderWithContext(<SharedObjectDetails />)
      expect(screen.getByText('Untitled')).toBeDefined()
      expect(screen.getByText(/counter/)).toBeDefined()
      selectLens('Settings')
      expect(screen.getByTitle('test-object-id')).toBeDefined()
      expect(screen.getByTitle('test-blockstore-id')).toBeDefined()
      expect(screen.getByTitle('test-peer-id')).toBeDefined()
    })

    it.each(['test-object-id', 'test-blockstore-id', 'test-peer-id'])(
      'copies %s to the clipboard when clicked',
      (id) => {
        renderWithContext(<SharedObjectDetails />)
        selectLens('Settings')
        const field = screen
          .getByTitle(id)
          .closest('[data-fact]')
          ?.querySelector('button')
        expect(field).not.toBeNull()
        fireEvent.click(field!)
        expect(mockClipboard.writeText).toHaveBeenCalledWith(id)
      },
    )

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
      selectLens('Settings')
      expect(screen.getAllByText('Unknown')).toHaveLength(3)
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

    it('opens on Objects with its count and New object', () => {
      const onCreateObject = vi.fn()
      renderWithContext(
        <SharedObjectDetails
          objectCount="2"
          objectsSection={<div>Tree</div>}
          onCreateObject={onCreateObject}
        />,
      )
      expect(screen.getByText('Tree')).toBeDefined()
      expect(screen.getByText('2 objects')).toBeDefined()
      fireEvent.click(screen.getByRole('button', { name: 'New object' }))
      expect(onCreateObject).toHaveBeenCalledTimes(1)
    })

    it('mounts the Settings lens only once selected', () => {
      renderWithContext(<SharedObjectDetails />)
      expect(screen.queryByTitle('test-object-id')).toBeNull()
      selectLens('Settings')
      expect(screen.getByTitle('test-object-id')).toBeDefined()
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

  describe.each([
    { label: 'Export', title: 'Export space', prop: 'onExportClick' },
    { label: 'Delete…', title: 'Delete space', prop: 'onDeleteClick' },
  ] as const)('$title row', ({ label, title, prop }) => {
    it('is hidden without a handler', () => {
      renderWithContext(<SharedObjectDetails />)
      selectLens('Settings')
      expect(screen.queryByText(title)).toBeNull()
    })

    it('calls its handler when pressed', () => {
      const handler = vi.fn()
      renderWithContext(<SharedObjectDetails {...{ [prop]: handler }} />)
      selectLens('Settings')
      fireEvent.click(screen.getByRole('button', { name: label }))
      expect(handler).toHaveBeenCalledTimes(1)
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

    it('renders org info section in identifiers when provided', () => {
      renderWithContext(
        <SharedObjectDetails
          orgInfoSection={
            <div>
              <span>My Organization</span>
              <span>Owner</span>
            </div>
          }
        />,
      )
      selectLens('Settings')
      expect(screen.getByText('My Organization')).toBeDefined()
      expect(screen.getByText('Owner')).toBeDefined()
    })

    it('does not render org info when not provided (personal space)', () => {
      renderWithContext(<SharedObjectDetails />)
      selectLens('Settings')
      expect(screen.queryByText('Organization')).toBeNull()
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

    it('keeps the title and Data rows in a compact container', () => {
      observedWidth = 240
      renderWithContext(
        <SharedObjectDetails onExportClick={vi.fn()} onDeleteClick={vi.fn()} />,
      )
      expect(screen.getByText('Untitled')).toBeDefined()
      expect(screen.queryByText(/counter/)).toBeNull()
      selectLens('Settings')
      expect(screen.getByText('Export space')).toBeDefined()
      expect(screen.getByText('Delete space')).toBeDefined()
      expect(screen.getByTitle('test-object-id')).toBeDefined()
    })
  })
})
