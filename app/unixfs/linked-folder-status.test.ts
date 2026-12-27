import { describe, expect, it } from 'vitest'

import { DeviceCapabilityState } from '@s4wave/sdk/device/device.pb.js'

import {
  formatBytes,
  linkedFolderNotice,
  parseControlLabel,
  parseLinkedNode,
  pathShowsLink,
  type LinkedFolderObservation,
} from './linked-folder-status.js'

// observe builds what one session observes of a linked folder.
function observe(
  over: Partial<LinkedFolderObservation> = {},
): LinkedFolderObservation {
  return {
    linker: true,
    online: true,
    node: { kind: 'watching', changing: 0 },
    hold: 'none',
    deviceName: 'Studio Mac',
    cloud: false,
    ...over,
  }
}

describe('parseLinkedNode', () => {
  it('reads the indexing counts the node publishes', () => {
    expect(
      parseLinkedNode(
        DeviceCapabilityState.ACTIVE,
        'indexing; 1204 files, 52428800 bytes',
      ),
    ).toEqual({ kind: 'indexing', files: 1204, bytes: 52428800 })
  })

  it('treats a starting node as indexing without counts', () => {
    expect(parseLinkedNode(DeviceCapabilityState.AVAILABLE, '')).toEqual({
      kind: 'indexing',
      files: null,
      bytes: null,
    })
    expect(parseLinkedNode(undefined, undefined)).toEqual({
      kind: 'indexing',
      files: null,
      bytes: null,
    })
  })

  it('reads watching and the files changing', () => {
    expect(parseLinkedNode(DeviceCapabilityState.ACTIVE, 'watching')).toEqual({
      kind: 'watching',
      changing: 0,
    })
    expect(
      parseLinkedNode(
        DeviceCapabilityState.ACTIVE,
        'watching; 3 files changing, linking once quiet',
      ),
    ).toEqual({ kind: 'watching', changing: 3 })
    expect(
      parseLinkedNode(
        DeviceCapabilityState.ACTIVE,
        'watching; 1 file changing',
      ),
    ).toEqual({ kind: 'watching', changing: 1 })
  })

  it('reads a rejected folder root', () => {
    expect(
      parseLinkedNode(DeviceCapabilityState.REJECTED, 'folder root changed'),
    ).toEqual({ kind: 'rejected' })
  })
})

describe('linkedFolderNotice on the linking Device', () => {
  it('shows indexing progress with file and byte counts', () => {
    const n = linkedFolderNotice(
      observe({ node: { kind: 'indexing', files: 1204, bytes: 52_400_000 } }),
    )
    expect(n).toMatchObject({
      state: 'linker-indexing',
      text: 'Indexing the folder',
      detail: '1,204 files · 52.4 MB',
      role: 'status',
    })
    expect(n?.reset).toBeFalsy()
  })

  it('shows indexing before the first batch without counts', () => {
    const n = linkedFolderNotice(
      observe({ node: { kind: 'indexing', files: null, bytes: null } }),
    )
    expect(n?.state).toBe('linker-indexing')
    expect(n?.detail).toBeUndefined()
  })

  it('shows a watched folder as linked', () => {
    expect(linkedFolderNotice(observe())).toMatchObject({
      state: 'linker-watching',
      text: 'Linked',
      detail: undefined,
    })
    expect(
      linkedFolderNotice(observe({ node: { kind: 'watching', changing: 2 } }))
        ?.detail,
    ).toBe('2 files changing. Spacewave links them once they settle.')
  })

  it('offers Reset when the folder root changed', () => {
    expect(
      linkedFolderNotice(observe({ node: { kind: 'rejected' } })),
    ).toMatchObject({
      state: 'linker-rejected',
      text: 'The folder is on another disk now',
      role: 'alert',
      reset: true,
    })
  })

  it('says indexing resumes while the Device sleeps', () => {
    expect(
      linkedFolderNotice(
        observe({ online: false, node: { kind: 'rejected' }, hold: 'storage' }),
      ),
    ).toMatchObject({
      state: 'linker-asleep',
      text: 'This Device continues indexing when it wakes',
    })
  })

  it('names a full Spacewave Cloud before indexing', () => {
    const n = linkedFolderNotice(
      observe({
        hold: 'storage',
        node: { kind: 'indexing', files: 1, bytes: 1 },
      }),
    )
    expect(n).toMatchObject({
      state: 'linker-held',
      text: 'Spacewave Cloud storage full',
      role: 'alert',
    })
    expect(n?.text).not.toBe('Storage full')
  })

  it('names a reached spending limit', () => {
    expect(linkedFolderNotice(observe({ hold: 'spending' }))).toMatchObject({
      state: 'linker-held',
      text: 'Spacewave Cloud spending limit reached',
    })
  })

  it('puts Reset ahead of the upload hold', () => {
    expect(
      linkedFolderNotice(
        observe({ node: { kind: 'rejected' }, hold: 'spending' }),
      )?.state,
    ).toBe('linker-rejected')
  })
})

describe('linkedFolderNotice for a member', () => {
  const member = (over: Partial<LinkedFolderObservation> = {}) =>
    linkedFolderNotice(observe({ linker: false, ...over }))

  it('shows nothing while the linking Device serves the folder', () => {
    expect(member()).toBeNull()
  })

  it('says a newer version is on its way while files change', () => {
    const n = member({ node: { kind: 'watching', changing: 1 } })
    expect(n).toMatchObject({
      state: 'member-newer',
      text: 'A newer version is on its way',
      detail: '1 file changing on Studio Mac',
    })
    expect(n?.reset).toBeFalsy()
  })

  it('says the owner is indexing while the full sync runs', () => {
    expect(
      member({ node: { kind: 'indexing', files: 10, bytes: 2048 } }),
    ).toMatchObject({
      state: 'member-indexing',
      text: "The owner's Device is indexing the folder",
      detail: '10 files · 2.0 KB',
    })
  })

  it('names the holders when no holder can serve the folder', () => {
    const n = member({ online: false })
    expect(n).toMatchObject({
      state: 'member-unavailable',
      text: 'Unavailable: no holder can serve it now',
      role: 'alert',
      holders: ['Studio Mac'],
    })
    expect(n?.detail).toContain('once Studio Mac wakes')
    expect(member({ node: { kind: 'rejected' } })?.detail).toContain(
      'once the owner resets the folder',
    )
  })

  it('names Spacewave Cloud among the holders serving an asleep Device', () => {
    expect(member({ online: false, cloud: true })).toMatchObject({
      state: 'member-available',
      text: 'Available from its holders',
      holders: ['Studio Mac', 'Spacewave Cloud'],
    })
  })

  it('never shows the hold or Reset to a member', () => {
    for (const node of [
      { kind: 'rejected' as const },
      { kind: 'indexing' as const, files: 1, bytes: 1 },
      { kind: 'watching' as const, changing: 4 },
    ]) {
      for (const online of [true, false]) {
        const n = member({ node, online, hold: 'storage' })
        expect(n?.reset).toBeFalsy()
        expect(n?.text ?? '').not.toContain('Spacewave Cloud storage full')
      }
    }
  })
})

describe('linked-folder helpers', () => {
  it('formats bytes in decimal units', () => {
    expect(formatBytes(0)).toBe('0 B')
    expect(formatBytes(999)).toBe('999 B')
    expect(formatBytes(1_500)).toBe('1.5 KB')
    expect(formatBytes(250_000_000)).toBe('250 MB')
    expect(formatBytes(3_200_000_000_000)).toBe('3.2 TB')
  })

  it('reads the quoted node ID of a controls edge', () => {
    expect(parseControlLabel('"linked-folder"')).toBe('linked-folder')
    expect(parseControlLabel('node-1')).toBe('node-1')
    expect(parseControlLabel('"broken')).toBe('')
    expect(parseControlLabel(undefined)).toBe('')
  })

  it('shows the notice on the linked path, inside it and its parents', () => {
    expect(pathShowsLink('/', 'photos')).toBe(true)
    expect(pathShowsLink('/photos', 'photos')).toBe(true)
    expect(pathShowsLink('/photos/2026', 'photos')).toBe(true)
    expect(pathShowsLink('/docs', 'photos')).toBe(false)
    expect(pathShowsLink('/photosets', 'photos')).toBe(false)
    expect(pathShowsLink('/media', 'media/photos')).toBe(true)
    expect(pathShowsLink('/anything', '')).toBe(true)
  })
})
