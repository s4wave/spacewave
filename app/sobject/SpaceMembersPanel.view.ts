// The members list and one member's removal, as the manager sees them.

type Panel = {
  loaded: boolean
  present: boolean
  removal: string
}

export const title = 'Space members and removing one'

export const state = (v: Panel) => {
  if (!v.loaded) return 'Loading members'
  if (!v.present) return 'Only you listed'
  if (v.removal === 'confirming') return 'Asked to confirm'
  if (v.removal === 'pending') return 'Removing'
  if (v.removal === 'asked') return 'Group asked'
  if (v.removal === 'failed') return 'Removal failed'
  return 'Member listed'
}

export const step = (action: string, from: Panel, to: Panel) => {
  // A step that keeps the drawn state draws no edge.
  if (state(from) === state(to)) return null

  if (action === 'Load') return 'members arrive'
  if (action === 'PressRemove') return 'presses Remove'
  if (action === 'Cancel') return 'presses Cancel'
  if (action === 'Confirm') return 'confirms'
  if (action === 'Removed') return 'member removed'
  if (action === 'AskedGroup') return 'group must agree'
  if (action === 'Fail') return 'write fails'
  if (action === 'Leaves') return 'member leaves'
  if (action === 'Joins') return 'member joins'
  if (action === 'Reopen') return null
  return null
}
