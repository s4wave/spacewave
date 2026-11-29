// The Make a splat dialog on a video or splat file, as drawn.

type Dialog = {
  devices: string
  capable: boolean
  chosen: boolean
  named: boolean
  start: string
}

export const title = 'Make a splat: Device, name and start'

export const state = (v: Dialog) => {
  if (v.start === 'applying') return 'Starting'
  if (v.start === 'approving') return 'Approving the run'
  if (v.start === 'unapproved') return 'Approval failed, Retry shown'
  if (v.start === 'started') return 'Run opens'
  if (v.devices === 'loading') return 'Looking for Devices'
  if (v.devices === 'failed') return 'Could not list Devices, Retry shown'
  if (!v.capable) return 'No Device can run the file'
  const refused = v.start === 'refused' ? ', refusal shown' : ''
  if (!v.chosen || !v.named) return 'Choosing' + refused
  return 'Ready to start' + refused
}

export const step = (action: string, from: Dialog, to: Dialog) => {
  // A step that keeps the drawn state draws no edge.
  if (state(from) === state(to)) return null
  const named: Record<string, string> = {
    RetryDevices: 'presses Retry',
    Choose: 'chooses a Device',
    Rename: 'edits the name',
    Start: 'presses Start',
    RetryApprove: 'presses Retry',
  }
  if (action === 'DevicesStep') {
    if (to.devices === 'failed') return 'list fails'
    return to.capable ? 'a capable Device listed' : 'no capable Device'
  }
  if (action === 'Apply') {
    return to.start === 'refused' ? 'op refused' : 'op applies'
  }
  if (action === 'Approve') {
    return to.start === 'started' ? 'run approved' : 'approval fails'
  }
  return named[action] ?? null
}
