import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { ForgeWorkerViewer } from './ForgeWorkerViewer.js'

const mockContents = {
  setProcessBinding: vi.fn().mockResolvedValue(undefined),
}

vi.mock('@aptre/bldr-sdk/hooks/useResource.js', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useResourceValue: () => mockContents,
}))

vi.mock('@aptre/bldr-sdk/hooks/useStreamingResource.js', () => ({
  useStreamingResource: () => ({
    value: {
      processBindings: [
        {
          objectKey: 'forge/worker/main',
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

vi.mock('@s4wave/web/forge/useForgeBlockData.js', () => ({
  useForgeBlock: () => ({
    value: {
      name: 'session-worker',
    },
    loading: false,
    error: null,
    retry: () => {},
  }),
}))

vi.mock('@s4wave/web/forge/useForgeLinkedEntities.js', () => ({
  useForgeLinkedEntities: () => ({
    entities: [
      {
        objectKey: 'forge/cluster/main',
        typeId: 'forge/cluster',
      },
    ],
    loading: false,
  }),
}))

vi.mock('./useForgeClusterSnapshot.js', () => ({
  useForgeClusterSnapshot: () => ({
    snapshot: {
      jobs: [],
      tasks: [],
      passes: [],
      executions: [
        {
          objectKey: 'forge/execution/active',
          clusterKey: 'forge/cluster/main',
          jobKey: 'forge/job/main',
          taskKey: 'forge/task/main',
          passKey: 'forge/pass/main',
          data: {
            peerId: '12D3KooWWorker',
            executionState: 2,
            timestamp: new Date('2026-04-17T12:05:00Z'),
          },
        },
        {
          objectKey: 'forge/execution/history',
          clusterKey: 'forge/cluster/main',
          jobKey: 'forge/job/main',
          taskKey: 'forge/task/main',
          passKey: 'forge/pass/prev',
          data: {
            peerId: '12D3KooWWorker',
            executionState: 3,
            timestamp: new Date('2026-04-17T12:00:00Z'),
            result: {
              success: true,
            },
          },
        },
      ],
      workers: [
        {
          objectKey: 'forge/worker/main',
          clusterKeys: ['forge/cluster/main'],
          keypairKeys: ['kp/12D3KooWWorker'],
          peerIds: ['12D3KooWWorker'],
          data: {
            name: 'session-worker',
          },
        },
      ],
    },
    loading: false,
  }),
}))

describe('ForgeWorkerViewer', () => {
  afterEach(() => {
    vi.clearAllMocks()
  })

  it('renders assignments/history and toggles process binding', async () => {
    const user = userEvent.setup()

    render(
      <ForgeWorkerViewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: {
              objectKey: 'forge/worker/main',
              objectType: 'forge/worker',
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
      />,
    )

    // The bar says the Worker is stopped here and what it is doing.
    const header = screen.getByRole('banner')
    expect(
      within(header).getByRole('heading', { name: 'session-worker' }),
    ).toBeTruthy()
    expect(within(header).getByText('Stopped')).toBeTruthy()
    expect(header.textContent).toContain('1 running, 1 finished')

    // The approval reads as what the Worker may do on this device.
    expect(screen.getByTestId('forge-worker-approval').textContent).toContain(
      'This Worker is stopped on this device.',
    )
    expect(screen.queryByText(/Process binding/)).toBeNull()

    // Runs split into running and finished, with plain states and ages;
    // the exact time stays on hover and pass keys stay out of the rows.
    const running = within(screen.getByRole('list', { name: 'Running now' }))
    expect(running.getAllByRole('listitem').length).toBe(1)
    expect(running.getByText('Running')).toBeTruthy()
    const finished = within(screen.getByRole('list', { name: 'Finished' }))
    expect(finished.getAllByRole('listitem').length).toBe(1)
    expect(finished.getByText('Succeeded')).toBeTruthy()
    expect(screen.queryByText('RUNNING')).toBeNull()
    expect(screen.queryByText('forge/pass/main')).toBeNull()
    expect(
      document.querySelector('time[datetime="2026-04-17T12:05:00.000Z"]'),
    ).toBeTruthy()

    // The facts name the identity the Worker runs as.
    expect(screen.getAllByTitle('12D3KooWWorker').length).toBeGreaterThan(0)

    await user.click(
      within(header).getByRole('button', { name: /start worker/i }),
    )

    expect(mockContents.setProcessBinding).toHaveBeenCalledWith(
      'forge/worker/main',
      'forge/worker',
      true,
    )
  })
})
