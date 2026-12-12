import { useMemo, useCallback } from 'react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { type To } from '@s4wave/web/router/router.js'
import { resolvePath } from '@s4wave/web/router/router-context.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import type { ObjectInfo } from '@s4wave/web/object/object.pb.js'
import { pluginPathPrefix } from '@s4wave/app/urls.js'
import { buildProjectedFileInlineURL } from '@s4wave/app/space/projected-url.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { useSessionIndex } from '@s4wave/web/contexts/resource-contexts.js'
import { getMimeType } from '@s4wave/web/hooks/useUnixFSHandle.js'
import { ObjectViewer } from '@s4wave/web/object/ObjectViewer.js'

// CanvasObjectNodeProps are the props for CanvasObjectNode.
interface CanvasObjectNodeProps {
  objectKey: string
  canvasObjectKey: string
  nodeId: string
  worldState: Resource<IWorldState>
  viewPath?: string
  onViewPathChange?: (path: string) => void
}

// CanvasObjectNode renders a full interactive ObjectViewer for a world object
// embedded in a canvas node. The viewer uses standalone mode with its own
// bottom bar.
export function CanvasObjectNode({
  objectKey,
  canvasObjectKey,
  nodeId,
  worldState,
  viewPath,
  onViewPathChange,
}: CanvasObjectNodeProps) {
  const spaceCtx = SpaceContainerContext.useContextSafe()
  const sessionIndex = useSessionIndex()
  const currentPath = viewPath || '/'

  const exportUrl = useMemo(
    () =>
      sessionIndex != null && spaceCtx?.spaceId
        ? `${pluginPathPrefix}/export/u/${sessionIndex}/so/${encodeURIComponent(spaceCtx.spaceId)}`
        : undefined,
    [sessionIndex, spaceCtx?.spaceId],
  )

  const handleViewerNavigate = useCallback(
    (to: To) => {
      const resolved = resolvePath(currentPath, to)
      onViewPathChange?.(resolved)
    },
    [currentPath, onViewPathChange],
  )

  const objectInfo: ObjectInfo = useMemo(
    () => ({
      info: {
        case: 'worldObjectInfo' as const,
        value: { objectKey },
      },
    }),
    [objectKey],
  )

  const stateNamespace = useMemo(
    () => ['canvas', canvasObjectKey, 'node', nodeId, 'viewer'],
    [canvasObjectKey, nodeId],
  )

  const inlineImageUrl = useMemo(() => {
    if (
      !viewPath ||
      viewPath === '/' ||
      !getMimeType(viewPath).startsWith('image/') ||
      sessionIndex == null ||
      !spaceCtx?.spaceId
    ) {
      return null
    }
    return buildProjectedFileInlineURL({
      sessionIndex,
      sharedObjectId: spaceCtx.spaceId,
      objectKey,
      path: viewPath,
    })
  }, [objectKey, sessionIndex, spaceCtx?.spaceId, viewPath])

  if (inlineImageUrl) {
    const fileName = viewPath?.split('/').filter(Boolean).pop() ?? 'Image'
    return (
      <div className="flex h-full w-full items-center justify-center overflow-hidden">
        <img
          src={inlineImageUrl}
          alt={fileName}
          draggable={false}
          className="h-full w-full object-contain select-none"
        />
      </div>
    )
  }

  return (
    <ObjectViewer
      objectInfo={objectInfo}
      worldState={worldState}
      standalone
      bottomBarId={`canvas-node-${nodeId}`}
      path={currentPath}
      exportUrl={exportUrl}
      onNavigate={handleViewerNavigate}
      stateNamespace={stateNamespace}
    />
  )
}
