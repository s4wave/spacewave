// The Space object browser: a tree of objects by type or by key, relations
// to follow as a graph or a grouped list, and search next to the data.

type Browser = {
  view: string
  load: string
  conn: string
  target: string
  count: number
  rel: string
}

export const title = 'Space object browser'

// Offline and a failed read are one: the screen says
// which, and offers Retry when the connection is up.
export const state = (v: Browser) => {
  if (v.conn === 'down' || v.load === 'failed')
    return 'Cannot load: offline or Retry'
  if (v.view === 'tree') return 'Objects by type or by key'
  if (v.view === 'object')
    return v.target === 'deleted'
      ? 'Deleted by another writer'
      : `Object and its relations as a ${v.rel}`
  return 'Search results'
}

export const step = (action: string, from: Browser, to: Browser) => {
  if (state(from) === state(to)) return null
  if (action === 'Disconnect') return 'connection drops'
  if (action === 'LoadFails') return 'read fails'
  if (action === 'Reconnect') return 'connection returns'
  if (action === 'OtherDeletes') return 'another writer deletes it'
  if (action !== 'Press') return null
  if (from.rel !== to.rel) return 'Graph or List'
  if (to.load === 'loading' && to.view === from.view) return 'Retry'
  if (to.view === 'object') return 'opens an object'
  if (to.view === 'search') return 'searches'
  if (from.view === 'object' || from.view === 'search') return 'Back'
  return null
}
