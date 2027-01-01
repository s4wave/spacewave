import type { FSHandle } from '@s4wave/sdk/unixfs/handle.js'
import { normalizeUnixFSLookupPath } from '@s4wave/sdk/unixfs/path.js'
import {
  readUnixFSTextFile,
  sameUnixFSVersion,
  type UnixFSTextFile,
} from '@s4wave/web/hooks/useUnixFSHandle.js'

export async function createTextFile(
  parent: FSHandle,
  name: string,
  content: string,
): Promise<void> {
  const data = new TextEncoder().encode(content)
  await parent.uploadFile(
    name,
    BigInt(data.byteLength),
    new ReadableStream<Uint8Array>({
      start(controller) {
        controller.enqueue(data)
        controller.close()
      },
    }),
  )
}

/** NoteChangedError reports a save that another writer's change stopped. */
export class NoteChangedError extends Error {
  constructor() {
    super('the note changed elsewhere')
    this.name = 'NoteChangedError'
  }
}

/** TextFileWrite is how replaceTextFile ended. */
export type TextFileWrite =
  | { kind: 'written'; version: Uint8Array }
  /** changed: nothing was written, and the path holds file instead. */
  | { kind: 'changed'; file: UnixFSTextFile }

/**
 * replaceTextFile writes text as the file at path under root, only while the
 * path still holds version, or still holds nothing when version is null. The
 * store checks that inside the commit, so a concurrent write is never lost.
 */
export async function replaceTextFile(
  root: FSHandle,
  path: string,
  text: string,
  version: Uint8Array | null,
): Promise<TextFileWrite> {
  // Upload the whole file in one commit and take the version it was given.
  const blob = new Blob([text], { type: 'text/plain;charset=utf-8' })
  const result = await root.uploadTree([
    {
      kind: 'file',
      path: normalizeUnixFSLookupPath(path),
      expect: version ? { kind: 'version', version } : { kind: 'missing' },
      totalSize: BigInt(blob.size),
      stream: blob.stream(),
      wantVersion: true,
    },
  ])
  if (result.kind === 'written') {
    const written = result.versions[0]?.version
    if (!written) throw new Error('the save returned no version')
    return { kind: 'written', version: written }
  }

  // Read what the path holds now, so the caller can show it.
  if (!result.version) {
    return { kind: 'changed', file: { text: '', version: null } }
  }
  const file = await readUnixFSTextFile(root, path)
  if (sameUnixFSVersion(file.version, version)) {
    throw new Error('the note changed, but its new text could not be read')
  }
  return { kind: 'changed', file }
}
