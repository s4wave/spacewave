import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import type { Space } from '@s4wave/sdk/space/space.js'
import {
  State,
  Task,
} from '@go/github.com/s4wave/spacewave/forge/task/task.pb.js'

const mocks = vi.hoisted(() => ({
  context: null as unknown,
}))
vi.mock('@s4wave/web/contexts/space-container-context.js', () => ({
  SpaceContainerContext: { useContextSafe: () => mocks.context },
}))
vi.mock('./SpacePluginObjects.js', () => ({
  SpacePluginObjects: () => null,
}))

import { SpacePluginBuild } from './SpacePluginBuild.js'

afterEach(cleanup)

it('reports the installation of a successful build and releases observation', async () => {
  let complete: (() => void) | undefined
  let current: Task = { taskState: State.TaskState_RUNNING }
  const releaseObject = vi.fn()
  const releaseCursor = vi.fn()
  const buildSpacePlugin = vi
    .fn()
    .mockResolvedValue({ jobKey: 'builds/one', taskKey: 'builds/one/build' })
  const navigateToObjects = vi.fn()
  mocks.context = {
    navigateToObjects,
    spaceWorldResource: {
      value: {
        listObjectsWithType: async (typeID: string) =>
          ({
            'unixfs/fs-node': [
              'glados/code-go/module/github.com/fatih/color@v1.19.0/h1:abc',
              'git-lfs/company',
              'llm-attachment/1234',
              'projects/colors',
            ],
            'spacewave/device': ['devices/local'],
          })[typeID] ?? [],
        getObject: async () => ({
          [Symbol.dispose]: releaseObject,
          getRootRef: async () => ({ rev: 1n, rootRef: {} }),
          accessWorldState: async () => ({
            [Symbol.dispose]: releaseCursor,
            unmarshal: async () => ({
              found: true,
              data: Task.toBinary(current),
            }),
          }),
          waitRev: (
            _revision: bigint,
            _ignoreMissing: boolean,
            signal: AbortSignal,
          ) =>
            new Promise<void>((resolve, reject) => {
              complete = resolve
              signal.addEventListener(
                'abort',
                () =>
                  reject(
                    signal.reason instanceof Error
                      ? signal.reason
                      : new Error('aborted'),
                  ),
                {
                  once: true,
                },
              )
            }),
        }),
      },
      loading: false,
      error: null,
    },
  }
  const space = { buildSpacePlugin } as unknown as Space
  const rendered = render(<SpacePluginBuild space={space} />)
  fireEvent.click(screen.getByText('Build a TypeScript plugin'))
  expect(
    await screen.findByRole('combobox', { name: 'Build device' }),
  ).toBeDefined()
  expect(
    screen.getByRole('button', { name: 'Build' }).hasAttribute('disabled'),
  ).toBe(true)
  fireEvent.click(screen.getByRole('combobox', { name: 'Source folder' }))
  expect(
    await screen.findByRole('option', { name: 'projects/colors' }),
  ).toBeDefined()
  expect(
    screen.queryByRole('option', {
      name: 'glados/code-go/module/github.com/fatih/color@v1.19.0/h1:abc',
    }),
  ).toBeNull()
  expect(screen.queryByRole('option', { name: 'git-lfs/company' })).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: 'Show 3 system folders' }))
  expect(
    await screen.findByRole('option', { name: 'git-lfs/company' }),
  ).toBeDefined()
  fireEvent.change(screen.getByLabelText('Filter source folders'), {
    target: { value: 'projects' },
  })
  expect(screen.queryByRole('option', { name: 'git-lfs/company' })).toBeNull()
  fireEvent.click(screen.getByRole('option', { name: 'projects/colors' }))
  fireEvent.click(screen.getByRole('button', { name: 'Edit source' }))
  expect(navigateToObjects).toHaveBeenCalledWith(['projects/colors'])
  fireEvent.click(screen.getByRole('combobox', { name: 'Build device' }))
  fireEvent.click(await screen.findByRole('option', { name: 'devices/local' }))
  fireEvent.change(screen.getByLabelText('Plugin manifest ID'), {
    target: { value: 'space-colors' },
  })
  fireEvent.click(screen.getByRole('button', { name: 'Build' }))
  await waitFor(() =>
    expect(buildSpacePlugin).toHaveBeenCalledWith({
      sourceKey: 'projects/colors',
      deviceKey: 'devices/local',
      manifestId: 'space-colors',
      platformId: 'js',
      milliCpu: 1000n,
      memoryBytes: 2n << 30n,
    }),
  )
  await waitFor(() =>
    expect(navigateToObjects).toHaveBeenCalledWith(['builds/one']),
  )
  await waitFor(() => expect(complete).toBeDefined())
  expect(screen.queryByText(/Plugin installed/)).toBeNull()

  await act(async () => {
    current = {
      taskState: State.TaskState_COMPLETE,
      result: { success: true },
    }
    complete?.()
  })
  expect(
    await screen.findByText(
      'space-colors installed. Its status appears in the installed list.',
    ),
  ).toBeDefined()
  rendered.unmount()
  expect(releaseObject).toHaveBeenCalledOnce()
  expect(releaseCursor).toHaveBeenCalledTimes(2)
})
