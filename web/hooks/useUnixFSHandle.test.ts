import { renderHook, waitFor } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'

import {
  getMimeType,
  isAudioMimeType,
  isVideoMimeType,
  readUnixFSHandleStat,
  resolveUnixFSHandle,
  unixFSHandleTextContentMaxBytes,
  useUnixFSTextFile,
} from './useUnixFSHandle.js'
import type { FSHandle } from '@s4wave/sdk/unixfs/handle.js'
import type { RegisterCleanup } from '@aptre/bldr-sdk/hooks/useResource.js'

describe('UnixFS MIME helpers', () => {
  it.each([
    ['song.mp3', 'audio/mpeg'],
    ['song.m4a', 'audio/mp4'],
    ['song.wav', 'audio/wav'],
    ['song.ogg', 'audio/ogg'],
    ['song.opus', 'audio/ogg'],
    ['song.oga', 'audio/ogg'],
    ['song.flac', 'audio/flac'],
    ['audiobook.m4b', 'audio/mp4'],
    ['ringtone.m4r', 'audio/mp4'],
  ])('classifies %s as audio', (filename, expected) => {
    const mimeType = getMimeType(filename)

    expect(mimeType).toBe(expected)
    expect(isAudioMimeType(mimeType)).toBe(true)
  })

  it('keeps webm extension routing as video media', () => {
    const mimeType = getMimeType('demo.webm')

    expect(mimeType).toBe('video/webm')
    expect(isVideoMimeType(mimeType)).toBe(true)
  })

  it('classifies Org files as text/org', () => {
    expect(getMimeType('notes/today.org')).toBe('text/org')
  })
})

describe('resolveUnixFSHandle', () => {
  it.each(['', '/', '.'])(
    'reuses the root handle for root path %s',
    async (path) => {
      const root = {
        clone: vi.fn(),
        lookupPath: vi.fn(),
      }
      const cleaned: unknown[] = []
      const cleanup: RegisterCleanup = (handle) => {
        cleaned.push(handle)
        return handle
      }
      const signal = new AbortController().signal

      const result = await resolveUnixFSHandle(
        root as unknown as FSHandle,
        path,
        signal,
        cleanup,
      )

      expect(result).toBe(root)
      expect(cleaned).toHaveLength(0)
      expect(root.clone).not.toHaveBeenCalled()
      expect(root.lookupPath).not.toHaveBeenCalled()
    },
  )

  it('looks up and owns non-root handles', async () => {
    const child = { [Symbol.dispose]: vi.fn() }
    const root = {
      lookupPath: vi.fn().mockResolvedValue({ handle: child }),
    }
    const cleaned: unknown[] = []
    const cleanup: RegisterCleanup = (handle) => {
      cleaned.push(handle)
      return handle
    }
    const signal = new AbortController().signal

    const result = await resolveUnixFSHandle(
      root as unknown as FSHandle,
      'docs',
      signal,
      cleanup,
    )

    expect(result).toBe(child)
    expect(root.lookupPath).toHaveBeenCalledWith('docs', signal)
    expect(cleaned).toEqual([child])
  })
})

describe('readUnixFSHandleStat', () => {
  it.each(['', '/', '.'])(
    'uses cached metadata for root handle path %s',
    async (path) => {
      const root = {
        getPath: vi.fn(() => path),
        getInfo: vi.fn(() => ({ isDir: true })),
        getFileInfo: vi.fn(),
      }

      const stat = await readUnixFSHandleStat(
        root as unknown as FSHandle,
        new AbortController().signal,
      )

      expect(stat.info).toEqual({ isDir: true })
      expect(stat.fileKind).toBe('directory')
      expect(stat.mimeType).toBe('inode/directory')
      expect(root.getFileInfo).not.toHaveBeenCalled()
    },
  )

  // A root handle opened through a typed object carries no metadata, and its
  // root may be a file, as for a file stored as its own World object.
  it('fetches metadata for a root handle with none cached', async () => {
    const root = {
      getPath: vi.fn(() => '/'),
      getInfo: vi.fn(() => ({})),
      getFileInfo: vi.fn().mockResolvedValue({ mode: 0o644 }),
    }

    const stat = await readUnixFSHandleStat(
      root as unknown as FSHandle,
      new AbortController().signal,
    )

    expect(stat.info).toEqual({ mode: 0o644 })
    expect(stat.fileKind).toBe('file')
    expect(root.getFileInfo).toHaveBeenCalledOnce()
  })

  it('fetches fresh metadata for non-root handles', async () => {
    const file = {
      getPath: vi.fn(() => 'getting-started.md'),
      getInfo: vi.fn(() => ({ isDir: false })),
      getFileInfo: vi.fn().mockResolvedValue({
        name: 'getting-started.md',
        isDir: false,
      }),
    }
    const signal = new AbortController().signal

    const stat = await readUnixFSHandleStat(file as unknown as FSHandle, signal)

    expect(stat.info).toEqual({ name: 'getting-started.md', isDir: false })
    expect(stat.fileKind).toBe('file')
    expect(stat.mimeType).toBe('text/markdown')
    expect(file.getFileInfo).toHaveBeenCalledWith(signal)
  })
})

describe('useUnixFSTextFile', () => {
  // textRoot is a root handle over one file whose listing the test drives.
  function textRoot(data: Uint8Array) {
    const file = { data, version: new Uint8Array([1]) }
    let listing = [{ name: 'note.md' }]
    let wake = () => {}
    const released: string[] = []
    const reads = vi.fn(async () => ({ ...file, eof: true }))
    async function* watchReaddir(signal: AbortSignal) {
      signal.addEventListener('abort', () => wake())
      while (!signal.aborted) {
        const next = new Promise<void>((resolve) => {
          wake = resolve
        })
        yield listing
        await next
      }
    }
    const root = {
      lookupPath: async (path: string) => ({
        handle: {
          readAt: reads,
          watchReaddir,
          release: () => released.push(path),
        },
      }),
    }
    return {
      released,
      reads,
      // The resource keeps its identity across renders, as the real one does.
      resource: {
        value: root as unknown as FSHandle,
        loading: false as const,
        error: null,
        retry: vi.fn(),
      },
      change(next: typeof listing, text?: string) {
        if (text !== undefined) {
          file.data = new TextEncoder().encode(text)
          file.version = new Uint8Array([file.version[0] + 1])
        }
        listing = next
        wake()
      },
    }
  }

  it('reads again only when the entry changes, and releases every handle', async () => {
    // Read the file as it is at first.
    const source = textRoot(new TextEncoder().encode('one'))
    const { result, unmount } = renderHook(() =>
      useUnixFSTextFile(source.resource, 'docs/note.md'),
    )
    await waitFor(() => expect(result.current.value?.text).toBe('one'))

    // Follow a change to the file's own entry.
    const entry = { name: 'note.md' }
    source.change([entry], 'two')
    await waitFor(() => expect(result.current.value?.text).toBe('two'))
    expect(result.current.value?.version).toEqual(new Uint8Array([2]))

    // Pass over a change to a neighbor, then report the file's removal.
    source.change([entry, { name: 'other.md' }])
    source.change([])
    await waitFor(() => expect(result.current.value?.version).toBeNull())
    expect(source.reads).toHaveBeenCalledTimes(2)

    // Closing ends the watch and releases the directory it held.
    unmount()
    await waitFor(() =>
      expect(source.released).toEqual(['docs/note.md', 'docs/note.md', 'docs']),
    )
  })

  it('refuses a file too large to save whole', async () => {
    const source = textRoot(new Uint8Array(unixFSHandleTextContentMaxBytes + 1))
    const { result } = renderHook(() =>
      useUnixFSTextFile(source.resource, 'docs/note.md'),
    )
    await waitFor(() =>
      expect(result.current.error?.message).toBe(
        'the file is too large to edit',
      ),
    )
  })
})
