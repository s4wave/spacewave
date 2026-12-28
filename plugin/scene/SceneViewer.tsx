import {
  type ReactNode,
  useCallback,
  useEffect,
  useMemo,
  useReducer,
  useState,
  useSyncExternalStore,
} from 'react'
import { LuBox } from 'react-icons/lu'
import { Object3D } from 'three'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import {
  PlaceSpatialFrameOp,
  PutSceneLayerOp,
  Scene,
} from '@s4wave/sdk/scene/scene.pb.js'
import {
  PlaceSpatialFrameOpTypeID,
  PutSceneLayerOpTypeID,
  SpatialTagTypeID,
} from '@s4wave/sdk/scene/scene_typeid.pb.js'
import { CameraTypeID } from '@s4wave/sdk/camera/camera_typeid.pb.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import type { KeyedSet } from '@s4wave/sdk/world/entity-set.js'
import type { ObjectQuery } from '@s4wave/sdk/sync/object-query.js'
import { accessObjectRootWorldState } from '@s4wave/sdk/world/utils.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { useOpenObject } from '@s4wave/web/object/object-link-utils.js'
import { ObjectViewerNotFoundState } from '@s4wave/web/object/ObjectViewerNotFoundState.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import {
  useStateAtomValue,
  useStateNamespace,
} from '@s4wave/web/state/persist-store.js'
import { useObjectQuery } from '@s4wave/web/sync/useObjectQuery.js'

import type { PoseComparison } from '@s4wave/sdk/scene/posetrack/posetrack.pb.js'

import {
  composeFrames,
  framePlaceKey,
  type LiveTransform,
  type PlacedFrame,
  type PlacedObject,
} from './frame-tree.js'
import { allLivePoses, type FrameView, type LivePoses } from './live-poses.js'
import { buildComparisonMarkers, comparePosesAt } from './pose-compare.js'
import { ComparePanel } from './ComparePanel.js'
import type { SceneHistory } from './pose-history.js'
import { SceneClock } from './scene-clock.js'
import { PlacePicker } from './PlacePicker.js'
import { tagLabel } from './place-picker-utils.js'
import {
  groundSession,
  initialLayer,
  initialPlace,
  reduceLayer,
  reducePlace,
  sceneView,
  type LayerEvent,
  type LayerState,
  type Placement,
  type PlaceEvent,
  type PlaceState,
  type SceneButton,
  type SceneStatus,
  type SceneView,
  type SplatRef,
} from './scene-viewer-state.js'
import { AnchorReadout } from './AnchorReadout.js'
import { FlowgraphPanel } from './FlowgraphPanel.js'
import { FlowgraphPicker } from './FlowgraphPicker.js'
import {
  hostPositionsFromMarkers,
  resolveFlowgraphOverlay,
  type ResolvedFlowgraphOverlay,
} from './flowgraph-layer.js'
import { GraphPicker } from './GraphPicker.js'
import {
  SceneCanvas,
  type CameraPose,
  type FrameMarker,
  type LiveMatrices,
  type MarkerShape,
  type PickedObject,
  type SplatProps,
} from './SceneCanvas.js'
import { SplatPicker } from './SplatPicker.js'
import { TimeBar } from './TimeBar.js'
import type { GraphProps } from './graph-view.js'
import { useFlowgraphLayer } from './use-flowgraph-layer.js'
import { useGlobeGround } from './use-globe-ground.js'
import { useGraphLayer, type GraphLayerView } from './use-graph-layer.js'
import { useLivePoses } from './use-live-poses.js'
import { usePoseHistory } from './use-pose-history.js'
import { useSceneFrames } from './use-scene-frames.js'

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

// writePlacement creates the placement's frame under the Scene's root. The
// frame watch confirms it.
async function writePlacement(
  world: IWorldState,
  root: string,
  placement: Placement,
): Promise<void> {
  const [x, y, z] = placement.position
  const op = PlaceSpatialFrameOp.create({
    frameKey: placement.frameKey,
    parentKey: root,
    objectKey: placement.objectKey,
    transform: { position: { x, y, z }, scale: 1 },
    timestamp: new Date(),
  })
  await world.applyWorldOp(
    PlaceSpatialFrameOpTypeID,
    PlaceSpatialFrameOp.toBinary(op),
    '',
  )
}

// PlacedView is what the frame tree draws: a marker for each object placed
// in a frame that reaches the root, how many placed objects do not, and the
// keys of all of them, which the picker leaves out. live moves the markers
// under live frames between renders, or is null when there are none.
interface PlacedView {
  markers: LabelledMarker[]
  canvasMarkers: FrameMarker[]
  unplaced: number
  objects: Set<string>
  live: LiveMatrices | null
}

// LabelledMarker is a marker with the name the placed things' list shows,
// and why a live one is not live.
interface LabelledMarker extends FrameMarker {
  label: string
  liveMessage?: string
}

// liveTransform reads each live frame's newest pose from poses.
function liveTransform(poses: LivePoses): LiveTransform {
  return (key, frame) => {
    const feeds = allLivePoses(frame)
    for (const feed of feeds) {
      const tr = poses.transform(feed, key)
      if (tr) return tr
    }
    return undefined
  }
}

// Scrubbed is the stored history a scrubbed clock shows.
interface Scrubbed {
  clock: SceneClock
  history: SceneHistory
}

// historyTransform reads each live frame's stored pose at the clock's time
// from the recorder that stores its track, or null in a gap.
function historyTransform(
  poses: LivePoses,
  { clock, history }: Scrubbed,
): LiveTransform {
  return (key, frame) => {
    const feeds = allLivePoses(frame)
    if (feeds.length === 0) return undefined
    const t = clock.time()
    if (t === undefined) {
      for (const feed of feeds) {
        const tr = poses.transform(feed, key)
        if (tr) return tr
      }
      return undefined
    }
    for (const feed of feeds) {
      const tr = history.at(poses.recorder(feed), key, t)
      if (tr) return tr
    }
    return null
  }
}

// liveSource is the nearest frame from key up to the root that a pose track
// moves, or undefined.
function liveSource(
  set: KeyedSet<PlacedFrame>,
  key: string,
): { key: string; frame: PlacedFrame } | undefined {
  for (let depth = 0; key && depth <= set.keys.length; depth++) {
    const row = set.rows.get(key)
    if (!row) return undefined
    if (allLivePoses(row.frame).length > 0) return { key, frame: row }
    key = row.parent ?? ''
  }
  return undefined
}

// placedView composes the frame tree into markers, each live frame at its
// newest pose. The root itself holds the splat, so it has no marker. A
// marker under a live frame shows that frame's LiveState, or while scrubbed
// its stored history at the shown time or a gap, moving as the clock does.
function placedView(
  set: KeyedSet<PlacedFrame> | null | undefined,
  root: string,
  poses: LivePoses,
  scrubbed: Scrubbed | null,
  comparison: PoseComparison | null,
): PlacedView {
  const view: PlacedView = {
    markers: [],
    canvasMarkers: [],
    unplaced: 0,
    objects: new Set(),
    live: null,
  }
  if (!set) return view
  const live = liveTransform(poses)
  const moved = new Set<string>()
  for (const [frameKey, pose] of composeFrames(set, root, live)) {
    const objects = set.rows.get(frameKey)?.objects ?? []
    if (frameKey === root || objects.length === 0) continue
    for (const object of objects) view.objects.add(object.key)
    if (!pose) {
      view.unplaced += objects.length
      continue
    }
    const source = liveSource(set, frameKey)
    const feeds = allLivePoses(source?.frame.frame)
    const livePose = feeds[0]
    if (livePose) moved.add(frameKey)
    for (const object of objects) {
      view.markers.push({
        id: `${frameKey} ${object.key}`,
        frameKey,
        objectKey: object.key,
        objectType: object.type,
        matrix: pose,
        shape: markerShape(object),
        label: object.tag ? tagLabel(object.tag) : object.key,
        live:
          livePose && source ? poses.state(livePose, source.key) : undefined,
        liveMessage: livePose ? poses.message(livePose) : undefined,
      })
    }
  }

  // Evaluate comparison markers in the same frame tree mode (past when
  // scrubbed, live otherwise) and keep them separate from PlacedList and moved.
  const past = scrubbed ? historyTransform(poses, scrubbed) : null
  const comparisonMarkers = buildComparisonMarkers(
    set,
    root,
    past ?? live,
    comparison,
  )
  view.canvasMarkers = [...view.markers, ...comparisonMarkers]
  if (moved.size === 0) return view
  if (!scrubbed || !past) {
    view.live = {
      subscribe: poses.subscribePoses,
      matrices: () => composeFrames(set, root, live, moved),
      capturedAt: () => poses.newestCapture(),
    }
    return view
  }

  // A scrubbed marker shows what history stores at the shown time.
  const shown = composeFrames(set, root, past, moved)
  for (const marker of view.markers) {
    if (!marker.live) continue
    marker.live = shown.get(marker.frameKey) ? 'history' : 'gap'
    marker.liveMessage = undefined
  }
  view.canvasMarkers = [...view.markers, ...comparisonMarkers]
  view.live = {
    subscribe: (onChange) => {
      const ticks = scrubbed.clock.subscribeTicks(onChange)
      const stored = scrubbed.history.subscribe(onChange)
      return () => {
        ticks()
        stored()
      }
    },
    matrices: () => composeFrames(set, root, past, moved),
    capturedAt: () => 0,
  }
  return view
}

// markerShape is how a placed object draws: a Camera as a frustum, a tag as
// a square of its printed size, and a Device or anything else as a dot.
function markerShape(object: PlacedObject): MarkerShape {
  if (object.type === CameraTypeID) return { kind: 'frustum' }
  if (object.tag?.size) return { kind: 'square', size: object.tag.size }
  return { kind: 'dot' }
}

// usePlacing runs the placing tool: it writes a dropped placement and keeps
// it shown until the frame watch has it, closes the gizmo when the write
// role goes, and writes a failed placement again on Retry.
function usePlacing(
  world: IWorldState | null,
  sceneKey: string,
  root: string,
  frames: KeyedSet<PlacedFrame> | null | undefined,
  writer: boolean,
) {
  const [place, dispatch] = useReducer(reducePlace, initialPlace)
  useEffect(() => {
    if (frames) dispatch({ type: 'frames', keys: new Set(frames.keys) })
  }, [frames])
  useEffect(() => {
    if (!writer) dispatch({ type: 'demoted' })
  }, [writer])

  // gizmo is the handle the person moves; Drop reads where it is.
  const gizmo = useMemo(() => new Object3D(), [])
  const write = useCallback(
    (placement: Placement) => {
      if (!world) return
      writePlacement(world, root, placement).catch((err: unknown) =>
        dispatch({
          type: 'rejected',
          message: err instanceof Error ? err.message : String(err),
        }),
      )
    },
    [world, root],
  )
  const press = useCallback(
    (event: PlaceEvent) => {
      if (event.type === 'drop') write(event.placement)
      if (event.type === 'retrySave' && place.kind === 'failed') {
        write(place.placement)
      }
      dispatch(event)
    },
    [place, write],
  )
  const drop = useCallback(() => {
    if (place.kind !== 'placing') return
    press({
      type: 'drop',
      placement: {
        frameKey: framePlaceKey(sceneKey, crypto.randomUUID()),
        objectKey: place.objectKey,
        position: gizmo.position.toArray() as Placement['position'],
      },
    })
  }, [place, press, sceneKey, gizmo])
  return { place, press, drop, gizmo }
}

// hasWebGL2 reports whether this browser can draw the splat.
function hasWebGL2(): boolean {
  return !!document.createElement('canvas').getContext('webgl2')
}

// sceneStatus is the Scene object's state: a value is ready once the saved
// camera is read, a read that settled with no value means the object was
// deleted, and a read that failed is failed.
function sceneStatus(
  scene: Resource<Scene | null>,
  cameraLoading: boolean,
): SceneStatus {
  if (scene.value) return cameraLoading ? 'loading' : 'ready'
  if (scene.loading) return 'loading'
  return scene.error ? 'failed' : 'gone'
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

// SceneViewer shows a Scene: its splat layer and graph layer drawn in 3D,
// orbited with the pointer, with the camera kept per tab. SceneViewer.tla
// specifies its states.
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

  // The placed frames, and the tool that places more.
  const root = scene.value?.rootFrame ?? ''
  const frames = useSceneFrames(worldState, root)
  const { place, press, drop, gizmo } = usePlacing(
    world,
    sceneKey,
    root,
    frames.value,
    writer,
  )
  const graph = useGraphLayer(worldState, sceneKey, scene.value)
  const flowgraph = useFlowgraphLayer(worldState, sceneKey, scene.value)
  const openObject = useOpenObject()
  const live = useLivePoses(worldState, frames.value)

  // attribution is the height of the globe's attribution at the canvas's
  // bottom right, which the overlay stays above.
  const [attribution, setAttribution] = useState(0)
  // zoomedOut tracks whether an anchored camera is far enough from the room
  // to display the zoomed-out anchor readout.
  const [zoomedOut, setZoomedOut] = useState(false)

  // The stored history of the recorded tracks, read once the person reaches
  // for the time bar, and the clock that shows it.
  const recorders = useMemo(() => live.poses.recorders(), [live])
  const [wanted, setWanted] = useState(false)
  const want = useCallback(() => setWanted(true), [])
  const past = usePoseHistory(worldState, recorders, wanted)
  const [clock] = useState(() => new SceneClock(() => past.history.through()))
  useEffect(() => () => clock.dispose(), [clock])
  const time = useSyncExternalStore(clock.subscribeState, clock.getState)
  // Track the frame being compared at a pinned time.
  const [compareState, setCompareState] = useState<{
    frameKey: string
    pinnedAtMs: number
  } | null>(null)
  const effectivePinnedAt = compareState
    ? time.kind === 'paused'
      ? time.at
      : compareState.pinnedAtMs
    : null
  const comparison = useMemo(() => {
    if (!compareState || effectivePinnedAt === null) return null
    const histObs = past.history.observationsAt(
      compareState.frameKey,
      effectivePinnedAt,
    )
    const histEst = past.history.estimatesAt(
      compareState.frameKey,
      effectivePinnedAt,
    )
    const observations =
      histObs.length > 0
        ? histObs
        : live.poses.observations(compareState.frameKey).map((obs) => ({
            source: obs.source,
            transform: obs.transform,
            observedAt: obs.capturedAt,
            confidence: obs.confidence,
            calibrationRev: obs.calibrationRev,
          }))
    const estimates =
      histEst.length > 0
        ? histEst
        : live.poses.estimates(compareState.frameKey).map((est) => ({
            source: est.source,
            transform: est.transform,
            observedAt: est.capturedAt,
            confidence: est.confidence,
            rule: est.rule,
            inputs: est.inputs,
            flowgraphKey: est.flowgraphKey,
            nodeId: est.nodeId,
          }))
    return comparePosesAt(
      compareState.frameKey,
      effectivePinnedAt,
      observations,
      estimates,
    )
  }, [compareState, effectivePinnedAt, past, live])

  const openCompare = useCallback(
    (frameKey: string) => {
      if (recorders.length > 0) want()
      const at = clock.time() ?? (live.poses.newestCapture() || Date.now())
      setCompareState({ frameKey, pinnedAtMs: at })
    },
    [recorders.length, want, clock, live],
  )
  const repinCompare = useCallback(() => {
    setCompareState((prev) =>
      prev
        ? {
            frameKey: prev.frameKey,
            pinnedAtMs:
              clock.time() ?? (live.poses.newestCapture() || Date.now()),
          }
        : null,
    )
  }, [clock, live])

  const placed = useMemo(
    () =>
      placedView(
        frames.value,
        root,
        live.poses,
        time.kind === 'live' ? null : { clock, history: past.history },
        comparison,
      ),
    [frames.value, root, live, past, clock, time, comparison],
  )

  const flowgraphOverlay = useMemo(
    () =>
      flowgraph.data
        ? resolveFlowgraphOverlay(
            flowgraph.data,
            hostPositionsFromMarkers(placed.markers),
          )
        : null,
    [flowgraph.data, placed.markers],
  )

  // The camera is per tab, so a reload keeps the view. The canvas reads it
  // once, as it mounts, so the Scene opens only once the camera is read.
  const ns = useStateNamespace(['scene'])
  const camera = useStateAtomValue<CameraPose | null>(ns, 'camera', null)
  const pose = camera.value
  const setPose = camera.setValue
  const anchor = frames.value?.rows.get(root)?.frame?.anchor ?? null
  const globe = useGlobeGround(anchor !== null)

  const status = sceneStatus(scene, camera.loading)
  const view = sceneView(
    gl,
    status,
    layer,
    place,
    writer,
    graph.status,
    graph.pin,
    globe.ground,
    flowgraph.status,
  )
  const stopped = stoppedScreen(gl, sceneKey, scene, status, view)
  if (stopped) return stopped
  const splat = splatProps(layer, dispatch)
  const graphLayer = graphProps(graph, view.draggable)
  const presses: Record<ScenePress, () => void> = {
    retry,
    drop,
    cancel: () => press({ type: 'cancel' }),
    retrysave: () => press({ type: 'retrySave' }),
    discard: () => press({ type: 'discard' }),
    retrygraph: graph.retry,
    retryflowgraph: flowgraph.retry,
    retrypin: graph.retryPin,
    discardpin: graph.discardPin,
    reopen: globe.reopen,
  }
  return (
    <div
      className="bg-background relative h-full min-h-0"
      data-layer={layer.kind}
      data-place={place.kind}
      data-placed={placed.markers.length}
      data-graph={graph.status.kind}
      data-graph-nodes={graph.members?.keys.length}
      data-flowgraph={flowgraph.status.kind}
      data-pin={graph.pin.kind}
      data-ground={globe.ground.kind}
    >
      {(splat || graphLayer || flowgraphOverlay || anchor) && world ? (
        <SceneCanvas
          world={world}
          splat={splat}
          graph={graphLayer}
          flowgraph={flowgraphOverlay}
          pose={pose}
          onPose={setPose}
          anchor={anchor}
          onZoomedOut={setZoomedOut}
          ground={groundSession(globe.ground)}
          onAttribution={setAttribution}
          markers={placed.canvasMarkers}
          live={placed.live}
          {...placingProps(place, gizmo)}
          onOpen={openObject}
        />
      ) : null}
      {anchor && zoomedOut ? <AnchorReadout anchor={anchor} /> : null}
      <SceneOverlay
        bottom={attribution}
        view={view}
        worldState={worldState}
        sceneKey={sceneKey}
        placed={placed}
        flowgraphOverlay={flowgraphOverlay}
        notes={placedNotes(placed.unplaced, frames.error?.message)}
        timeBar={
          recorders.length !== 0 ? (
            <TimeBar
              clock={clock}
              state={time}
              history={past.history}
              onWant={want}
            />
          ) : null
        }
        onPress={(button) => presses[button]()}
        onPick={pick}
        onGraph={graph.add}
        onFlowgraph={flowgraph.add}
        comparison={comparison}
        onCompare={openCompare}
        onRepinCompare={repinCompare}
        onCloseCompare={() => setCompareState(null)}
        onPlace={(objectKey) => press({ type: 'place', objectKey })}
        onOpen={openObject}
      />
    </div>
  )
}

// stoppedScreen is what shows in place of the canvas: the Scene's failed
// read, the wait for it, its deletion, or why nothing draws; or null while it
// draws. A deleted Scene shows ObjectViewer's not-found state, which replaces
// this viewer once the object's watch sees the deletion, so the screen reads
// the same whichever watch answers first.
function stoppedScreen(
  gl: boolean,
  sceneKey: string,
  scene: Resource<Scene | null>,
  status: SceneStatus,
  view: SceneView,
) {
  if (gl && status === 'gone') {
    return <ObjectViewerNotFoundState objectKey={sceneKey} />
  }
  if (gl && status === 'failed' && scene.error) {
    return (
      <ViewerStatus
        state="failed"
        message={`Could not read the Scene: ${scene.error.message}`}
        retry={scene.retry}
      />
    )
  }
  if (view.drawing) return null
  return gl && status === 'loading' ? (
    <ViewerStatus state="waiting" what="the Scene" rows={0} />
  ) : (
    <ViewerStatus state="empty" message={view.hint} icon={<LuBox />} />
  )
}

// placingProps are what the placing tool shows on the canvas: the faint dot
// of a placement being written, or the gizmo while placing.
function placingProps(place: PlaceState, gizmo: Object3D) {
  return {
    pending: place.kind === 'pending' ? place.placement : null,
    gizmo: place.kind === 'placing' ? gizmo : null,
  }
}

// splatProps is the splat layer the canvas reads or draws, while loading or
// shown.
function splatProps(
  layer: LayerState,
  onEvent: (event: LayerEvent) => void,
): SplatProps | null {
  if (layer.kind !== 'loading' && layer.kind !== 'shown') return null
  return { splat: layer.splat, attempt: layer.attempt, onEvent }
}

// graphProps is the graph layer the canvas reads or draws, while loading or
// shown.
function graphProps(
  graph: GraphLayerView,
  draggable: boolean,
): GraphProps | null {
  if (graph.status.kind !== 'loading' && graph.status.kind !== 'shown') {
    return null
  }
  return {
    set: graph.members,
    fixed: graph.fixed,
    draggable,
    onDrop: graph.drop,
  }
}

// buttonLabels are the words on each press.
const buttonLabels: Record<SceneButton, string> = {
  open: 'Placed things',
  retry: 'Retry',
  add: 'Choose splat',
  place: 'Place',
  drop: 'Drop here',
  cancel: 'Cancel',
  retrysave: 'Retry save',
  discard: 'Discard',
  addgraph: 'Add graph',
  retrygraph: 'Retry graph',
  addflowgraph: 'Add Flowgraph',
  retryflowgraph: 'Retry Flowgraph',
  flowgraph: 'Flowgraph nodes',
  retrypin: 'Retry pin',
  discardpin: 'Discard pin',
  reopen: 'Reopen globe',
}

// SceneMenu is a press that opens a list instead of acting.
type SceneMenu = Extract<
  SceneButton,
  'open' | 'add' | 'place' | 'addgraph' | 'addflowgraph' | 'flowgraph'
>

// ScenePress is a press that acts.
type ScenePress = Exclude<SceneButton, SceneMenu>

// isMenu reports whether a press opens a list.
function isMenu(button: SceneButton): button is SceneMenu {
  return (
    button === 'open' ||
    button === 'add' ||
    button === 'place' ||
    button === 'addgraph' ||
    button === 'addflowgraph' ||
    button === 'flowgraph'
  )
}

// placedNotes are the lines about placed things the tree cannot show.
function placedNotes(unplaced: number, frameError?: string): string[] {
  const notes: string[] = []
  if (frameError) notes.push(`Could not read the placed things: ${frameError}`)
  if (unplaced === 1) notes.push('1 placed thing is not attached to this room')
  else if (unplaced) {
    notes.push(`${unplaced} placed things are not attached to this room`)
  }
  return notes
}

// SceneOverlay is the line under the canvas: the time bar when a recorder
// stores a track, what the person waits for, and the presses the current
// state allows. A picker stays open only while its press is allowed. It sits
// bottom pixels up, above the globe's attribution, which nothing may cover.
function SceneOverlay({
  bottom,
  view,
  worldState,
  sceneKey,
  placed,
  flowgraphOverlay,
  notes,
  timeBar,
  onPress,
  onPick,
  onGraph,
  onFlowgraph,
  comparison,
  onCompare,
  onRepinCompare,
  onCloseCompare,
  onPlace,
  onOpen,
}: {
  bottom: number
  view: SceneView
  worldState: Resource<IWorldState>
  sceneKey: string
  placed: PlacedView
  flowgraphOverlay: ResolvedFlowgraphOverlay | null
  notes: readonly string[]
  timeBar: ReactNode
  comparison: PoseComparison | null
  onCompare: (frameKey: string) => void
  onRepinCompare: () => void
  onCloseCompare: () => void
  onPress: (button: ScenePress) => void
  onPick: (splat: SplatRef) => void
  onGraph: (typeIds: readonly string[]) => void
  onFlowgraph: (flowgraphKey: string) => void
  onPlace: (objectKey: string) => void
  onOpen: (object: PickedObject) => void
}) {
  const [menu, setMenu] = useState<SceneMenu | null>(null)
  const [dismissedFlowgraphKey, setDismissedFlowgraphKey] = useState<
    string | null
  >(null)
  const open = menu && view.buttons.includes(menu) ? menu : null
  const unplacedOverlay = visibleUnplacedFlowgraph(
    flowgraphOverlay,
    open,
    comparison,
    dismissedFlowgraphKey,
  )
  const hasStatus =
    Boolean(view.hint) || view.buttons.length > 0 || notes.length > 0
  if (!hasStatus && !timeBar && !unplacedOverlay) return null
  const press = (button: SceneButton) => {
    if (!isMenu(button)) onPress(button)
    else setMenu((was) => (was === button ? null : button))
  }
  return (
    <div
      className="bottom-attribution absolute inset-x-0 flex flex-col gap-1 p-3"
      style={{ '--attribution': `${bottom}px` }}
    >
      {timeBar}
      <OverlayStatusBar view={view} notes={notes} open={open} onPress={press} />
      <OverlayInlinePanels
        open={open}
        comparison={comparison}
        unplacedOverlay={unplacedOverlay}
        onRepinCompare={onRepinCompare}
        onCloseCompare={onCloseCompare}
        onDismissFlowgraph={setDismissedFlowgraphKey}
        onOpen={onOpen}
      />
      {open ? (
        <OverlayMenu
          menu={open}
          worldState={worldState}
          sceneKey={sceneKey}
          placed={placed}
          flowgraphOverlay={flowgraphOverlay}
          onClose={() => setMenu(null)}
          onCompare={(frameKey) => {
            setMenu(null)
            onCompare(frameKey)
          }}
          onPick={onPick}
          onGraph={onGraph}
          onFlowgraph={onFlowgraph}
          onPlace={onPlace}
          onOpen={onOpen}
        />
      ) : null}
    </div>
  )
}

function visibleUnplacedFlowgraph(
  overlay: ResolvedFlowgraphOverlay | null,
  open: SceneMenu | null,
  comparison: PoseComparison | null,
  dismissedKey: string | null,
): ResolvedFlowgraphOverlay | null {
  if (open || comparison || !overlay || overlay.unplaced.length === 0) {
    return null
  }
  return dismissedKey === overlay.flowgraphKey ? null : overlay
}

function OverlayStatusBar({
  view,
  notes,
  open,
  onPress,
}: {
  view: SceneView
  notes: readonly string[]
  open: SceneMenu | null
  onPress: (button: SceneButton) => void
}) {
  return (
    <div role="status" className="flex flex-wrap items-center gap-2 text-sm">
      {view.hint ? (
        <span className="text-foreground-alt">{view.hint}</span>
      ) : null}
      {notes.map((note) => (
        <span key={note} className="text-foreground-alt">
          {note}
        </span>
      ))}
      {view.buttons.map((button) => (
        <button
          key={button}
          type="button"
          className="underline"
          aria-expanded={isMenu(button) ? open === button : undefined}
          onClick={() => onPress(button)}
        >
          {buttonLabels[button]}
        </button>
      ))}
    </div>
  )
}

function OverlayInlinePanels({
  open,
  comparison,
  unplacedOverlay,
  onRepinCompare,
  onCloseCompare,
  onDismissFlowgraph,
  onOpen,
}: {
  open: SceneMenu | null
  comparison: PoseComparison | null
  unplacedOverlay: ResolvedFlowgraphOverlay | null
  onRepinCompare: () => void
  onCloseCompare: () => void
  onDismissFlowgraph: (flowgraphKey: string) => void
  onOpen: (object: PickedObject) => void
}) {
  if (comparison && !open) {
    return (
      <ComparePanel
        comparison={comparison}
        onRepin={onRepinCompare}
        onClose={onCloseCompare}
        onOpen={onOpen}
      />
    )
  }
  if (unplacedOverlay) {
    return (
      <FlowgraphPanel
        overlay={unplacedOverlay}
        onOpen={onOpen}
        onClose={() => onDismissFlowgraph(unplacedOverlay.flowgraphKey)}
      />
    )
  }
  return null
}

// OverlayMenu is the open menu over the overlay line: the placed things'
// list or a picker, each closing when it is used.
function OverlayMenu({
  menu,
  worldState,
  sceneKey,
  placed,
  flowgraphOverlay,
  onClose,
  onCompare,
  onPick,
  onGraph,
  onFlowgraph,
  onPlace,
  onOpen,
}: {
  menu: SceneMenu
  worldState: Resource<IWorldState>
  sceneKey: string
  placed: PlacedView
  flowgraphOverlay: ResolvedFlowgraphOverlay | null
  onClose: () => void
  onCompare: (frameKey: string) => void
  onPick: (splat: SplatRef) => void
  onGraph: (typeIds: readonly string[]) => void
  onFlowgraph: (flowgraphKey: string) => void
  onPlace: (objectKey: string) => void
  onOpen: (object: PickedObject) => void
}) {
  const closeAndOpen = (object: PickedObject) => {
    onClose()
    onOpen(object)
  }
  let body: ReactNode
  switch (menu) {
    case 'open':
      body = (
        <PlacedList
          markers={placed.markers}
          onCompare={onCompare}
          onOpen={closeAndOpen}
        />
      )
      break
    case 'addgraph':
      body = (
        <GraphPicker
          onPick={(typeIds) => {
            onClose()
            onGraph(typeIds)
          }}
        />
      )
      break
    case 'addflowgraph':
      body = (
        <FlowgraphPicker
          worldState={worldState}
          onPick={(flowgraphKey) => {
            onClose()
            onFlowgraph(flowgraphKey)
          }}
        />
      )
      break
    case 'flowgraph':
      body = flowgraphOverlay ? (
        <FlowgraphPanel overlay={flowgraphOverlay} onOpen={closeAndOpen} />
      ) : null
      break
    case 'add':
      body = (
        <SplatPicker
          worldState={worldState}
          onPick={(splat) => {
            onClose()
            onPick(splat)
          }}
        />
      )
      break
    case 'place':
      body = (
        <PlacePicker
          worldState={worldState}
          sceneKey={sceneKey}
          placed={placed.objects}
          onPick={(objectKey) => {
            onClose()
            onPlace(objectKey)
          }}
        />
      )
      break
  }
  return (
    <div className="bg-background absolute inset-x-3 bottom-full max-h-72 overflow-auto rounded border p-2">
      {body}
    </div>
  )
}

// typeLabels name the kinds of placed things the list tells apart.
const typeLabels: Record<string, string> = {
  [CameraTypeID]: 'Camera',
  [DeviceTypeID]: 'Device',
  [SpatialTagTypeID]: 'Tag',
}

// liveLabels name each FrameView in the placed things' list.
const liveLabels: Record<FrameView, string> = {
  connecting: 'Connecting',
  live: 'Live',
  stale: 'Not seen',
  ended: 'Stopped',
  offline: 'Offline',
  history: 'Recorded',
  gap: 'Not recorded',
}

// PlacedList lists the things placed in the room, each opening its viewer as
// a click on its marker does. A live thing shows its LiveState, and why its
// track stopped.
function PlacedList({
  markers,
  onCompare,
  onOpen,
}: {
  markers: readonly LabelledMarker[]
  onCompare: (frameKey: string) => void
  onOpen: (object: PickedObject) => void
}) {
  if (markers.length === 0) {
    return (
      <p className="text-foreground-alt text-sm">
        Place puts things in this room.
      </p>
    )
  }
  return (
    <ul aria-label="Placed things" className="flex flex-col gap-1 text-sm">
      {markers.map((marker) => (
        <li key={marker.id} className="flex items-center gap-1">
          <button
            type="button"
            className="hover:bg-background-secondary flex-1 rounded px-2 py-1 text-left"
            onClick={() => onOpen(marker)}
          >
            <span className="flex justify-between gap-2">
              <span>{marker.label}</span>
              <span className="text-foreground-alt">
                {marker.live ? (
                  <span data-live={marker.live} title={marker.liveMessage}>
                    {liveLabels[marker.live]}{' '}
                  </span>
                ) : null}
                {typeLabels[marker.objectType] ?? ''}
              </span>
            </span>
          </button>
          {marker.live ? (
            <button
              type="button"
              className="text-foreground-alt hover:text-foreground shrink-0 px-1.5 py-1 text-xs underline"
              onClick={() => onCompare(marker.frameKey)}
            >
              Compare
            </button>
          ) : null}
        </li>
      ))}
    </ul>
  )
}
