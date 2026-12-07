import { describe, expect, test } from 'bun:test'

import { type CacheEntry, cacheFamily, selectStale } from './ci-prune-caches.js'

// entry builds a cache entry created and last accessed at the given hours.
function entry(
  id: number,
  key: string,
  created: number,
  accessed: number,
  ref = 'refs/heads/master',
): CacheEntry {
  return {
    id,
    ref,
    key,
    createdAt: new Date(created * 3600_000),
    lastAccessedAt: new Date(accessed * 3600_000),
    sizeInBytes: 1,
  }
}

describe('ci-prune-caches', () => {
  test('groups keys by their per-run suffix', () => {
    expect(cacheFamily('Linux-X64-nightly-electron-gocache-47682047584')).toBe(
      'Linux-X64-nightly-electron-gocache',
    )
    expect(
      cacheFamily(
        'Linux-X64-e2e-wasm-manifests-drive-b48c1ceda9663f538d9462bfff00c396c19d3b4d',
      ),
    ).toBe('Linux-X64-e2e-wasm-manifests-drive')
    expect(cacheFamily('Linux-X64-playwright-go-driver-v0.6401.0')).toBe(
      'Linux-X64-playwright-go-driver-v0.6401.0',
    )
    expect(cacheFamily('TrustedSigning-0.5.8')).toBe('TrustedSigning-0.5.8')
  })

  test('keeps every entry a job may still restore', () => {
    const entries = [
      // The newest entry of its family.
      entry(1, 'Linux-gocache-200', 10, 10),
      // Restored after the newer entry was saved: a second live variant.
      entry(2, 'Linux-gocache-100', 5, 11),
      // Superseded, but the newer entry is still inside its grace period.
      entry(3, 'Linux-tools-aaaaaaa', 12, 12),
      entry(4, 'Linux-tools-bbbbbbb', 6, 6),
      // A pinned key with no per-run suffix.
      entry(5, 'Linux-playwright-v1.2', 1, 1),
      // The same family on another ref, unused since master's newer entry.
      entry(6, 'Linux-gocache-50', 2, 2, 'refs/heads/dev-stack'),
    ]
    const stale = selectStale(entries, () => true, new Date(12.5 * 3600_000))
    expect(stale.map((e) => e.id)).toEqual([])
  })

  test('drops superseded entries and entries of dead refs', () => {
    const entries = [
      entry(1, 'Linux-gocache-300', 10, 10),
      entry(2, 'Linux-gocache-200', 5, 9),
      entry(3, 'Linux-gocache-100', 1, 1),
      entry(4, 'Linux-gocache-400', 11, 11, 'refs/pull/7/merge'),
    ]
    const stale = selectStale(
      entries,
      (ref) => ref === 'refs/heads/master',
      new Date(11 * 3600_000),
    )
    expect(stale.map((e) => e.id).sort()).toEqual([2, 3, 4])
  })
})
