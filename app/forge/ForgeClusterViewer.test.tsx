import React from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { CreateWizardObjectOp } from '@s4wave/sdk/world/wizard/wizard.pb.js'
import { ForgeJobCreateOp } from '@s4wave/core/forge/job/job.pb.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { keysWorld } from '@s4wave/web/test/world-query.js'
import { ForgeClusterViewer } from './ForgeClusterViewer.js'
import { CreateWizardObjectOpTypeID } from '@s4wave/sdk/world/wizard/wizard_typeid.pb.js'

const mockVisibleWizardTypeSet = new Set(['forge/job'])

vi.mock('@s4wave/web/forge/ForgeViewerShell.js', () => ({
  forgeBlockStatus: () => null,
  ForgeViewerShell: ({
    details,
    tabs,
  }: {
    details?: { facts: React.ReactNode }
    tabs?: Array<{ id: string; label: string; content: React.ReactNode }>
  }) => {
    const [activeTab, setActiveTab] = React.useState(tabs?.[0]?.id)
    return (
      <div data-testid="forge-viewer-shell">
        {details?.facts}
        <div role="tablist">
          {tabs?.map((tab) => (
            <button
              type="button"
              key={tab.id}
              role="tab"
              aria-selected={activeTab === tab.id}
              onClick={() => setActiveTab(tab.id)}
            >
              {tab.label}
            </button>
          ))}
        </div>
        {tabs?.find((tab) => tab.id === activeTab)?.content}
      </div>
    )
  },
}))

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

vi.mock('./useForgeClusterSnapshot.js', () => ({
  useForgeClusterSnapshot: () => ({
    snapshot: {
      jobs: [],
      tasks: [],
      passes: [],
      executions: [],
      workers: [],
    },
    loading: false,
    error: mockSnapshotError,
    retry: mockRetrySnapshot,
  }),
}))

vi.mock('../space/useVisibleObjectWizardTypeSet.js', () => ({
  useVisibleObjectWizardTypeSet: () => mockVisibleWizardTypeSet,
}))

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
    mockVisibleWizardTypeSet.clear()
    mockVisibleWizardTypeSet.add('forge/job')
    vi.clearAllMocks()
  })

  it('opens the job wizard with the current cluster preselected', async () => {
    const user = userEvent.setup()
    renderViewer()

    await user.click(screen.getByRole('tab', { name: 'Jobs' }))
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

  it('settles a new empty cluster across each interactive tab', async () => {
    const user = userEvent.setup()
    renderViewer()

    expect(screen.queryByText(/Loading task breakdown/i)).toBeNull()
    expect(screen.getByText('No tasks assigned yet')).toBeTruthy()

    await user.click(screen.getByRole('tab', { name: 'Workers' }))
    expect(screen.queryByText(/Loading workers/i)).toBeNull()
    expect(screen.getByText('No workers assigned')).toBeTruthy()

    await user.click(screen.getByRole('tab', { name: 'Jobs' }))
    expect(screen.queryByText(/Loading jobs/i)).toBeNull()
    expect(screen.getByText('No jobs in cluster')).toBeTruthy()

    // The identity the Settings tab held is now in Details.
    expect(screen.queryByRole('tab', { name: 'Settings' })).toBeNull()
    expect(screen.getByText('Object Key')).toBeTruthy()
    expect(screen.getByTitle('forge/cluster/main')).toBeTruthy()
  })

  it('shows snapshot failures before empty states and retries from each data tab', async () => {
    const user = userEvent.setup()
    mockSnapshotError = new Error('graph unavailable')
    renderViewer()

    expect(screen.getByText('Task states unavailable')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: /retry/i }))

    await user.click(screen.getByRole('tab', { name: 'Workers' }))
    expect(screen.getByText('Workers unavailable')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: /retry/i }))

    await user.click(screen.getByRole('tab', { name: 'Jobs' }))
    expect(screen.getByText('Jobs unavailable')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: /retry/i }))

    expect(mockRetrySnapshot).toHaveBeenCalledTimes(3)
  })

  it('hides the create-job affordance when forge jobs are experimental', async () => {
    mockVisibleWizardTypeSet.clear()

    const user = userEvent.setup()
    renderViewer()
    await user.click(screen.getByRole('tab', { name: 'Jobs' }))

    expect(screen.queryByRole('button', { name: /create job/i })).toBeNull()
  })
})
