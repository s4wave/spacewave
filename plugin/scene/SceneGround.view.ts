// The ground around an anchored Scene, as the person viewing it sees it.

type Ground = {
  anchor: string
  ground: string
  drawn: boolean
}

export const title = 'The globe around a Scene placed on the Earth'

const labels: Record<string, string> = {
  off: 'No place on the Earth: no globe',
  opening: 'Opening the globe',
  shown: 'The globe draws around the room',
  none: 'No globe, and why',
  limit: 'No globe until tomorrow',
  failed: 'Globe failed: Reopen',
  expired: 'Globe session ended: Reopen',
}

export const state = (v: Ground) =>
  (labels[v.ground] ?? v.ground) +
  (v.drawn && v.ground !== 'shown' ? ', tiles kept' : '')

const steps: Record<string, string> = {
  Anchored: 'someone places it on the Earth',
  Unanchored: 'someone clears its place',
  Opens: 'the cloud opens a session',
  Refused: 'the cloud refuses',
  Limited: "today's sessions are used",
  Fails: 'the request fails',
  Expires: 'the session ends',
  LimitEnds: 'a new day begins',
  Reopen: 'you press Reopen',
}

export const step = (action: string, from: Ground, to: Ground) =>
  state(from) === state(to) ? null : (steps[action] ?? null)

export const group = (v: Ground) =>
  v.ground === 'shown' ? 'viewing' : v.ground === 'off' ? 'stopped' : 'waiting'

export const colors = { viewing: 'teal', waiting: 'orange', stopped: 'purple' }
