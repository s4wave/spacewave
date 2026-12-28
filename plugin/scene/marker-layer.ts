import {
  ConeGeometry,
  DoubleSide,
  Group,
  Matrix4,
  Mesh,
  MeshBasicMaterial,
  PlaneGeometry,
  SphereGeometry,
  type Camera,
  type Raycaster,
} from 'three'

import type { FramePose } from './frame-tree.js'
import type { FrameView } from './live-poses.js'
import type { ProbeMarker } from './scene-probe.js'
import type { Placement } from './scene-viewer-state.js'

// MarkerShape is how a placed object draws: a dot, a camera's frustum, or a
// tag's square of its printed edge in meters.
export type MarkerShape =
  | { kind: 'dot' }
  | { kind: 'frustum' }
  | { kind: 'square'; size: number }

// PickedObject is the object a marker stands for.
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
  // shape is how the marker draws.
  shape: MarkerShape
  // live is what a tracked frame shows: draws dimmed when live poses are not
  // live, draws as stored history, and hides in a gap. Undefined for a frame
  // no pose track moves.
  live?: FrameView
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
export class MarkerLayer {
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
        world: [world[12]!, world[13]!, world[14]!],
        view: [v[12]!, v[13]!, v[14]!],
        view32: [Math.fround(v[12]!), Math.fround(v[13]!), Math.fround(v[14]!)],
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
