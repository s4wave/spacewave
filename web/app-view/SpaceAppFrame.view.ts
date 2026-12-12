// The frame around a Space app's view in one pane: what the person sees while
// it loads, shows rows, follows a search, and reports a refused change.

type Frame = { pane: string; rows: string; change: string }

export const title = 'The frame around a Space app view, in one pane'

const outside: Record<string, string> = {
  loading: 'Loading',
  failed: 'Failure with Retry',
  newer: 'This object needs a newer build',
  missing: 'The build for this object is missing',
}

// A pending change only turns its control off, so it shares a box with idle.
export const state = (v: Frame) => {
  if (v.pane !== 'content') return outside[v.pane]
  const rows = v.rows === 'previous' ? 'Previous rows, catching up' : 'The app'
  return v.change === 'refused' ? `${rows}\nchange refused` : rows
}

export const step = (action: string, from: Frame, _to: Frame) =>
  ({
    Attach: 'attached',
    AttachFails: 'cannot attach',
    ObjectIsNewer: 'object is newer',
    BuildIsMissing: 'no build',
    BuildChanges: from.pane === 'content' ? null : 'a build is installed',
    LoseConnection: 'connection lost',
    Retry: 'press Retry',
    Search: from.rows === 'previous' ? null : 'type in search',
    RowsArrive: 'rows arrive',
    Change: null,
    Accepted: null,
    Refused: 'change refused',
    Again: 'try again',
    Dismiss: 'dismiss',
  })[action] ?? null

export const group = (v: Frame) =>
  v.pane === 'failed' || v.change === 'refused'
    ? 'failure'
    : v.pane === 'content'
      ? 'app'
      : v.pane === 'loading'
        ? 'waiting'
        : 'stopped'

export const colors = {
  waiting: 'tan',
  app: 'teal',
  stopped: 'orange',
  failure: 'pink',
}
