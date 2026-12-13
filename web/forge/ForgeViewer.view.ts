// The Forge viewer shell: the record's read state, its outcome, the view
// and a row's disclosure, as the person sees them.

type ForgeViewer = {
  read: string
  outcome: string
  view: string
  row: string
}

export const title = 'Forge viewer: status, outcome, view and row detail'

// body words what fills the viewer under the bar.
const body = (v: ForgeViewer) => {
  if (v.read === 'waiting') return 'loading'
  if (v.read === 'failed') return 'could not read, Retry'
  if (v.read === 'empty') return 'no data yet'
  if (v.view !== 'list') return 'other view'
  return v.row === 'open' ? 'list, row open' : 'list'
}

export const state = (v: ForgeViewer) => ({
  Body: body(v),
  Notice:
    v.read === 'read' && v.outcome === 'failed' ? 'why it failed' : 'none',
})

const steps: Record<string, string> = {
  Read: 'the record reads',
  Change: 'the run moves on',
  Retry: 'presses Retry',
  SwitchView: 'picks a view',
  Toggle: 'presses the row chevron',
}

export const step = (action: string, from: ForgeViewer, to: ForgeViewer) => {
  const a = state(from)
  const b = state(to)
  if (a.Body === b.Body && a.Notice === b.Notice) return null
  return steps[action] ?? null
}
