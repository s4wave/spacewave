// The Scene viewer's states, as SceneViewer.tla names them. The Scene and the
// write role come from the World and the Space; the splat layer's lifecycle
// is the reducer below.

// SplatRef names a splat file: a UnixFS object and the file's path in it.
export interface SplatRef {
  objectKey: string
  path: string
}

// sameSplat reports whether two refs name the same file.
export function sameSplat(a: SplatRef | null, b: SplatRef | null): boolean {
  return a?.objectKey === b?.objectKey && a?.path === b?.path
}

// LayerState is the splat layer: none, writing the picked splat to the
// Scene, loading its bytes, shown, or failed with the step Retry repeats.
// Each attempt to read the splat has its own number, so a retry remounts the
// loader.
export type LayerState =
  | { kind: 'none' }
  | { kind: 'writing'; splat: SplatRef }
  | {
      kind: 'loading'
      splat: SplatRef
      attempt: number
      loaded: number
      total: number
    }
  | { kind: 'shown'; splat: SplatRef; attempt: number }
  | {
      kind: 'failed'
      splat: SplatRef
      attempt: number
      message: string
      step: 'write' | 'read'
    }

// LayerEvent moves the splat layer between its states.
export type LayerEvent =
  // scene reports the splat layer of the watched Scene block.
  | { type: 'scene'; splat: SplatRef | null }
  // pick starts writing a chosen splat to the Scene.
  | { type: 'pick'; splat: SplatRef }
  // writeFailed reports the World refused or lost the layer write.
  | { type: 'writeFailed'; message: string }
  // progress reports bytes read of the splat file.
  | { type: 'progress'; loaded: number; total: number }
  // shown reports the splat is drawn.
  | { type: 'shown' }
  // readFailed reports the splat could not be read or parsed.
  | { type: 'readFailed'; message: string }
  // retry repeats the failed step.
  | { type: 'retry' }

export const initialLayer: LayerState = { kind: 'none' }

// layerSplat returns the splat the layer is writing, loading or showing.
function layerSplat(state: LayerState): SplatRef | null {
  return state.kind === 'none' ? null : state.splat
}

// reduceLayer applies one event to the splat layer.
export function reduceLayer(state: LayerState, event: LayerEvent): LayerState {
  switch (event.type) {
    case 'scene':
      // A picked splat stays optimistic until the watched Scene shows it.
      if (sameSplat(event.splat, layerSplat(state))) {
        return state.kind === 'writing' ? loading(event.splat!, 0) : state
      }
      if (!event.splat) return state.kind === 'writing' ? state : initialLayer
      return loading(event.splat, 0)
    case 'pick':
      return { kind: 'writing', splat: event.splat }
    case 'writeFailed':
      return state.kind === 'writing'
        ? {
            kind: 'failed',
            splat: state.splat,
            attempt: 0,
            message: event.message,
            step: 'write',
          }
        : state
    case 'progress':
      return state.kind === 'loading'
        ? { ...state, loaded: event.loaded, total: event.total }
        : state
    case 'shown':
      return state.kind === 'loading'
        ? { kind: 'shown', splat: state.splat, attempt: state.attempt }
        : state
    case 'readFailed':
      return state.kind === 'loading'
        ? {
            kind: 'failed',
            splat: state.splat,
            attempt: state.attempt,
            message: event.message,
            step: 'read',
          }
        : state
    case 'retry':
      if (state.kind !== 'failed') return state
      return state.step === 'write'
        ? { kind: 'writing', splat: state.splat }
        : loading(state.splat, state.attempt + 1)
  }
}

function loading(splat: SplatRef, attempt: number): LayerState {
  return { kind: 'loading', splat, attempt, loaded: 0, total: 0 }
}

// Placement is one placing write: the new frame's key, the object placed in
// it, and its position in the root frame, in meters.
export interface Placement {
  frameKey: string
  objectKey: string
  position: [number, number, number]
}

// PlaceState is the placing tool and its write, as SceneViewer.tla's mode
// and save: idle, placing an object with the gizmo, the placement written and
// shown until the frame watch shows it, or the write failed.
export type PlaceState =
  | { kind: 'idle' }
  | { kind: 'placing'; objectKey: string }
  | { kind: 'pending'; placement: Placement }
  | { kind: 'failed'; placement: Placement; message: string }

// PlaceEvent moves the placing tool between its states.
export type PlaceEvent =
  // place opens the gizmo for an object.
  | { type: 'place'; objectKey: string }
  // cancel closes the gizmo without writing.
  | { type: 'cancel' }
  // drop writes the placement where the gizmo is.
  | { type: 'drop'; placement: Placement }
  // frames reports the frames the watch holds; the pending one ends there.
  | { type: 'frames'; keys: ReadonlySet<string> }
  // rejected reports the World refused or lost the write.
  | { type: 'rejected'; message: string }
  // retrySave writes the failed placement again.
  | { type: 'retrySave' }
  // discard drops the failed placement.
  | { type: 'discard' }
  // demoted reports the write role was taken away, which closes the gizmo.
  | { type: 'demoted' }

export const initialPlace: PlaceState = { kind: 'idle' }

// reducePlace applies one event to the placing tool.
export function reducePlace(state: PlaceState, event: PlaceEvent): PlaceState {
  switch (event.type) {
    case 'place':
      return state.kind === 'idle'
        ? { kind: 'placing', objectKey: event.objectKey }
        : state
    case 'cancel':
    case 'demoted':
      return state.kind === 'placing' ? initialPlace : state
    case 'drop':
      return state.kind === 'placing'
        ? { kind: 'pending', placement: event.placement }
        : state
    case 'frames':
      return state.kind === 'pending' &&
        event.keys.has(state.placement.frameKey)
        ? initialPlace
        : state
    case 'rejected':
      return state.kind === 'pending'
        ? {
            kind: 'failed',
            placement: state.placement,
            message: event.message,
          }
        : state
    case 'retrySave':
      return state.kind === 'failed'
        ? { kind: 'pending', placement: state.placement }
        : state
    case 'discard':
      return state.kind === 'failed' ? initialPlace : state
  }
}

// SceneStatus is the Scene object: opening, ready, or deleted.
export type SceneStatus = 'loading' | 'ready' | 'gone'

// SceneButton is a press the viewer offers, as SceneViewer.tla names it.
export type SceneButton =
  | 'open'
  | 'retry'
  | 'add'
  | 'place'
  | 'drop'
  | 'cancel'
  | 'retrysave'
  | 'discard'

// SceneView is what the viewer shows: whether it draws, its presses, and the
// line that says what the person waits for when nothing can be pressed.
export interface SceneView {
  drawing: boolean
  buttons: SceneButton[]
  hint: string
}

// sceneView derives the screen from the state alone, as Shown and Hint do in
// SceneViewer.tla. Orbiting is the canvas itself, so it has no button.
export function sceneView(
  gl: boolean,
  scene: SceneStatus,
  layer: LayerState,
  place: PlaceState,
  writer: boolean,
): SceneView {
  if (!gl) {
    return { drawing: false, buttons: [], hint: 'This browser cannot draw 3D' }
  }
  if (scene === 'loading') {
    return { drawing: false, buttons: [], hint: 'Opening the Scene' }
  }
  if (scene === 'gone') {
    return { drawing: false, buttons: [], hint: 'This Scene was deleted' }
  }
  const buttons: SceneButton[] = []
  // open is the placed things' list, the keyboard's way to what a marker
  // click opens.
  if (
    (layer.kind === 'loading' || layer.kind === 'shown') &&
    place.kind !== 'placing'
  ) {
    buttons.push('open')
  }
  if (layer.kind === 'failed') buttons.push('retry')
  if (writer && (layer.kind === 'none' || layer.kind === 'failed')) {
    buttons.push('add')
  }
  if (writer && layer.kind === 'shown' && place.kind === 'idle') {
    buttons.push('place')
  }
  if (place.kind === 'placing') buttons.push('drop', 'cancel')
  if (place.kind === 'failed') {
    if (writer) buttons.push('retrysave')
    buttons.push('discard')
  }
  return {
    drawing: true,
    buttons,
    hint: layerHint(layer) || placeHint(place),
  }
}

function placeHint(place: PlaceState): string {
  switch (place.kind) {
    case 'pending':
      return 'Saving the placement'
    case 'failed':
      return `Could not save the placement: ${place.message}`
    default:
      return ''
  }
}

function layerHint(layer: LayerState): string {
  switch (layer.kind) {
    case 'none':
      return 'This Scene has no splat yet'
    case 'writing':
      return 'Saving the splat'
    case 'loading':
      return layer.total
        ? `Loading the splat: ${formatMB(layer.loaded)} of ${formatMB(layer.total)}`
        : 'Loading the splat'
    case 'failed':
      return layer.step === 'write'
        ? `Could not save the splat: ${layer.message}`
        : `Could not load the splat: ${layer.message}`
    case 'shown':
      return ''
  }
}

function formatMB(bytes: number): string {
  return `${(bytes / 1e6).toFixed(1)} MB`
}
