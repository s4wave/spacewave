// The Scanner viewer as drawn, by what the bar offers.

type Scanner = {
  watch: string
  up: boolean
  pages: number
  scan: string
  saving: boolean
}

export const title = 'Scanner: one document, page by page'

export const state = (v: Scanner) => {
  if (v.watch === 'waiting') return 'Loading'
  if (v.watch === 'failed') return 'Could not read, Retry shown'
  if (v.scan !== 'none') return 'Scanning, Stop shown'
  const pages = v.pages > 0
  if (!v.up) return pages ? 'No path, Save shown' : 'No path'
  return pages ? 'Scan and Save shown' : 'Scan shown'
}

export const step = (action: string, from: Scanner, to: Scanner) => {
  // Draw one document, and leave out the failures that end every state.
  if (state(from) === state(to)) return null
  const named: Record<string, string> = {
    WatchOpen: 'arrives',
    Retry: 'presses Retry',
    Return: 'a Device returns',
    Leave: 'last Device leaves',
    Scan: 'presses Scan',
    Again: 'presses Scan again',
    PageArrives: 'page arrives',
    ScanEnds: 'scan fails or stops',
    Remove: 'removes the last page',
  }
  if (action === 'WatchFail') {
    return from.pages === 0 && from.scan === 'none' ? 'watch fails' : null
  }
  if ((action === 'WatchOpen' || action === 'Retry') && from.pages > 0) {
    return null
  }
  return named[action] ?? null
}
