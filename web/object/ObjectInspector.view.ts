// The Object Inspector's lenses and what the selected lens shows.

type Inspector = {
  open: boolean
  lens: string
  read: Record<string, string>
  more: boolean
  paging: boolean
  holes: boolean
}

export const title = 'Object Inspector: lazy lenses'

const lensNames: Record<string, string> = {
  overview: 'Overview',
  relations: 'Relations',
  history: 'History',
  storage: 'Storage',
}

export const state = (v: Inspector) => {
  if (!v.open) return 'Closed'
  const name = lensNames[v.lens] ?? v.lens
  if (v.lens === 'overview') return name
  const read = v.read[v.lens]
  if (read === 'idle' || read === 'loading') return `${name}: reading`
  if (read === 'failed') return `${name}: failed, Retry shown`
  if (v.lens === 'history' && v.paging) return `${name}: reading next page`
  if (v.lens === 'history' && v.more) return `${name}: Load more shown`
  if (v.lens === 'storage' && v.holes) return `${name}: missing blocks`
  return `${name}: ready`
}

export const step = (action: string, from: Inspector, to: Inspector) => {
  // A step that keeps the drawn state draws no edge.
  if (state(from) === state(to)) return null

  // Each action labels the edge it draws.
  if (action === 'Open') return 'clicks the object pill'
  if (action === 'Close') return 'closes'
  if (action === 'Select') return 'selects a lens'
  if (action === 'Arrive') return 'read arrives'
  if (action === 'Fail') return 'read fails'
  if (action === 'Retry') return 'presses Retry'
  if (action === 'LoadMore') return 'presses Load more'
  if (action === 'PageArrive') return 'page arrives'
  if (action === 'PageFail') return 'page fails'
  if (action === 'FetchMissing') return 'presses Fetch missing'
  if (action === 'Delete') return 'deletes the object'
  return null
}
