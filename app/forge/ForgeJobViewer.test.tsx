import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { CreateWizardObjectOp } from '@s4wave/sdk/world/wizard/wizard.pb.js'
import { ForgeTaskCreateOp } from '@s4wave/core/forge/task/task.pb.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { keysWorld } from '@s4wave/web/test/world-query.js'
import { resourceOf } from '@aptre/bldr-sdk/hooks/index.js'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { Task } from '@go/github.com/s4wave/spacewave/forge/task/task.pb.js'
import type { EntityRow, KeyedSet } from '@s4wave/sdk/world/entity-set.js'
import { ForgeJobViewer } from './ForgeJobViewer.js'
import { CreateWizardObjectOpTypeID } from '@s4wave/sdk/world/wizard/wizard_typeid.pb.js'

const mockVisibleWizardTypeSet = new Set(['forge/task'])

// job is the Job block the viewer reads. A test replaces it.
const job = vi.hoisted(() => ({ current: {} as Record<string, unknown> }))

vi.mock('@s4wave/web/forge/useForgeBlockData.js', () => ({
  useForgeBlock: () => ({
    value: job.current,
    loading: false,
    error: null,
    retry: () => {},
  }),
}))

// tasks is the followed task set the viewer reads. A test replaces it and
// renders again to move the set through its states.
const tasks = vi.hoisted(() => ({
  current: undefined as unknown as Resource<KeyedSet<EntityRow<Partial<Task>>>>,
}))

vi.mock('@s4wave/web/hooks/useEntitySet.js', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useEntitySet: () => tasks.current,
}))

// taskSet is a read task set. keys lists members whose bodies are not read.
function taskSet(
  rows: Record<string, Partial<Task>>,
  { keys = Object.keys(rows), complete = true, seqno = 1n } = {},
): KeyedSet<EntityRow<Partial<Task>>> {
  return {
    seqno,
    keys,
    rows: new Map(Object.entries(rows).map(([key, value]) => [key, { value }])),
    complete,
  }
}

// loaded is a resource holding set.
function loaded(
  set: KeyedSet<EntityRow<Partial<Task>>>,
): Resource<KeyedSet<EntityRow<Partial<Task>>>> {
  return resourceOf({
    value: set,
    loading: false,
    error: null,
    retry: vi.fn(),
  })
}

const buildInput = { name: 'Build input', taskState: 4 }
const shipOutput = { name: 'Ship output', taskState: 2 }

vi.mock('./useForgeTaskDependencyGraph.js', () => ({
  useForgeTaskDependencyGraph: () => ({
    edges: [
      {
        from: 'forge/task/a',
        to: 'forge/task/b',
        kind: 'subtask',
      },
    ],
    loading: false,
  }),
}))

vi.mock('../space/useVisibleObjectWizardTypeSet.js', () => ({
  useVisibleObjectWizardTypeSet: () => mockVisibleWizardTypeSet,
}))

describe('ForgeJobViewer', () => {
  const mockApplyWorldOp = vi
    .fn<
      (
        opTypeId: string,
        opData: Uint8Array,
        auth: string,
      ) => Promise<{ seqno: bigint; sysErr: boolean }>
    >()
    .mockResolvedValue({ seqno: 1n, sysErr: false })
  const mockSpaceWorld = {
    ...keysWorld([]),
    applyWorldOp: mockApplyWorldOp,
  }
  const mockNavigateToObjects = vi.fn()

  function renderViewer() {
    const view = render(viewer())
    return { ...view, update: () => view.rerender(viewer()) }
  }

  function viewer() {
    return (
      <SpaceContainerContext.Provider
        spaceId="space-1"
        spaceState={{ ready: true }}
        spaceWorldResource={{
          value: mockSpaceWorld as never,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
        spaceWorld={mockSpaceWorld as never}
        navigateToRoot={vi.fn()}
        navigateToObjects={mockNavigateToObjects}
        openObjectInNewTab={vi.fn()}
        navigateToSubPath={vi.fn()}
      >
        <ForgeJobViewer
          objectInfo={{
            info: {
              case: 'worldObjectInfo',
              value: {
                objectKey: 'forge/job/main',
                objectType: 'forge/job',
              },
            },
          }}
          worldState={{
            value: {} as never,
            loading: false,
            error: null,
            retry: vi.fn(),
          }}
          objectState={{} as never}
        />
      </SpaceContainerContext.Provider>
    )
  }

  beforeEach(() => {
    job.current = { timestamp: new Date('2026-04-17T00:00:00Z'), jobState: 1 }
    tasks.current = loaded(
      taskSet({ 'forge/task/a': buildInput, 'forge/task/b': shipOutput }),
    )
  })

  afterEach(() => {
    cleanup()
    mockVisibleWizardTypeSet.clear()
    mockVisibleWizardTypeSet.add('forge/task')
    vi.clearAllMocks()
  })

  it('opens the task wizard with the current job preselected', async () => {
    const user = userEvent.setup()
    renderViewer()

    await user.click(screen.getByRole('button', { name: /add task/i }))

    expect(mockSpaceWorld.applyWorldOp).toHaveBeenCalledTimes(1)
    const [opTypeId, opData] = mockApplyWorldOp.mock.calls[0]
    expect(opTypeId).toBe(CreateWizardObjectOpTypeID)

    const decoded = CreateWizardObjectOp.fromBinary(opData)
    expect(decoded.objectKey).toBe('wizard/task-1')
    expect(decoded.wizardTypeId).toBe('wizard/forge/task')
    expect(decoded.targetTypeId).toBe('forge/task')
    expect(decoded.initialStep).toBe(1)

    const initialConfigData = decoded.initialConfigData
    if (!initialConfigData) {
      throw new Error('expected initial task config data')
    }
    const config = ForgeTaskCreateOp.fromBinary(initialConfigData)
    expect(config.jobKey).toBe('forge/job/main')
    expect(mockNavigateToObjects).toHaveBeenCalledWith([decoded.objectKey])
  })

  it('says how far the job got and lists its tasks in plain words', async () => {
    const user = userEvent.setup()
    renderViewer()

    // The bar says how far the Job got.
    const header = screen.getByRole('banner')
    expect(header.textContent).toContain('1 of 2 tasks done')

    // Each task is a row with its state in words, never the enum name.
    const rows = screen.getAllByTestId('forge-task-row')
    expect(rows.map((r) => r.textContent)).toEqual([
      expect.stringContaining('Build input'),
      expect.stringContaining('Ship output'),
    ])
    expect(within(rows[0]).getByText('Complete')).toBeTruthy()
    expect(screen.queryByText('COMPLETE')).toBeNull()
    expect(screen.queryByText('PENDING')).toBeNull()

    // With two tasks, no row opens on its own; the chevron opens one.
    const show = within(rows[0]).getByRole('button', {
      name: 'Show Build input',
    })
    expect(show.getAttribute('aria-expanded')).toBe('false')

    // The bar's View choice opens the task order.
    const views = within(header).getByRole('group', { name: 'View' })
    const order = within(views).getByRole('button', { name: 'Order' })
    expect(order.getAttribute('aria-pressed')).toBe('false')
    await user.click(order)
    expect(order.getAttribute('aria-pressed')).toBe('true')

    // A dependency names its kind in words, not the raw edge kind.
    expect(screen.getAllByText('Subtask').length).toBeGreaterThan(0)
    expect(screen.queryByText('subtask')).toBeNull()
    expect(screen.getAllByLabelText('leads to').length).toBeGreaterThan(0)
  })

  it('words a failed job as Failed and names the failing task', () => {
    // The Job ended with a failure, and one of its tasks holds the error.
    job.current = { jobState: 3, result: { success: false } }
    tasks.current = loaded(
      taskSet({
        'forge/task/a': buildInput,
        'forge/task/b': {
          name: 'Ship output',
          taskState: 4,
          result: { success: false, failError: 'exit status 2' },
        },
      }),
    )
    renderViewer()

    // The badge reads the outcome, not Complete, and the notice says which
    // task failed and why.
    const header = screen.getByRole('banner')
    expect(within(header).getByText('Failed')).toBeTruthy()
    expect(within(header).queryByText('Complete')).toBeNull()
    expect(screen.getByTestId('forge-job-failed').textContent).toBe(
      'Ship output failed: exit status 2',
    )
    const failedRow = screen.getAllByTestId('forge-task-row')[1]
    expect(failedRow.textContent).toContain('exit status 2')
  })

  it('hides the add-task affordance when forge tasks are experimental', () => {
    mockVisibleWizardTypeSet.clear()

    renderViewer()

    expect(screen.queryByRole('button', { name: /add task/i })).toBeNull()
  })

  it('keeps the rows and never lowers progress while a task is linked', () => {
    const view = renderViewer()
    const header = screen.getByRole('banner')
    expect(header.textContent).toContain('1 of 2 tasks done')

    // A third task is linked and read in the same wake: no loading line,
    // the rows stay, and the count and its row arrive together.
    tasks.current = loaded(
      taskSet({
        'forge/task/a': buildInput,
        'forge/task/b': shipOutput,
        'forge/task/c': { name: 'Publish', taskState: 4 },
      }),
    )
    view.update()
    expect(screen.queryByText('Loading tasks')).toBeNull()
    expect(screen.getAllByText('Build input').length).toBeGreaterThan(0)
    expect(header.textContent).toContain('2 of 3 tasks done')

    // A removed task leaves its row and the count.
    tasks.current = loaded(
      taskSet({
        'forge/task/a': buildInput,
        'forge/task/c': { name: 'Publish', taskState: 4 },
      }),
    )
    view.update()
    expect(screen.queryByText('Ship output')).toBeNull()
    expect(header.textContent).toContain('2 of 2 tasks done')
  })

  it('shows the first pages of a large job as they arrive', () => {
    tasks.current = loaded(
      taskSet(
        { 'forge/task/a': buildInput },
        {
          keys: ['forge/task/a', 'forge/task/b', 'forge/task/c'],
          complete: false,
        },
      ),
    )
    renderViewer()
    expect(screen.getAllByText('Build input').length).toBeGreaterThan(0)
    expect(screen.getByText('Loading 2 more')).toBeTruthy()
    expect(screen.queryByText('No tasks in this Job yet')).toBeNull()
  })

  it('reports a failure before the first read, never an empty job', () => {
    tasks.current = resourceOf({
      value: null,
      loading: false,
      error: new Error('stream reset'),
      retry: vi.fn(),
    })
    renderViewer()
    expect(screen.queryByText('No tasks in this Job yet')).toBeNull()
    expect(screen.getAllByText(/Could not read the tasks/).length).toBe(1)
    expect(screen.getAllByRole('button', { name: /retry/i }).length).toBe(1)
  })

  it('keeps the rows under a failure after the first read', () => {
    tasks.current = resourceOf({
      value: null,
      last: taskSet({ 'forge/task/a': buildInput }),
      loading: false,
      error: new Error('stream reset'),
      retry: vi.fn(),
    })
    renderViewer()
    expect(screen.getAllByText('Build input').length).toBeGreaterThan(0)
    expect(screen.getAllByText(/Could not read the tasks/).length).toBe(1)
  })
})
