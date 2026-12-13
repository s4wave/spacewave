import { describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { resourceOf } from '@aptre/bldr-sdk/hooks/index.js'

import { ForgeTaskViewer } from './ForgeTaskViewer.js'

vi.mock('@s4wave/web/forge/useForgeBlockData.js', () => ({
  useForgeBlock: () => ({
    value: {
      name: 'Publish artifact',
      peerId: '12D3KooWTask',
      passNonce: 2n,
      taskState: 2,
      timestamp: new Date('2026-04-17T12:00:00Z'),
      valueSet: {
        outputs: [
          {
            name: 'bundle',
          },
        ],
      },
      result: {
        success: true,
      },
    },
    loading: false,
    error: null,
    retry: () => {},
  }),
}))

// set is a read entity set of rows, in key order.
function set(rows: [string, object][]) {
  return resourceOf({
    value: {
      seqno: 1n,
      keys: rows.map(([key]) => key),
      rows: new Map(rows.map(([key, value]) => [key, { value }])),
      complete: true,
    },
    loading: false,
    error: null,
    retry: () => {},
  })
}

// The pass set lists the older pass first, so the viewer's newest-first
// order is its own. The current pass has one execution with a log.
vi.mock('@s4wave/web/hooks/useEntitySet.js', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useEntitySet: (_world: unknown, query: { origin: string }) => {
    if (query.origin === 'forge/task/main') {
      return set([
        [
          'forge/pass/1',
          {
            passNonce: 1n,
            passState: 4,
            replicas: 1,
            timestamp: new Date('2026-04-17T12:02:00Z'),
            execStates: [],
            result: { failError: 'cache miss' },
          },
        ],
        [
          'forge/pass/2',
          {
            passNonce: 2n,
            passState: 2,
            replicas: 1,
            timestamp: new Date('2026-04-17T12:05:00Z'),
            execStates: [{ objectKey: 'forge/execution/current' }],
          },
        ],
      ])
    }
    if (query.origin === 'forge/pass/2') {
      return set([
        [
          'forge/execution/current',
          {
            executionState: 2,
            peerId: '12D3KooWExec',
            timestamp: new Date('2026-04-17T12:05:05Z'),
            logEntries: [{ level: 'info', message: 'compiling bundle' }],
          },
        ],
      ])
    }
    return set([])
  },
}))

describe('ForgeTaskViewer', () => {
  it('opens on the latest run, then the passes and values', async () => {
    const user = userEvent.setup()
    render(
      <ForgeTaskViewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: {
              objectKey: 'forge/task/main',
              objectType: 'forge/task',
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

    // The bar names the task and says it is running.
    const header = screen.getByRole('banner')
    expect(
      within(header).getByRole('heading', { name: 'Publish artifact' }),
    ).toBeTruthy()
    expect(within(header).getByText('Running')).toBeTruthy()

    // The latest run shows first: the current pass, where it runs, and the
    // tail of its log, without opening the pass or the execution.
    expect(screen.getByText(/Pass 2 of 2/)).toBeTruthy()
    expect(screen.getByText('Run on 12D3KooWExec')).toBeTruthy()
    expect(screen.getByRole('log').textContent).toContain('compiling bundle')

    // The pass history lists the newest pass first, with the older one's
    // failure on its second line.
    const views = within(header).getByRole('group', { name: 'View' })
    await user.click(within(views).getByRole('button', { name: 'Passes' }))
    const passes = within(screen.getByRole('list', { name: 'Passes' }))
      .getAllByRole('listitem')
      .map((row) => row.textContent)
    expect(passes).toEqual([
      expect.stringContaining('Pass 2'),
      expect.stringContaining('cache miss'),
    ])

    // The values view lists the task's outputs.
    await user.click(within(views).getByRole('button', { name: 'Values' }))
    expect(screen.getByText('bundle')).toBeTruthy()
  })
})
