import { useCallback, useEffect, useRef } from 'react'
import { LuBox } from 'react-icons/lu'

import { resourceContent } from '@aptre/bldr-sdk/hooks/index.js'
import { parseObjectUri } from '@s4wave/sdk/space/object-uri.js'
import { useOpenCommand } from '@s4wave/web/command/command-context.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { EmptyState } from '@s4wave/web/ui/EmptyState.js'
import { toast } from '@s4wave/web/ui/toast.js'

import { ObjectBrowser } from './browser/ObjectBrowser.js'
import { resolveSpaceIndex } from './resolve-space-index.js'
import { applySpaceIndexPath } from './space-settings.js'

export type { SpaceIndexResolution } from './resolve-space-index.js'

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
        <ObjectBrowser />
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
