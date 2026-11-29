// The Scene viewer, as the person who opened it sees it.

type Viewer = {
  gl: string
  scene: string
  layer: string
  role: string
  mode: string
  save: string
}

export const title = 'Opening a Scene and placing a spot'

export const state = (v: Viewer) => {
  if (v.gl === 'none') return 'No 3D: this browser cannot draw it'
  if (v.scene === 'loading') return 'Opening the Scene'
  if (v.scene === 'gone') return 'Deleted by someone else'
  if (v.mode === 'placing') return 'Placing: tap a spot'
  if (v.save === 'pending') return 'Saving the spot'
  if (v.save === 'failed') return 'Not saved: Retry or Discard'
  if (v.layer === 'none')
    return v.role === 'writer' ? 'Empty: pick a splat' : 'Empty: no splat yet'
  if (v.layer === 'loading') return 'Loading the splat'
  if (v.layer === 'failed') return 'Splat failed: Retry'
  return 'Viewing: orbit the room'
}

const steps: Record<string, string> = {
  SceneOpens: 'it opens',
  SceneDeleted: 'someone deletes it',
  LayerLoads: 'the splat loads',
  LayerFails: 'the read or write fails',
  Retry: 'you press Retry',
  Add: 'you pick a splat',
  Promoted: 'you get the write role',
  Place: 'you press Place',
  Cancel: 'you cancel',
  Drop: 'you tap a spot',
  Saved: 'the World shows it',
  Rejected: 'the write fails',
  RetrySave: 'you press Retry to save',
  Discard: 'you discard it',
  Demoted: 'your write role is removed',
}

export const step = (action: string, from: Viewer, to: Viewer) =>
  state(from) === state(to) ? null : (steps[action] ?? null)

export const group = (v: Viewer) =>
  v.gl === 'none' || v.scene === 'gone'
    ? 'stopped'
    : v.mode === 'placing' || v.save !== 'idle'
      ? 'editing'
      : 'viewing'

export const colors = { viewing: 'teal', editing: 'orange', stopped: 'purple' }
