import type {
  FSHandle,
  TreeUploadFile,
  TreeUploadResult,
} from '@s4wave/sdk/unixfs/handle.js'
import type { DirEntry } from '@s4wave/sdk/unixfs/handle.pb.js'

interface StoredFile {
  data: Uint8Array<ArrayBuffer>
  version: Uint8Array
  entry: DirEntry
}

/** NoteStoreUpload is one upload the editor asked the store to commit. */
export interface NoteStoreUpload {
  path: string
  text: string
  expect: TreeUploadFile['expect']
}

/**
 * NoteStore is an in-memory UnixFS object for editor tests. It gives each
 * write a new version, refuses an upload whose expectation no longer holds, and
 * reports each change to the directory watches, as the Go resource does.
 */
export class NoteStore {
  /** uploads lists each upload that reached the store, in order. */
  uploads: NoteStoreUpload[] = []
  /** beforeCommit runs before an upload commits, to hold it or to fail it. */
  beforeCommit: (upload: NoteStoreUpload) => Promise<void> = async () => {}
  /** openWatches counts the directory watches in progress. */
  openWatches = 0
  /** openHandles counts the handles looked up or held and not yet released. */
  openHandles = 0
  /** root is the handle on the store's root directory. */
  readonly root = this.handle('', false)

  private files = new Map<string, StoredFile>()
  private versions = 0
  private changed = Promise.withResolvers<void>()

  constructor(files: Record<string, string>) {
    for (const [path, text] of Object.entries(files)) this.write(path, text)
  }

  /** read returns the text stored at path, or null when it holds no file. */
  read(path: string): string | null {
    const file = this.files.get(path)
    return file ? new TextDecoder().decode(file.data) : null
  }

  /** write stores text at path, as another client does. */
  write(path: string, text: string): Uint8Array {
    const data = new TextEncoder().encode(text)
    const version = new Uint8Array([++this.versions])
    const entry = {
      name: path.split('/').pop(),
      size: BigInt(data.byteLength),
      modTime: BigInt(this.versions),
    }
    this.files.set(path, { data, version, entry })
    this.notify()
    return version
  }

  /** remove deletes the file at path, as another client does. */
  remove(path: string) {
    this.files.delete(path)
    this.notify()
  }

  // notify wakes every watch.
  private notify() {
    const { resolve } = this.changed
    this.changed = Promise.withResolvers<void>()
    resolve()
  }

  // handle returns a handle at path, counted until its release.
  private handle(path: string, counted = true): FSHandle {
    if (counted) this.openHandles += 1
    let released = false
    const handle = {
      released: false,
      lookupPath: async (name: string) => {
        const child = [path, name].filter(Boolean).join('/')
        const isFile = this.files.has(child)
        const isDirectory =
          !child ||
          [...this.files.keys()].some((k) => k.startsWith(`${child}/`))
        if (!isFile && !isDirectory) throw new Error(`${child} not found`)
        return { handle: this.handle(child), traversedPath: [name] }
      },
      readAt: async () => {
        const file = this.files.get(path)
        if (!file) throw new Error(`${path} not found`)
        return { data: file.data, eof: true, version: file.version }
      },
      watchReaddir: (signal: AbortSignal) => this.watch(path, signal),
      uploadTree: async ([upload]: TreeUploadFile[]) => this.commit(upload),
      hold: () => this.handle(path),
      release: () => {
        if (counted && !released) this.openHandles -= 1
        released = true
      },
    }
    return handle as unknown as FSHandle
  }

  // watch yields the listing of a directory now and after each change.
  private async *watch(
    directory: string,
    signal: AbortSignal,
  ): AsyncIterable<DirEntry[]> {
    const aborted = new Promise<void>((resolve) =>
      signal.addEventListener('abort', () => resolve(), { once: true }),
    )
    this.openWatches += 1
    try {
      while (!signal.aborted) {
        const next = this.changed.promise
        yield [...this.files]
          .filter(
            ([path]) => path.split('/').slice(0, -1).join('/') === directory,
          )
          .map(([, file]) => file.entry)
        await Promise.race([next, aborted])
      }
    } finally {
      this.openWatches -= 1
    }
  }

  // commit applies an upload while the path holds what the upload expects.
  private async commit(upload: TreeUploadFile): Promise<TreeUploadResult> {
    const { path, expect } = upload
    const text = await new Response(upload.stream).text()
    const request = { path, text, expect }
    this.uploads.push(request)
    await this.beforeCommit(request)

    const current = this.files.get(path)
    const holds =
      expect.kind === 'overwrite' ||
      (expect.kind === 'missing' && !current) ||
      (expect.kind === 'version' && current?.version[0] === expect.version[0])
    if (!holds) return { kind: 'conflict', path, version: current?.version }
    const version = this.write(path, text)
    return {
      kind: 'written',
      bytesWritten: upload.totalSize,
      filesWritten: 1n,
      directoriesWritten: 0n,
      versions: [{ path, version }],
    }
  }
}
