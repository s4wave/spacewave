// How a theme reaches and stays in sync with a bridged plugin viewer,
// including rapid switches, out-of-order updates, and reconnects.

type State = {
  hostRev: number
  viewerPhase: string
  viewerRev: number
  pending: number[]
  lastRejected: boolean
}

export const title = 'How a theme stays in sync with every viewer'

export const state = (v: State) => {
  if (v.viewerPhase === 'closed') return 'Viewer closed'
  if (v.viewerPhase === 'connecting') return 'Viewer loading theme'
  if (v.lastRejected) return 'Invalid theme kept out'
  if (v.viewerRev === v.hostRev && v.pending.length === 0)
    return 'Viewer matches host theme'
  return 'Updating viewer to latest theme'
}

const arrows: Record<string, string> = {
  SelectValidTheme: 'you pick a new theme',
  DeliverUpdate: 'viewer applies latest theme',
  RejectInvalidPatch: 'bad theme arrives',
  CloseViewer: 'you close the pane',
  ReconnectViewer: 'you reopen the pane',
}

export const step = (action: string) => arrows[action] ?? null

export const group = (v: State) => {
  if (v.viewerPhase === 'closed') return 'end'
  if (v.viewerPhase === 'connecting') return 'start'
  if (v.lastRejected) return 'warn'
  return 'work'
}

export const colors = {
  start: 'blue',
  work: 'teal',
  warn: 'orange',
  end: 'tan',
}
