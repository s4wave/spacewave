import { useCallback, useEffect, useReducer, useState } from 'react'
import { LuBox } from 'react-icons/lu'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { PutSceneLayerOp, Scene } from '@s4wave/sdk/scene/scene.pb.js'
import { PutSceneLayerOpTypeID } from '@s4wave/sdk/scene/scene_typeid.pb.js'
import type { ObjectQuery } from '@s4wave/sdk/sync/object-query.js'
import { accessObjectRootWorldState } from '@s4wave/sdk/world/utils.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/SpaceContainerContext.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { useStateAtom, useStateNamespace } from '@s4wave/web/state/persist.js'
import { useObjectQuery } from '@s4wave/web/sync/useObjectQuery.js'

import {
  initialLayer,
  reduceLayer,
  sceneView,
  type LayerState,
  type SceneStatus,
  type SceneView,
  type SplatRef,
} from './scene-viewer-state.js'
import { SplatCanvas, type CameraPose } from './SplatCanvas.js'
import { SplatPicker } from './SplatPicker.js'

// SPLAT_LAYER_ID is the id of the Scene's one splat layer.
const SPLAT_LAYER_ID = 'splat'

// readScene decodes the Scene block at the object's root.
const readScene: ObjectQuery<Scene | null> = async (object, signal) => {
  using cursor = await accessObjectRootWorldState(object, signal)
  const block = await cursor.getBlock({}, signal)
  return block.found && block.data ? Scene.fromBinary(block.data) : null
}

// sceneSplat returns the splat the Scene's splat layer names.
function sceneSplat(scene: Scene | null | undefined): SplatRef | null {
  const layer = scene?.layers?.find((l) => l.id === SPLAT_LAYER_ID)
  if (layer?.body?.case !== 'splat') return null
  const { objectKey, path } = layer.body.value
  return objectKey && path ? { objectKey, path } : null
}

// writeSplat sets the Scene's splat layer. The watched Scene confirms it.
async function writeSplat(
  world: IWorldState,
  sceneKey: string,
  splat: SplatRef,
): Promise<void> {
  const op = PutSceneLayerOp.create({
    objectKey: sceneKey,
    layer: { id: SPLAT_LAYER_ID, body: { case: 'splat', value: splat } },
  })
  await world.applyWorldOp(
    PutSceneLayerOpTypeID,
    PutSceneLayerOp.toBinary(op),
    '',
  )
}

// hasWebGL2 reports whether this browser can draw the splat.
function hasWebGL2(): boolean {
  return !!document.createElement('canvas').getContext('webgl2')
}

// sceneStatus is the Scene object's state: a value is ready, a finished read
// with no value means the object was deleted.
function sceneStatus(scene: Resource<Scene | null>): SceneStatus {
  if (scene.value) return 'ready'
  return scene.loading ? 'loading' : 'gone'
}

// useSplatLayer runs the splat layer: it follows the watched Scene, writes a
// picked splat and keeps it optimistic until the Scene shows it, and repeats
// a failed write or read on Retry.
function useSplatLayer(
  world: IWorldState | null,
  sceneKey: string,
  scene: Scene | null | undefined,
) {
  const [layer, dispatch] = useReducer(reduceLayer, initialLayer)
  const watched = sceneSplat(scene)
  const { objectKey = '', path = '' } = watched ?? {}
  useEffect(() => {
    dispatch({
      type: 'scene',
      splat: objectKey ? { objectKey, path } : null,
    })
  }, [objectKey, path])

  const write = useCallback(
    (splat: SplatRef) => {
      if (!world) return
      writeSplat(world, sceneKey, splat).catch((err: unknown) =>
        dispatch({
          type: 'writeFailed',
          message: err instanceof Error ? err.message : String(err),
        }),
      )
    },
    [world, sceneKey],
  )
  const pick = useCallback(
    (splat: SplatRef) => {
      dispatch({ type: 'pick', splat })
      write(splat)
    },
    [write],
  )
  const retry = useCallback(() => {
    if (layer.kind === 'failed' && layer.step === 'write') write(layer.splat)
    dispatch({ type: 'retry' })
  }, [layer, write])
  return { layer, dispatch, pick, retry }
}

// SceneViewer shows a Scene: its splat layer drawn in 3D, orbited with the
// pointer, with the camera kept per tab. SceneViewer.tla specifies its states.
export default function SceneViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const sceneKey = getObjectKey(objectInfo)
  const scene = useObjectQuery(worldState, sceneKey, readScene)
  const writer =
    SpaceContainerContext.useContextSafe()?.canDeleteObjects ?? false
  const [gl] = useState(hasWebGL2)
  const world = worldState.value
  const { layer, dispatch, pick, retry } = useSplatLayer(
    world,
    sceneKey,
    scene.value,
  )

  // The camera is per tab, so a reload keeps the view.
  const ns = useStateNamespace(['scene'])
  const [pose, setPose] = useStateAtom<CameraPose | null>(ns, 'camera', null)

  if (gl && scene.error) {
    return (
      <ViewerStatus
        state="failed"
        message={`Could not read the Scene: ${scene.error.message}`}
        retry={scene.retry}
      />
    )
  }
  const status = sceneStatus(scene)
  const view = sceneView(gl, status, layer, writer)
  if (!view.drawing) {
    return gl && status === 'loading' ? (
      <ViewerStatus state="waiting" what="the Scene" rows={0} />
    ) : (
      <ViewerStatus state="empty" message={view.hint} icon={<LuBox />} />
    )
  }
  const drawn = layerDrawn(layer)
  return (
    <div
      className="bg-background relative h-full min-h-0"
      data-layer={layer.kind}
    >
      {drawn && world ? (
        <SplatCanvas
          world={world}
          splat={drawn.splat}
          attempt={drawn.attempt}
          pose={pose}
          onPose={setPose}
          onEvent={dispatch}
        />
      ) : null}
      <SceneOverlay
        view={view}
        worldState={worldState}
        onPick={pick}
        onRetry={retry}
      />
    </div>
  )
}

// DrawnLayer is a layer whose splat the canvas reads: loading or shown.
type DrawnLayer = Extract<LayerState, { kind: 'loading' | 'shown' }>

// layerDrawn returns the layer when the canvas should be reading or drawing.
function layerDrawn(layer: LayerState): DrawnLayer | null {
  return layer.kind === 'loading' || layer.kind === 'shown' ? layer : null
}

// SceneOverlay is the line under the canvas: what the person waits for, and
// the presses the current state allows.
function SceneOverlay({
  view,
  worldState,
  onPick,
  onRetry,
}: {
  view: SceneView
  worldState: Resource<IWorldState>
  onPick: (splat: SplatRef) => void
  onRetry: () => void
}) {
  const [picking, setPicking] = useState(false)
  const canAdd = view.buttons.includes('add')
  if (!view.hint && view.buttons.length === 0) return null
  return (
    <>
      <div
        role="status"
        className="absolute inset-x-0 bottom-0 flex flex-wrap items-center gap-2 p-3 text-sm"
      >
        {view.hint ? (
          <span className="text-foreground-alt">{view.hint}</span>
        ) : null}
        {view.buttons.includes('retry') ? (
          <button type="button" className="underline" onClick={onRetry}>
            Retry
          </button>
        ) : null}
        {canAdd ? (
          <button
            type="button"
            className="underline"
            aria-expanded={picking}
            onClick={() => setPicking((open) => !open)}
          >
            Choose splat
          </button>
        ) : null}
      </div>
      {picking && canAdd ? (
        <div className="bg-background absolute inset-x-3 bottom-12 max-h-72 overflow-auto rounded border p-2">
          <SplatPicker
            worldState={worldState}
            onPick={(splat) => {
              setPicking(false)
              onPick(splat)
            }}
          />
        </div>
      ) : null}
    </>
  )
}
