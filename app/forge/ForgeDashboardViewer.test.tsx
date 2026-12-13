import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { resourceOf } from '@aptre/bldr-sdk/hooks/index.js'
import { ForgeJobCreateOp } from '@s4wave/core/forge/job/job.pb.js'
import { CreateWizardObjectOp } from '@s4wave/sdk/world/wizard/wizard.pb.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { keysWorld } from '@s4wave/web/test/world-query.js'
import { ForgeDashboardViewer } from './ForgeDashboardViewer.js'
import { CreateWizardObjectOpTypeID } from '@s4wave/sdk/world/wizard/wizard_typeid.pb.js'

const mockVisibleWizardTypeSet = new Set(['forge/cluster', 'forge/job'])
const mockContents = {
  setProcessBinding: vi.fn().mockResolvedValue(undefined),
}
const mockSpaceWorld = {
  ...keysWorld([]),
  applyWorldOp: vi.fn().mockResolvedValue({ seqno: 1n, sysErr: false }),
}
const mockNavigateToObjects = vi.fn()

vi.mock('@aptre/bldr-sdk/hooks/useResource.js', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useResourceValue: () => mockContents,
}))

vi.mock('@aptre/bldr-sdk/hooks/useStreamingResource.js', () => ({
  useStreamingResource: () => ({
    value: {
      processBindings: [
        {
          objectKey: 'forge/worker/session',
          typeId: 'forge/worker',
          approved: false,
        },
      ],
    },
    loading: false,
    error: null,
    retry: vi.fn(),
  }),
}))

vi.mock('@s4wave/web/contexts/contexts.js', () => ({
  SpaceContentsContext: {
    useContext: () => mockContents,
  },
}))

const mockMembersRetry = vi.fn()
let mockMembersError: Error | null = null
const membersSet = { seqno: 1n, keys: [], rows: new Map(), complete: true }

vi.mock('./useForgeDashboardActivity.js', () => ({
  useForgeDashboardWork: () => ({
    members: resourceOf({
      value: mockMembersError ? null : membersSet,
      last: membersSet,
      loading: false,
      error: mockMembersError,
      retry: mockMembersRetry,
    }),
    entities: [
      { objectKey: 'forge/cluster/main', typeId: 'forge/cluster' },
      { objectKey: 'forge/worker/session', typeId: 'forge/worker' },
    ],
    entries: [
      {
        id: 'activity-1',
        objectKey: 'forge/execution/run-1',
        typeId: 'forge/execution',
        title: 'Execution finished',
        detail: 'noop execution complete',
        timestamp: new Date('2026-04-17T12:00:00Z'),
        active: false,
      },
      {
        id: 'activity-2',
        objectKey: 'forge/task/build',
        typeId: 'forge/task',
        title: 'Task running',
        detail: 'forge/task/build',
        timestamp: new Date('2026-04-17T11:00:00Z'),
        active: true,
      },
    ],
  }),
}))

vi.mock('../space/useVisibleObjectWizardTypeSet.js', () => ({
  useVisibleObjectWizardTypeSet: () => mockVisibleWizardTypeSet,
}))

vi.mock('@s4wave/web/forge/useForgeBlockData.js', () => ({
  useForgeBlockData: () => ({
    name: 'Forge Dashboard',
  }),
}))

describe('ForgeDashboardViewer', () => {
  function renderViewer(worldError: Error | null = null) {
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
        <ForgeDashboardViewer
          objectInfo={{
            info: {
              case: 'worldObjectInfo',
              value: {
                objectKey: 'forge/dashboard',
                objectType: 'spacewave/forge/dashboard',
              },
            },
          }}
          worldState={resourceOf({
            value: {} as never,
            loading: false,
            error: worldError,
            retry: vi.fn(),
          })}
          objectState={{} as never}
        />
      </SpaceContainerContext.Provider>,
    )
  }

  afterEach(() => {
    cleanup()
    mockVisibleWizardTypeSet.clear()
    mockVisibleWizardTypeSet.add('forge/cluster')
    mockVisibleWizardTypeSet.add('forge/job')
    mockMembersError = null
    vi.clearAllMocks()
  })

  it('starts a stopped worker from its notice', async () => {
    const user = userEvent.setup()

    renderViewer()

    // A stopped Worker is a notice with its Start press.
    const notice = screen.getByTestId('forge-dashboard-pending-workers')
    expect(notice.textContent).toContain(
      'A Worker in this Space is stopped on this device, so its tasks wait.',
    )
    await user.click(within(notice).getByRole('button', { name: 'Start' }))

    expect(mockContents.setProcessBinding).toHaveBeenCalledWith(
      'forge/worker/session',
      'forge/worker',
      true,
    )
  })

  it('opens cluster and job wizards from the dashboard header', async () => {
    const user = userEvent.setup()
    renderViewer()

    const [createClusterButton] = screen.getAllByRole('button', {
      name: /create cluster/i,
    })
    const [createJobButton] = screen.getAllByRole('button', {
      name: /create job/i,
    })
    if (!createClusterButton || !createJobButton) {
      throw new Error('expected dashboard create actions')
    }

    await user.click(createClusterButton)
    await user.click(createJobButton)

    expect(mockSpaceWorld.applyWorldOp).toHaveBeenCalledTimes(2)

    const [clusterOpTypeId, clusterOpData] = mockSpaceWorld.applyWorldOp.mock
      .calls[0] as [string, Uint8Array]
    expect(clusterOpTypeId).toBe(CreateWizardObjectOpTypeID)
    const clusterOp = CreateWizardObjectOp.fromBinary(clusterOpData)
    expect(clusterOp.objectKey).toBe('wizard/cluster-1')
    expect(clusterOp.wizardTypeId).toBe('wizard/forge/cluster')
    expect(clusterOp.targetTypeId).toBe('forge/cluster')
    expect(clusterOp.targetKeyPrefix).toBe('forge/cluster/')
    expect(clusterOp.name).toBe('cluster')

    const [jobOpTypeId, jobOpData] = mockSpaceWorld.applyWorldOp.mock
      .calls[1] as [string, Uint8Array]
    expect(jobOpTypeId).toBe(CreateWizardObjectOpTypeID)
    const jobOp = CreateWizardObjectOp.fromBinary(jobOpData)
    expect(jobOp.objectKey).toBe('wizard/job-1')
    expect(jobOp.wizardTypeId).toBe('wizard/forge/job')
    expect(jobOp.targetTypeId).toBe('forge/job')
    expect(jobOp.initialStep).toBe(1)

    const initialConfigData = jobOp.initialConfigData
    if (!initialConfigData) {
      throw new Error('expected initial job config data')
    }
    const config = ForgeJobCreateOp.fromBinary(initialConfigData)
    expect(config.clusterKey).toBe('forge/cluster/main')
    expect(mockNavigateToObjects).toHaveBeenNthCalledWith(1, [
      clusterOp.objectKey,
    ])
    expect(mockNavigateToObjects).toHaveBeenNthCalledWith(2, [jobOp.objectKey])
  })

  it('keeps creation actions in the one bar', () => {
    renderViewer()

    const header = screen.getByRole('banner')
    expect(header.textContent).toContain('Create Job')
    expect(header.textContent).toContain('Create Cluster')
    expect(screen.queryByTestId('forge-viewer-action-bar')).toBeNull()
  })

  it('keeps creation failures visible with safe retry copy', async () => {
    const user = userEvent.setup()
    mockSpaceWorld.applyWorldOp.mockRejectedValueOnce(
      new Error('sql: internal backend failure'),
    )
    renderViewer()

    const [createJobButton] = screen.getAllByRole('button', {
      name: /create job/i,
    })
    if (!createJobButton) {
      throw new Error('expected dashboard create job action')
    }
    await user.click(createJobButton)

    const notice = await screen.findByTestId('forge-dashboard-creation-error')
    expect(notice.getAttribute('role')).toBe('alert')
    expect(notice.getAttribute('data-tone')).toBe('alert')
    expect(notice.textContent).toContain('Could not open a new Job. Try again.')
    expect(screen.queryByText('sql: internal backend failure')).toBeNull()
  })

  it('opens on recent activity, newest first, with ages', () => {
    renderViewer()

    const rows = within(screen.getByRole('list', { name: 'Recent activity' }))
      .getAllByRole('listitem')
      .map((row) => row.textContent)
    expect(rows).toEqual([
      expect.stringContaining('Execution finished'),
      expect.stringContaining('Task running'),
    ])
    expect(screen.getByText('noop execution complete')).toBeTruthy()

    // A detail that only repeats the key reads as the object's name.
    expect(screen.queryByText('forge/task/build')).toBeNull()

    // The time reads as an age, the exact time on hover.
    const time = document.querySelector(
      'time[datetime="2026-04-17T12:00:00.000Z"]',
    )
    expect(time?.getAttribute('title')).toBe(
      new Date('2026-04-17T12:00:00Z').toLocaleString(),
    )
  })

  it('counts in-progress work and linked kinds in plain words', async () => {
    const user = userEvent.setup()
    renderViewer()

    // The bar sums the work; the facts count each kind.
    expect(screen.getByRole('banner').textContent).toContain(
      '0 Jobs, 1 in progress',
    )
    expect(screen.getAllByTitle('In progress').length).toBeGreaterThan(0)

    // Linked work names each kind in words, never the type id.
    const views = within(screen.getByRole('banner')).getByRole('group', {
      name: 'View',
    })
    await user.click(within(views).getByRole('button', { name: 'Linked work' }))
    const linked = within(screen.getByRole('list', { name: 'Linked work' }))
    expect(linked.getAllByText('Cluster').length).toBeGreaterThan(0)
    expect(linked.getAllByText('Worker').length).toBeGreaterThan(0)
    expect(screen.queryByText('CLUSTER')).toBeNull()
  })

  it('draws a refresh failure after the first read as a notice with Retry', async () => {
    const user = userEvent.setup()
    mockMembersError = new Error('watch reset')
    renderViewer()

    const notices = screen.getAllByTestId('forge-dashboard-kept-failure')
    expect(notices.length).toBeGreaterThan(0)
    expect(notices[0]?.getAttribute('role')).toBe('alert')
    expect(notices[0]?.textContent).toContain(
      'Could not refresh this dashboard',
    )
    expect(notices[0]?.textContent).toContain('watch reset')

    const [retry] = screen.getAllByRole('button', { name: 'Retry' })
    if (!retry) throw new Error('expected Retry on the notice')
    await user.click(retry)
    expect(mockMembersRetry).toHaveBeenCalledTimes(1)
  })

  it('keeps world failures persistent with safe Forge copy', () => {
    renderViewer(new Error('listGraphEdgeBuckets: backend unavailable'))

    expect(
      screen.getByText(
        'Could not read the Forge work linked to this dashboard. Try again to reload it.',
      ),
    ).toBeTruthy()
    expect(screen.queryByText(/listGraphEdgeBuckets/)).toBeNull()
    expect(
      screen.getByRole('button', { name: /retry|try again/i }),
    ).toBeTruthy()
  })

  it('hides create actions when forge creators are not visible', () => {
    mockVisibleWizardTypeSet.clear()

    renderViewer()

    expect(screen.queryByRole('button', { name: /create cluster/i })).toBeNull()
    expect(screen.queryByRole('button', { name: /create job/i })).toBeNull()
  })
})
