// The Scene viewer, as the person who opened it sees it.

type Viewer = {
  gl: string
  scene: string
  layer: string
  role: string
  mode: string
  save: string
  picker: string
  graph: string
  pin: string
  anchor: string
}

export const title = 'Opening a Scene and placing a spot'

export const state = (v: Viewer) => {
  if (v.gl === 'none') return 'No 3D: this browser cannot draw it'
  if (v.scene === 'loading') return 'Opening the Scene'
  if (v.scene === 'gone') return 'Deleted by someone else'
  if (v.scene === 'failed') return 'Scene read failed: Retry'
  if (v.mode === 'placing') return 'Placing: tap a spot'
  if (v.picker === 'list') return 'Picking what to place'
  if (v.picker === 'editing') return 'New tag: family, number, size'
  if (v.picker === 'saving') return 'Creating the tag'
  if (v.picker === 'failed') return 'Tag not created: Try again'
  if (v.pin === 'pending') return 'Pinning the node'
  if (v.pin === 'failed') return 'Pin not saved: Retry or Discard'
  if (v.save === 'pending') return 'Saving the spot'
  if (v.save === 'failed') return 'Not saved: Retry or Discard'
  if (v.layer === 'none')
    return v.role === 'writer' ? 'Empty: pick a splat' : 'Empty: no splat yet'
  if (v.layer === 'loading') return 'Loading the splat'
  if (v.layer === 'failed') return 'Splat failed: Retry'
  if (v.graph === 'loading') return 'Laying out the graph'
  if (v.graph === 'failed') return 'Graph failed: Retry'
  return v.anchor === 'set'
    ? 'Viewing: zoom from the room to the globe'
    : 'Viewing: orbit the room'
}

const steps: Record<string, string> = {
  SceneOpens: 'it opens',
  SceneDeleted: 'someone deletes it',
  SceneFails: 'the read fails',
  RetryScene: 'you press Retry',
  LayerLoads: 'the splat loads',
  LayerFails: 'the read or write fails',
  Retry: 'you press Retry',
  Add: 'you pick a splat',
  Promoted: 'you get the write role',
  Place: 'you press Place',
  Pick: 'you pick a thing',
  NewTag: 'you press New tag',
  Create: 'you create the tag',
  CancelTag: 'you cancel the tag',
  TagCreated: 'the World has the tag',
  TagRefused: 'the tag write fails',
  Cancel: 'you cancel',
  Drop: 'you tap a spot',
  Saved: 'the World shows it',
  Rejected: 'the write fails',
  RetrySave: 'you press Retry to save',
  Discard: 'you discard it',
  Demoted: 'your write role is removed',
  AddGraph: 'you add a graph',
  RetryGraph: 'you retry the graph',
  GraphLoads: 'the graph lays out',
  GraphFails: 'the graph read fails',
  Drag: 'you drop a dragged node',
  PinSaved: 'the World shows the pin',
  PinRefused: 'the pin write fails',
  RetryPin: 'you retry the pin',
  DiscardPin: 'you discard the pin',
  Anchored: 'someone places it on the Earth',
  Unanchored: 'someone clears its place on the Earth',
}

export const step = (action: string, from: Viewer, to: Viewer) =>
  state(from) === state(to) ? null : (steps[action] ?? null)

export const group = (v: Viewer) =>
  v.gl === 'none' || v.scene === 'gone' || v.scene === 'failed'
    ? 'stopped'
    : v.mode === 'placing' ||
        v.save !== 'idle' ||
        v.picker !== 'closed' ||
        v.pin !== 'idle'
      ? 'editing'
      : 'viewing'

export const colors = { viewing: 'teal', editing: 'orange', stopped: 'purple' }
