import {
  parseObjectUri,
  SUBPATH_DELIMITER,
} from '@s4wave/sdk/space/object-uri.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import {
  isInternalObject,
  listInternalTypes,
  OBJECT_KEY_DELIMITER,
  type InternalTypes,
} from '@s4wave/web/space/object-tree.js'

// spaceIndexPageSize is how many keys one index lookup reads at a time.
const spaceIndexPageSize = 100

// SpaceIndexResolution is where the root route of a Space leads.
export interface SpaceIndexResolution {
  // path is the index path to open, or an empty string to show the object list.
  path: string
  // stale is set when path replaces a configured index that no longer exists.
  stale: boolean
  // hasVisibleObjects is set when the Space has an object to list.
  hasVisibleObjects: boolean
}

// resolveSpaceIndex resolves the configured index path against the World. A
// missing index object is replaced by its lowest numbered sibling, such as
// files-1 for files, or else by the first visible object.
export async function resolveSpaceIndex(
  world: IWorldState,
  indexPath: string | undefined,
  signal?: AbortSignal,
): Promise<SpaceIndexResolution> {
  const internalTypes = await listInternalTypes(world, signal)
  const first = await firstVisibleObjectKey(world, internalTypes, signal)
  const hasVisibleObjects = !!first
  const path = indexPath ?? ''
  if (!path || path === '/') {
    return { path: '', stale: false, hasVisibleObjects }
  }

  const parsed = parseObjectUri(path)
  const indexObjectKey = parsed.objectKey
  if (!indexObjectKey) {
    return { path: '', stale: true, hasVisibleObjects }
  }
  if (await isVisibleObject(world, indexObjectKey, internalTypes, signal)) {
    return { path, stale: false, hasVisibleObjects }
  }

  const replacement =
    (await lowestNumberedObjectKey(
      world,
      indexObjectKey,
      internalTypes,
      signal,
    )) || first
  if (!replacement) {
    return { path: '', stale: true, hasVisibleObjects }
  }
  return {
    path: parsed.path
      ? replacement + SUBPATH_DELIMITER + parsed.path
      : replacement,
    stale: true,
    hasVisibleObjects,
  }
}

// isVisibleObject returns whether key is an object shown in the Space.
async function isVisibleObject(
  world: IWorldState,
  key: string,
  internalTypes: InternalTypes,
  signal?: AbortSignal,
): Promise<boolean> {
  const { objects } = await world.listObjects({ prefix: key, limit: 1 }, signal)
  const object = objects?.[0]
  return (
    object?.objectKey === key && !isInternalObject(object.typeId, internalTypes)
  )
}

// firstVisibleObjectKey returns the first key shown in the Space, or empty.
// Internal objects are few, so the scan ends within a page or two.
async function firstVisibleObjectKey(
  world: IWorldState,
  internalTypes: InternalTypes,
  signal?: AbortSignal,
): Promise<string> {
  let startAfter = ''
  for (;;) {
    const { objects, more } = await world.listObjects(
      { startAfter, limit: spaceIndexPageSize },
      signal,
    )
    for (const object of objects ?? []) {
      const key = object.objectKey ?? ''
      if (key && !isInternalObject(object.typeId, internalTypes)) return key
      startAfter = key
    }
    if (!more || !objects?.length) return ''
  }
}

// lowestNumberedObjectKey returns the visible key-N sibling with the lowest N
// on the first listing page, or an empty string.
async function lowestNumberedObjectKey(
  world: IWorldState,
  key: string,
  internalTypes: InternalTypes,
  signal?: AbortSignal,
): Promise<string> {
  const prefix = key + '-'
  const { objects } = await world.listObjects(
    { prefix, delimiter: OBJECT_KEY_DELIMITER, limit: spaceIndexPageSize },
    signal,
  )
  const numbered = (objects ?? [])
    .flatMap((object) => {
      const objectKey = object.objectKey ?? ''
      if (isInternalObject(object.typeId, internalTypes)) return []
      const suffix = Number(objectKey.slice(prefix.length))
      return Number.isInteger(suffix) && suffix > 0
        ? [{ objectKey, suffix }]
        : []
    })
    .sort((a, b) => a.suffix - b.suffix)
  return numbered[0]?.objectKey ?? ''
}
