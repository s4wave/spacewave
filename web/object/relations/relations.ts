import type {
  GraphEdgeBucket,
  ObjectMeasure,
  ObjectMetadata,
} from '@s4wave/sdk/world/world.pb.js'
import { iriToKey, isIRI } from '@s4wave/sdk/world/graph-utils.js'
import { TypePred } from '@s4wave/sdk/world/types/types.js'
import {
  getObjectDisplayName,
  getObjectTypeLabel,
  type ObjectTypeMetadataById,
} from '@s4wave/web/space/object-tree.js'

// An object's relations, read from its graph edges and grouped for the
// relations graph and list, and the names objects and types show in them.

// NameType names a type for a person: singular, or plural for a family.
export type NameType = (typeId: string, plural?: boolean) => string

// nameTypeWith names a type by its registered label, else by the last
// segment of its ID in words, such as "Forge job" for "glados/forge-job".
export function nameTypeWith(metadataById?: ObjectTypeMetadataById): NameType {
  return (typeId, plural) => {
    if (!typeId) return plural ? 'Objects' : 'Object'
    const label = getObjectTypeLabel(typeId, metadataById)
    const name =
      label === typeId ? humanize(typeId.split('/').at(-1) ?? typeId) : label
    return plural ? pluralize(name) : name
  }
}

// humanize writes an ID segment in words with a capital first letter.
function humanize(segment: string): string {
  const words = segment.replace(/[-_]+/g, ' ').trim()
  return words.charAt(0).toUpperCase() + words.slice(1)
}

// pluralize writes the plural of a name. A name that already ends in a plural
// s, such as a label registered as "Code landings", keeps it.
export function pluralize(name: string): string {
  if (/(ss|us|is|x|z|ch|sh)$/i.test(name)) return name + 'es'
  if (/s$/i.test(name)) return name
  if (/[^aeiou]y$/i.test(name)) return name.slice(0, -1) + 'ies'
  return name + 's'
}

// keyName names an object from its key when its type declares no title: the
// key's last segment, skipping trailing segments that only repeat the type,
// so "sessions/01jd8/llm-session" of type "glados/llm-session" reads "01jd8"
// rather than the type's name on every row.
export function keyName(objectKey: string, typeId: string): string {
  const parts = objectKey.split('/').filter(Boolean)
  const kind = typeId.split('/').at(-1)
  while (parts.length > 1 && parts.at(-1) === kind) parts.pop()
  return getObjectDisplayName(parts.join('/'))
}

// objectName is the name an object shows: its declared title, else its key's
// name.
export function objectName(o: {
  objectKey: string
  typeId: string
  title: string
}): string {
  return o.title || keyName(o.objectKey, o.typeId)
}

// RelationEnd is the object at the far end of a relation.
export interface RelationEnd {
  objectKey: string
  typeId: string
  title: string
  // state is what the object's type declares as its state, empty for none.
  state: string
  // measures are the object's summable quantities, such as a receipt's tokens.
  measures: readonly ObjectMeasure[]
}

// RelationGroup is the relations of one direction and predicate to objects of
// one type. A group of more than one member is a family, which the graph draws
// as one counted node.
export interface RelationGroup {
  id: string
  direction: 'out' | 'in'
  predicate: string
  label: string
  typeId: string
  members: RelationEnd[]
}

// relationEndKeys lists the keys at the far end of the bucket's relations,
// each once, for one metadata read.
export function relationEndKeys(bucket: GraphEdgeBucket | undefined): string[] {
  const keys = new Set<string>()
  for (const { iri } of bucketEnds(bucket)) keys.add(iriToKey(iri))
  return Array.from(keys)
}

// groupRelations groups the bucket's relations by direction, predicate and
// far-end type: outgoing first, each direction by label. Type edges and
// literal values are not relations to objects and are left out.
export function groupRelations(
  bucket: GraphEdgeBucket | undefined,
  metadata: ReadonlyMap<string, ObjectMetadata>,
): RelationGroup[] {
  const groups = new Map<string, RelationGroup>()
  for (const { direction, predicate, iri } of bucketEnds(bucket)) {
    const objectKey = iriToKey(iri)
    const md = metadata.get(objectKey)
    const typeId = md?.typeId ?? ''
    const id = direction + ' ' + predicate + ' ' + typeId
    let group = groups.get(id)
    if (!group) {
      group = {
        id,
        direction,
        predicate,
        label: predicateLabel(predicate),
        typeId,
        members: [],
      }
      groups.set(id, group)
    }
    if (!group.members.some((m) => m.objectKey === objectKey)) {
      group.members.push({
        objectKey,
        typeId,
        title: md?.declaration?.title || '',
        state: md?.declaration?.state || '',
        measures: md?.declaration?.measures ?? [],
      })
    }
  }
  return Array.from(groups.values()).toSorted(
    (a, b) =>
      (a.direction === b.direction ? 0 : a.direction === 'out' ? -1 : 1) ||
      a.label.localeCompare(b.label) ||
      a.typeId.localeCompare(b.typeId),
  )
}

// stateSummary sums a family's member states, most common first, such as
// "3 running, 2 passed", or empty when no member declares a state.
export function stateSummary(members: readonly RelationEnd[]): string {
  const counts = new Map<string, number>()
  for (const { state } of members) {
    if (state) counts.set(state, (counts.get(state) ?? 0) + 1)
  }
  return Array.from(counts)
    .toSorted((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
    .map(([state, n]) => n + ' ' + state)
    .join(', ')
}

// measureSummary sums a family's member measures by name, in the order the
// members first declare them, such as "$3.18, 1.9 M tokens", or empty when no
// member declares a measure.
export function measureSummary(members: readonly RelationEnd[]): string {
  const sums = new Map<string, { unit: string; value: number }>()
  for (const { measures } of members) {
    for (const { name = '', unit = '', value = 0 } of measures) {
      const sum = sums.get(name) ?? { unit, value: 0 }
      sum.value += value
      sums.set(name, sum)
    }
  }
  return Array.from(sums, ([name, { unit, value }]) =>
    formatMeasure(name, unit, value),
  ).join(', ')
}

// formatMeasure writes one summed measure: dollars for the usd unit, else the
// amount with a K or M suffix and its unit or name, such as "1.9 M tokens".
export function formatMeasure(
  name: string,
  unit: string,
  value: number,
): string {
  if (unit === 'usd') return '$' + value.toFixed(2)
  const scaled =
    value >= 1e6
      ? (value / 1e6).toFixed(1) + ' M'
      : value >= 1e4
        ? (value / 1e3).toFixed(0) + ' K'
        : String(Math.round(value * 100) / 100)
  return scaled + ' ' + (unit || name)
}

// bucketEnds yields each relation of the bucket as its direction, predicate
// and far-end IRI.
function* bucketEnds(bucket: GraphEdgeBucket | undefined) {
  for (const quad of bucket?.outgoing ?? []) {
    if (quad.predicate === TypePred || !isIRI(quad.obj)) continue
    yield {
      direction: 'out' as const,
      predicate: quad.predicate ?? '',
      iri: quad.obj,
    }
  }
  for (const quad of bucket?.incoming ?? []) {
    if (quad.predicate === TypePred || !isIRI(quad.subject)) continue
    yield {
      direction: 'in' as const,
      predicate: quad.predicate ?? '',
      iri: quad.subject,
    }
  }
}

// predicateLabel names a predicate in words: the last segment of its IRI,
// such as "pursues" for <glados/pursues>, with dashes and underscores as
// spaces.
export function predicateLabel(predicate: string): string {
  const bare = isIRI(predicate) ? predicate.slice(1, -1) : predicate
  const segment = bare.split('/').filter(Boolean).at(-1) ?? bare
  return segment.replace(/[-_]+/g, ' ').trim() || 'related'
}
