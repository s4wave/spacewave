import { useEffect, useMemo } from 'react'
import {
  BufferAttribute,
  BufferGeometry,
  Group,
  LineBasicMaterial,
  LineSegments,
  Mesh,
  MeshBasicMaterial,
  OctahedronGeometry,
  Vector2,
  Vector3,
  type Camera,
  type Object3D,
} from 'three'

import type { FramePose } from './frame-tree.js'
import type {
  FlowgraphOverlayCable,
  PlacedFlowgraphNode,
  ResolvedFlowgraphOverlay,
} from './flowgraph-layer.js'
import type { PickedObject } from './marker-layer.js'
import type { LiveMatrices } from './SceneCanvas.js'

// NODE_RADIUS sizes a Flowgraph node marker in meters, slightly larger than a
// standard host dot so it reads cleanly around its host.
const NODE_RADIUS = 0.095

// PICK_RADIUS is how near in CSS pixels a click must land to pick a node.
const PICK_RADIUS = 12

// FlowgraphPick is a picked Flowgraph node, reporting the host object it opens.
export interface FlowgraphPick extends PickedObject {
  nodeId: string
  distance: number
}

interface DrawnFlowgraphNode {
  mesh: Mesh
  node: PlacedFlowgraphNode
}

// FlowgraphOverlayLayer draws a Flowgraph's placed nodes at their host
// positions and cables between placed endpoints. Unplaced nodes are never
// added here.
export class FlowgraphOverlayLayer {
  readonly group = new Group()
  private readonly geometry = new OctahedronGeometry(NODE_RADIUS, 0)
  private readonly material = new MeshBasicMaterial({
    color: 0x22d3ee,
    wireframe: true,
    depthTest: false,
  })
  private readonly cableGeometry = new BufferGeometry()
  private readonly cableMaterial = new LineBasicMaterial({
    color: 0x38bdf8,
    transparent: true,
    opacity: 0.85,
    depthTest: false,
  })
  private readonly cableLines: LineSegments
  private readonly drawn = new Map<string, DrawnFlowgraphNode>()
  private cables: readonly FlowgraphOverlayCable[] = []
  private readonly framePositions = new Map<string, Vector3>()
  private readonly frameVisible = new Map<string, boolean>()

  constructor() {
    this.group.name = 'flowgraph-overlay'
    this.cableLines = new LineSegments(this.cableGeometry, this.cableMaterial)
    this.cableLines.name = 'flowgraph-cables'
    this.cableLines.renderOrder = 2
    this.cableLines.frustumCulled = false
    this.group.add(this.cableLines)
  }

  // sync replaces the drawn Flowgraph nodes and cables with overlay.
  sync(overlay: ResolvedFlowgraphOverlay | null): void {
    const placed = overlay?.placed ?? []
    this.cables = overlay?.cables ?? []
    const seen = new Set<string>()
    this.framePositions.clear()
    this.frameVisible.clear()

    for (const node of placed) {
      seen.add(node.id)
      let entry = this.drawn.get(node.id)
      if (!entry) {
        const mesh = new Mesh(this.geometry, this.material)
        mesh.name = `flowgraph-node:${node.id}`
        mesh.renderOrder = 2
        this.group.add(mesh)
        entry = { mesh, node }
        this.drawn.set(node.id, entry)
      }
      entry.node = node
      entry.mesh.visible = true
      entry.mesh.position.set(
        node.position[0],
        node.position[1],
        node.position[2],
      )
      entry.mesh.updateMatrixWorld()
      this.framePositions.set(
        node.hostFrameKey,
        new Vector3(node.position[0], node.position[1], node.position[2]),
      )
      this.frameVisible.set(node.hostFrameKey, true)
    }

    for (const [id, entry] of this.drawn) {
      if (seen.has(id)) continue
      this.group.remove(entry.mesh)
      this.drawn.delete(id)
    }

    this.rebuildCables()
  }

  // move updates placed Flowgraph nodes and cables whose host frames moved via
  // live pose tracks or scrubbing, hiding any node whose host is in a gap.
  move(matrices: ReadonlyMap<string, FramePose>): void {
    let changed = false
    const pos = new Vector3()
    for (const entry of this.drawn.values()) {
      const matrix = matrices.get(entry.node.hostFrameKey)
      if (matrix === undefined) continue
      changed = true
      if (matrix === null) {
        entry.mesh.visible = false
        this.frameVisible.set(entry.node.hostFrameKey, false)
        continue
      }
      pos.setFromMatrixPosition(matrix)
      entry.mesh.visible = true
      entry.mesh.position.copy(pos)
      entry.mesh.updateMatrixWorld()
      this.framePositions.set(entry.node.hostFrameKey, pos.clone())
      this.frameVisible.set(entry.node.hostFrameKey, true)
    }
    if (changed) this.rebuildCables()
  }

  // pick returns the host of the visible placed Flowgraph node nearest the
  // camera within PICK_RADIUS pixels of pixel, or null.
  pick(camera: Camera, dom: HTMLElement, pixel: Vector2): FlowgraphPick | null {
    const rect = dom.getBoundingClientRect()
    const at = new Vector3()
    let best: FlowgraphPick | null = null
    for (const entry of this.drawn.values()) {
      if (!entry.mesh.visible) continue
      at.copy(entry.mesh.position)
      const distance = at.distanceTo(camera.position)
      at.project(camera)
      if (at.z < -1 || at.z > 1) continue
      const x = ((at.x + 1) / 2) * rect.width + rect.left
      const y = ((1 - at.y) / 2) * rect.height + rect.top
      if (Math.hypot(x - pixel.x, y - pixel.y) > PICK_RADIUS) continue
      if (best && best.distance <= distance) continue
      best = {
        objectKey: entry.node.hostKey,
        objectType: entry.node.hostType,
        nodeId: entry.node.nodeId,
        distance,
      }
    }
    return best
  }

  // dispose frees all Three.js geometries and materials.
  dispose(): void {
    this.geometry.dispose()
    this.material.dispose()
    this.cableGeometry.dispose()
    this.cableMaterial.dispose()
  }

  private rebuildCables(): void {
    const coords: number[] = []
    for (const cable of this.cables) {
      if (
        this.frameVisible.get(cable.fromFrameKey) === false ||
        this.frameVisible.get(cable.toFrameKey) === false
      ) {
        continue
      }
      const from = this.framePositions.get(cable.fromFrameKey)
      const to = this.framePositions.get(cable.toFrameKey)
      coords.push(
        from ? from.x : cable.from[0],
        from ? from.y : cable.from[1],
        from ? from.z : cable.from[2],
        to ? to.x : cable.to[0],
        to ? to.y : cable.to[1],
        to ? to.z : cable.to[2],
      )
    }
    this.cableGeometry.setAttribute(
      'position',
      new BufferAttribute(new Float32Array(coords), 3),
    )
    this.cableGeometry.setDrawRange(0, coords.length / 3)
  }
}

// useFlowgraphOverlay keeps a FlowgraphOverlayLayer in the Three.js scene,
// syncing it with overlay and live frame updates.
export function useFlowgraphOverlay(
  scene: Object3D,
  invalidate: () => void,
  overlay: ResolvedFlowgraphOverlay | null,
  live: LiveMatrices | null,
): FlowgraphOverlayLayer {
  const layer = useMemo(() => new FlowgraphOverlayLayer(), [])
  useEffect(() => {
    scene.add(layer.group)
    return () => {
      scene.remove(layer.group)
      layer.dispose()
    }
  }, [scene, layer])
  useEffect(() => {
    layer.sync(overlay)
    if (overlay && live) layer.move(live.matrices())
    invalidate()
  }, [layer, overlay, live, invalidate])
  useEffect(() => {
    if (!overlay || !live) return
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
  }, [layer, overlay, live, invalidate])
  return layer
}
