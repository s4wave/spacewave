import { FSHandle } from '@s4wave/sdk/unixfs/handle.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { FSNodeTypeID } from '@go/github.com/s4wave/spacewave/db/unixfs/block/fstree_typeid.pb.js'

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
  if (access.typeId !== FSNodeTypeID) {
    ref.release()
    throw new Error(`${objectKey} is not a file tree`)
  }
  return new FSHandle(ref)
}

// readSplatFile reads the file at path in the UnixFS object at objectKey
// into memory with concurrent range reads, reporting the bytes read after
// each one. It holds the file tree open only while it reads, and aborting
// signal cancels every read in flight.
export async function readSplatFile(
  world: IWorldState,
  objectKey: string,
  path: string,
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

// SPLAT_ORIGIN is the origin of the URLs the splat plugin answers: each
// file of the splat layer's UnixFS object has the URL of its path below it,
// so a tileset's relative tile URIs resolve to the files beside it. The
// .invalid host keeps any fetch the plugin does not answer off the network.
const SPLAT_ORIGIN = 'https://splat.invalid/'

// WRAP_SUFFIX ends the URL of the one-tile tileset the plugin makes for a
// splat that is a single file rather than a tileset.
const WRAP_SUFFIX = '.tileset.json'

// HALF_EXTENT_M is the half size of a one-tile tileset's box. The tile is the
// whole room, so the box only needs to hold every camera that views it.
const HALF_EXTENT_M = 1e4

// isTileset reports whether a splat path names a 3D Tiles tileset, which
// the renderer streams tile by tile, rather than one splat file.
export function isTileset(path: string): boolean {
  return path.toLowerCase().endsWith('.json')
}

// splatChoices lists the splats among paths, sorted: each tileset, and each
// GLB outside a tileset's directory, since those are its tiles.
export function splatChoices(paths: Iterable<string>): string[] {
  const all = [...paths]
  const dirs = all
    .filter((path) => path.toLowerCase().endsWith('tileset.json'))
    .map((path) => path.slice(0, path.lastIndexOf('/') + 1))
  return all
    .filter(
      (path) =>
        path.toLowerCase().endsWith('tileset.json') ||
        !dirs.some((dir) => path.startsWith(dir)),
    )
    .sort()
}

// encodePath percent-encodes each segment of a relative path.
function encodePath(path: string): string {
  return path.split('/').map(encodeURIComponent).join('/')
}

// splatURL is the tileset URL that loads the splat at path: the tileset
// itself, or a one-tile tileset around a single splat file.
export function splatURL(path: string): string {
  const url = SPLAT_ORIGIN + encodePath(path.replace(/^\/+/, ''))
  return isTileset(path) ? url : url + WRAP_SUFFIX
}

// wrapTileset is a tileset whose root tile is the splat file named file,
// which sits beside it.
function wrapTileset(file: string) {
  const e = HALF_EXTENT_M
  return {
    asset: { version: '1.1' },
    geometricError: e,
    root: {
      boundingVolume: { box: [0, 0, 0, e, 0, 0, 0, e, 0, 0, 0, e] },
      geometricError: 0,
      refine: 'REPLACE',
      content: { uri: encodePath(file) },
    },
  }
}

// SplatSourceOptions are the UnixFSSplatPlugin constructor arguments.
export interface SplatSourceOptions {
  // read reads the bytes of the file at path in the splat layer's object.
  read: (path: string, signal: AbortSignal) => Promise<ArrayBuffer>
}

// UnixFSSplatPlugin is a tiles renderer plugin that answers each splat URL
// from the file at its path, parsing a tileset and passing a tile's bytes
// through, and makes the one-tile tileset of a single splat file. The
// renderer asks only for the tiles in view, so a tileset streams by level of
// detail. Disposing the plugin aborts every read in flight.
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
    if (!url.startsWith(SPLAT_ORIGIN)) return null
    const path = decodeURIComponent(new URL(url).pathname.slice(1))
    if (path.endsWith(WRAP_SUFFIX)) {
      const file = path.slice(0, -WRAP_SUFFIX.length).split('/').pop() ?? ''
      return Promise.resolve(wrapTileset(file))
    }
    const signals = [this.abort.signal]
    if (options?.signal) signals.push(options.signal)
    const bytes = this.read(path, AbortSignal.any(signals))
    if (!isTileset(path)) return bytes
    return bytes.then((data) => JSON.parse(new TextDecoder().decode(data)))
  }

  dispose() {
    this.abort.abort()
  }
}
