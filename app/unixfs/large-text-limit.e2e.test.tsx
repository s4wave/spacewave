import { describe, expect, it } from 'vitest'
import { cleanup, render } from 'vitest-browser-react'
import { CodeView } from '@s4wave/code/CodeView.js'
import { languages } from '@s4wave/code/languages.js'
import type { FSHandle, TreeUploadEntry } from '@s4wave/sdk/unixfs/handle.js'
import { unixFSHandleTextContentMaxBytes } from '@s4wave/web/hooks/useUnixFSHandle.js'

import { readTextContent } from './read-text-content.js'
import { encodeText } from './text-file.js'

function makePayload(bytes: number): Uint8Array<ArrayBuffer> {
  const line =
    'export function compute(index: number): number { return index * 2 + 1 }\n'
  const enc = new TextEncoder().encode(line)
  const out = new Uint8Array(new ArrayBuffer(bytes))
  for (let off = 0; off < bytes; off += enc.length) {
    out.set(enc.subarray(0, Math.min(enc.length, bytes - off)), off)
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

function makeHandle(data: Uint8Array<ArrayBuffer>): {
  handle: FSHandle
  getStored: () => Uint8Array<ArrayBuffer>
} {
  let stored = data
  let version = new Uint8Array([1])
  const handle = {
    readAt: async (offset: bigint, length: bigint, signal?: AbortSignal) => {
      if (signal?.aborted) throw new DOMException('aborted', 'AbortError')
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

describe('UnixFS large text browser verification', () => {
  it('opens a 2 MiB file editable in CodeView, round-trips byte-for-byte, and aborts cleanly', async () => {
    const size = 2 * 1024 * 1024
    const { handle, getStored } = makeHandle(makePayload(size))
    const ts = languages.get('ts')

    const opened = await readTextContent(handle, new AbortController().signal)
    expect(opened.preview).toBeNull()
    expect(opened.text.length).toBe(size)

    const rendered = await render(
      <div className="h-150 w-225">
        <CodeView text={opened.text} language={ts} />
      </div>,
    )
    await new Promise((resolve) =>
      requestAnimationFrame(() => resolve(undefined)),
    )
    await rendered.unmount()
    await cleanup()

    const edited = '// saved from chromium\n' + opened.text
    const encoded = encodeText(edited, opened.crlf)
    const blob = new Blob([encoded], { type: 'text/plain;charset=utf-8' })
    const writeRes = await handle.uploadTree([
      {
        kind: 'file',
        path: 'large.ts',
        expect: { kind: 'version', version: opened.version! },
        totalSize: BigInt(blob.size),
        stream: blob.stream(),
        wantVersion: true,
      },
    ])
    expect(writeRes.kind).toBe('written')
    expect(bytesEqual(getStored(), encoded)).toBe(true)

    const ac = new AbortController()
    ac.abort()
    await expect(readTextContent(handle, ac.signal)).rejects.toThrow()
  })

  it('keeps files strictly above the 4 MiB ceiling as non-editable large previews', async () => {
    const { handle } = makeHandle(
      makePayload(unixFSHandleTextContentMaxBytes + 1),
    )
    const opened = await readTextContent(handle, new AbortController().signal)
    expect(opened.preview).toBe('large')
    expect(opened.text.length).toBe(unixFSHandleTextContentMaxBytes)
  })
})
