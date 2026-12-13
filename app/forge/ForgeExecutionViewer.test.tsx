import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, within } from '@testing-library/react'

import { ForgeExecutionViewer } from './ForgeExecutionViewer.js'

vi.mock('@s4wave/web/forge/useForgeBlockData.js', () => ({
  useForgeBlock: () => ({
    value: {
      peerId: '12D3KooWExec',
      executionState: 2,
      timestamp: new Date('2026-04-17T12:00:00Z'),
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
      logEntries: [
        {
          level: 'info',
          message: 'started noop execution',
        },
      ],
    },
    loading: false,
    error: null,
    retry: () => {},
  }),
}))

describe('ForgeExecutionViewer', () => {
  afterEach(() => {
    vi.useRealTimers()
  })

  it('opens on the log, then the inputs and outputs', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-04-17T12:01:05Z'))

    render(
      <ForgeExecutionViewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: {
              objectKey: 'forge/execution/main',
              objectType: 'forge/execution',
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

    // The bar says where and when the execution runs.
    const header = screen.getByRole('banner')
    expect(within(header).getByText('Running')).toBeTruthy()
    expect(header.textContent).toContain('Run on 12D3KooWExec, started 1m ago')

    // The log is the first view.
    expect(screen.getByRole('log').textContent).toContain(
      'started noop execution',
    )

    // The inputs and outputs are their own views.
    const views = within(header).getByRole('group', { name: 'View' })
    fireEvent.click(within(views).getByRole('button', { name: 'Inputs' }))
    expect(screen.getByText('source')).toBeTruthy()
    fireEvent.click(within(views).getByRole('button', { name: 'Outputs' }))
    expect(screen.getByText('artifact')).toBeTruthy()
  })
})
