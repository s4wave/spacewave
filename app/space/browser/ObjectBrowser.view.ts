// The Space object browser: a tree of objects by type or by key, and search
// next to the data. Opening an object leaves for its viewer.

type Browser = {
  view: string
  load: string
  conn: string
  count: number
}

export const title = 'Space object browser'

// Offline and a failed read are one: the screen says
// which, and offers Retry when the connection is up.
export const state = (v: Browser) => {
  if (v.conn === 'down' || v.load === 'failed')
    return 'Cannot load: offline or Retry'
  if (v.view === 'tree') return 'Objects by type or by key'
  return 'Search results'
}

export const step = (action: string, from: Browser, to: Browser) => {
  if (state(from) === state(to)) return null
  if (action === 'Disconnect') return 'connection drops'
  if (action === 'LoadFails') return 'read fails'
  if (action === 'Reconnect') return 'connection returns'
  if (action !== 'Press') return null
  if (to.load === 'loading' && to.view === from.view) return 'Retry'
  if (to.view === 'search') return 'searches'
  if (from.view === 'search') return 'Back'
  return null
}
