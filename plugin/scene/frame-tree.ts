import { Matrix4, Quaternion, Vector3 } from 'three'

import { changePattern } from '@s4wave/sdk/world/change-feed.js'
import type {
  KeyedSet,
  KeyedSetReader,
  KeyedSetSource,
} from '@s4wave/sdk/world/entity-set.js'
import { iriToKey } from '@s4wave/sdk/world/graph-utils.js'
import { TypePred, typeIDFromIRI } from '@s4wave/sdk/world/types/types.js'
import { GraphEdgeBucketDirection } from '@s4wave/sdk/world/world.pb.js'
import {
  SpatialFrame,
  SpatialTag,
  type Transform,
} from '@s4wave/sdk/scene/scene.pb.js'
import { SpatialTagTypeID } from '@s4wave/sdk/scene/scene_typeid.pb.js'

// SpatialParentPred links a SpatialFrame to its parent frame.
export const SpatialParentPred = '<spatial/parent>'
// SpatialFramePred links a placed object to its SpatialFrame.
export const SpatialFramePred = '<spatial/frame>'

// PlacedObject is an object placed in a frame, with its type, and the tag's
// body when it is a SpatialTag.
export interface PlacedObject {
  readonly key: string
  readonly type: string
  readonly tag?: SpatialTag
}

// PlacedFrame is one frame of a Scene's tree as one World revision holds it.
// frame is undefined when the object is missing or is not a SpatialFrame.
export interface PlacedFrame {
  readonly frame?: SpatialFrame
  readonly parent?: string
  readonly objects: readonly PlacedObject[]
}

// edgeLimit bounds the edges one listing reads per frame, as the entity set
// bounds a link listing; a frame past it fails the watch with its reason.
const edgeLimit = 100_000

// listEdges lists, for each of keys, the far end of its pred edges in
// direction, as end reads it from the quad: by default the object key.
async function listEdges(
  tx: KeyedSetReader,
  keys: readonly string[],
  pred: string,
  direction: GraphEdgeBucketDirection,
  signal: AbortSignal,
  end: (iri: string) => string = iriToKey,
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
      quads.map((q) => end((out ? q.obj : q.subject) ?? '')),
    )
  }
  return ends
}

// sceneFrameSource is the keyed set of the frames below root, each with its
// body, its parent and the objects placed in it. One watch of it keeps a
// Scene's whole tree current: listing walks the tree one level per call, and
// a read of any number of frames takes three rounds of batched calls before
// the frames' body pages: the parent and placement edges together, the
// placed objects' types, then the placed tags' bodies. Any parent link in
// the Space lists the tree again, since a frame placed anywhere may join it.
// A placed object's type and a tag's body are read with its frame: no
// operation changes either after the object is created.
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
      const [parents, placed] = await Promise.all([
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
      const objects = await readPlaced(tx, placed, signal)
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
                objects: (placed.get(key) ?? []).map(
                  (object) => objects.get(object) ?? { key: object, type: '' },
                ),
              },
            ] as const
          }),
        }
      }
    },
  }
}

// readPlaced reads the type of each placed object, and the body of each
// placed SpatialTag.
async function readPlaced(
  tx: KeyedSetReader,
  placed: Map<string, string[]>,
  signal: AbortSignal,
): Promise<Map<string, PlacedObject>> {
  const keys = [...new Set([...placed.values()].flat())]
  const types = await listEdges(
    tx,
    keys,
    TypePred,
    GraphEdgeBucketDirection.OUT,
    signal,
    typeIDFromIRI,
  )
  const objects = new Map<string, PlacedObject>(
    keys.map((key) => [key, { key, type: types.get(key)?.[0] ?? '' }]),
  )

  // Read the tags' bodies; a tag that does not decode draws as a thing.
  const tags = keys.filter((key) => objects.get(key)?.type === SpatialTagTypeID)
  if (tags.length === 0) return objects
  for await (const page of tx.getObjectBodyPages(tags, signal)) {
    for (const body of page.bodies ?? []) {
      const key = body.objectKey ?? ''
      const tag = decodeTag(body.exists ? body.body : undefined)
      if (tag) objects.set(key, { key, type: SpatialTagTypeID, tag })
    }
  }
  return objects
}

// decodeTag decodes a SpatialTag body with a size to draw, or returns
// undefined.
function decodeTag(body: Uint8Array | undefined): SpatialTag | undefined {
  if (!body) return undefined
  try {
    const tag = SpatialTag.fromBinary(body)
    return tag.size && tag.size > 0 ? tag : undefined
  } catch {
    return undefined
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

// LiveTransform returns a frame's live pose relative to its parent,
// undefined to use its stored transform, or null when the frame has no pose
// at the shown time, which leaves it and the frames below it unplaced.
export type LiveTransform = (
  key: string,
  frame: SpatialFrame,
) => Transform | null | undefined

// composeFrames maps each frame below root, or only those of keys and their
// ancestors, to its matrix in root's coordinates, with live poses in place
// of the stored transforms live returns. three.js matrices hold JavaScript
// numbers, so the composition runs in 64-bit floats; only the renderer
// narrows them to 32 bits.
export function composeFrames(
  set: KeyedSet<PlacedFrame>,
  root: string,
  live?: LiveTransform,
  keys: Iterable<string> = set.keys,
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
      const local = live?.(key, row.frame)
      result =
        parent && local !== null
          ? parent.clone().multiply(localMatrix(local ?? row.frame.transform))
          : null
    }
    poses.set(key, result)
    return result
  }
  for (const key of keys) pose(key, 0)
  return poses
}

// localMatrix is a frame's transform to its parent: scale, then rotate,
// then translate.
export function localMatrix(t: Transform | undefined): Matrix4 {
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
