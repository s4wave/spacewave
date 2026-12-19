import { describe, expect, it, vi } from 'vitest'

import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

import { AddDeviceWizardTypeID } from '../../device/add-device-wizard.js'

// commits contains the pinned and fetched commits each fake worktree handle
// returns for the object key its ref identifies.
const commits: Record<string, { pinned: string; fetched: string }> = {
  'plugin-repos/s4wave/spreadsheet/worktree': { pinned: 'aaa', fetched: 'bbb' },
}

vi.mock('@s4wave/sdk/git/worktree.js', () => ({
  GitWorktreeHandle: class {
    constructor(private readonly ref: { key: string }) {}
    getWorktreeInfo() {
      return Promise.resolve({ headCommitHash: commits[this.ref.key].pinned })
    }
    getRepoHandle() {
      const fetched = commits[this.ref.key].fetched
      return Promise.resolve({
        resolveRef: (refName: string) =>
          Promise.resolve({
            commitHash: refName === 'refs/remotes/origin/HEAD' ? fetched : '',
          }),
        [Symbol.dispose]: () => {},
      })
    }
    [Symbol.dispose]() {}
  },
}))

vi.mock('../../space/space-plugin-devices.js', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  readBuildDeviceChoice: (_world: unknown, key: string) =>
    Promise.resolve({
      key,
      label: key === 'devices/laptop' ? 'Laptop' : 'Phone',
      buildCapable: key === 'devices/laptop',
    }),
}))

import { readPluginRepositories } from './plugin-repositories.js'

describe('readPluginRepositories', () => {
  it('reads build-capable Devices first and plugin repositories only', async () => {
    const world = {
      listObjectsWithType: (typeId: string) =>
        Promise.resolve(
          {
            'git/worktree': [
              'notes/worktree',
              'plugin-repos/s4wave/spreadsheet/worktree',
            ],
            [DeviceTypeID]: ['devices/phone', 'devices/laptop'],
            [AddDeviceWizardTypeID]: ['wizard/add-device-1'],
          }[typeId] ?? [],
        ),
      accessTypedObject: (key: string) => Promise.resolve({ resourceId: key }),
      getResourceRef: () => ({ createRef: (key: string) => ({ key }) }),
    } as unknown as IWorldState

    expect(await readPluginRepositories(world)).toEqual({
      devices: [
        { key: 'devices/laptop', label: 'Laptop', buildCapable: true },
        { key: 'devices/phone', label: 'Phone', buildCapable: false },
      ],
      addDeviceWizards: ['wizard/add-device-1'],
      repositories: [
        {
          name: 's4wave/spreadsheet',
          pinnedCommit: 'aaa',
          fetchedCommit: 'bbb',
        },
      ],
    })
  })
})
