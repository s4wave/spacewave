import { useCallback, useMemo } from 'react'

import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { CameraHandle, CameraTypeID } from '@s4wave/sdk/camera/camera.js'
import {
  readObjectUseFromCapabilityId,
  readObjectUses,
} from '@s4wave/sdk/flowgraph/object-uses.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'
import {
  getObjectKey,
  type ObjectViewerComponentProps,
} from '@s4wave/web/object/object.js'
import { useObjectName } from '@s4wave/web/object/object-viewer-context.js'

import { frameObjectState } from '../frame/frame-object-state.js'
import type { FrameSource } from '../frame/play-frames.js'
import { CameraView } from './CameraView.js'

export { CameraTypeID }

/** CameraViewer shows a view-only picture from the Camera's Device. */
export function CameraViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const cameraKey = getObjectKey(objectInfo)
  const { navigateToObjects } = SpaceContainerContext.useContext()

  // Open the Camera handle the watch and frame stream share.
  const handle = useAccessTypedHandle(
    worldState,
    cameraKey,
    CameraHandle,
    CameraTypeID,
  )

  // Follow the Camera and its Device in this pane.
  const streamFactory = useCallback(
    (h: CameraHandle, signal: AbortSignal) => h.watchCamera(signal),
    [],
  )
  const watch = useStreamingResource(handle, streamFactory, [])
  useObjectName(watch.value?.camera?.name)

  // Resolve any authorized Flowgraph node bound to or producing this Camera.
  // Never emit a capability Flowgraph route until World authorization succeeds.
  const capId = watch.value?.camera?.capabilityId ?? ''
  const flowgraphUse = useWorldQuery(
    worldState,
    async (state, signal) => {
      if (capId) {
        const fromCap = await readObjectUseFromCapabilityId(
          state,
          capId,
          signal,
        )
        if (fromCap) return fromCap
      }
      const matches = await readObjectUses(state, cameraKey, signal)
      return matches[0] ?? null
    },
    [cameraKey, capId],
  )
  const flowgraphRoute = flowgraphUse.value
    ? `${flowgraphUse.value.flowgraphKey}/-/node/${flowgraphUse.value.nodeId}`
    : null

  const onOpenFlowgraph = useMemo(
    () =>
      flowgraphRoute ? () => navigateToObjects([flowgraphRoute]) : undefined,
    [flowgraphRoute, navigateToObjects],
  )

  // The Camera's frame source has no input stream.
  const source = useMemo<FrameSource | undefined>(() => {
    const h = handle.value
    return h
      ? { kind: 'view', open: (signal) => h.watchFrames(signal) }
      : undefined
  }, [handle.value])
  const view = frameObjectState(
    handle,
    watch,
    'camera',
    watch.value?.camera,
    watch.value?.device,
  )
  return (
    <CameraView view={view} source={source} onOpenFlowgraph={onOpenFlowgraph} />
  )
}
