import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { resourceOf } from '@aptre/bldr-sdk/hooks/index.js'

import { ForgeViewerShell } from './ForgeViewerShell.js'
import { forgeBlockStatus } from './forge-block-status.js'

// retry stands in for a resource's Retry.
const retry = () => {}

// block is a block resource in one read state.
function block(
  value: unknown,
  loading: boolean,
  error: Error | null = null,
): Resource<unknown> {
  return resourceOf({ value, loading, error, retry })
}

describe('forgeBlockStatus', () => {
  it.each([
    [
      'loading with no value',
      block(null, true),
      { state: 'waiting', what: 'the task' },
    ],
    ['loading with a value', block({ name: 't' }, true), null],
    [
      'failed',
      block(null, false, new Error('stream reset')),
      {
        state: 'failed',
        message: 'Could not read the task: stream reset',
        retry,
      },
    ],
    [
      'no block',
      block(null, false),
      { state: 'empty', message: 'No data is stored for the task yet.' },
    ],
    ['a value', block({ name: 't' }, false), null],
  ])('maps %s', (_, resource, want) => {
    expect(forgeBlockStatus('the task', resource)).toEqual(want)
  })
})

describe('ForgeViewerShell', () => {
  afterEach(cleanup)

  it('joins every action into the one bar and switches views there', async () => {
    // Count presses on each kind of action.
    const user = userEvent.setup()
    const createJob = vi.fn()
    const startWorker = vi.fn()

    // A dashboard with two views, a bar action and an object action.
    render(
      <ForgeViewerShell
        icon={<span aria-hidden="true">F</span>}
        title="Forge Dashboard"
        stateKey="forge/dashboard"
        tabs={[
          {
            id: 'activity',
            label: 'Activity',
            content: <div>Activity content</div>,
          },
          {
            id: 'work',
            label: 'Linked work',
            content: <div>Linked work content</div>,
          },
        ]}
        headerActions={[{ id: 'job', label: 'Create Job', onClick: createJob }]}
        actions={[{ label: 'Start Worker', onClick: startWorker }]}
      />,
    )

    // Both actions sit in the bar; there is no second action bar.
    const header = screen.getByRole('banner')
    expect(
      screen.getByRole('heading', { level: 2, name: 'Forge Dashboard' }),
    ).toBeTruthy()
    expect(header.textContent).toContain('Create Job')
    expect(header.textContent).toContain('Start Worker')
    expect(screen.queryByTestId('forge-viewer-action-bar')).toBeNull()

    // The first view shows, and the bar's View choice switches it.
    expect(screen.getByText('Activity content')).toBeTruthy()
    const views = within(header).getByRole('group', { name: 'View' })
    await user.click(within(views).getByRole('button', { name: 'Linked work' }))
    expect(screen.getByText('Linked work content')).toBeTruthy()
    expect(screen.queryByText('Activity content')).toBeNull()

    // Each press reaches its own handler once.
    await user.click(within(header).getByRole('button', { name: 'Create Job' }))
    await user.click(
      within(header).getByRole('button', { name: 'Start Worker' }),
    )
    expect(createJob).toHaveBeenCalledTimes(1)
    expect(startWorker).toHaveBeenCalledTimes(1)
  })

  it('hides Details, the tabs and the actions while a status shows', () => {
    // A failed block takes the body. Only the bar's title stays.
    render(
      <ForgeViewerShell
        icon={<span aria-hidden="true">F</span>}
        title="Task"
        stateKey="forge/task"
        details={{ label: 'Task', facts: <div>Task facts</div> }}
        status={{
          state: 'failed',
          message: 'Could not read the task: gone',
          retry,
        }}
        tabs={[
          {
            id: 'overview',
            label: 'Overview',
            content: <div>Overview content</div>,
          },
        ]}
        actions={[{ label: 'Start Worker', onClick: retry }]}
      />,
    )

    // The status shows in place of everything the block would fill.
    expect(screen.getByText('Could not read the task: gone')).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Details' })).toBeNull()
    expect(screen.queryByRole('group', { name: 'View' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Start Worker' })).toBeNull()
    expect(screen.queryByText('Overview content')).toBeNull()
  })
})
