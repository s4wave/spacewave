import { describe, expect, it } from 'vitest'
import type { FSHandle, TreeUploadEntry } from '@s4wave/sdk/unixfs/handle.js'
import { unixFSHandleTextContentMaxBytes } from '@s4wave/web/hooks/useUnixFSHandle.js'

import { readTextContent } from './read-text-content.js'
import { encodeText } from './text-file.js'

function makeBytes(size: number): Uint8Array<ArrayBuffer> {
  const line = 'const value = 42 // unixfs text payload\n'
  const chunk = new TextEncoder().encode(line)
  const out = new Uint8Array(new ArrayBuffer(size))
  for (let off = 0; off < size; off += chunk.length) {
    out.set(chunk.subarray(0, Math.min(chunk.length, size - off)), off)
  }
  return out
}

function bytesEqual(a: Uint8Array, b: Uint8Array): boolean {
  if (a.byteLength !== b.byteLength) return false
  for (let i = 0; i < a.byteLength; i++) {
    if (a[i] !== b[i]) return false
  }
  return true
}

function makeMemoryHandle(initial: Uint8Array<ArrayBuffer>) {
  let stored = initial
  let version = new Uint8Array([1])
  const handle = {
    readAt: async (offset: bigint, length: bigint, signal?: AbortSignal) => {
      if (signal?.aborted) {
        throw new DOMException('aborted', 'AbortError')
      }
      const start = Number(offset)
      const end = Math.min(stored.length, start + Number(length))
      return {
        data: stored.slice(start, end),
        eof: end >= stored.length,
        version,
      }
    },
    uploadTree: async (entries: readonly TreeUploadEntry[]) => {
      const entry = entries[0]
      if (!entry || entry.kind !== 'file') {
        throw new Error('expected file upload entry')
      }
      const buf = await new Response(entry.stream).arrayBuffer()
      stored = new Uint8Array(buf)
      version = new Uint8Array([version[0] + 1])
      return {
        kind: 'written' as const,
        bytesWritten: BigInt(stored.byteLength),
        filesWritten: 1n,
        directoriesWritten: 0n,
        versions: [{ path: entry.path, version }],
      }
    },
  } as unknown as FSHandle
  return { handle, getStored: () => stored }
}

describe('readTextContent raised limit', () => {
  it('opens a >512 KiB file editable, round-trips byte-for-byte, and aborts cleanly', async () => {
    expect(unixFSHandleTextContentMaxBytes).toBe(4 * 1024 * 1024)
    const size = 2 * 1024 * 1024
    const initial = makeBytes(size)
    const { handle, getStored } = makeMemoryHandle(initial)

    // Read a 2 MiB file (> 512 KiB): editable with no preview cap.
    const opened = await readTextContent(handle, new AbortController().signal)
    expect(opened.preview).toBeNull()
    expect(opened.text.length).toBe(size)

    // Edit and save through Blob.stream() round-trips byte-for-byte.
    const editedText = '// header\n' + opened.text
    const encoded = encodeText(editedText, opened.crlf)
    const blob = new Blob([encoded], { type: 'text/plain;charset=utf-8' })
    const result = await handle.uploadTree([
      {
        kind: 'file',
        path: 'large.ts',
        expect: { kind: 'version', version: opened.version! },
        totalSize: BigInt(blob.size),
        stream: blob.stream(),
        wantVersion: true,
      },
    ])
    expect(result.kind).toBe('written')
    expect(bytesEqual(getStored(), encoded)).toBe(true)
    const reread = await readTextContent(handle, new AbortController().signal)
    expect(reread.preview).toBeNull()
    expect(reread.text).toBe(editedText)

    // Mid-read abort rejects cleanly without corrupting stored bytes.
    const ac = new AbortController()
    ac.abort()
    await expect(readTextContent(handle, ac.signal)).rejects.toThrow()
    expect(bytesEqual(getStored(), encoded)).toBe(true)
  })

  it('opens a file strictly above the 4 MiB ceiling as a non-editable large preview', async () => {
    const overLimit = makeBytes(unixFSHandleTextContentMaxBytes + 1)
    const { handle } = makeMemoryHandle(overLimit)

    const opened = await readTextContent(handle, new AbortController().signal)
    expect(opened.preview).toBe('large')
    expect(opened.text.length).toBe(unixFSHandleTextContentMaxBytes)
  })
})
