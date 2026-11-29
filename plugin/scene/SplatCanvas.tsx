import { useEffect, useEffectEvent, useMemo, useRef } from 'react'
import { Canvas, useThree } from '@react-three/fiber'
import { TilesPlugin, TilesRenderer } from '3d-tiles-renderer/r3f'
import type { TilesRenderer as Tiles } from '3d-tiles-renderer/three'
import { GaussianSplatPlugin } from '3d-tiles-rendererjs-3dgs-plugin'
import { GaussianSplatRenderer } from 'gaussian-splat-lite'
import {
  Box3,
  Group,
  Mesh,
  MeshBasicMaterial,
  SphereGeometry,
  Vector3,
  type Camera,
  type Matrix4,
  type Object3D,
} from 'three'
import { OrbitControls } from 'three/addons/controls/OrbitControls.js'
import { TransformControls } from 'three/addons/controls/TransformControls.js'

import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

import type { LayerEvent, Placement, SplatRef } from './scene-viewer-state.js'
import {
  readSplatFile,
  TILESET_URL,
  UnixFSSplatPlugin,
  type SplatSourceOptions,
} from './splat-source.js'

// CameraPose is the orbit camera: where it is and the point it orbits.
export interface CameraPose {
  position: [number, number, number]
  target: [number, number, number]
}

// SplatCanvasProps are the splat to draw and where to report its lifecycle.
export interface SplatCanvasProps {
  // world is the Space's World, which holds the splat file.
  world: IWorldState
  // splat names the file.
  splat: SplatRef
  // attempt numbers the read; a new attempt reads the file again.
  attempt: number
  // pose is the saved camera, or null to frame the splat once it loads.
  pose: CameraPose | null
  // onPose saves the camera after each orbit.
  onPose: (pose: CameraPose) => void
  // onEvent reports progress, the splat drawn, or a failed read. It must be
  // stable, such as a reducer dispatch, or each render reads the file again.
  onEvent: (event: LayerEvent) => void
  // markers are the placed frames, each at its matrix in the root frame.
  markers: readonly FrameMarker[]
  // pending is the placement being written, shown until the watch has it.
  pending: Placement | null
  // gizmo is the handle the person moves while placing, or null. The
  // viewer reads its position on Drop.
  gizmo: Object3D | null
}

// FrameMarker is one placed frame the canvas draws.
export interface FrameMarker {
  frameKey: string
  matrix: Matrix4
}

// SplatCanvas draws one splat on demand: it renders a frame only when the
// camera moves, a tile loads or the splat sort finishes, so an idle Scene
// draws nothing.
export function SplatCanvas(props: SplatCanvasProps) {
  return (
    <Canvas
      frameloop="demand"
      dpr={[1, 2]}
      gl={{ antialias: false }}
      camera={{ fov: 50, near: 0.05, far: 2000, position: [0, 2, 8] }}
      aria-label="Scene"
    >
      <SplatScene {...props} />
    </Canvas>
  )
}

// turnToGLB turns the z-up tiles frame back to the splat GLB's y-up frame.
function turnToGLB(tiles: Tiles | null) {
  tiles?.group.rotation.set(-Math.PI / 2, 0, 0)
}

// NO_ARGS is the splat plugin's constructor arguments: its defaults.
const NO_ARGS: [] = []

function SplatScene({
  world,
  splat,
  attempt,
  pose,
  onPose,
  onEvent,
  markers,
  pending,
  gizmo,
}: SplatCanvasProps) {
  const gl = useThree((s) => s.gl)
  const scene = useThree((s) => s.scene)
  const camera = useThree((s) => s.camera)
  const invalidate = useThree((s) => s.invalidate)
  const controls = useOrbit(camera, gl.domElement, invalidate, pose, onPose)
  useMarkers(scene, invalidate, markers, pending)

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

  // Each attempt builds a new source, which reads the file again.
  const source = useMemo<[SplatSourceOptions]>(
    () => [
      {
        read: (signal: AbortSignal) =>
          readSplatFile(world, splat, signal, (loaded, total) =>
            onEvent({ type: 'progress', loaded, total }),
          ),
      },
    ],
    // attempt asks for a fresh read of the same file.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [world, splat, attempt, onEvent],
  )

  // The saved pose wins over framing, including one saved before this load.
  const framed = useRef(pose !== null)
  return (
    <>
      {gizmo ? (
        <Gizmo handle={gizmo} orbit={controls} invalidate={invalidate} />
      ) : null}
      <TilesRenderer
        key={`${splat.objectKey}/${splat.path}/${attempt}`}
        url={TILESET_URL}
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
    </>
  )
}

// MARKER_RADIUS is a placed frame's dot, in meters.
const MARKER_RADIUS = 0.06

// MarkerLayer is the group of dots for placed frames, with a faint dot at
// the placement being written. It keeps one mesh per frame key, so a change
// of the tree touches only the dots it moves, adds or removes.
class MarkerLayer {
  readonly group = new Group()
  private readonly geometry = new SphereGeometry(MARKER_RADIUS, 16, 8)
  private readonly placed = new MeshBasicMaterial({
    color: 0xf5a524,
    depthTest: false,
  })
  private readonly saving = new MeshBasicMaterial({
    color: 0xf5a524,
    transparent: true,
    opacity: 0.45,
    depthTest: false,
  })
  private readonly ghost = this.dot(this.saving)
  private readonly dots = new Map<string, Mesh>()

  // sync moves the dots to markers, adding and removing dots by frame key.
  sync(markers: readonly FrameMarker[]) {
    const seen = new Set<string>()
    for (const marker of markers) {
      seen.add(marker.frameKey)
      let mesh = this.dots.get(marker.frameKey)
      if (!mesh) {
        mesh = this.dot(this.placed)
        mesh.name = marker.frameKey
        mesh.matrixAutoUpdate = false
        this.dots.set(marker.frameKey, mesh)
      }
      mesh.matrix.copy(marker.matrix)
      mesh.matrixWorldNeedsUpdate = true
    }

    // A frame gone from the tree loses its dot.
    for (const [key, mesh] of this.dots) {
      if (seen.has(key)) continue
      this.group.remove(mesh)
      this.dots.delete(key)
    }
  }

  // showPending draws the faint dot at placement, or hides it for null.
  showPending(placement: Placement | null) {
    this.ghost.visible = placement !== null
    if (placement) this.ghost.position.fromArray(placement.position)
  }

  // dispose frees the GPU buffers; three uploads them again if drawn.
  dispose() {
    this.geometry.dispose()
    this.placed.dispose()
    this.saving.dispose()
  }

  // dot adds a mesh drawn over the splat, which does not hide it.
  private dot(material: MeshBasicMaterial): Mesh {
    const mesh = new Mesh(this.geometry, material)
    mesh.renderOrder = 1
    this.group.add(mesh)
    return mesh
  }
}

// useMarkers keeps a MarkerLayer in the scene, matching markers and pending,
// and draws a frame for each change.
function useMarkers(
  scene: Object3D,
  invalidate: () => void,
  markers: readonly FrameMarker[],
  pending: Placement | null,
) {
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
    layer.showPending(pending)
    invalidate()
  }, [layer, markers, pending, invalidate])
}

// Gizmo attaches a move gizmo to handle, starting at the point the camera
// orbits. Orbiting pauses while the gizmo is dragged.
function Gizmo({
  handle,
  orbit,
  invalidate,
}: {
  handle: Object3D
  orbit: OrbitControls
  invalidate: () => void
}) {
  const scene = useThree((s) => s.scene)
  const camera = useThree((s) => s.camera)
  const dom = useThree((s) => s.gl.domElement)
  useEffect(() => {
    handle.position.copy(orbit.target)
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

// useOrbit attaches orbit controls to the canvas. It restores the saved pose
// once, draws a frame on each change, and saves the pose after each orbit.
function useOrbit(
  camera: Camera,
  dom: HTMLElement,
  invalidate: () => void,
  pose: CameraPose | null,
  onPose: (pose: CameraPose) => void,
): OrbitControls {
  const controls = useMemo(() => new OrbitControls(camera, dom), [camera, dom])
  const initial = useRef(pose)
  const save = useEffectEvent(onPose)
  useEffect(() => {
    if (initial.current) {
      camera.position.fromArray(initial.current.position)
      controls.target.fromArray(initial.current.target)
    }
    controls.update()
    const change = () => invalidate()
    const end = () =>
      save({
        position: camera.position.toArray() as CameraPose['position'],
        target: controls.target.toArray() as CameraPose['target'],
      })
    controls.addEventListener('change', change)
    controls.addEventListener('end', end)
    return () => {
      controls.removeEventListener('change', change)
      controls.removeEventListener('end', end)
      controls.dispose()
    }
  }, [camera, controls, invalidate])
  return controls
}

// BoundedObject is a splat mesh, which knows the box of its Gaussian centers.
interface BoundedObject extends Object3D {
  getBoundingBox(centersOnly?: boolean, target?: Box3): Box3
}

// frameSplat points the camera at the middle of the splat from far enough
// back to see the room.
function frameSplat(scene: Object3D, camera: Camera, controls: OrbitControls) {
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
  controls.target.copy(center)
  camera.position
    .copy(center)
    .add(new Vector3(0, 0.35, 1).normalize().multiplyScalar(radius))
  controls.update()
}

function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}
