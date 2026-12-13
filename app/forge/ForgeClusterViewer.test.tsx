import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { CreateWizardObjectOp } from '@s4wave/sdk/world/wizard/wizard.pb.js'
import { ForgeJobCreateOp } from '@s4wave/core/forge/job/job.pb.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { keysWorld } from '@s4wave/web/test/world-query.js'
import { ForgeClusterViewer } from './ForgeClusterViewer.js'
import { CreateWizardObjectOpTypeID } from '@s4wave/sdk/world/wizard/wizard_typeid.pb.js'

const mockVisibleWizardTypeSet = new Set(['forge/job'])

vi.mock('@s4wave/web/forge/useForgeBlockData.js', () => ({
  useForgeBlock: () => ({
    value: {
      name: 'Build Cluster',
      peerId: '12D3KooWCluster',
    },
    loading: false,
    error: null,
    retry: () => {},
  }),
}))

vi.mock('@s4wave/web/forge/useForgeLinkedEntities.js', () => ({
  useForgeLinkedEntities: () => ({
    entities: [],
    loading: false,
  }),
}))

const mockRetrySnapshot = vi.fn()
let mockSnapshotError: Error | null = null
const emptySnapshot = {
  jobs: [] as unknown[],
  tasks: [] as unknown[],
  passes: [] as unknown[],
  executions: [] as unknown[],
  workers: [] as unknown[],
}
let mockSnapshot = emptySnapshot

vi.mock('./useForgeClusterSnapshot.js', () => ({
  useForgeClusterSnapshot: () => ({
    snapshot: mockSnapshot,
    loading: false,
    error: mockSnapshotError,
    retry: mockRetrySnapshot,
  }),
}))

vi.mock('../space/useVisibleObjectWizardTypeSet.js', () => ({
  useVisibleObjectWizardTypeSet: () => mockVisibleWizardTypeSet,
}))

// showView presses one of the bar's views.
async function showView(
  user: ReturnType<typeof userEvent.setup>,
  name: string,
) {
  const views = within(screen.getByRole('banner')).getByRole('group', {
    name: 'View',
  })
  await user.click(within(views).getByRole('button', { name }))
}

describe('ForgeClusterViewer', () => {
  const mockSpaceWorld = {
    ...keysWorld([]),
    applyWorldOp: vi.fn().mockResolvedValue({ seqno: 1n, sysErr: false }),
  }
  const mockNavigateToObjects = vi.fn()

  function renderViewer() {
    return render(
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
        <ForgeClusterViewer
          objectInfo={{
            info: {
              case: 'worldObjectInfo',
              value: {
                objectKey: 'forge/cluster/main',
                objectType: 'forge/cluster',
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
      </SpaceContainerContext.Provider>,
    )
  }

  afterEach(() => {
    cleanup()
    mockSnapshotError = null
    mockSnapshot = emptySnapshot
    mockVisibleWizardTypeSet.clear()
    mockVisibleWizardTypeSet.add('forge/job')
    vi.clearAllMocks()
  })

  it('opens the job wizard with the current cluster preselected', async () => {
    const user = userEvent.setup()
    renderViewer()

    await user.click(screen.getByRole('button', { name: /create job/i }))

    expect(mockSpaceWorld.applyWorldOp).toHaveBeenCalledTimes(1)
    const [opTypeId, opData] = mockSpaceWorld.applyWorldOp.mock.calls[0] as [
      string,
      Uint8Array,
    ]
    expect(opTypeId).toBe(CreateWizardObjectOpTypeID)

    const decoded = CreateWizardObjectOp.fromBinary(opData)
    expect(decoded.objectKey).toBe('wizard/job-1')
    expect(decoded.wizardTypeId).toBe('wizard/forge/job')
    expect(decoded.targetTypeId).toBe('forge/job')
    expect(decoded.initialStep).toBe(1)

    const config = ForgeJobCreateOp.fromBinary(decoded.initialConfigData)
    expect(config.clusterKey).toBe('forge/cluster/main')
    expect(mockNavigateToObjects).toHaveBeenCalledWith([decoded.objectKey])
  })

  it('settles a new empty cluster in each view', async () => {
    const user = userEvent.setup()
    renderViewer()

    // The Jobs view comes first and says it is empty, not loading.
    expect(screen.getByRole('banner').textContent).toContain(
      '0 Jobs, 0 Workers',
    )
    expect(screen.queryByText(/Loading Jobs/)).toBeNull()
    expect(screen.getByText('No Jobs in this Cluster yet')).toBeTruthy()

    await showView(user, 'Workers')
    expect(screen.queryByText(/Loading Workers/)).toBeNull()
    expect(screen.getByText('No Workers in this Cluster yet')).toBeTruthy()

    // The facts keep the Cluster's object key.
    expect(screen.getAllByTitle('forge/cluster/main').length).toBeGreaterThan(0)
  })

  it('shows a snapshot failure once with Retry, never an empty cluster', async () => {
    const user = userEvent.setup()
    mockSnapshotError = new Error('graph unavailable')
    renderViewer()

    expect(screen.getByRole('alert').textContent).toContain('graph unavailable')
    expect(screen.queryByText('No Jobs in this Cluster yet')).toBeNull()
    expect(screen.getByText('Jobs could not be read')).toBeTruthy()

    await showView(user, 'Workers')
    expect(screen.queryByText('No Workers in this Cluster yet')).toBeNull()
    expect(screen.getAllByRole('button', { name: 'Retry' }).length).toBe(1)
    await user.click(screen.getByRole('button', { name: 'Retry' }))
    expect(mockRetrySnapshot).toHaveBeenCalledTimes(1)
  })

  it('words task states, workers and jobs plainly in a busy cluster', async () => {
    const user = userEvent.setup()
    mockSnapshot = {
      ...emptySnapshot,
      jobs: [
        {
          objectKey: 'forge/job/build',
          clusterKey: 'forge/cluster/main',
          data: { jobState: 1 },
        },
      ],
      tasks: [
        {
          objectKey: 'forge/task/a',
          jobKey: 'forge/job/build',
          data: { taskState: 5 },
        },
        {
          objectKey: 'forge/task/b',
          jobKey: 'forge/job/build',
          data: { taskState: 4 },
        },
      ],
      workers: [
        {
          objectKey: 'forge/worker/one',
          clusterKeys: ['forge/cluster/main'],
          keypairKeys: [],
          peerIds: ['12D3KooWOne'],
          data: { name: 'Laptop worker' },
        },
      ],
    }
    renderViewer()

    // Task counts read as plain states in the facts, never enum names.
    expect(screen.getAllByText(/1 retrying/).length).toBeGreaterThan(0)
    expect(screen.queryByText('RETRY')).toBeNull()

    // A waiting job shows its progress, a plain badge and Start.
    const jobs = within(screen.getByRole('list', { name: 'Jobs' }))
    expect(jobs.getByText('1 of 2 tasks done')).toBeTruthy()
    expect(jobs.getByText('Waiting')).toBeTruthy()
    expect(screen.queryByText('PENDING')).toBeNull()
    expect(jobs.getByRole('button', { name: 'Start' })).toBeTruthy()

    // A worker row counts its runs, identities and Clusters in words.
    await showView(user, 'Workers')
    const workers = within(screen.getByRole('list', { name: 'Workers' }))
    expect(workers.getByText('Laptop worker')).toBeTruthy()
    expect(workers.getByText('0 runs')).toBeTruthy()
    expect(workers.getByText('1 identity, in 1 Cluster')).toBeTruthy()
    expect(screen.queryByText(/peer IDs/)).toBeNull()
  })

  it('hides the create-job affordance when forge jobs are experimental', () => {
    mockVisibleWizardTypeSet.clear()

    renderViewer()

    expect(screen.queryByRole('button', { name: /create job/i })).toBeNull()
  })
})
