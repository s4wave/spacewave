import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'
import type React from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

import type { ObjectViewerComponent } from './object.js'
import { ObjectViewerDetails } from './ObjectViewerDetails.js'
import type {
  ObjectRelations,
  RelationExpansions,
} from './relations/ObjectRelations.js'

const { downloadURL, toast, relationsRead, expansionsRead } = vi.hoisted(
  () => ({
    downloadURL: vi.fn(),
    toast: { error: vi.fn() },
    // relationsRead is what the relations section's World read answers.
    relationsRead: {
      current: {
        value: null,
        loading: true,
        error: null,
        retry: () => {},
      } as Resource<ObjectRelations>,
    },
    // expansionsRead is what the expanded nodes' World read answers.
    expansionsRead: {
      current: {
        value: new Map(),
        loading: false,
        error: null,
        retry: () => {},
      } as Resource<RelationExpansions>,
    },
  }),
)

// The expansions read keys on the object and the expanded keys; the center
// read keys on the object alone.
vi.mock('@s4wave/web/hooks/useWorldQuery.js', () => ({
  useWorldQuery: (_world: unknown, _query: unknown, deps: unknown[]) =>
    deps.length > 1 ? expansionsRead.current : relationsRead.current,
}))
vi.mock('@s4wave/web/hooks/useObjectTypeMetadata.js', () => ({
  useObjectTypeMetadata: () => undefined,
}))

vi.mock('@s4wave/web/download.js', () => ({ downloadURL }))
vi.mock('@s4wave/web/ui/toaster.js', () => ({ toast }))
vi.mock('@s4wave/web/ui/tooltip.js', () => ({
  Tooltip: ({ children }: { children: React.ReactNode }) => <>{children}</>,
  TooltipTrigger: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
  TooltipContent: ({ children }: { children: React.ReactNode }) => (
    <span>{children}</span>
  ),
}))

const components: ObjectViewerComponent[] = [
  {
    componentID: 'spacewave.debug.viewer',
    typeID: '*',
    name: 'Debug Viewer',
    component: () => null,
  },
  {
    componentID: 'gizmo.worklist.viewer',
    typeID: 'gizmo/worklist',
    name: 'Worklist',
    component: () => null,
  },
]

// world is a live World for the relations section; its read is mocked.
const world: Resource<IWorldState> = {
  value: {} as IWorldState,
  loading: false,
  error: null,
  retry: () => {},
}

// relations is a worklist that holds one task and is owned by one person.
const relations: ObjectRelations = {
  objectKey: 'gizmo/worklist/1',
  typeId: 'gizmo/worklist',
  title: 'Groceries',
  truncated: false,
  groups: [
    {
      id: 'out <hasTask> gizmo/task',
      direction: 'out',
      predicate: '<hasTask>',
      label: 'Has task',
      typeId: 'gizmo/task',
      members: [
        {
          objectKey: 'gizmo/task/1',
          typeId: 'gizmo/task',
          title: 'Buy milk',
          state: '',
          measures: [],
        },
      ],
    },
    {
      id: 'in <owns> gizmo/person',
      direction: 'in',
      predicate: '<owns>',
      label: 'Owns',
      typeId: 'gizmo/person',
      members: [
        {
          objectKey: 'gizmo/person/ada',
          typeId: 'gizmo/person',
          title: 'Ada',
          state: '',
          measures: [],
        },
      ],
    },
  ],
}

// readRelations sets what the relations read answers.
function readRelations(read: Partial<Resource<ObjectRelations>>) {
  relationsRead.current = {
    value: null,
    loading: false,
    error: null,
    retry: vi.fn(),
    ...read,
  } as Resource<ObjectRelations>
}

// readExpansions sets what the expanded nodes' read answers.
function readExpansions(value: RelationExpansions) {
  expansionsRead.current = {
    value,
    loading: false,
    error: null,
    retry: vi.fn(),
  } as Resource<RelationExpansions>
}

// writableWorld is a live World whose graph writes are spies.
function writableWorld(fail?: Error) {
  const state = {
    setGraphQuad: vi.fn(() =>
      fail ? Promise.reject(fail) : Promise.resolve(),
    ),
    deleteGraphQuad: vi.fn(() =>
      fail ? Promise.reject(fail) : Promise.resolve(),
    ),
  }
  const resource: Resource<IWorldState> = {
    value: state as unknown as IWorldState,
    loading: false,
    error: null,
    retry: () => {},
  }
  return { state, resource }
}

// offlineWorld is a World whose connection dropped.
const offlineWorld: Resource<IWorldState> = {
  value: null,
  loading: false,
  error: new Error('offline'),
  last: null,
  retry: () => {},
}

// renderRelations draws the details of the worklist with its relations.
function renderRelations(
  overrides: Partial<React.ComponentProps<typeof ObjectViewerDetails>> = {},
) {
  const onOpenObject = vi.fn()
  const onCloseClick = vi.fn()
  render(
    <ObjectViewerDetails
      objectKey="gizmo/worklist/1"
      typeID="gizmo/worklist"
      availableComponents={[]}
      onComponentSelect={vi.fn()}
      world={world}
      onOpenObject={onOpenObject}
      onCloseClick={onCloseClick}
      {...overrides}
    />,
  )
  selectLens('Relations')
  return { onOpenObject, onCloseClick }
}

// selectLens picks an Inspector lens tab.
function selectLens(name: string) {
  fireEvent.mouseDown(screen.getByRole('tab', { name }), { button: 0 })
}

// spyWorld is a World whose inspector reads are spies that answer nothing.
function spyWorld() {
  const state = {
    inspectObjectStorage: vi.fn(() => new Promise(() => {})),
    listObjectChangelog: vi.fn(() => new Promise(() => {})),
  }
  const resource: Resource<IWorldState> = {
    value: state as unknown as IWorldState,
    loading: false,
    error: null,
    retry: () => {},
  }
  return { state, resource }
}

describe('ObjectViewerDetails', () => {
  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
    readExpansions(new Map())
  })

  it('copies the object key with the fact row copy press', () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText },
      configurable: true,
    })

    render(
      <ObjectViewerDetails
        objectKey="gizmo/worklist/1"
        typeID="gizmo/worklist"
        availableComponents={[]}
        onComponentSelect={vi.fn()}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Copy Object key' }))
    expect(writeText).toHaveBeenCalledWith('gizmo/worklist/1')
  })

  it('exposes missing requested component IDs in the object internals panel', () => {
    render(
      <ObjectViewerDetails
        objectKey="gizmo/worklist/1"
        typeID="gizmo/worklist"
        availableComponents={components}
        selectedComponent={components[0]}
        missingComponentID="gizmo.missing.viewer"
        onComponentSelect={vi.fn()}
      />,
    )

    expect(screen.getByText('Missing Component ID')).toBeDefined()
    expect(screen.getByTitle('gizmo.missing.viewer')).toBeDefined()
    expect(screen.getByText('ID: spacewave.debug.viewer')).toBeDefined()
  })

  it('omits the danger zone when object deletion is unavailable', () => {
    render(
      <ObjectViewerDetails
        objectKey="gizmo/worklist/1"
        typeID="gizmo/worklist"
        availableComponents={components}
        onComponentSelect={vi.fn()}
      />,
    )

    expect(screen.queryByText('Danger Zone')).toBeNull()
  })

  it('names the object before confirming deletion', async () => {
    const onDeleteConfirm = vi.fn().mockResolvedValue(undefined)
    render(
      <ObjectViewerDetails
        objectKey="gizmo/worklist/1"
        typeID="gizmo/worklist"
        availableComponents={components}
        onComponentSelect={vi.fn()}
        onDeleteConfirm={onDeleteConfirm}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Danger Zone' }))
    fireEvent.click(screen.getByRole('button', { name: /Delete Object/ }))

    const confirmation = screen.getByText(/This will permanently delete/)
    expect(confirmation.textContent).toContain('gizmo/worklist/1')

    const deleteButtons = screen.getAllByRole('button', {
      name: 'Delete Object',
    })
    fireEvent.click(deleteButtons.at(-1)!)

    await waitFor(() => {
      expect(onDeleteConfirm).toHaveBeenCalledTimes(1)
    })
  })

  it('provides immediate viewer selection feedback and an open affordance', () => {
    const onComponentSelect = vi.fn()
    const onCloseClick = vi.fn()
    render(
      <ObjectViewerDetails
        objectKey="gizmo/worklist/1"
        typeID="gizmo/worklist"
        availableComponents={components}
        selectedComponent={components[0]}
        onComponentSelect={onComponentSelect}
        onCloseClick={onCloseClick}
      />,
    )

    const debugRow = screen.getByRole('button', { name: /Debug Viewer/ })
    const worklistRow = screen.getByRole('button', { name: /Worklist/ })
    expect(debugRow.getAttribute('aria-pressed')).toBe('true')
    expect(worklistRow.getAttribute('aria-pressed')).toBe('false')
    expect(debugRow.className).toContain('border-brand/30')
    expect(screen.getByText('Active')).toBeDefined()
    expect(screen.getByRole('button', { name: 'Open viewer' })).toBeDefined()

    fireEvent.click(worklistRow)

    expect(onComponentSelect).toHaveBeenCalledWith(components[1])
    expect(worklistRow.getAttribute('aria-pressed')).toBe('true')
    expect(debugRow.getAttribute('aria-pressed')).toBe('false')
    expect(screen.getByRole('button', { name: 'Open viewer' })).toBeDefined()

    fireEvent.click(screen.getByRole('button', { name: 'Open viewer' }))
    expect(onCloseClick).toHaveBeenCalledTimes(1)
  })

  it('persists export busy and user-safe failure states', async () => {
    let rejectExport!: (reason: unknown) => void
    downloadURL.mockReturnValueOnce(
      new Promise<void>((_, reject) => {
        rejectExport = reject
      }),
    )

    render(
      <ObjectViewerDetails
        objectKey="gizmo/worklist/1"
        typeID="gizmo/worklist"
        exportUrl="/exports/gizmo-worklist-1.zip"
        availableComponents={[]}
        onComponentSelect={vi.fn()}
      />,
    )

    const exportButton = screen.getByRole('button', { name: /Export Data/ })
    fireEvent.click(exportButton)

    expect(screen.getByText('Preparing export…')).toBeDefined()
    expect(exportButton.getAttribute('disabled')).not.toBeNull()

    rejectExport(new Error('internal export status 503'))
    await waitFor(() => {
      expect(screen.getByText('Export could not be prepared')).toBeDefined()
    })

    expect(screen.queryByText('internal export status 503')).toBeNull()
    expect(screen.getByRole('button', { name: 'Try again' })).toBeDefined()
    expect(toast.error).toHaveBeenCalledWith('Export could not be prepared')
  })

  it('persists a successful export state', async () => {
    downloadURL.mockResolvedValueOnce(undefined)

    render(
      <ObjectViewerDetails
        objectKey="gizmo/worklist/1"
        typeID="gizmo/worklist"
        exportUrl="/exports/gizmo-worklist-1.zip"
        availableComponents={[]}
        onComponentSelect={vi.fn()}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: /Export Data/ }))

    await waitFor(() => {
      expect(screen.getByText('Export ready')).toBeDefined()
    })
    expect(
      screen.getByText('The object contents are ready to download.'),
    ).toBeDefined()
  })

  it('shows no relations section without a World', () => {
    render(
      <ObjectViewerDetails
        objectKey="gizmo/worklist/1"
        typeID="gizmo/worklist"
        availableComponents={[]}
        onComponentSelect={vi.fn()}
      />,
    )
    expect(screen.queryByRole('region', { name: 'Relations' })).toBeNull()
  })

  it('draws the relations as a graph, then as a list', () => {
    readRelations({ value: relations })
    renderRelations()

    const section = screen.getByRole('region', { name: 'Relations' })
    expect(section.textContent).toContain('2')
    expect(
      screen.getByRole('group', { name: 'Relations of Groceries' }),
    ).toBeDefined()

    fireEvent.click(screen.getByRole('radio', { name: 'List' }))
    const list = screen.getByRole('list', { name: 'Related objects' })
    expect(list.textContent).toContain('Buy milk')
    expect(list.textContent).toContain('Ada')
  })

  it('opens a related object and closes the details', () => {
    readRelations({ value: relations })
    const { onOpenObject, onCloseClick } = renderRelations()

    fireEvent.click(screen.getByRole('radio', { name: 'List' }))
    fireEvent.click(
      screen.getByRole('button', { name: /^Owns, incoming, Ada/ }),
    )
    expect(onOpenObject).toHaveBeenCalledWith('gizmo/person/ada')
    expect(onCloseClick).toHaveBeenCalledTimes(1)
  })

  it('opens no related object while offline', () => {
    readRelations({ value: relations })
    const { onOpenObject } = renderRelations({
      world: offlineWorld,
    })

    fireEvent.click(screen.getByRole('radio', { name: 'List' }))
    const row = screen.getByRole('button', { name: /^Owns, incoming, Ada/ })
    expect(row.hasAttribute('disabled')).toBe(true)
    fireEvent.click(row)
    expect(onOpenObject).not.toHaveBeenCalled()
  })

  it('says when the object has no relations', () => {
    readRelations({ value: { ...relations, groups: [] } })
    renderRelations()
    expect(screen.getByText('No relations')).toBeDefined()
    expect(screen.queryByRole('radiogroup')).toBeNull()
  })

  it('says while the relations load', () => {
    readRelations({ loading: true })
    renderRelations()
    expect(screen.getByText('Loading relations…')).toBeDefined()
  })

  it('says offline before the relations load', () => {
    readRelations({ loading: true })
    renderRelations({
      world: offlineWorld,
    })
    expect(screen.getByText('Offline: reconnecting')).toBeDefined()
  })

  it('retries a failed relations read', () => {
    const retry = vi.fn()
    readRelations({ error: new Error('read failed'), retry })
    renderRelations()
    expect(screen.getByText('Could not load relations')).toBeDefined()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(retry).toHaveBeenCalledTimes(1)
  })

  it('notes relations past the read limit', () => {
    readRelations({ value: { ...relations, truncated: true } })
    renderRelations()
    expect(
      screen.getByText('Showing the first 200 relations each way'),
    ).toBeDefined()
  })

  it('expands a related object into its own relations', () => {
    readRelations({ value: relations })
    readExpansions(
      new Map([
        [
          'gizmo/person/ada',
          {
            objectKey: 'gizmo/person/ada',
            typeId: 'gizmo/person',
            title: 'Ada',
            truncated: false,
            groups: [
              {
                id: 'out <owns> gizmo/worklist',
                direction: 'out',
                predicate: '<owns>',
                label: 'Owns',
                typeId: 'gizmo/worklist',
                members: [
                  {
                    objectKey: 'gizmo/worklist/2',
                    typeId: 'gizmo/worklist',
                    title: 'Chores',
                    state: '',
                    measures: [],
                  },
                ],
              },
            ],
          },
        ],
      ]),
    )
    renderRelations()

    const expand = screen.getByRole('button', { name: 'Expand Ada' })
    expect(expand.getAttribute('aria-expanded')).toBe('false')
    fireEvent.click(expand)
    expect(
      screen
        .getByRole('button', { name: 'Collapse Ada' })
        .getAttribute('aria-expanded'),
    ).toBe('true')
    expect(
      screen.getByRole('group', { name: 'Relations of Groceries' }).textContent,
    ).toContain('Chores')

    fireEvent.click(screen.getByRole('radio', { name: 'List' }))
    expect(
      screen.getByRole('list', { name: 'Related objects of Ada' }).textContent,
    ).toContain('Chores')
  })

  it('offers no expansion while offline', () => {
    readRelations({ value: relations })
    renderRelations({ world: offlineWorld })
    expect(screen.queryByRole('button', { name: 'Expand Ada' })).toBeNull()
  })

  it('filters the relations by predicate', () => {
    readRelations({ value: relations })
    renderRelations()
    fireEvent.click(screen.getByRole('radio', { name: 'List' }))

    const chips = screen.getByRole('group', { name: 'Filter by relation' })
    const owns = Array.from(chips.querySelectorAll('button')).find((b) =>
      b.textContent?.startsWith('Owns'),
    )
    expect(owns?.getAttribute('aria-pressed')).toBe('true')
    fireEvent.click(owns!)
    expect(owns?.getAttribute('aria-pressed')).toBe('false')
    const list = screen.getByRole('list', { name: 'Related objects' })
    expect(list.textContent).toContain('Buy milk')
    expect(list.textContent).not.toContain('Ada')

    fireEvent.click(screen.getByRole('button', { name: 'Show all' }))
    expect(
      screen.getByRole('list', { name: 'Related objects' }).textContent,
    ).toContain('Ada')
  })

  it('hides link editing without write access or while offline', () => {
    readRelations({ value: relations })
    renderRelations({ world: writableWorld().resource })
    expect(screen.queryByRole('button', { name: 'Add link' })).toBeNull()
    cleanup()

    renderRelations({ world: offlineWorld, canWrite: true })
    expect(screen.queryByRole('button', { name: 'Add link' })).toBeNull()
    fireEvent.click(screen.getByRole('radio', { name: 'List' }))
    expect(screen.queryByRole('button', { name: /^Remove link/ })).toBeNull()
  })

  it('adds an incoming link through the World graph', async () => {
    readRelations({ value: relations })
    const { state, resource } = writableWorld()
    renderRelations({ world: resource, canWrite: true })

    fireEvent.click(screen.getByRole('button', { name: 'Add link' }))
    const form = screen.getByRole('form', { name: 'Add link' })
    fireEvent.click(screen.getByRole('radio', { name: 'Incoming' }))
    fireEvent.change(screen.getByRole('combobox', { name: 'Relation' }), {
      target: { value: 'gizmo/follows' },
    })
    fireEvent.change(
      screen.getByRole('textbox', { name: 'Target object key' }),
      { target: { value: 'gizmo/person/bob' } },
    )
    fireEvent.submit(form)

    await waitFor(() =>
      expect(state.setGraphQuad).toHaveBeenCalledWith(
        '<gizmo/person/bob>',
        '<gizmo/follows>',
        '<gizmo/worklist/1>',
      ),
    )
    await waitFor(() =>
      expect(screen.queryByRole('form', { name: 'Add link' })).toBeNull(),
    )
  })

  it('shows a failed link inline', async () => {
    readRelations({ value: relations })
    const { resource } = writableWorld(new Error('permission denied'))
    renderRelations({ world: resource, canWrite: true })

    fireEvent.click(screen.getByRole('button', { name: 'Add link' }))
    fireEvent.submit(screen.getByRole('form', { name: 'Add link' }))
    expect(screen.getByRole('alert').textContent).toBe(
      'Enter a relation and a target object key.',
    )

    fireEvent.change(screen.getByRole('combobox', { name: 'Relation' }), {
      target: { value: '<owns>' },
    })
    fireEvent.change(
      screen.getByRole('textbox', { name: 'Target object key' }),
      { target: { value: 'gizmo/person/bob' } },
    )
    fireEvent.submit(screen.getByRole('form', { name: 'Add link' }))
    await waitFor(() =>
      expect(screen.getByRole('alert').textContent).toContain(
        'permission denied',
      ),
    )
  })

  it('removes a link after confirming', async () => {
    readRelations({ value: relations })
    const { state, resource } = writableWorld()
    renderRelations({ world: resource, canWrite: true })

    fireEvent.click(screen.getByRole('radio', { name: 'List' }))
    fireEvent.click(
      screen.getByRole('button', { name: 'Remove link Owns Ada' }),
    )
    expect(state.deleteGraphQuad).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Remove' }))

    await waitFor(() =>
      expect(state.deleteGraphQuad).toHaveBeenCalledWith(
        '<gizmo/person/ada>',
        '<owns>',
        '<gizmo/worklist/1>',
        undefined,
      ),
    )
  })

  it('shows a failed removal inline', async () => {
    readRelations({ value: relations })
    const { resource } = writableWorld(new Error('permission denied'))
    renderRelations({ world: resource, canWrite: true })

    fireEvent.click(screen.getByRole('radio', { name: 'List' }))
    fireEvent.click(
      screen.getByRole('button', { name: 'Remove link Owns Ada' }),
    )
    fireEvent.click(screen.getByRole('button', { name: 'Remove' }))
    await waitFor(() =>
      expect(screen.getByRole('alert').textContent).toContain(
        'Could not remove the link',
      ),
    )
  })

  it('reads nothing until a lens is selected, and keeps a visited lens', async () => {
    readRelations({ loading: true })
    const { state, resource } = spyWorld()
    render(
      <ObjectViewerDetails
        objectKey="gizmo/worklist/1"
        typeID="gizmo/worklist"
        availableComponents={[]}
        onComponentSelect={vi.fn()}
        world={resource}
      />,
    )

    expect(screen.getByRole('tab', { name: 'Overview' })).toBeDefined()
    expect(screen.queryByRole('region', { name: 'Relations' })).toBeNull()
    expect(state.inspectObjectStorage).not.toHaveBeenCalled()
    expect(state.listObjectChangelog).not.toHaveBeenCalled()

    selectLens('History')
    await waitFor(() => {
      expect(state.listObjectChangelog).toHaveBeenCalledTimes(1)
    })
    expect(state.inspectObjectStorage).not.toHaveBeenCalled()

    selectLens('Storage')
    await waitFor(() => {
      expect(state.inspectObjectStorage).toHaveBeenCalledTimes(1)
    })
    selectLens('History')
    expect(screen.getByRole('region', { name: 'History' })).toBeDefined()
    expect(state.listObjectChangelog).toHaveBeenCalledTimes(1)
  })

  it('hides deletion while offline', () => {
    render(
      <ObjectViewerDetails
        objectKey="gizmo/worklist/1"
        typeID="gizmo/worklist"
        availableComponents={[]}
        onComponentSelect={vi.fn()}
        onDeleteConfirm={vi.fn()}
        world={offlineWorld}
      />,
    )
    expect(screen.queryByText('Danger Zone')).toBeNull()
  })
})
