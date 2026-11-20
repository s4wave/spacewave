import { useCallback, useEffect, useRef } from 'react'
import { LuBox } from 'react-icons/lu'

import { resourceContent } from '@aptre/bldr-sdk/hooks/index.js'
import {
  parseObjectUri,
  SUBPATH_DELIMITER,
} from '@s4wave/sdk/space/object-uri.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { useOpenCommand } from '@s4wave/web/command/CommandContext.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/SpaceContainerContext.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'
import {
  isInternalObject,
  listInternalTypes,
  OBJECT_KEY_DELIMITER,
  type InternalTypes,
} from '@s4wave/web/space/object-tree.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { EmptyState } from '@s4wave/web/ui/EmptyState.js'
import { toast } from '@s4wave/web/ui/toaster.js'

import { ObjectBrowser } from './browser/ObjectBrowser.js'
import { applySpaceIndexPath } from './space-settings.js'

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

// SpaceIndex handles the root route of a space.
export function SpaceIndex() {
  const { spaceState, spaceWorld, spaceWorldResource, navigateToSubPath } =
    SpaceContainerContext.useContext()
  const openCommand = useOpenCommand()
  const redirectedIndexPathRef = useRef<string | null>(null)
  const repairedIndexPathRef = useRef<string | null>(null)

  const indexPath = spaceState.settings?.indexPath
  const indexResource = useWorldQuery(
    spaceWorldResource,
    (world, signal) => resolveSpaceIndex(world, indexPath, signal),
    [indexPath],
  )
  const indexResolution = resourceContent(indexResource)
  const redirectPath =
    indexResolution?.path && indexResolution.path !== '/'
      ? indexResolution.path
      : null
  const stale = !!indexResolution?.stale

  const handleCreateClick = useCallback(() => {
    openCommand('spacewave.create-object')
  }, [openCommand])

  useEffect(() => {
    if (!redirectPath) {
      redirectedIndexPathRef.current = null
      return
    }
    if (redirectedIndexPathRef.current === redirectPath) {
      return
    }
    redirectedIndexPathRef.current = redirectPath
    navigateToSubPath(redirectPath)
  }, [navigateToSubPath, redirectPath])

  useEffect(() => {
    if (!stale || !redirectPath || !spaceWorld) {
      return
    }
    const repairKey = `${indexPath ?? ''}->${redirectPath}`
    if (repairedIndexPathRef.current === repairKey) {
      return
    }
    repairedIndexPathRef.current = repairKey
    void applySpaceIndexPath(spaceWorld, redirectPath, {
      expectedIndexPath: indexPath ?? '',
    }).then(
      () => {
        const label = parseObjectUri(redirectPath).objectKey || redirectPath
        toast.success(`Default object updated to ${label}`)
      },
      () => {},
    )
  }, [stale, redirectPath, spaceWorld, indexPath])

  if (redirectPath) {
    return null
  }

  // A failed read claims nothing about the Space: its notice stands alone
  // unless the objects from the last read are kept beneath the notice.
  const failure = indexResource.error && (
    <ViewerStatus
      state="failed"
      message={`Could not read the Space's objects: ${indexResource.error.message}`}
      retry={indexResource.retry}
    />
  )
  if (failure && !indexResolution?.hasVisibleObjects) {
    return <div className="flex min-h-0 min-w-0 flex-1 flex-col">{failure}</div>
  }
  if (!indexResolution) {
    return null
  }

  if (indexResolution.hasVisibleObjects) {
    return (
      <div className="flex min-h-0 min-w-0 flex-1 flex-col">
        {failure}
        <EmptyState
          className="shrink-0"
          icon={<LuBox className="text-foreground-alt size-7" />}
          title="Choose an object"
          description="Select an object to view, or add a new one."
          action={{
            label: 'Add an object',
            onClick: handleCreateClick,
          }}
        />
        <div className="min-h-0 flex-1 overflow-auto px-4 pb-4">
          <ObjectBrowser />
        </div>
      </div>
    )
  }

  return (
    <EmptyState
      className="flex-1"
      icon={<LuBox className="text-foreground-alt size-7" />}
      title="Empty Space"
      description="This space has no objects yet."
      action={{
        label: 'Create your first object',
        onClick: handleCreateClick,
      }}
    />
  )
}
