import { useEffect, useEffectEvent, useMemo, useRef } from 'react'
import {
  addAfterEffect,
  Canvas,
  createPortal,
  useFrame,
  useThree,
} from '@react-three/fiber'
import { TilesPlugin, TilesRenderer } from '3d-tiles-renderer/r3f'
import type { TilesRenderer as Tiles } from '3d-tiles-renderer/three'
import { GaussianSplatPlugin } from '3d-tiles-rendererjs-3dgs-plugin'
import { GaussianSplatRenderer } from 'gaussian-splat-lite'
import {
  Box3,
  ConeGeometry,
  DoubleSide,
  Group,
  Matrix4,
  Mesh,
  MeshBasicMaterial,
  PlaneGeometry,
  Raycaster,
  SphereGeometry,
  Vector2,
  Vector3,
  type Camera,
  type Object3D,
} from 'three'
import { TransformControls } from 'three/addons/controls/TransformControls.js'

import type { GeodeticAnchor } from '@s4wave/sdk/scene/scene.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

import type { FramePose } from './frame-tree.js'
import type { FrameView } from './live-poses.js'
import { sceneProbe, type ProbeMarker } from './scene-probe.js'

import { GlobeAttributionOverlay } from './GlobeAttribution.js'
import { GLOBE_ROOT, GlobeTilesPlugin } from './globe-tiles.js'
import { useGraph, type GraphLayer, type GraphProps } from './graph-view.js'
import {
  disposeGlobe,
  globeControls,
  globeGroup,
  orbitControls,
  placeGlobe,
  type SceneControls,
} from './scene-controls.js'
import type {
  GlobeSession,
  LayerEvent,
  Placement,
  SplatRef,
} from './scene-viewer-state.js'
import {
  readSplatFile,
  splatURL,
  UnixFSSplatPlugin,
  type SplatSourceOptions,
} from './splat-source.js'

// CameraPose is the orbit camera: where it is and the point it orbits.
export interface CameraPose {
  position: [number, number, number]
  target: [number, number, number]
}

// SplatProps are the splat to draw and where to report its lifecycle.
export interface SplatProps {
  // splat names the file.
  splat: SplatRef
  // attempt numbers the read; a new attempt reads the file again.
  attempt: number
  // onEvent reports progress, the splat drawn, or a failed read. It must be
  // stable, such as a reducer dispatch, or each render reads the file again.
  onEvent: (event: LayerEvent) => void
}

// SceneCanvasProps are the layers to draw, the placed things, and where to
// report the camera and the presses.
export interface SceneCanvasProps {
  // world is the Space's World, which holds the splat file.
  world: IWorldState
  // splat is the splat layer being read or drawn, or null.
  splat: SplatProps | null
  // graph is the graph layer being read or drawn, or null.
  graph: GraphProps | null
  // pose is the saved camera, or null to frame the splat once it loads.
  pose: CameraPose | null
  // onPose saves the camera after each orbit.
  onPose: (pose: CameraPose) => void
  // anchor is the root frame's place on the Earth, or null. An anchored
  // Scene draws the globe around the room and zooms out to it.
  anchor: GeodeticAnchor | null
  // ground is the open globe session whose provider tiles draw the ground
  // around an anchored Scene, or null for the bare ellipsoid.
  ground: GlobeSession | null
  // onAttribution reports the height of the ground's attribution at the
  // canvas's bottom right, 0 when none shows, so the viewer keeps its overlay
  // above it. It must be stable, such as a state setter.
  onAttribution: (height: number) => void
  // markers are the placed frames, each at its matrix in the root frame.
  markers: readonly FrameMarker[]
  // live moves the markers of live frames between renders, or is null when
  // no marker is under a live frame.
  live: LiveMatrices | null
  // pending is the placement being written, shown until the watch has it.
  pending: Placement | null
  // gizmo is the handle the person moves while placing, or null. The
  // viewer reads its position on Drop.
  gizmo: Object3D | null
  // onOpen opens the object of a clicked marker or graph node. Clicks pick
  // nothing while the gizmo is shown.
  onOpen: (object: PickedObject) => void
}

// MarkerShape is how a placed object draws: a Camera as a frustum looking
// down its frame's -Z axis, a SpatialTag as a square of its printed size in
// its frame's XY plane, and anything else as a dot.
export type MarkerShape =
  | { kind: 'frustum' }
  | { kind: 'square'; size: number }
  | { kind: 'dot' }

// PickedObject is the object a marker stands for, which a click opens.
export interface PickedObject {
  objectKey: string
  objectType: string
}

// FrameMarker is one placed object the canvas draws at its frame.
export interface FrameMarker extends PickedObject {
  // id is unique per frame and object.
  id: string
  // frameKey is the frame the object is placed in.
  frameKey: string
  // matrix is the frame's pose in the root frame.
  matrix: Matrix4
  shape: MarkerShape
  // live is what a frame under a live frame shows: the marker dims while
  // live poses are not live, draws as stored history, and hides in a gap.
  // Undefined for a frame no pose track moves.
  live?: FrameView
}

// LiveMatrices are the root-frame matrices of the frames pose tracks move.
export interface LiveMatrices {
  // subscribe calls onChange after a pose or the shown time moves; it
  // returns the unsubscribe.
  subscribe(onChange: () => void): () => void
  // matrices composes the moved frames' matrices at the shown time: the
  // newest poses when live, the stored history when scrubbed, null for a
  // frame with no pose then.
  matrices(): ReadonlyMap<string, FramePose>
  // capturedAt is the newest shown pose's capture time in milliseconds since
  // the epoch, or 0 when the shown poses are stored history.
  capturedAt(): number
}

// SceneCanvas draws a Scene's layers and placed things on demand: it renders
// a frame only when the camera moves, a tile loads, the splat sort finishes
// or the graph layout ticks, so an idle Scene draws nothing.
export function SceneCanvas(props: SceneCanvasProps) {
  return (
    <Canvas
      frameloop="demand"
      dpr={[1, 2]}
      gl={{ antialias: false }}
      camera={{ fov: 50, near: 0.05, far: 2000, position: [0, 2, 8] }}
      aria-label="Scene"
    >
      <SceneContent {...props} />
    </Canvas>
  )
}

// turnToGLB turns the z-up tiles frame back to the splat GLB's y-up frame.
function turnToGLB(tiles: Tiles | null) {
  tiles?.group.rotation.set(-Math.PI / 2, 0, 0)
}

// NO_ARGS is the splat plugin's constructor arguments: its defaults.
const NO_ARGS: [] = []

// SceneContent is the canvas's scene: the orbit, the markers, the gizmo
// while placing, and the splat and graph layers that are set.
function SceneContent({
  world,
  splat,
  graph,
  pose,
  onPose,
  anchor,
  ground,
  onAttribution,
  markers,
  live,
  pending,
  gizmo,
  onOpen,
}: SceneCanvasProps) {
  const gl = useThree((s) => s.gl)
  const scene = useThree((s) => s.scene)
  const camera = useThree((s) => s.camera)
  const invalidate = useThree((s) => s.invalidate)
  const [controls, globe] = useControls(
    camera,
    gl.domElement,
    scene,
    invalidate,
    pose,
    onPose,
    anchor,
  )
  const markerLayer = useMarkers(scene, invalidate, markers, live, pending)
  useSceneProbe(camera, markerLayer, live)
  const graphLayer = useGraph(
    scene,
    camera,
    gl.domElement,
    invalidate,
    controls,
    graph,
    CLICK_SLOP,
    onOpen,
  )
  useClickPick(
    camera,
    gl.domElement,
    gizmo === null,
    markerLayer,
    graphLayer,
    onOpen,
  )

  // The saved pose wins over framing, including one saved before this load.
  const framed = useRef(pose !== null)
  return (
    <>
      {gizmo ? (
        <Gizmo handle={gizmo} orbit={controls} invalidate={invalidate} />
      ) : null}
      {splat ? (
        <SplatTiles
          world={world}
          {...splat}
          framed={framed}
          controls={controls}
        />
      ) : null}
      {globe && ground
        ? createPortal(
            <GroundTiles session={ground} onAttribution={onAttribution} />,
            globe,
          )
        : null}
    </>
  )
}

// SplatTiles draws the splat layer: a tileset it streams tile by tile, or
// one splat file as a one-tile tileset.
function SplatTiles({
  world,
  splat,
  attempt,
  onEvent,
  framed,
  controls,
}: SplatProps & {
  world: IWorldState
  framed: { current: boolean }
  controls: SceneControls
}) {
  const gl = useThree((s) => s.gl)
  const scene = useThree((s) => s.scene)
  const camera = useThree((s) => s.camera)
  const invalidate = useThree((s) => s.invalidate)

  // The splat renderer sorts off the frame and asks for a frame when done.
  const splats = useMemo(
    () => new GaussianSplatRenderer({ renderer: gl, onDirty: invalidate }),
    [gl, invalidate],
  )
  useEffect(() => {
    scene.add(splats)
    return () => {
      scene.remove(splats)
      splats.dispose()
    }
  }, [scene, splats])

  // Each attempt builds a new source, which reads the files again. Progress
  // sums the bytes of every file read so far: the one splat file, or a
  // tileset and the tiles in view.
  const source = useMemo<[SplatSourceOptions]>(
    () => {
      const sizes = new Map<string, [loaded: number, total: number]>()
      const report = () => {
        let loaded = 0
        let total = 0
        for (const [l, t] of sizes.values()) {
          loaded += l
          total += t
        }
        onEvent({ type: 'progress', loaded, total })
      }
      return [
        {
          read: (path: string, signal: AbortSignal) =>
            readSplatFile(world, splat.objectKey, path, signal, (l, t) => {
              sizes.set(path, [l, t])
              report()
            }),
        },
      ]
    },
    // attempt asks for a fresh read of the same file.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [world, splat, attempt, onEvent],
  )
  return (
    <TilesRenderer
      key={`${splat.objectKey}/${splat.path}/${attempt}`}
      url={splatURL(splat.path)}
      ref={turnToGLB}
      onLoadModel={(event: { scene: Object3D }) => {
        if (!framed.current) {
          framed.current = true
          frameSplat(event.scene, camera, controls)
        }
        onEvent({ type: 'shown' })
        invalidate()
      }}
      onLoadError={(event: { error: unknown }) =>
        onEvent({ type: 'readFailed', message: errorMessage(event.error) })
      }
    >
      <TilesPlugin plugin={UnixFSSplatPlugin} args={source} />
      <TilesPlugin plugin={GaussianSplatPlugin} args={NO_ARGS} />
    </TilesRenderer>
  )
}

// GroundTiles draws the provider's ground through one globe session, in the
// globe group's Earth-centered coordinates, with the provider's attributions
// over the canvas's bottom right. A new session is a new renderer, since its
// tile URLs carry the session; the old one's tiles stay drawn until the new
// one replaces it.
function GroundTiles({
  session,
  onAttribution,
}: {
  session: GlobeSession
  onAttribution: (height: number) => void
}) {
  const args = useMemo<[GlobeSession]>(() => [session], [session])
  return (
    <TilesRenderer key={session.ticket} url={GLOBE_ROOT}>
      <TilesPlugin plugin={GlobeTilesPlugin} args={args} />
      <GlobeAttributionOverlay onHeight={onAttribution} />
    </TilesRenderer>
  )
}

// MARKER_RADIUS is a placed frame's dot, in meters.
const MARKER_RADIUS = 0.06

// FRUSTUM_DEPTH and FRUSTUM_RADIUS size a Camera's marker, in meters.
const FRUSTUM_DEPTH = 0.2
const FRUSTUM_RADIUS = 0.14

// frustumGeometry is an open four-sided pyramid with its apex at the origin
// and its square base FRUSTUM_DEPTH down -Z, edges along X and Y.
function frustumGeometry(): ConeGeometry {
  const geometry = new ConeGeometry(FRUSTUM_RADIUS, FRUSTUM_DEPTH, 4, 1, true)
  geometry.rotateY(Math.PI / 4)
  geometry.rotateX(Math.PI / 2)
  geometry.translate(0, 0, -FRUSTUM_DEPTH / 2)
  return geometry
}

// DrawnMarker is a marker's mesh and what it stands for.
interface DrawnMarker extends PickedObject {
  mesh: Mesh
  kind: MarkerShape['kind']
  frameKey: string
  shape: MarkerShape
}

// MarkerLayer is the group of placed objects' markers, with a faint dot at
// the placement being written. It keeps one mesh per marker id, so a change
// of the tree touches only the markers it moves, adds or removes. Markers
// draw over the splat, which never hides them.
class MarkerLayer {
  readonly group = new Group()
  private readonly geometries = {
    dot: new SphereGeometry(MARKER_RADIUS, 16, 8),
    frustum: frustumGeometry(),
    square: new PlaneGeometry(1, 1),
  }
  private readonly materials = {
    dot: new MeshBasicMaterial({ color: 0xf5a524, depthTest: false }),
    frustum: new MeshBasicMaterial({
      color: 0x4aa3ff,
      wireframe: true,
      depthTest: false,
    }),
    square: new MeshBasicMaterial({
      color: 0xffffff,
      side: DoubleSide,
      depthTest: false,
    }),
  }
  // dimmed are the materials of a live marker that is not live: stale,
  // connecting, ended or offline, holding its last spot.
  private readonly dimmed = {
    dot: dim(this.materials.dot),
    frustum: dim(this.materials.frustum),
    square: dim(this.materials.square),
  }
  private readonly saving = new MeshBasicMaterial({
    color: 0xf5a524,
    transparent: true,
    opacity: 0.45,
    depthTest: false,
  })
  private readonly ghost = this.mesh('dot', this.saving)
  private readonly drawn = new Map<string, DrawnMarker>()
  private readonly size = new Matrix4()
  // moves counts the calls to move, so a reader can tell a frame drawn after
  // a live move from one drawn before it.
  moves = 0

  // sync moves the markers to markers, adding, replacing and removing
  // meshes by id.
  sync(markers: readonly FrameMarker[]) {
    const seen = new Set<string>()
    for (const marker of markers) {
      seen.add(marker.id)
      const { kind } = marker.shape
      let drawn = this.drawn.get(marker.id)
      if (drawn?.kind !== kind) {
        if (drawn) this.group.remove(drawn.mesh)
        const mesh = this.mesh(kind, this.materials[kind])
        mesh.name = marker.id
        mesh.matrixAutoUpdate = false
        drawn = {
          mesh,
          kind,
          objectKey: '',
          objectType: '',
          frameKey: '',
          shape: marker.shape,
        }
        this.drawn.set(marker.id, drawn)
      }
      drawn.objectKey = marker.objectKey
      drawn.objectType = marker.objectType
      drawn.frameKey = marker.frameKey
      drawn.shape = marker.shape
      const dimmed =
        marker.live !== undefined &&
        marker.live !== 'live' &&
        marker.live !== 'history'
      drawn.mesh.material = (dimmed ? this.dimmed : this.materials)[kind]
      drawn.mesh.visible = marker.live !== 'gap'
      this.place(drawn, marker.matrix)
    }

    // An object gone from the tree loses its marker.
    for (const [id, drawn] of this.drawn) {
      if (seen.has(id)) continue
      this.group.remove(drawn.mesh)
      this.drawn.delete(id)
    }
  }

  // move places the markers of the frames matrices holds, between syncs,
  // and hides those it holds no pose for.
  move(matrices: ReadonlyMap<string, FramePose>) {
    this.moves++
    for (const drawn of this.drawn.values()) {
      const matrix = matrices.get(drawn.frameKey)
      if (matrix === undefined) continue
      drawn.mesh.visible = matrix !== null
      if (matrix) this.place(drawn, matrix)
    }
  }

  // place sets a marker's mesh to its frame's matrix, scaled to its shape.
  private place(drawn: DrawnMarker, matrix: Matrix4) {
    drawn.mesh.matrix.copy(matrix)
    if (drawn.shape.kind === 'square') {
      const edge = drawn.shape.size
      drawn.mesh.matrix.multiply(this.size.makeScale(edge, edge, 1))
    }
    drawn.mesh.matrixWorldNeedsUpdate = true
  }

  // probe reads each marker's drawn position for a browser test: in the
  // world, and relative to camera as three's 64-bit model-view product
  // gives it and as the GPU's 32-bit uniform holds it.
  probe(camera: Camera): ProbeMarker[] {
    const view = new Matrix4()
    const out: ProbeMarker[] = []
    for (const [id, drawn] of this.drawn) {
      const world = drawn.mesh.matrixWorld.elements
      view.multiplyMatrices(camera.matrixWorldInverse, drawn.mesh.matrixWorld)
      const v = view.elements
      out.push({
        id,
        frameKey: drawn.frameKey,
        world: [world[12], world[13], world[14]],
        view: [v[12], v[13], v[14]],
        view32: [Math.fround(v[12]), Math.fround(v[13]), Math.fround(v[14])],
      })
    }
    return out
  }

  // showPending draws the faint dot at placement, or hides it for null.
  showPending(placement: Placement | null) {
    this.ghost.visible = placement !== null
    if (placement) this.ghost.position.fromArray(placement.position)
  }

  // pick returns the object of the nearest marker ray hits and how far
  // along the ray, or null.
  pick(ray: Raycaster): (PickedObject & { distance: number }) | null {
    const meshes = [...this.drawn.values()]
      .map((drawn) => drawn.mesh)
      .filter((mesh) => mesh.visible)
    const hit = ray.intersectObjects(meshes, false)[0]
    const drawn = hit ? this.drawn.get(hit.object.name) : undefined
    return drawn && hit
      ? {
          objectKey: drawn.objectKey,
          objectType: drawn.objectType,
          distance: hit.distance,
        }
      : null
  }

  // dispose frees the GPU buffers; three uploads them again if drawn.
  dispose() {
    for (const geometry of Object.values(this.geometries)) geometry.dispose()
    for (const material of Object.values(this.materials)) material.dispose()
    for (const material of Object.values(this.dimmed)) material.dispose()
    this.saving.dispose()
  }

  // mesh adds a mesh of shape kind, drawn after the splat.
  private mesh(kind: MarkerShape['kind'], material: MeshBasicMaterial): Mesh {
    const mesh = new Mesh(this.geometries[kind], material)
    mesh.renderOrder = 1
    this.group.add(mesh)
    return mesh
  }
}

// dim is a see-through copy of a marker material.
function dim(material: MeshBasicMaterial): MeshBasicMaterial {
  const copy = material.clone()
  copy.transparent = true
  copy.opacity = 0.35
  return copy
}

// CLICK_SLOP is how far, in CSS pixels, a press may move and still be a
// click rather than an orbit.
const CLICK_SLOP = 4

// useMarkers keeps a MarkerLayer in the scene, matching markers and pending,
// and draws a frame for each change. Live poses move their markers at most
// once per display frame, however fast they arrive.
function useMarkers(
  scene: Object3D,
  invalidate: () => void,
  markers: readonly FrameMarker[],
  live: LiveMatrices | null,
  pending: Placement | null,
): MarkerLayer {
  const layer = useMemo(() => new MarkerLayer(), [])
  useEffect(() => {
    scene.add(layer.group)
    return () => {
      scene.remove(layer.group)
      layer.dispose()
    }
  }, [scene, layer])
  useEffect(() => {
    layer.sync(markers)
    if (live) layer.move(live.matrices())
    layer.showPending(pending)
    invalidate()
  }, [layer, markers, live, pending, invalidate])
  useEffect(() => {
    if (!live) return
    let frame = 0
    const draw = () => {
      frame = 0
      layer.move(live.matrices())
      invalidate()
    }
    const unsubscribe = live.subscribe(() => {
      if (!frame) frame = requestAnimationFrame(draw)
    })
    return () => {
      unsubscribe()
      cancelAnimationFrame(frame)
    }
  }, [layer, live, invalidate])
  return layer
}

// useSceneProbe fills a browser test's scene probe, when the page set one in
// a development build: the drawn markers, and for each rendered frame that
// moved a live marker, the time since the newest pose's capture.
function useSceneProbe(
  camera: Camera,
  layer: MarkerLayer,
  live: LiveMatrices | null,
) {
  useEffect(() => {
    const probe = sceneProbe()
    if (!probe) return
    probe.markers = () => layer.probe(camera)
    return () => {
      delete probe.markers
    }
  }, [camera, layer])
  useEffect(() => {
    const probe = sceneProbe()
    if (!probe || !live) return
    let moves = layer.moves
    return addAfterEffect(() => {
      if (layer.moves === moves) return
      moves = layer.moves
      const capturedAt = live.capturedAt()
      if (!capturedAt) return
      ;(probe.captureToDrawn ??= []).push(Date.now() - capturedAt)
    })
  }, [layer, live])
}

// useClickPick opens what a click lands on while pickable: the nearer of the
// marker the ray through the click hits and the graph node drawn under it. A
// press and release within CLICK_SLOP is a click.
function useClickPick(
  camera: Camera,
  dom: HTMLElement,
  pickable: boolean,
  markers: MarkerLayer,
  graph: GraphLayer | null,
  onOpen: (object: PickedObject) => void,
) {
  const open = useEffectEvent(onOpen)
  useEffect(() => {
    if (!pickable) return
    const ray = new Raycaster()
    let down: Vector2 | null = null
    const press = (event: PointerEvent) => {
      down =
        event.button === 0 ? new Vector2(event.clientX, event.clientY) : null
    }
    const release = (event: PointerEvent) => {
      const at = new Vector2(event.clientX, event.clientY)
      const from = down
      down = null
      if (!from || from.distanceTo(at) > CLICK_SLOP) return
      const rect = dom.getBoundingClientRect()
      ray.setFromCamera(
        new Vector2(
          ((at.x - rect.left) / rect.width) * 2 - 1,
          -((at.y - rect.top) / rect.height) * 2 + 1,
        ),
        camera,
      )
      const marker = markers.pick(ray)
      const node = graph?.pick(camera, dom, at) ?? null
      const picked =
        marker && (!node || marker.distance <= node.distance) ? marker : node
      if (picked) {
        open({ objectKey: picked.objectKey, objectType: picked.objectType })
      }
    }
    dom.addEventListener('pointerdown', press)
    dom.addEventListener('pointerup', release)
    return () => {
      dom.removeEventListener('pointerdown', press)
      dom.removeEventListener('pointerup', release)
    }
  }, [pickable, camera, dom, markers, graph])
}

// Gizmo attaches a move gizmo to handle, starting at the point the camera
// turns about. The camera holds still while the gizmo is dragged.
function Gizmo({
  handle,
  orbit,
  invalidate,
}: {
  handle: Object3D
  orbit: SceneControls
  invalidate: () => void
}) {
  const scene = useThree((s) => s.scene)
  const camera = useThree((s) => s.camera)
  const dom = useThree((s) => s.gl.domElement)
  useEffect(() => {
    orbit.focus(handle.position)
    const gizmo = new TransformControls(camera, dom)
    const change = () => invalidate()
    const dragging = (event: { value: unknown }) => {
      orbit.enabled = !event.value
    }
    gizmo.addEventListener('change', change)
    gizmo.addEventListener('dragging-changed', dragging)
    scene.add(handle)
    gizmo.attach(handle)
    const helper = gizmo.getHelper()
    scene.add(helper)
    invalidate()
    return () => {
      gizmo.removeEventListener('change', change)
      gizmo.removeEventListener('dragging-changed', dragging)
      gizmo.detach()
      scene.remove(helper, handle)
      gizmo.dispose()
      orbit.enabled = true
      invalidate()
    }
  }, [handle, orbit, camera, dom, scene, invalidate])
  return null
}

// useControls attaches the Scene's camera controls to the canvas: an orbit,
// or GlobeControls with the Earth placed around the room while the root
// frame is anchored. It restores the saved pose once, draws a frame on each
// change, and saves the pose after each gesture. Anchoring or clearing the
// anchor swaps the controls and leaves the camera where it is. It returns the
// controls and the globe group, null while the root has no anchor.
function useControls(
  camera: Camera,
  dom: HTMLElement,
  scene: Object3D,
  invalidate: () => void,
  pose: CameraPose | null,
  onPose: (pose: CameraPose) => void,
  anchor: GeodeticAnchor | null,
): [SceneControls, Group | null] {
  const anchored = anchor !== null
  const globe = useMemo(() => (anchored ? globeGroup() : null), [anchored])
  const controls = useMemo(
    () =>
      globe
        ? globeControls(camera, dom, scene, globe)
        : orbitControls(camera, dom),
    [camera, dom, scene, globe],
  )

  // The Earth joins the scene while the root is anchored, and moves with
  // each anchor the watch delivers.
  useEffect(() => {
    if (!globe) return
    scene.add(globe)
    return () => {
      scene.remove(globe)
      disposeGlobe(globe)
    }
  }, [scene, globe])
  useEffect(() => {
    if (!globe || !anchor) return
    placeGlobe(globe, anchor)
    invalidate()
  }, [globe, anchor, invalidate])

  const initial = useRef(pose)
  const save = useEffectEvent(onPose)
  useEffect(() => {
    if (initial.current) {
      controls.look(
        new Vector3().fromArray(initial.current.position),
        new Vector3().fromArray(initial.current.target),
      )
      initial.current = null
    }
    const focus = new Vector3()
    const unsubscribe = controls.subscribe(invalidate, () =>
      save({
        position: camera.position.toArray() as CameraPose['position'],
        target: controls.focus(focus).toArray() as CameraPose['target'],
      }),
    )
    invalidate()
    return () => {
      unsubscribe()
      controls.dispose()
    }
  }, [camera, controls, invalidate])

  // GlobeControls applies its input once per drawn frame, before the
  // frame renders.
  useFrame(() => controls.update(), -1)
  return [controls, globe]
}

// BoundedObject is a splat mesh, which knows the box of its Gaussian centers.
interface BoundedObject extends Object3D {
  getBoundingBox(centersOnly?: boolean, target?: Box3): Box3
}

// frameSplat points the camera at the middle of the splat from far enough
// back to see the room.
function frameSplat(scene: Object3D, camera: Camera, controls: SceneControls) {
  scene.updateWorldMatrix(true, true)
  const box = new Box3()
  const part = new Box3()
  scene.traverse((object) => {
    if (!('getBoundingBox' in object)) return
    ;(object as BoundedObject).getBoundingBox(true, part)
    box.union(part.applyMatrix4(object.matrixWorld))
  })
  if (box.isEmpty()) return
  const center = box.getCenter(new Vector3())
  const radius = box.getSize(new Vector3()).length() / 2
  controls.look(
    center
      .clone()
      .add(new Vector3(0, 0.35, 1).normalize().multiplyScalar(radius)),
    center,
  )
}

function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}
