// The Relations lens's graph: what it draws and which edit runs.

type Graph = {
  read: string
  nodes: number
  expRead: string
  filtered: boolean
  form: string
  addFail: boolean
  row: string
  rmFail: boolean
}

export const title = 'Relation graph: expand, filter and edit links'

export const state = (v: Graph) => {
  if (v.read === 'loading') return 'Loading relations'
  if (v.read === 'failed') return 'Could not load relations, Retry shown'
  if (v.form === 'adding') return 'Adding a link'
  if (v.row === 'removing') return 'Removing a link'
  if (v.addFail) return 'Link failed, form open'
  if (v.form === 'open') return 'Add link form open'
  if (v.rmFail) return 'Removal failed'
  if (v.row === 'confirming') return 'Asks to remove a link'
  if (v.expRead === 'failed') return 'Expansion failed, Retry shown'
  if (v.nodes > 0) return 'Expanded graph'
  return 'Relations drawn'
}

export const step = (action: string, from: Graph, to: Graph) => {
  // A step that keeps the drawn state draws no edge.
  if (state(from) === state(to)) return null

  // Each action labels the edge it draws.
  if (action === 'Arrive') return 'read arrives'
  if (action === 'Fail') return 'read fails'
  if (action === 'Retry') return 'presses Retry'
  if (action === 'Expand') return 'presses Expand'
  if (action === 'Collapse') return 'presses Collapse'
  if (action === 'ExpandDone') return 'expansion read ends'
  if (action === 'RetryExpand') return 'presses Retry'
  if (action === 'OpenForm') return 'presses Add link'
  if (action === 'Cancel') return 'presses Cancel'
  if (action === 'Submit') return 'presses Add'
  if (action === 'AddLand') return 'link lands'
  if (action === 'AddFail') return 'link fails'
  if (action === 'Unlink') return 'presses Remove link'
  if (action === 'Keep') return 'presses Keep'
  if (action === 'Confirm') return 'presses Remove'
  if (action === 'RemoveLand') return 'removal lands'
  if (action === 'RemoveFail') return 'removal fails'
  return null
}
