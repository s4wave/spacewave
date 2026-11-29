import { FSHandle } from '@s4wave/sdk/unixfs/handle.js'
import { UnixFSTypeID } from '@s4wave/sdk/unixfs/type.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

import type { SplatRef } from './scene-viewer-state.js'

// CHUNK_BYTES is the size of each range read of a splat file.
const CHUNK_BYTES = 4 << 20
// CHUNKS_IN_FLIGHT bounds the concurrent range reads of one file.
const CHUNKS_IN_FLIGHT = 4

// openUnixFS opens the UnixFS object at objectKey. The caller releases the
// handle.
async function openUnixFS(
  world: IWorldState,
  objectKey: string,
  signal: AbortSignal,
): Promise<FSHandle> {
  const access = await world.accessTypedObject(objectKey, signal)
  if (!access.resourceId) throw new Error(`${objectKey} was not found`)
  const ref = world.getResourceRef().createRef(access.resourceId)
  if (access.typeId !== UnixFSTypeID) {
    ref.release()
    throw new Error(`${objectKey} is not a file tree`)
  }
  return new FSHandle(ref)
}

// readSplatFile reads the splat file into memory with concurrent range
// reads, reporting the bytes read after each one. It holds the file tree
// open only while it reads, and aborting signal cancels every read in flight.
export async function readSplatFile(
  world: IWorldState,
  { objectKey, path }: SplatRef,
  signal: AbortSignal,
  onProgress: (loaded: number, total: number) => void,
): Promise<ArrayBuffer> {
  using root = await openUnixFS(world, objectKey, signal)
  using file = (await root.lookupPath(path, signal)).handle
  const total = Number(await file.getSize(signal))
  const bytes = new Uint8Array(total)
  onProgress(0, total)

  // Each worker takes the next chunk until the file is read.
  let next = 0
  let loaded = 0
  const worker = async () => {
    while (next < total) {
      const offset = next
      const length = Math.min(CHUNK_BYTES, total - offset)
      next += length
      const { data } = await file.readAt(BigInt(offset), BigInt(length), signal)
      if (data.byteLength !== length) {
        throw new Error(`short read at ${offset} of ${path}`)
      }
      bytes.set(data, offset)
      loaded += length
      onProgress(loaded, total)
    }
  }
  await Promise.all(Array.from({ length: CHUNKS_IN_FLIGHT }, worker))
  return bytes.buffer
}

// TILESET_URL is the URL of the one-tile tileset that wraps a splat. The
// .invalid host keeps any fetch the plugin does not answer off the network.
export const TILESET_URL = 'https://splat.invalid/tileset.json'

// CONTENT_URL is the tile content URL the tileset resolves to.
const CONTENT_URL = 'https://splat.invalid/splat.glb'

// HALF_EXTENT_M is the half size of the tileset's box. The tile is the whole
// room, so the box only needs to hold every camera that views it.
const HALF_EXTENT_M = 1e4

// splatTileset is a tileset whose root tile is the splat file.
const splatTileset = {
  asset: { version: '1.1' },
  geometricError: HALF_EXTENT_M,
  root: {
    boundingVolume: {
      box: [
        0,
        0,
        0,
        HALF_EXTENT_M,
        0,
        0,
        0,
        HALF_EXTENT_M,
        0,
        0,
        0,
        HALF_EXTENT_M,
      ],
    },
    geometricError: 0,
    refine: 'REPLACE',
    content: { uri: 'splat.glb' },
  },
}

// SplatSourceOptions are the UnixFSSplatPlugin constructor arguments.
export interface SplatSourceOptions {
  // read reads the splat file's bytes.
  read: (signal: AbortSignal) => Promise<ArrayBuffer>
}

// UnixFSSplatPlugin is a tiles renderer plugin that answers the one-tile
// tileset from memory and its content from read. Disposing the plugin aborts
// a read in flight.
export class UnixFSSplatPlugin {
  readonly name = 'SPACEWAVE_UNIXFS_SPLAT'
  private readonly read: SplatSourceOptions['read']
  private readonly abort = new AbortController()

  constructor({ read }: SplatSourceOptions) {
    this.read = read
  }

  fetchData(
    url: string,
    options?: { signal?: AbortSignal },
  ): Promise<unknown> | null {
    if (url === TILESET_URL)
      return Promise.resolve(structuredClone(splatTileset))
    if (url !== CONTENT_URL) return null
    const signals = [this.abort.signal]
    if (options?.signal) signals.push(options.signal)
    return this.read(AbortSignal.any(signals))
  }

  dispose() {
    this.abort.abort()
  }
}
