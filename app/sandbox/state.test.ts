import { describe, expect, it } from 'vitest'

import {
  checkSandboxViewerInvariants,
  createInitialSandboxViewerState,
  sandboxViewerReducer,
  shownActions,
} from './state.js'

describe('sandboxViewerReducer', () => {
  it('matches SandboxViewerScreen.tla lifecycle from dormant through running, takeover, snapshot, stop, and restore', () => {
    let state = createInitialSandboxViewerState()
    expect(Array.from(shownActions(state))).toEqual(['boot'])
    expect(checkSandboxViewerInvariants(state)).toEqual([])

    // Boot waiting on capacity, then cancel back to dormant.
    state = sandboxViewerReducer(state, {
      type: 'click_boot',
      waitForDevice: true,
    })
    expect(state.phase).toBe('waiting_device')
    expect(Array.from(shownActions(state))).toEqual(['cancel'])
    expect(checkSandboxViewerInvariants(state)).toEqual([])

    state = sandboxViewerReducer(state, { type: 'click_cancel' })
    expect(state.phase).toBe('dormant')

    // Boot directly -> booting -> running_watch -> running_control -> release.
    state = sandboxViewerReducer(state, { type: 'click_boot' })
    expect(state.phase).toBe('booting')
    expect(Array.from(shownActions(state))).toEqual(['stop'])
    expect(checkSandboxViewerInvariants(state)).toEqual([])

    state = sandboxViewerReducer(state, { type: 'guest_ready' })
    expect(state.phase).toBe('running_watch')
    expect(state.humanInput).toBe(false)
    expect(Array.from(shownActions(state))).toEqual([
      'take_control',
      'snapshot',
      'stop',
    ])

    state = sandboxViewerReducer(state, { type: 'click_take_control' })
    expect(state.phase).toBe('running_control')
    expect(state.humanInput).toBe(true)
    expect(Array.from(shownActions(state))).toEqual([
      'release_control',
      'snapshot',
      'stop',
    ])
    expect(checkSandboxViewerInvariants(state)).toEqual([])

    // Snapshot releases human input immediately and yields a checkpoint.
    state = sandboxViewerReducer(state, { type: 'click_snapshot' })
    expect(state.phase).toBe('snapshotting')
    expect(state.humanInput).toBe(false)
    expect(Array.from(shownActions(state))).toEqual(['stop'])
    expect(checkSandboxViewerInvariants(state)).toEqual([])

    state = sandboxViewerReducer(state, {
      type: 'snapshot_done',
      checkpointKey: 'sandbox-checkpoint/cp-1',
    })
    expect(state.phase).toBe('running_watch')
    expect(state.hasCheckpoint).toBe(true)
    expect(state.activeCheckpointKey).toBe('sandbox-checkpoint/cp-1')

    // Stop to dormant -> Restore button now appears alongside Boot.
    state = sandboxViewerReducer(state, { type: 'click_stop' })
    expect(state.phase).toBe('dormant')
    expect(Array.from(shownActions(state))).toEqual(['boot', 'restore'])

    // Restore with ABI mismatch -> prompt with cold_boot_disk and cancel.
    state = sandboxViewerReducer(state, {
      type: 'click_restore',
      checkpointKey: 'sandbox-checkpoint/cp-1',
      abiMismatch: true,
    })
    expect(state.phase).toBe('abi_mismatch')
    expect(Array.from(shownActions(state))).toEqual([
      'cold_boot_disk',
      'cancel',
    ])
    expect(checkSandboxViewerInvariants(state)).toEqual([])

    // Opt in to disk-only cold boot.
    state = sandboxViewerReducer(state, { type: 'click_cold_boot_disk' })
    expect(state.phase).toBe('booting')
    expect(checkSandboxViewerInvariants(state)).toEqual([])
  })

  it('releases human input and retains crash artifacts on guest crash', () => {
    let state = createInitialSandboxViewerState({
      phase: 'running_control',
      hasCheckpoint: true,
    })
    expect(state.humanInput).toBe(true)

    state = sandboxViewerReducer(state, {
      type: 'guest_crash',
      errorMessage: 'kernel panic: VFS unable to mount root',
    })
    expect(state.phase).toBe('failed')
    expect(state.humanInput).toBe(false)
    expect(state.hasCrashArtifacts).toBe(true)
    expect(Array.from(shownActions(state))).toEqual(['boot', 'restore'])
    expect(checkSandboxViewerInvariants(state)).toEqual([])
  })

  it('handles external writer changedElsewhere and object_deleted cleanly', () => {
    let state = createInitialSandboxViewerState({
      phase: 'running_watch',
      lastRevision: 3n,
    })

    state = sandboxViewerReducer(state, {
      type: 'world_sync',
      revision: 4n,
      externalWriter: true,
      payload: {
        phase: 'dormant',
        hasDisplay: true,
        hasCheckpoint: true,
        hasCrashArtifacts: false,
        activeCheckpointKey: 'sandbox-checkpoint/cp-ext',
        checkpointKeys: ['sandbox-checkpoint/cp-ext'],
        errorMessage: '',
        backendId: 'kvm-qemu',
        deviceKey: 'devices/thumper',
      },
    })
    expect(state.changedElsewhere).toBe(true)
    expect(state.phase).toBe('dormant')

    state = sandboxViewerReducer(state, { type: 'dismiss_changed_elsewhere' })
    expect(state.changedElsewhere).toBe(false)

    state = sandboxViewerReducer(state, { type: 'object_deleted' })
    expect(state.deleted).toBe(true)
    expect(state.humanInput).toBe(false)
    expect(Array.from(shownActions(state))).toEqual([])
  })

  it('offers no Screen view or Take control without a display', () => {
    let state = createInitialSandboxViewerState({
      phase: 'running_watch',
      hasDisplay: false,
    })
    expect(state.activeTab).toBe('terminal')
    expect(Array.from(shownActions(state))).toEqual(['snapshot', 'stop'])
    expect(checkSandboxViewerInvariants(state)).toEqual([])

    state = sandboxViewerReducer(state, { type: 'select_tab', tab: 'screen' })
    expect(state.activeTab).toBe('terminal')
    state = sandboxViewerReducer(state, { type: 'click_take_control' })
    expect(state.humanInput).toBe(false)
    expect(checkSandboxViewerInvariants(state)).toEqual([])
  })

  it('keeps human control when an external observation keeps the sandbox running with a display', () => {
    let state = createInitialSandboxViewerState({
      phase: 'running_control',
      lastRevision: 2n,
    })
    state = sandboxViewerReducer(state, {
      type: 'world_sync',
      revision: 3n,
      externalWriter: true,
      payload: {
        phase: 'running_watch',
        hasDisplay: true,
        hasCheckpoint: true,
        hasCrashArtifacts: false,
        activeCheckpointKey: 'sandbox-checkpoint/cp-1',
        checkpointKeys: ['sandbox-checkpoint/cp-1'],
        errorMessage: '',
        backendId: 'kvm-qemu',
        deviceKey: 'devices/forge',
      },
    })
    expect(state.phase).toBe('running_control')
    expect(state.humanInput).toBe(true)
    expect(checkSandboxViewerInvariants(state)).toEqual([])
  })

  it('ends control when a sync drops the display', () => {
    let state = createInitialSandboxViewerState({ phase: 'running_control' })
    expect(state.humanInput).toBe(true)
    state = sandboxViewerReducer(state, {
      type: 'world_sync',
      revision: 2n,
      payload: {
        phase: 'running_watch',
        hasDisplay: false,
        hasCheckpoint: false,
        hasCrashArtifacts: false,
        activeCheckpointKey: '',
        checkpointKeys: [],
        errorMessage: '',
        backendId: 's4fs-ns',
        deviceKey: '',
      },
    })
    expect(state.phase).toBe('running_watch')
    expect(state.humanInput).toBe(false)
    expect(state.activeTab).toBe('terminal')
    expect(checkSandboxViewerInvariants(state)).toEqual([])
  })

  it('restores the checkpoint named, and only a listed one', () => {
    const keys = ['sandbox-checkpoint/cp-1', 'sandbox-checkpoint/cp-2']
    let state = createInitialSandboxViewerState({
      phase: 'dormant',
      checkpointKeys: keys,
    })
    expect(state.activeCheckpointKey).toBe(keys[1])

    const refused = sandboxViewerReducer(state, {
      type: 'click_restore',
      checkpointKey: 'sandbox-checkpoint/elsewhere',
    })
    expect(refused).toBe(state)

    state = sandboxViewerReducer(state, {
      type: 'click_restore',
      checkpointKey: keys[0],
    })
    expect(state.phase).toBe('booting')
    expect(state.activeCheckpointKey).toBe(keys[0])
    expect(checkSandboxViewerInvariants(state)).toEqual([])
  })
})
