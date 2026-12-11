// One command's row in the keyboard shortcuts tab: where its keys come from,
// the recorder, the question a taken key raises, and the account write.

type Row = {
  mode: string
  src: string
  has: boolean
  contested: string
  deviceOnly: boolean
  write: string
  attempt: string
}

export const title = 'Keyboard shortcuts: one command row'

// Where the keys live (default, account, this device), the "Only on this
// device" switch and who answers a shared key change no label, so the chart
// stays about what the person is doing and what is in flight.
export const state = (v: Row) => {
  if (v.write === 'pending') return 'Saving to your account'
  if (v.write === 'failed') return 'Your account did not save'
  if (v.mode === 'recording') return 'Recording: press the new shortcut'
  if (v.mode === 'conflict') return 'That key is already used'
  return 'Row lists its shortcuts'
}

const edits: Record<string, string> = {
  set: 'presses a free key',
  take: 'presses Take it',
  both: 'presses Keep both',
  remove: 'presses Remove',
  reset: 'presses Reset',
  resetAll: 'presses Reset all',
}

export const step = (action: string, from: Row, to: Row) => {
  if (action === 'RecordFree') return 'presses a free key'
  if (action === 'RecordTaken') return 'presses a key another command uses'
  if (action === 'WriteLands') return 'the account saves'
  if (action === 'WriteFails') return 'the account refuses or is offline'
  if (action === 'ChangedElsewhere') return 'another device changes the keymap'
  if (from.deviceOnly !== to.deviceOnly) return null
  if (from.write === 'failed') {
    if (to.write === 'pending') return 'presses Try again'
    return 'presses Discard or Save on this device'
  }
  if (to.write === 'pending') return edits[to.attempt]
  if (to.mode === 'recording') {
    return from.mode === 'conflict' ? 'presses Try another' : 'presses Change'
  }
  if (from.mode === 'recording') return 'presses a free key, or Esc'
  if (from.mode === 'conflict') return 'presses Take it, Keep both or Cancel'
  return 'presses Remove or Reset'
}
