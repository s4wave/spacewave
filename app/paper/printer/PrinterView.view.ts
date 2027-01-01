// The Printer viewer as drawn: the paths in one half of the state, the
// document in the other.

type Printer = { watch: string; up: string[]; job: string }

export const title = 'Printer: paths and one document'

export const state = (v: Printer) => {
  if (v.watch === 'waiting') return 'Loading'
  if (v.watch === 'failed') return 'Could not read, Retry shown'
  const print = v.up.length === 0 ? 'No path' : 'Print shown'
  const jobs: Record<string, string> = {
    offered: 'connecting',
    taken: 'printing',
    stopped: 'needs attention',
  }
  return jobs[v.job] ? `${print}, ${jobs[v.job]}` : print
}

export const step = (action: string, from: Printer, to: Printer) => {
  // Draw the changes of the document while one path works.
  if (state(from) === state(to)) return null
  if (from.watch !== to.watch) {
    if (from.job !== 'none') return null
    if (action === 'WatchOpen') return 'arrives'
    return action === 'WatchFail' ? 'watch fails' : 'presses Retry'
  }
  if (from.up.length !== to.up.length) {
    if (from.job !== 'none') return null
    return to.up.length === 0 ? 'last Device leaves' : 'a Device returns'
  }
  const named: Record<string, string> = {
    Print: 'picks a file',
    Take: 'a Device is ready',
    Refuse: 'no path takes it',
  }
  if (action !== 'JobStep') return named[action] ?? null
  if (from.up.length === 0) return null
  return to.job === 'stopped' ? 'printer stops' : 'job ends'
}
