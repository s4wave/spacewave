// The QR scanner dialog of a linking step, as drawn.

type Scanner = {
  camera: 'starting' | 'running' | 'stopped' | 'failed'
  dialog: 'open' | 'closed' | 'read'
  taken: number
}

export const title = 'Scan a QR code'

export const state = (v: Scanner) => {
  if (v.dialog === 'closed') return 'The step, unchanged'
  if (v.dialog === 'read') return 'The step, with the code filled in'
  if (v.camera === 'failed') return 'Couldn’t open the camera'
  if (v.camera === 'running') return 'Camera picture'
  return 'Empty square, asking for the camera'
}

// What the camera does once the dialog is gone shows nothing.
export const step = (action: string) => {
  if (action === 'Start') return 'the browser allows the camera'
  if (action === 'Fail') return 'the camera is refused or missing'
  if (action === 'Read') return 'the camera reads a pairing code'
  if (action === 'Close') return 'the person closes the dialog'
  return null
}
