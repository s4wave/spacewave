import React, { type DependencyList } from 'react'
import { describe, it, expect, afterEach, vi } from 'vitest'
import {
  fireEvent,
  render,
  screen,
  cleanup,
  waitFor,
  within,
} from '@testing-library/react'
import { ObjectBrowser } from './ObjectBrowser.js'
import { StateNamespaceProvider, atom } from '@s4wave/web/state/persist.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { SpaceState } from '@s4wave/sdk/space/space.pb.js'
import type { EngineWorldState } from '@s4wave/sdk/world/engine-state.js'
import { SetSpaceIndexPathOp } from '@s4wave/core/space/world/ops/ops.pb.js'
import type { WorldQuery } from '@s4wave/sdk/world/world-query.js'
import type { TypeCountEntry } from '@s4wave/sdk/world/world.pb.js'
import type { TypedObject } from '@s4wave/web/test/world-query.js'

const h = vi.hoisted(() => ({
  objects: [] as TypedObject[],
  // searches keeps each query's matches, so a render reads the same value
  // as the streaming resource would.
  searches: new Map<string, unknown>(),
}))

vi.mock('@s4wave/web/hooks/useWorldQuery.js', async () => {
  const { listingWorld, useFakeWorldQuery } =
    await import('@s4wave/web/test/world-query.js')
  const world = listingWorld(() => h.objects)
  return {
    // A closed view passes a World with no value: its read never opens.
    useWorldQuery: <T,>(
      open: Resource<unknown>,
      query: WorldQuery<T>,
      deps: DependencyList,
    ) =>
      useFakeWorldQuery(
        world,
        (state, signal) =>
          open.value ? query(state, signal) : new Promise<T>(() => {}),
        [!!open.value, ...deps],
      ),
  }
})

// The type counts follow the seeded objects, as the World's watch would. The
// search read, whose deps lead with its query, matches seeded keys instead.
vi.mock('@aptre/bldr-sdk/hooks/useStreamingResource.js', () => ({
  useStreamingResource: (
    _world: unknown,
    _read: unknown,
    deps: unknown[] = [],
  ) => {
    if (typeof deps[0] === 'string') {
      const query = deps[0]
      const cacheKey = deps.map(String).join('|')
      const cached = h.searches.get(cacheKey)
      if (cached) return cached
      const groups = new Map<
        string,
        { typeId: string; rows: Record<string, string>[] }
      >()
      for (const { objectKey, objectType: typeId, internal } of h.objects) {
        if (internal || !objectKey.includes(query)) continue
        const group = groups.get(typeId) ?? { typeId, rows: [] }
        group.rows.push({ objectKey, typeId, title: '', state: '' })
        groups.set(typeId, group)
      }
      const value = [...groups.values()]
      const read = { value, loading: false, error: null, retry: () => {} }
      h.searches.set(cacheKey, read)
      return read
    }
    const counts = new Map<string, TypeCountEntry>()
    for (const { objectType: typeId, internal } of h.objects) {
      const entry = counts.get(typeId) ?? { typeId, count: 0n, internal }
      entry.count = (entry.count ?? 0n) + 1n
      counts.set(typeId, entry)
    }
    return { value: counts, loading: false, error: null, retry: () => {} }
  },
}))

vi.mock('@s4wave/web/hooks/useObjectTypeMetadata.js', () => ({
  useObjectTypeMetadata: () => undefined,
}))

vi.mock('@s4wave/web/ui/toaster.js', () => ({
  toast: {
    success: vi.fn(),
    error: vi.fn(),
  },
}))

vi.mock('@s4wave/web/ui/tooltip.js', () => ({
  Tooltip: ({ children }: { children: React.ReactNode }) => <>{children}</>,
  TooltipTrigger: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
  TooltipContent: ({ children }: { children: React.ReactNode }) => (
    <span>{children}</span>
  ),
}))

const mockOpenCommand = vi.fn()

vi.mock('@s4wave/web/command/CommandContext.js', () => ({
  useOpenCommand: () => mockOpenCommand,
}))

vi.mock('@s4wave/web/ui/DropdownMenu.js', () => ({
  DropdownMenu: ({
    children,
    open,
  }: {
    children: React.ReactNode
    open?: boolean
  }) =>
    open === false ? null : (
      <div data-testid={open ? 'context-menu' : undefined}>{children}</div>
    ),
  DropdownMenuTrigger: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
  DropdownMenuContent: ({ children }: { children: React.ReactNode }) => (
    <div>{children}</div>
  ),
  DropdownMenuItem: ({
    children,
    onClick,
    variant,
    disabled,
  }: {
    children: React.ReactNode
    onClick?: () => void
    variant?: string
    disabled?: boolean
  }) => (
    <button
      type="button"
      onClick={onClick}
      data-variant={variant}
      disabled={disabled}
    >
      {children}
    </button>
  ),
  DropdownMenuSeparator: () => <hr />,
}))

// BrowserSpace is a Space's World objects and settings.
interface BrowserSpace {
  objects: TypedObject[]
  settings: SpaceState['settings']
}

describe('ObjectBrowser', () => {
  const mockNavigateToObjects = vi.fn()

  const mockSpaceWorld = {
    applyWorldOp: vi.fn().mockResolvedValue({ seqno: 1n, sysErr: false }),
    deleteObject: vi.fn().mockResolvedValue({ deleted: true }),
    renameObject: vi.fn().mockResolvedValue({ release: vi.fn() }),
    getEngine: vi.fn(),
  } as unknown as EngineWorldState

  const mockWorldResource: Resource<EngineWorldState> = {
    value: mockSpaceWorld,
    loading: false,
    error: null,
    retry: vi.fn(),
  }

  const mockSpace: BrowserSpace = {
    objects: [
      { objectKey: 'object-layout/main', objectType: 'alpha/object-layout' },
      { objectKey: 'files', objectType: 'unixfs/fs-node' },
      { objectKey: 'canvas-1', objectType: 'canvas' },
      { objectKey: 'settings', objectType: 'space/settings', internal: true },
    ],
    settings: { indexPath: 'object-layout/main' },
  }

  // stateRoot is the persisted UI state the browser reads; a test that
  // remounts the browser keeps it to see what the browser remembered.
  let stateRoot = atom({})

  function renderBrowser(
    space: BrowserSpace = mockSpace,
    canDeleteObjects = true,
  ) {
    h.objects = space.objects
    return render(
      <StateNamespaceProvider rootAtom={stateRoot}>
        <SpaceContainerContext.Provider
          spaceId="test-space"
          spaceState={{ ready: true, settings: space.settings }}
          spaceWorldResource={mockWorldResource}
          spaceWorld={mockSpaceWorld}
          canDeleteObjects={canDeleteObjects}
          navigateToRoot={vi.fn()}
          navigateToObjects={mockNavigateToObjects}
          openObjectInNewTab={vi.fn()}
          navigateToSubPath={vi.fn()}
        >
          <ObjectBrowser />
        </SpaceContainerContext.Provider>
      </StateNamespaceProvider>,
    )
  }

  // openRow expands the type row named typeName and opens the actions menu
  // of its object named objectName at a right click.
  async function openRow(typeName: RegExp, objectName: string | RegExp) {
    fireEvent.click(await screen.findByRole('button', { name: typeName }))
    const row = await screen.findByRole('treeitem', { name: objectName })
    fireEvent.contextMenu(row, { clientX: 120, clientY: 140 })
    return row
  }

  afterEach(() => {
    cleanup()
    h.searches.clear()
    stateRoot = atom({})
    vi.clearAllMocks()
  })

  it('lists the visible types, without internal ones', async () => {
    renderBrowser()
    expect(
      await screen.findByRole('treeitem', { name: /^Canvas, 1/ }),
    ).toBeDefined()
    expect(
      screen.getByRole('treeitem', { name: /^File System, 1/ }),
    ).toBeDefined()
    expect(screen.queryByRole('treeitem', { name: /settings/i })).toBeNull()
  })

  it('opens a type in place to its objects', async () => {
    renderBrowser()
    fireEvent.click(
      await screen.findByRole('button', { name: /expand canvas/i }),
    )
    expect(
      await screen.findByRole('treeitem', { name: 'Canvas 1' }),
    ).toBeDefined()
  })

  it('opens an object in its viewer at a double click on its row', async () => {
    renderBrowser()
    fireEvent.click(
      await screen.findByRole('button', { name: /expand canvas/i }),
    )
    fireEvent.doubleClick(
      await screen.findByRole('treeitem', { name: 'Canvas 1' }),
    )
    expect(mockNavigateToObjects).toHaveBeenCalledWith(['canvas-1'])
    expect(screen.getByRole('treeitem', { name: 'Canvas 1' })).toBeDefined()
  })

  it('opens the selected object in its viewer at Enter', async () => {
    renderBrowser()
    fireEvent.click(
      await screen.findByRole('button', { name: /expand canvas/i }),
    )
    fireEvent.click(await screen.findByRole('treeitem', { name: 'Canvas 1' }))
    fireEvent.keyDown(screen.getByRole('tree'), { key: 'Enter' })
    expect(mockNavigateToObjects).toHaveBeenCalledWith(['canvas-1'])
  })

  it('offers no relations in the actions menu', async () => {
    renderBrowser()
    await openRow(/expand canvas/i, 'Canvas 1')
    const menu = within(screen.getByTestId('context-menu'))
    expect(menu.getByRole('button', { name: 'Open' })).toBeDefined()
    expect(menu.queryByRole('button', { name: /relations/i })).toBeNull()
  })

  it('hides object deletion without mutation permission', async () => {
    renderBrowser(mockSpace, false)
    await openRow(/expand file system/i, /files/i)
    expect(screen.getByTestId('context-menu')).toBeDefined()
    expect(screen.queryByRole('button', { name: 'Delete' })).toBeNull()
  })

  it('deletes an object through the space world owner', async () => {
    renderBrowser()
    await openRow(/expand file system/i, /files/i)
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
    const dialog = within(await screen.findByRole('dialog'))
    expect(dialog.getByText(/permanently delete .files./)).toBeDefined()
    expect(mockSpaceWorld.deleteObject).not.toHaveBeenCalled()
    fireEvent.click(dialog.getByRole('button', { name: 'Delete object' }))

    await waitFor(() => {
      expect(mockSpaceWorld.deleteObject).toHaveBeenCalledWith('files')
    })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })

  it('keeps the delete dialog open with the reason when the delete fails', async () => {
    vi.mocked(mockSpaceWorld.deleteObject).mockRejectedValueOnce(
      new Error('offline'),
    )
    renderBrowser()
    await openRow(/expand file system/i, /files/i)
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
    const dialog = within(await screen.findByRole('dialog'))
    fireEvent.click(dialog.getByRole('button', { name: 'Delete object' }))

    expect(
      await dialog.findByText('Delete could not be completed. Try again.'),
    ).toBeDefined()
    expect(screen.getByRole('dialog')).toBeDefined()
  })

  it('opens the actions menu at a right click on a search match', async () => {
    renderBrowser()
    await screen.findByRole('treeitem', { name: /^Canvas, 1/ })
    fireEvent.change(screen.getByRole('searchbox'), {
      target: { value: 'files' },
    })
    // The List remounts its rows as results settle, so the right click
    // goes to the row on screen when the menu is checked.
    await waitFor(() => {
      fireEvent.contextMenu(screen.getByRole('row', { name: /files/ }), {
        clientX: 40,
        clientY: 60,
      })
      expect(screen.getByTestId('context-menu')).toBeDefined()
    })
    const menu = within(screen.getByTestId('context-menu'))
    expect(menu.getByRole('button', { name: 'Open' })).toBeDefined()
    fireEvent.click(menu.getByRole('button', { name: 'Delete' }))
    const dialog = within(await screen.findByRole('dialog'))
    fireEvent.click(dialog.getByRole('button', { name: 'Delete object' }))
    await waitFor(() => {
      expect(mockSpaceWorld.deleteObject).toHaveBeenCalledWith('files')
    })
  })

  it('renames an object key from the actions menu', async () => {
    renderBrowser()
    await openRow(/expand file system/i, /files/i)
    fireEvent.click(screen.getByRole('button', { name: /rename key/i }))

    fireEvent.change(screen.getByLabelText('New object key'), {
      target: { value: 'files-main' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Rename' }))

    await waitFor(() => {
      expect(mockSpaceWorld.renameObject).toHaveBeenCalledWith(
        'files',
        'files-main',
        { descendants: true },
      )
    })
  })

  it('moves the index with a renamed parent key', async () => {
    renderBrowser({
      objects: [
        { objectKey: 'repo-1', objectType: 'git/repo' },
        { objectKey: 'repo-1/workdir', objectType: 'unixfs/fs-node' },
      ],
      settings: { indexPath: 'repo-1/workdir', pluginIds: ['spacewave-app'] },
    })
    await openRow(/expand git repository/i, 'Repo 1')
    fireEvent.click(screen.getByRole('button', { name: /rename key/i }))
    fireEvent.change(screen.getByLabelText('New object key'), {
      target: { value: 'myrepo' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Rename' }))

    await waitFor(() => {
      expect(mockSpaceWorld.applyWorldOp).toHaveBeenCalledTimes(1)
    })
    expect(mockSpaceWorld.renameObject).toHaveBeenCalledWith(
      'repo-1',
      'myrepo',
      { descendants: true },
    )
    const settingsData = vi.mocked(mockSpaceWorld.applyWorldOp).mock
      .calls[0]?.[1]
    const settingsOp = SetSpaceIndexPathOp.fromBinary(settingsData)
    expect(settingsOp.indexPath).toBe('myrepo/workdir')
  })

  it('sets an object as the index', async () => {
    renderBrowser({
      objects: [
        { objectKey: 'repo-1', objectType: 'git/repo' },
        { objectKey: 'files', objectType: 'unixfs/fs-node' },
      ],
      settings: { indexPath: 'repo-1', pluginIds: ['spacewave-app'] },
    })
    await openRow(/expand file system/i, /files/i)
    fireEvent.click(screen.getByRole('button', { name: 'Set as index' }))
    const dialog = within(await screen.findByRole('dialog'))
    expect(mockSpaceWorld.applyWorldOp).not.toHaveBeenCalled()
    fireEvent.click(dialog.getByRole('button', { name: 'Set as index' }))

    await waitFor(() => {
      expect(mockSpaceWorld.applyWorldOp).toHaveBeenCalledTimes(1)
    })
    const settingsData = vi.mocked(mockSpaceWorld.applyWorldOp).mock
      .calls[0]?.[1]
    expect(settingsData).toBeInstanceOf(Uint8Array)
    const settingsOp = SetSpaceIndexPathOp.fromBinary(settingsData)
    expect(settingsOp.indexPath).toBe('files')
  })

  it('anchors the actions menu in document.body at the click position', async () => {
    renderBrowser()
    await openRow(/expand canvas/i, 'Canvas 1')

    const anchor = document.body.querySelector(
      '[data-slot="dropdown-menu-ghost-anchor"]',
    )
    if (!(anchor instanceof HTMLDivElement)) {
      throw new Error('expected dropdown menu ghost anchor')
    }
    expect(anchor.style.getPropertyValue('--dropdown-ghost-left')).toBe('120px')
    expect(anchor.style.getPropertyValue('--dropdown-ghost-top')).toBe('140px')
  })

  it('shows the last search when the browser opens again', async () => {
    const first = renderBrowser()
    await screen.findByRole('treeitem', { name: /^Canvas, 1/ })
    fireEvent.change(screen.getByRole('searchbox'), {
      target: { value: 'files' },
    })
    await screen.findByRole('row', { name: /files/ })
    first.unmount()

    renderBrowser()
    expect((screen.getByRole('searchbox') as HTMLInputElement).value).toBe(
      'files',
    )
    expect(await screen.findByRole('row', { name: /files/ })).toBeDefined()
  })

  it('says when the Space has no objects', async () => {
    renderBrowser({ objects: [], settings: {} })
    expect(
      await screen.findByText('This Space has no objects yet'),
    ).toBeDefined()
  })

  it('refreshes search matches immediately after deleting an object', async () => {
    vi.mocked(mockSpaceWorld.deleteObject).mockImplementationOnce(
      async (key) => {
        h.objects = h.objects.filter((o) => o.objectKey !== key)
        return { deleted: true }
      },
    )
    renderBrowser({
      objects: [
        { objectKey: 'files-1', objectType: 'unixfs/fs-node' },
        { objectKey: 'files-2', objectType: 'unixfs/fs-node' },
      ],
      settings: {},
    })
    await screen.findByRole('treeitem', { name: /^File Systems, 2/ })
    fireEvent.change(screen.getByRole('searchbox'), {
      target: { value: 'files' },
    })
    await waitFor(() => {
      fireEvent.contextMenu(screen.getByRole('row', { name: /Files 1/ }), {
        clientX: 80,
        clientY: 90,
      })
      expect(screen.getByTestId('context-menu')).toBeDefined()
    })
    const menu = within(screen.getByTestId('context-menu'))
    fireEvent.click(menu.getByRole('button', { name: 'Delete' }))
    const dialog = within(await screen.findByRole('dialog'))
    fireEvent.click(dialog.getByRole('button', { name: 'Delete object' }))

    await waitFor(() => {
      expect(mockSpaceWorld.deleteObject).toHaveBeenCalledWith('files-1')
      expect(screen.queryByRole('row', { name: /Files 1/ })).toBeNull()
    })
    expect(screen.getByRole('row', { name: /Files 2/ })).toBeDefined()
  })
})
