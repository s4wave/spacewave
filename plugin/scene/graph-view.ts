import {
  useEffect,
  useEffectEvent,
  useState,
  useSyncExternalStore,
} from 'react'
import {
  BufferAttribute,
  BufferGeometry,
  DataTexture,
  Group,
  LineBasicMaterial,
  LineSegments,
  Plane,
  Points,
  PointsMaterial,
  Raycaster,
  Vector2,
  Vector3,
  type Camera,
  type Object3D,
} from 'three'

import { CameraTypeID } from '@s4wave/sdk/camera/camera_typeid.pb.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import { FlowgraphTypeID } from '@s4wave/sdk/flowgraph/flowgraph_typeid.pb.js'
import {
  SceneTypeID,
  SpatialTagTypeID,
} from '@s4wave/sdk/scene/scene_typeid.pb.js'
import type { KeyedSet } from '@s4wave/sdk/world/entity-set.js'

import type { SceneControls } from './scene-controls.js'
import {
  GraphSlots,
  type LayoutRequest,
  type LayoutTick,
  type Point,
} from './graph-layout.js'
import type { GraphNode } from './graph-source.js'

// GraphProps are the graph layer the canvas draws: its members, the members
// held at a point, whether a node can be dragged, and where a drag ends.
export interface GraphProps {
  // set is the watched members, or null while the first read runs.
  set: KeyedSet<GraphNode> | null
  // fixed holds the pinned members, the pin being written among them.
  fixed: ReadonlyMap<string, Point>
  // draggable is true when a drag pins the node it moves.
  draggable: boolean
  // onDrop reports where a dragged node was let go.
  onDrop: (key: string, at: Point) => void
}

// GraphPick is the member a press is on, how far from the camera, and its
// slot.
export interface GraphPick {
  objectKey: string
  objectType: string
  distance: number
  slot: number
}

// typeColors color each node by its type; any other type draws gray.
const typeColors: Record<string, number> = {
  [FlowgraphTypeID]: 0x4aa3ff,
  [DeviceTypeID]: 0xf5a524,
  [CameraTypeID]: 0x45d483,
  [SpatialTagTypeID]: 0xffffff,
  [SceneTypeID]: 0xc77dff,
}
const otherColor = 0x9a9a9a

// NODE_SIZE is a node's dot, in meters.
const NODE_SIZE = 0.08

// PICK_RADIUS is how near, in CSS pixels, a press must land to a node to
// pick it.
const PICK_RADIUS = 10

// dotTexture is a round sprite, which turns each square point into a dot.
function dotTexture(): DataTexture {
  const size = 32
  const data = new Uint8Array(size * size * 4)
  for (let y = 0; y < size; y++) {
    for (let x = 0; x < size; x++) {
      const dx = x + 0.5 - size / 2
      const dy = y + 0.5 - size / 2
      const i = (y * size + x) * 4
      data[i] = data[i + 1] = data[i + 2] = 255
      data[i + 3] = dx * dx + dy * dy <= (size / 2) ** 2 ? 255 : 0
    }
  }
  const texture = new DataTexture(data, size, size)
  texture.needsUpdate = true
  return texture
}

// GraphLayer draws a graph layer: a dot per member and a line per edge
// between members, placed by the force layout in a worker. It keeps one
// slot per member and edge, so a change of the members sends the worker only
// what changed, and a tick copies the worker's positions into the geometry
// and hands the buffers back.
export class GraphLayer {
  readonly group = new Group()
  private readonly slots = new GraphSlots()
  private readonly worker = new Worker(
    new URL('./graph-layout.worker.ts', import.meta.url),
    { type: 'module' },
  )
  private readonly nodeGeometry = new BufferGeometry()
  private readonly linkGeometry = new BufferGeometry()
  private readonly texture = dotTexture()
  private readonly nodeMaterial = new PointsMaterial({
    size: NODE_SIZE,
    vertexColors: true,
    map: this.texture,
    alphaTest: 0.5,
  })
  private readonly linkMaterial = new LineBasicMaterial({
    color: 0x9a9a9a,
    transparent: true,
    opacity: 0.4,
  })
  private positions = new Float32Array(0)
  private colors = new Float32Array(0)
  private links = new Float32Array(0)
  private readonly color = new Vector3()

  constructor(private readonly invalidate: () => void) {
    const points = new Points(this.nodeGeometry, this.nodeMaterial)
    const lines = new LineSegments(this.linkGeometry, this.linkMaterial)
    // A free slot holds NaN, which no bounding volume can hold.
    points.frustumCulled = lines.frustumCulled = false
    this.group.add(lines, points)
    this.worker.onmessage = (event: MessageEvent<LayoutTick>) =>
      this.tick(event.data)
  }

  // sync moves the drawing to the watched members and the fixed points.
  sync(set: KeyedSet<GraphNode>, fixed: ReadonlyMap<string, Point>): void {
    const change = this.slots.sync(set, fixed)
    if (!change) return
    this.grow()
    for (const [slot, type] of change.typed) this.paint(slot, type)
    this.nodeGeometry.getAttribute('color').needsUpdate = true
    this.post(change.update)
  }

  // fix holds the node at slot at a point while it is dragged.
  fix(slot: number, at: Point): void {
    this.post({
      type: 'update',
      nodeCapacity: this.slots.nodeCapacity,
      linkCapacity: this.slots.linkCapacity,
      remove: [],
      removeLinks: [],
      add: [],
      addLinks: [],
      fix: [{ slot, at }],
    })
  }

  // drag keeps the layout moving while a node is dragged.
  drag(active: boolean): void {
    this.post({ type: 'drag', active })
  }

  // position returns the drawn position of the node at slot.
  position(slot: number, out: Vector3): Vector3 {
    return out.fromArray(this.positions, slot * 3)
  }

  // pick returns the member nearest the camera of those drawn within
  // PICK_RADIUS of the press at pixel, or null. It projects every slot,
  // once per press.
  pick(camera: Camera, dom: HTMLElement, pixel: Vector2): GraphPick | null {
    const rect = dom.getBoundingClientRect()
    const at = new Vector3()
    let best: GraphPick | null = null
    for (let slot = 0; slot * 3 < this.positions.length; slot++) {
      const key = this.slots.key(slot)
      if (!key || Number.isNaN(this.positions[slot * 3])) continue
      this.position(slot, at)
      const distance = at.distanceTo(camera.position)
      at.project(camera)
      if (at.z < -1 || at.z > 1) continue
      const x = ((at.x + 1) / 2) * rect.width + rect.left
      const y = ((1 - at.y) / 2) * rect.height + rect.top
      if (Math.hypot(x - pixel.x, y - pixel.y) > PICK_RADIUS) continue
      if (best && best.distance <= distance) continue
      best = {
        objectKey: key,
        objectType: this.slots.type(slot),
        distance,
        slot,
      }
    }
    return best
  }

  // dispose stops the layout and frees the GPU buffers.
  dispose(): void {
    this.worker.terminate()
    this.nodeGeometry.dispose()
    this.linkGeometry.dispose()
    this.nodeMaterial.dispose()
    this.linkMaterial.dispose()
    this.texture.dispose()
  }

  private post(request: LayoutRequest, transfer: Transferable[] = []): void {
    this.worker.postMessage(request, transfer)
  }

  // tick copies the worker's positions into the geometry and returns the
  // buffers for the next tick.
  private tick(tick: LayoutTick): void {
    this.positions.set(tick.nodes.subarray(0, this.positions.length))
    this.links.set(tick.links.subarray(0, this.links.length))
    this.nodeGeometry.getAttribute('position').needsUpdate = true
    this.linkGeometry.getAttribute('position').needsUpdate = true
    this.post({ type: 'return', nodes: tick.nodes, links: tick.links }, [
      tick.nodes.buffer,
      tick.links.buffer,
    ])
    this.invalidate()
  }

  // grow sizes the geometry to the slots' capacities, keeping what it
  // draws.
  private grow(): void {
    const nodes = this.slots.nodeCapacity * 3
    if (nodes !== this.positions.length) {
      this.positions = resized(this.positions, nodes)
      const colors = resized(this.colors, nodes, 0)
      this.colors = colors
      this.nodeGeometry.setAttribute(
        'position',
        new BufferAttribute(this.positions, 3),
      )
      this.nodeGeometry.setAttribute('color', new BufferAttribute(colors, 3))
      this.nodeGeometry.setDrawRange(0, this.slots.nodeCapacity)
    }
    const links = this.slots.linkCapacity * 6
    if (links !== this.links.length) {
      this.links = resized(this.links, links)
      this.linkGeometry.setAttribute(
        'position',
        new BufferAttribute(this.links, 3),
      )
      this.linkGeometry.setDrawRange(0, this.slots.linkCapacity * 2)
    }
  }

  // paint colors the node at slot by its type.
  private paint(slot: number, type: string): void {
    const hex = typeColors[type] ?? otherColor
    this.color.set(
      ((hex >> 16) & 0xff) / 255,
      ((hex >> 8) & 0xff) / 255,
      (hex & 0xff) / 255,
    )
    this.color.toArray(this.colors, slot * 3)
  }
}

// resized copies from into a new array of length n, filling the rest with
// fill, which is NaN for positions so a new slot draws nothing.
function resized(
  from: Float32Array,
  n: number,
  fill = NaN,
): Float32Array<ArrayBuffer> {
  const to = new Float32Array(n).fill(fill)
  to.set(from.subarray(0, n))
  return to
}

// useGraph keeps a GraphLayer in the scene while graph is set, matching its
// members and pins. While draggable, a press on a node takes the pointer
// from the orbit: moving it past slop drags the node on the plane facing the
// camera through it, and letting go reports the drop; a press that does not
// move opens the node. It returns the layer, for the canvas's click picker.
export function useGraph(
  scene: Object3D,
  camera: Camera,
  dom: HTMLElement,
  invalidate: () => void,
  orbit: SceneControls,
  graph: GraphProps | null,
  slop: number,
  onOpen: (object: { objectKey: string; objectType: string }) => void,
): GraphLayer | null {
  // The layer starts its worker, so it is made in an effect, which runs
  // once per mount, rather than during render.
  const shown = graph !== null
  const [store] = useState(() => {
    let current: GraphLayer | null = null
    const listeners = new Set<() => void>()
    return {
      subscribe(listener: () => void) {
        listeners.add(listener)
        return () => listeners.delete(listener)
      },
      getSnapshot: () => current,
      set(next: GraphLayer | null) {
        current = next
        for (const listener of listeners) listener()
      },
    }
  })
  const layer = useSyncExternalStore(store.subscribe, store.getSnapshot)
  useEffect(() => {
    if (!shown) return
    const made = new GraphLayer(invalidate)
    scene.add(made.group)
    store.set(made)
    return () => {
      scene.remove(made.group)
      made.dispose()
      store.set(null)
      invalidate()
    }
  }, [shown, scene, invalidate, store])
  const set = graph?.set ?? null
  const fixed = graph?.fixed
  useEffect(() => {
    if (layer && set && fixed) layer.sync(set, fixed)
  }, [layer, set, fixed])

  const draggable = !!graph?.draggable
  const drop = useEffectEvent((key: string, at: Point) =>
    graph?.onDrop(key, at),
  )
  const open = useEffectEvent(onOpen)
  useEffect(() => {
    if (!layer || !draggable) return
    const ray = new Raycaster()
    const plane = new Plane()
    const facing = new Vector3()
    const hit = new Vector3()
    let press: { pick: GraphPick; from: Vector2; moved: boolean } | null = null
    const pixel = (event: PointerEvent) =>
      new Vector2(event.clientX, event.clientY)

    // The press listens in the capture phase, so a press on a node stops
    // before the orbit and the marker picker hear it.
    const down = (event: PointerEvent) => {
      if (event.button !== 0) return
      const at = pixel(event)
      const pick = layer.pick(camera, dom, at)
      if (!pick) return
      event.stopImmediatePropagation()
      dom.setPointerCapture(event.pointerId)
      camera.getWorldDirection(facing)
      plane.setFromNormalAndCoplanarPoint(
        facing,
        layer.position(pick.slot, hit),
      )
      press = { pick, from: at, moved: false }
    }
    const move = (event: PointerEvent) => {
      if (!press) return
      const at = pixel(event)
      if (!press.moved && press.from.distanceTo(at) <= slop) return
      if (!press.moved) {
        press.moved = true
        orbit.enabled = false
        layer.drag(true)
      }
      const rect = dom.getBoundingClientRect()
      ray.setFromCamera(
        new Vector2(
          ((at.x - rect.left) / rect.width) * 2 - 1,
          -((at.y - rect.top) / rect.height) * 2 + 1,
        ),
        camera,
      )
      if (ray.ray.intersectPlane(plane, hit)) {
        layer.fix(press.pick.slot, hit.toArray() as Point)
      }
    }
    const up = (event: PointerEvent) => {
      if (!press) return
      const { pick, moved } = press
      press = null
      dom.releasePointerCapture(event.pointerId)
      if (!moved) {
        open(pick)
        return
      }
      orbit.enabled = true
      layer.drag(false)
      drop(pick.objectKey, hit.toArray() as Point)
    }
    dom.addEventListener('pointerdown', down, { capture: true })
    dom.addEventListener('pointermove', move)
    dom.addEventListener('pointerup', up)
    return () => {
      dom.removeEventListener('pointerdown', down, { capture: true })
      dom.removeEventListener('pointermove', move)
      dom.removeEventListener('pointerup', up)
      if (press?.moved) {
        orbit.enabled = true
        layer.drag(false)
      }
    }
  }, [layer, draggable, camera, dom, orbit, slop])
  return layer
}
