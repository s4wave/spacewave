import { Matrix4, Quaternion, Vector3 } from 'three'

import { changePattern } from '@s4wave/sdk/world/change-feed.js'
import type {
  KeyedSet,
  KeyedSetReader,
  KeyedSetSource,
} from '@s4wave/sdk/world/entity-set.js'
import { iriToKey } from '@s4wave/sdk/world/graph-utils.js'
import { GraphEdgeBucketDirection } from '@s4wave/sdk/world/world.pb.js'
import { SpatialFrame } from '@s4wave/sdk/scene/scene.pb.js'

// SpatialParentPred links a SpatialFrame to its parent frame.
export const SpatialParentPred = '<spatial/parent>'
// SpatialFramePred links a placed object to its SpatialFrame.
export const SpatialFramePred = '<spatial/frame>'

// PlacedFrame is one frame of a Scene's tree as one World revision holds it.
// frame is undefined when the object is missing or is not a SpatialFrame.
export interface PlacedFrame {
  readonly frame?: SpatialFrame
  readonly parent?: string
  readonly objects: readonly string[]
}

// edgeLimit bounds the edges one listing reads per frame, as the entity set
// bounds a link listing; a frame past it fails the watch with its reason.
const edgeLimit = 100_000

// listEdges lists, for each of keys, the keys at the other end of its pred
// edges in direction.
async function listEdges(
  tx: KeyedSetReader,
  keys: readonly string[],
  pred: string,
  direction: GraphEdgeBucketDirection,
  signal: AbortSignal,
): Promise<Map<string, string[]>> {
  const ends = new Map<string, string[]>()
  if (keys.length === 0) return ends
  const resp = await tx.listGraphEdgeBuckets([...keys], edgeLimit, {
    predicate: pred,
    direction,
    abortSignal: signal,
  })
  const out = direction === GraphEdgeBucketDirection.OUT
  for (const [i, bucket] of (resp.buckets ?? []).entries()) {
    if (out ? bucket.outgoingTruncated : bucket.incomingTruncated) {
      throw new Error(`More than ${edgeLimit} frames link to ${keys[i]}.`)
    }
    const quads = (out ? bucket.outgoing : bucket.incoming) ?? []
    ends.set(
      keys[i],
      quads.map((q) => iriToKey((out ? q.obj : q.subject) ?? '')),
    )
  }
  return ends
}

// sceneFrameSource is the keyed set of the frames below root, each with its
// body, its parent and the objects placed in it. One watch of it keeps a
// Scene's whole tree current: listing walks the tree one level per call, and
// a read takes two concurrent edge listings and the body pages for any number of
// frames. Any parent link in the Space lists the tree again, since a frame
// placed anywhere may join it.
export function sceneFrameSource(root: string): KeyedSetSource<PlacedFrame> {
  const parentPattern = changePattern({ predicate: SpatialParentPred })
  const framePattern = changePattern({ predicate: SpatialFramePred })
  return {
    members: { patterns: [parentPattern, framePattern] },
    // list walks the tree breadth first from root. visited keeps a cycle
    // written by hand from looping; a cycle never reaches root anyway.
    list: async (tx, signal) => {
      const keys = [root]
      const visited = new Set(keys)
      for (let level = [root]; level.length !== 0;) {
        const children = await listEdges(
          tx,
          level,
          SpatialParentPred,
          GraphEdgeBucketDirection.IN,
          signal,
        )
        level = [...children.values()].flat().filter((key) => {
          if (visited.has(key)) return false
          visited.add(key)
          return true
        })
        keys.push(...level)
      }
      return keys
    },
    names: (keys) => ({ keys }),
    // route lists again on a parent link, and reads again the frame a
    // parent or placement link names, so a moved or newly placed object
    // shows without listing.
    route: (change) => {
      const keys = [...(change.keys ?? [])]
      let list = false
      for (const quad of change.quads ?? []) {
        if (quad.predicate === parentPattern.predicate) {
          list = true
          keys.push(iriToKey(quad.subject ?? ''))
        } else if (quad.predicate === framePattern.predicate) {
          keys.push(iriToKey(quad.obj ?? ''))
        }
      }
      return { list, keys }
    },
    read: async function* (tx, keys, signal) {
      if (keys.length === 0) return
      const [parents, objects] = await Promise.all([
        listEdges(
          tx,
          keys,
          SpatialParentPred,
          GraphEdgeBucketDirection.OUT,
          signal,
        ),
        listEdges(
          tx,
          keys,
          SpatialFramePred,
          GraphEdgeBucketDirection.IN,
          signal,
        ),
      ])
      for await (const page of tx.getObjectBodyPages([...keys], signal)) {
        yield {
          seqno: page.worldSeqno,
          rows: (page.bodies ?? []).map((body) => {
            const key = body.objectKey ?? ''
            return [
              key,
              {
                frame: decodeFrame(body.exists ? body.body : undefined),
                parent: parents.get(key)?.[0],
                objects: objects.get(key) ?? [],
              },
            ] as const
          }),
        }
      }
    },
  }
}

// decodeFrame decodes a SpatialFrame body, or returns undefined for a
// missing object or one that holds something else.
function decodeFrame(body: Uint8Array | undefined): SpatialFrame | undefined {
  if (!body) return undefined
  try {
    const frame = SpatialFrame.fromBinary(body)
    return frame.transform ? frame : undefined
  } catch {
    return undefined
  }
}

// FramePose is where a frame sits in the Scene: its matrix to the root
// frame, or null when a frame on its way to the root is not readable.
export type FramePose = Matrix4 | null

// composeFrames maps each frame below root to its matrix in root's
// coordinates. three.js matrices hold JavaScript numbers, so the composition
// runs in 64-bit floats; only the renderer narrows them to 32 bits.
export function composeFrames(
  set: KeyedSet<PlacedFrame>,
  root: string,
): Map<string, FramePose> {
  const poses = new Map<string, FramePose>()
  const pose = (key: string, depth: number): FramePose => {
    const known = poses.get(key)
    if (known !== undefined) return known
    const row = set.rows.get(key)
    let result: FramePose = null
    // The root is the Scene's origin. A frame two parent links have made
    // part of a cycle runs out of depth and stays unplaced.
    if (row?.frame && key === root) result = new Matrix4()
    else if (row?.frame && row.parent && depth < set.keys.length) {
      const parent = pose(row.parent, depth + 1)
      result = parent ? parent.clone().multiply(localMatrix(row.frame)) : null
    }
    poses.set(key, result)
    return result
  }
  for (const key of set.keys) pose(key, 0)
  return poses
}

// localMatrix is a frame's transform to its parent: scale, then rotate,
// then translate.
function localMatrix(frame: SpatialFrame): Matrix4 {
  const t = frame.transform
  const p = t?.position
  const q = t?.orientation
  const s = t?.scale ?? 1
  return new Matrix4().compose(
    new Vector3(p?.x ?? 0, p?.y ?? 0, p?.z ?? 0),
    q
      ? new Quaternion(q.x ?? 0, q.y ?? 0, q.z ?? 0, q.w ?? 0)
      : new Quaternion(),
    new Vector3(s, s, s),
  )
}

// framePlaceKey is the key the viewer creates a placement's frame at, under
// the Scene, so a Scene's frames list beside it.
export function framePlaceKey(sceneKey: string, id: string): string {
  return `${sceneKey}/frame/${id}`
}
