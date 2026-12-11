import type { TypeCountEntry } from '@s4wave/sdk/world/world.pb.js'

// The object browser's model: navigation and the actions each state shows.
// Shown and Hint mirror ObjectBrowser.tla, so the screen offers an action
// only in the states where it works. Opening an object leaves the browser for
// the object's viewer, so it is no press of the browser's own.

// Grouping is how the browse tree groups the Space's objects: under their
// types, or under their keys' path segments.
export type Grouping = 'types' | 'keys'

// BrowserNav is what the browser shows: the browse tree or search results.
export type BrowserNav = { view: 'tree' } | { view: 'search'; query: string }

// BrowserState is the browser's navigation and the tree's grouping, which a
// person keeps across views.
export interface BrowserState {
  nav: BrowserNav
  grouping: Grouping
}

// BrowserEvent is a person's press that moves the browser.
export type BrowserEvent =
  | { type: 'search'; query: string }
  | { type: 'group'; grouping: Grouping }
  | { type: 'back' }

export const initialBrowserState: BrowserState = {
  nav: { view: 'tree' },
  grouping: 'types',
}

// browserReducer moves the browser on a press.
export function browserReducer(
  state: BrowserState,
  event: BrowserEvent,
): BrowserState {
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
    case 'back':
      if (state.nav.view === 'tree') return state
      return { ...state, nav: { view: 'tree' } }
  }
}

// BrowserAction is a button of ObjectBrowser.tla.
export type BrowserAction =
  | 'openObject'
  | 'back'
  | 'search'
  | 'group'
  | 'add'
  | 'retry'
  | 'rowActions'

// BrowserScreen is the state ObjectBrowser.tla charts: the view, the read
// behind it, the connection, and how many visible objects the World holds.
export interface BrowserScreen {
  view: BrowserNav['view']
  load: 'loading' | 'ready' | 'failed'
  conn: 'up' | 'down'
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
  if (!online || s.count === 0) return shown
  add('openObject')
  if (s.view === 'tree') add('rowActions')
  return shown
}

// browserHint is the spec's Hint: what the screen says when a person has
// nothing to press, or why an action is missing.
export function browserHint(s: BrowserScreen): string {
  if (s.load === 'loading') return 'Loading'
  if (s.conn === 'down') return 'Offline: reconnecting'
  if (s.load === 'failed') return 'Could not load'
  if (s.count === 0) return 'This Space has no objects yet'
  return ''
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
