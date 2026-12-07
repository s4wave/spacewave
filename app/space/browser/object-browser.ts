import type {
  GraphEdgeBucket,
  ObjectMeasure,
  ObjectMetadata,
  TypeCountEntry,
} from '@s4wave/sdk/world/world.pb.js'
import { iriToKey, isIRI } from '@s4wave/sdk/world/graph-utils.js'
import { TypePred } from '@s4wave/sdk/world/types/types.js'
import {
  getObjectDisplayName,
  getObjectTypeLabel,
  type ObjectTypeMetadataById,
} from '@s4wave/web/space/object-tree.js'

// The object browser's model: navigation, the actions each state shows, and
// the relations of one object grouped for the graph and the list. Shown and
// Hint mirror ObjectBrowser.tla, so the screen offers an action only in the
// states where it works.

// Grouping is how the browse tree groups the Space's objects: under their
// types, or under their keys' path segments.
export type Grouping = 'types' | 'keys'

// ListNav is a list of objects to open: the browse tree or search results.
export type ListNav = { view: 'tree' } | { view: 'search'; query: string }

// BrowserNav is what the browser shows. An object remembers the list it was
// opened from, so Back after following relations returns to that list.
export type BrowserNav =
  | ListNav
  | { view: 'object'; objectKey: string; list: ListNav }

// RelationsView is how an object's relations show.
export type RelationsView = 'graph' | 'list'

// BrowserState is the browser's navigation and the two choices a person
// keeps across views: the tree's grouping and the relations view.
export interface BrowserState {
  nav: BrowserNav
  grouping: Grouping
  rel: RelationsView
}

// BrowserEvent is a person's press. openObject from an object follows a
// relation and keeps the list Back returns to.
export type BrowserEvent =
  | { type: 'search'; query: string }
  | { type: 'group'; grouping: Grouping }
  | { type: 'openObject'; objectKey: string }
  | { type: 'back' }
  | { type: 'toggleRelations' }

export const initialBrowserState: BrowserState = {
  nav: { view: 'tree' },
  grouping: 'types',
  rel: 'graph',
}

// browserReducer moves the browser on a press.
export function browserReducer(
  state: BrowserState,
  event: BrowserEvent,
): BrowserState {
  const { nav } = state
  switch (event.type) {
    case 'search':
      return {
        ...state,
        nav: event.query.trim()
          ? { view: 'search', query: event.query }
          : { view: 'tree' },
      }
    case 'group':
      return { ...state, grouping: event.grouping, nav: { view: 'tree' } }
    case 'openObject': {
      const list = nav.view === 'object' ? nav.list : nav
      return {
        ...state,
        nav: { view: 'object', objectKey: event.objectKey, list },
      }
    }
    case 'back':
      if (nav.view === 'tree') return state
      return {
        ...state,
        nav: nav.view === 'object' ? nav.list : { view: 'tree' },
      }
    case 'toggleRelations':
      return { ...state, rel: state.rel === 'graph' ? 'list' : 'graph' }
  }
}

// BrowserAction is a button of ObjectBrowser.tla.
export type BrowserAction =
  | 'openObject'
  | 'follow'
  | 'back'
  | 'search'
  | 'group'
  | 'add'
  | 'retry'
  | 'copyKey'
  | 'open'
  | 'toggleRelations'
  | 'rowActions'

// BrowserScreen is the state ObjectBrowser.tla charts: the view, the read
// behind it, the connection, whether the open object still exists, and how
// many visible objects the World holds.
export interface BrowserScreen {
  view: BrowserNav['view']
  load: 'loading' | 'ready' | 'failed'
  conn: 'up' | 'down'
  target: 'present' | 'deleted'
  count: number
}

// shownActions is the spec's Shown: the actions on screen, from the state
// alone. The bar's search, grouping and Add need only the connection, so they
// stay while a read loads or fails.
export function shownActions(s: BrowserScreen): ReadonlySet<BrowserAction> {
  const shown = new Set<BrowserAction>(s.view === 'tree' ? [] : ['back'])
  const online = s.conn === 'up'
  const add = (...actions: BrowserAction[]) => {
    for (const a of actions) shown.add(a)
  }

  // The bar.
  if (online && s.view === 'tree') add('search', 'group', 'add')
  if (online && s.view === 'search') add('search')

  // The body.
  if (s.load === 'loading') return shown
  if (s.load === 'failed') {
    if (online) add('retry')
    return shown
  }
  const present = s.view === 'object' && s.target === 'present'
  if (!online) {
    if (present) add('copyKey', 'open', 'toggleRelations')
    return shown
  }
  if (s.view === 'object') {
    if (present) add('follow', 'copyKey', 'open', 'toggleRelations')
    return shown
  }
  if (s.count > 0) add('openObject')
  if (s.count > 0 && s.view === 'tree') add('rowActions')
  return shown
}

// browserHint is the spec's Hint: what the screen says when a person has
// nothing to press, or why an action is missing.
export function browserHint(s: BrowserScreen): string {
  if (s.load === 'loading') return 'Loading'
  if (s.conn === 'down') return 'Offline: reconnecting'
  if (s.load === 'failed') return 'Could not load'
  if (s.view === 'object' && s.target === 'deleted')
    return 'Deleted by another writer'
  if (s.count === 0) return 'This Space has no objects yet'
  return ''
}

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

// TypeCounts maps each present type to its count entry.
export type TypeCounts = ReadonlyMap<string, TypeCountEntry>

// applyTypeCounts applies one watch response to counts: a zero count removes
// the type, any other count replaces it.
export function applyTypeCounts(
  counts: TypeCounts,
  entries: readonly TypeCountEntry[],
): TypeCounts {
  const next = new Map(counts)
  for (const entry of entries) {
    const typeId = entry.typeId ?? ''
    if (!entry.count) {
      next.delete(typeId)
    } else {
      next.set(typeId, entry)
    }
  }
  return next
}

// visibleTypeCounts lists the types that are not internal, and the total of
// their objects.
export function visibleTypeCounts(counts: TypeCounts): {
  types: TypeCountEntry[]
  total: number
} {
  const types = Array.from(counts.values()).filter((entry) => !entry.internal)
  const total = types.reduce((sum, entry) => sum + Number(entry.count ?? 0n), 0)
  return { types, total }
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
