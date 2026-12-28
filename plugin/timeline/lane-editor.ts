import {
  CurveInterpolation,
  Track,
  type Clip,
} from '@s4wave/sdk/timeline/timeline.pb.js'

// KeyframeSelection identifies one selected keyframe on a control clip.
export interface KeyframeSelection {
  trackId: string
  clipId: string
  keyframeIndex: number
}

// DragPreview holds the in-progress local position of a dragged keyframe before
// pointerup commits it to World state.
export interface DragPreview {
  trackId: string
  clipId: string
  keyframeIndex: number
  offsetNs: bigint
  value: number
}

// UndoEntry stores the previous Track snapshot before a committed edit.
export interface UndoEntry {
  trackId: string
  previous: Track
}

// LaneEditorState tracks keyframe selection, drag preview, undo history,
// in-flight save state, and the latest edit notice.
export interface LaneEditorState {
  selected: KeyframeSelection | null
  drag: DragPreview | null
  undoStack: UndoEntry[]
  saving: boolean
  notice: string | null
}

// LaneEditorAction enumerates every transition handled by laneEditorReducer.
export type LaneEditorAction =
  | { type: 'select'; selection: KeyframeSelection | null }
  | { type: 'drag-start'; drag: DragPreview }
  | { type: 'drag-move'; offsetNs: bigint; value: number }
  | { type: 'drag-cancel' }
  | { type: 'save-start'; clearDrag?: boolean }
  | {
      type: 'save-ok'
      pushUndo?: UndoEntry
      popUndo?: boolean
      selected?: KeyframeSelection
    }
  | { type: 'save-error'; notice: string }
  | { type: 'clear-notice' }

// initialLaneEditorState is the clean idle editor state.
export const initialLaneEditorState: LaneEditorState = {
  selected: null,
  drag: null,
  undoStack: [],
  saving: false,
  notice: null,
}

// laneEditorReducer updates lane editing state without mutating prior objects.
export function laneEditorReducer(
  state: LaneEditorState,
  action: LaneEditorAction,
): LaneEditorState {
  switch (action.type) {
    case 'select':
      return { ...state, selected: action.selection }
    case 'drag-start':
      return {
        ...state,
        selected: {
          trackId: action.drag.trackId,
          clipId: action.drag.clipId,
          keyframeIndex: action.drag.keyframeIndex,
        },
        drag: action.drag,
        notice: null,
      }
    case 'drag-move':
      if (!state.drag) return state
      return {
        ...state,
        drag: {
          ...state.drag,
          offsetNs: action.offsetNs,
          value: action.value,
        },
      }
    case 'drag-cancel':
      return { ...state, drag: null }
    case 'save-start':
      return {
        ...state,
        saving: true,
        notice: null,
        drag: action.clearDrag ? null : state.drag,
      }
    case 'save-ok': {
      let undoStack = state.undoStack
      if (action.popUndo) {
        undoStack = undoStack.slice(0, -1)
      } else if (action.pushUndo) {
        undoStack = [...undoStack, action.pushUndo]
      }
      return {
        ...state,
        saving: false,
        drag: null,
        selected: action.selected ?? state.selected,
        undoStack,
        notice: null,
      }
    }
    case 'save-error':
      return { ...state, saving: false, drag: null, notice: action.notice }
    case 'clear-notice':
      return { ...state, notice: null }
  }
}

// cloneTrack deep-clones a Track through protobuf binary encoding.
export function cloneTrack(track: Track): Track {
  return Track.fromBinary(Track.toBinary(track))
}

// isNormalizedControlClip reports whether a clip binds a DMX or MIDI lane
// whose scalar values must stay inside [0, 1].
export function isNormalizedControlClip(clip: Clip): boolean {
  if (clip.body?.case !== 'control') return false
  const targetCase = clip.body.value.lane?.target?.case
  return targetCase === 'dmx' || targetCase === 'midi'
}

// clampBigInt bounds value inside [min, max].
function clampBigInt(value: bigint, min: bigint, max: bigint): bigint {
  if (value < min) return min
  if (value > max) return max
  return value
}

// moveKeyframeInTrackWithIndex clones track, moves one control keyframe
// clamped to the clip duration (and [0, 1] for DMX/MIDI lanes), sorts
// keyframes by offset, and returns both the updated track and the moved
// keyframe's post-sort index.
export function moveKeyframeInTrackWithIndex(
  track: Track,
  clipId: string,
  keyframeIndex: number,
  offsetNs: bigint,
  value: number,
): { track: Track; keyframeIndex: number } {
  const next = cloneTrack(track)
  const clip = (next.clips ?? []).find((c) => c.id === clipId)
  if (!clip || clip.body?.case !== 'control') {
    return { track: next, keyframeIndex }
  }

  const keyframes = clip.body.value.keyframes ?? []
  const target = keyframes[keyframeIndex]
  if (!target) {
    return { track: next, keyframeIndex }
  }

  const clampedOffset = clampBigInt(offsetNs, 0n, clip.durationNs ?? 0n)
  const finiteValue = Number.isFinite(value) ? value : (target.value ?? 0)
  const clampedValue = isNormalizedControlClip(clip)
    ? Math.max(0, Math.min(1, finiteValue))
    : finiteValue

  target.offsetNs = clampedOffset
  target.value = clampedValue
  keyframes.sort((a, b) => {
    const da = a.offsetNs ?? 0n
    const db = b.offsetNs ?? 0n
    return da < db ? -1 : da > db ? 1 : 0
  })
  const movedIndex = keyframes.indexOf(target)
  return {
    track: next,
    keyframeIndex: movedIndex >= 0 ? movedIndex : keyframeIndex,
  }
}

// moveKeyframeInTrack clones track, moves one control keyframe clamped to the
// clip duration (and [0, 1] for DMX/MIDI lanes), and sorts keyframes by offset.
export function moveKeyframeInTrack(
  track: Track,
  clipId: string,
  keyframeIndex: number,
  offsetNs: bigint,
  value: number,
): Track {
  return moveKeyframeInTrackWithIndex(track, clipId, keyframeIndex, offsetNs, value)
    .track
}

// setKeyframeInterpolationInTrack clones track and sets the interpolation mode
// on one control keyframe.
export function setKeyframeInterpolationInTrack(
  track: Track,
  clipId: string,
  keyframeIndex: number,
  interpolation: CurveInterpolation,
): Track {
  const next = cloneTrack(track)
  const clip = (next.clips ?? []).find((c) => c.id === clipId)
  if (!clip || clip.body?.case !== 'control') return next

  const target = (clip.body.value.keyframes ?? [])[keyframeIndex]
  if (!target) return next

  target.interpolation = interpolation
  return next
}
