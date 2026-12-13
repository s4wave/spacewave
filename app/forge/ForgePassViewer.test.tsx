import { describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { resourceOf } from '@aptre/bldr-sdk/hooks/index.js'

import { ForgePassViewer } from './ForgePassViewer.js'

vi.mock('@s4wave/web/forge/useForgeBlockData.js', () => ({
  useForgeBlock: () => ({
    value: {
      peerId: '12D3KooWPass',
      passNonce: 4n,
      replicas: 2,
      passState: 4,
      timestamp: new Date('2026-04-17T12:10:00Z'),
      valueSet: {
        inputs: [
          {
            name: 'source',
          },
        ],
        outputs: [
          {
            name: 'artifact',
          },
        ],
      },
      execStates: [{}, {}],
      result: {
        failError: 'validation mismatch',
      },
    },
    loading: false,
    error: null,
    retry: () => {},
  }),
}))

vi.mock('@s4wave/web/hooks/useEntitySet.js', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useEntitySet: () =>
    resourceOf({
      value: {
        seqno: 1n,
        keys: ['forge/execution/1'],
        rows: new Map<string, object>(
          (
            [
              [
                'forge/execution/1',
                {
                  peerId: '12D3KooWExec',
                  executionState: 2,
                  timestamp: new Date('2026-04-17T12:11:00Z'),
                  result: { success: true },
                  logEntries: [{ level: 'info', message: 'checked artifact' }],
                },
              ],
            ] as [string, object][]
          ).map(([key, value]) => [key, { value }]),
        ),
        complete: true,
      },
      loading: false,
      error: null,
      retry: () => {},
    }),
}))

describe('ForgePassViewer', () => {
  it('says how the pass ended and opens on its executions', async () => {
    const user = userEvent.setup()
    render(
      <ForgePassViewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: {
              objectKey: 'forge/pass/main',
              objectType: 'forge/pass',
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

    // The bar names the attempt and its outcome, and the notice says why.
    const header = screen.getByRole('banner')
    expect(within(header).getByRole('heading', { name: 'Pass 4' })).toBeTruthy()
    expect(within(header).getByText('Failed')).toBeTruthy()
    expect(screen.getByRole('alert').textContent).toBe(
      'This pass failed: validation mismatch',
    )

    // The executions show first, with where each ran and the log tail.
    expect(screen.getByText('Run on 12D3KooWExec')).toBeTruthy()
    expect(screen.getByRole('log').textContent).toContain('checked artifact')

    // The values view lists what the pass read and wrote.
    const views = within(header).getByRole('group', { name: 'View' })
    await user.click(within(views).getByRole('button', { name: 'Values' }))
    expect(screen.getByText('source')).toBeTruthy()
    expect(screen.getByText('artifact')).toBeTruthy()
  })
})
