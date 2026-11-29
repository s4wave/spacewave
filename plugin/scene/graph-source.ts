import { changePattern } from '@s4wave/sdk/world/change-feed.js'
import {
  entitySetPattern,
  listEntitySet,
  matchesPattern,
  type EntitySetSpec,
  type KeyedSetSource,
} from '@s4wave/sdk/world/entity-set.js'
import { iriToKey, isIRI, keyToIRI } from '@s4wave/sdk/world/graph-utils.js'
import { TypePred, typeIDFromIRI } from '@s4wave/sdk/world/types/types.js'
import { GraphEdgeBucketDirection } from '@s4wave/sdk/world/world.pb.js'
import type { GraphSource } from '@s4wave/sdk/scene/scene.pb.js'

// GraphEdge is one quad from a member: its predicate and the object it
// names.
export interface GraphEdge {
  readonly predicate: string
  readonly target: string
}

// GraphNode is one member as one World revision holds it: its type and
// every quad from it, whether or not the far end is a member. The layer
// keeps the edges between members, so a member that joins later gains its
// edges without reading the others again. truncated is true when the member
// has more quads than one read returns.
export interface GraphNode {
  readonly type: string
  readonly edges: readonly GraphEdge[]
  readonly truncated: boolean
}

// nodeEdgeLimit bounds the quads read from one member.
const nodeEdgeLimit = 1000

// readBatch is how many members one edge listing reads, so the layer draws
// the first members while the rest are read.
const readBatch = 1000

// graphSpecs maps a graph layer's sources to entity sets.
function graphSpecs(sources: readonly GraphSource[]): EntitySetSpec[] {
  return sources.flatMap((src) =>
    src.source?.case === 'typeId' && src.source.value
      ? [{ case: 'type' as const, typeId: src.source.value }]
      : [],
  )
}

// graphSource is the keyed set of a graph layer's members, the union of its
// sources, each with its type and the quads from it. One quad pattern per
// member, matched by its subject, follows the member's quads; the World
// indexes patterns by term, so each costs one lookup per change. A read of
// any number of members takes one batched edge listing per readBatch.
export function graphSource(
  sources: readonly GraphSource[],
): KeyedSetSource<GraphNode> {
  const specs = graphSpecs(sources)
  const patterns = specs.map(entitySetPattern)
  return {
    members: { patterns },
    list: async (tx, signal) => {
      const lists = await Promise.all(
        specs.map((spec) => listEntitySet(tx, spec, signal)),
      )
      return [...new Set(lists.flat())]
    },
    names: (keys) => ({
      keys,
      patterns: keys.map((key) => changePattern({ subject: keyToIRI(key) })),
    }),
    // route lists again on a source's membership quad, and reads again the
    // member a quad starts from.
    route: (change, members) => {
      const keys = [...(change.keys ?? [])]
      let list = false
      for (const quad of change.quads ?? []) {
        if (patterns.some((pattern) => matchesPattern(pattern, quad))) {
          list = true
        }
        const subject = iriToKey(quad.subject ?? '')
        if (members.has(subject)) keys.push(subject)
      }
      return { list, keys }
    },
    read: async function* (tx, keys, signal) {
      if (keys.length === 0) return
      const { seqno } = await tx.getSeqno(signal)
      const listing = (i: number) => {
        const batch = keys.slice(i, i + readBatch)
        return tx
          .listGraphEdgeBuckets(batch, nodeEdgeLimit, {
            direction: GraphEdgeBucketDirection.OUT,
            abortSignal: signal,
          })
          .then((resp) =>
            (resp.buckets ?? []).map(
              (bucket, j) => [batch[j], readNode(bucket)] as const,
            ),
          )
      }
      // The next batch is read while the consumer takes this one, so one
      // listing is in flight and at most two batches are held.
      let next = listing(0)
      for (let i = 0; i < keys.length; i += readBatch) {
        // eslint-disable-next-line react-doctor/async-await-in-loop -- pages yield in request order, one listing ahead.
        const rows = await next
        if (i + readBatch < keys.length) next = listing(i + readBatch)
        yield { seqno, rows }
      }
    },
  }
}

// readNode reads a member's type and edges from its outgoing quads.
function readNode(bucket: {
  outgoing?: { predicate?: string; obj?: string }[]
  outgoingTruncated?: boolean
}): GraphNode {
  let type = ''
  const edges: GraphEdge[] = []
  for (const quad of bucket.outgoing ?? []) {
    const obj = quad.obj ?? ''
    if (quad.predicate === TypePred) {
      type = typeIDFromIRI(obj)
      continue
    }
    // A quad to a literal value has no object to join.
    if (!isIRI(obj)) continue
    edges.push({ predicate: quad.predicate ?? '', target: iriToKey(obj) })
  }
  return { type, edges, truncated: !!bucket.outgoingTruncated }
}
