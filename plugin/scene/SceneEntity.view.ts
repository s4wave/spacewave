// One tracked object in a Scene, as a person watching it sees it.

type Entity = {
  dev: string
  track: string
  fresh: boolean
  known: string
  clock: string
  at: string
  view: string
}

export const title = 'A tracked object in a Scene: what the viewer shows'

const labels: Record<string, string> = {
  connecting: 'Connecting: the stored spot',
  live: 'Live: the dot follows it',
  stale: 'Not seen: the dot holds still',
  ended: 'Stopped: the last spot',
  offline: 'Offline: last spot and its age',
  history: 'Looking back: the stored path',
  gap: 'Looking back: a gap, no dot',
}

export const state = (v: Entity) => labels[v.view] ?? v.view

const steps: Record<string, string> = {
  Open: 'its computer answers',
  Arrive: 'a position arrives',
  Stall: 'a second, no position',
  Ends: 'its feed stops',
  Notice: 'its computer comes or goes',
  Revise: 'its computer changes',
  PressLive: 'you press Live',
}

export const step = (action: string, from: Entity, to: Entity) => {
  if (from.view === to.view) return null
  if (action === 'Back') return 'you drag back'
  if (action.startsWith('Scrub')) return 'you scrub'
  return steps[action] ?? null
}

export const group = (v: Entity) =>
  v.clock === 'scrub' ? 'past' : v.view === 'live' ? 'live' : 'waiting'

export const colors = { live: 'teal', waiting: 'orange', past: 'purple' }
