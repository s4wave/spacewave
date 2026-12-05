import { describe, expect, it } from 'vitest'

import {
  PINNED_BOOT_SNAPSHOT_SCHEMA_VERSION,
  WarmBootMachine,
  buildPinnedBootSnapshotCachePath,
  isValidPinnedBootSnapshot,
  pluginRootsMatch,
  type PinnedBootSnapshot,
} from './warm-boot.js'

const sampleSnapshot: PinnedBootSnapshot = {
  schemaVersion: PINNED_BOOT_SNAPSHOT_SCHEMA_VERSION,
  generationId: 'gen-a',
  pluginRoots: {
    'spacewave-core': 'root-core-1',
    'spacewave-app': 'root-app-1',
  },
  pinnedImportMap: {
    '@s4wave/web': '/b/pa/spacewave-web/manifest/root-web-1/web-pkgs/@s4wave/web/',
  },
}

describe('WarmBootMachine', () => {
  it('enters WarmOptimisticShell on matching generation snapshot and attaches on root match', () => {
    const machine = new WarmBootMachine()
    expect(machine.navigate('gen-a', sampleSnapshot)).toBe('WarmOptimisticShell')
    expect(machine.streamsAttached).toBe(false)

    machine.startReconciling()
    expect(machine.phase).toBe('ReconcilingRoots')

    const res = machine.reconcile({
      'spacewave-core': 'root-core-1',
      'spacewave-app': 'root-app-1',
    })
    expect(res).toEqual({ outcome: 'matched' })
    expect(machine.phase).toBe('WarmAttached')
    expect(machine.streamsAttached).toBe(true)
  })

  it('refuses to attach streams on root mismatch and emits updated snapshot for clean reload', () => {
    const machine = new WarmBootMachine()
    expect(machine.navigate('gen-a', sampleSnapshot)).toBe('WarmOptimisticShell')

    machine.startReconciling()
    const res = machine.reconcile({
      'spacewave-core': 'root-core-2',
      'spacewave-app': 'root-app-1',
    })
    expect(res.outcome).toBe('mismatch')
    expect(machine.phase).toBe('GenerationMismatch')
    expect(machine.streamsAttached).toBe(false)
    if (res.outcome === 'mismatch') {
      expect(res.nextSnapshot.pluginRoots['spacewave-core']).toBe('root-core-2')
      expect(res.nextSnapshot.generationId).toBe('gen-a')
    }
  })

  it('falls back to ColdBoot when snapshot generation differs from promoted generation', () => {
    const machine = new WarmBootMachine()
    expect(machine.navigate('gen-b', sampleSnapshot)).toBe('ColdBoot')
    expect(machine.uiRoots).toBeNull()

    const persisted = machine.completeColdBoot(
      'gen-b',
      { 'spacewave-core': 'root-core-2' },
      { '@s4wave/web': '/b/pa/spacewave-web/manifest/root-web-2/web-pkgs/@s4wave/web/' },
    )
    expect(machine.phase).toBe('WarmAttached')
    expect(machine.streamsAttached).toBe(true)
    expect(persisted.generationId).toBe('gen-b')
  })

  it('validates snapshot structure and cache path', () => {
    expect(isValidPinnedBootSnapshot(sampleSnapshot)).toBe(true)
    expect(isValidPinnedBootSnapshot({ ...sampleSnapshot, pluginRoots: {} })).toBe(false)
    expect(isValidPinnedBootSnapshot(null)).toBe(false)
    expect(pluginRootsMatch({ a: 'r1' }, { a: 'r1', b: 'r2' })).toBe(true)
    expect(pluginRootsMatch({ a: 'r1' }, { a: 'r2' })).toBe(false)
    expect(buildPinnedBootSnapshotCachePath('gen-a')).toBe(
      '/__bldr_pinned_boot_snapshot__/gen-a.json',
    )
  })
})
