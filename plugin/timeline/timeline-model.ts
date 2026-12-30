import {
  SegmentGateMode,
  TrackKind,
  type Clip,
  type ControlLane,
  type Timeline,
  type Track,
} from '@s4wave/sdk/timeline/timeline.pb.js'

import {
  compareTrackRecording,
  type RecordingComparisonView,
} from './recording-comparison.js'

// LaneKind is the domain a lane draws: the Timeline's track kinds, named for
// the person reading the lanes.
export type LaneKind = 'audio' | 'spatial' | 'control' | 'signal'

// LANE_KINDS orders the lane groups top to bottom.
const LANE_KINDS: readonly LaneKind[] = [
  'audio',
  'spatial',
  'control',
  'signal',
]

// LANE_LABELS names each lane group.
export const LANE_LABELS: Record<LaneKind, string> = {
  audio: 'Audio',
  spatial: 'Spatial 3D',
  control: 'Control',
  signal: 'Cues',
}

// ClipView is one clip block: where it starts and how long it runs, in
// nanoseconds, and a short detail line from its body.
interface ClipView {
  id: string
  name: string
  startNs: number
  durationNs: number
  detail: string
  clip?: Clip
}

// LaneView is one track's lane.
export interface LaneView {
  id: string
  name: string
  kind: LaneKind
  muted: boolean
  clips: ClipView[]
  track?: Track
  recordingComparison?: RecordingComparisonView | null
}

// SegmentView is one segment band. gate is set for WAIT_OPERATOR and
// WAIT_CONDITION segments.
export interface SegmentView {
  id: string
  name: string
  startNs: number
  durationNs: number
  gate: {
    label: string
    mode: SegmentGateMode
    portName?: string
  } | null
}

// GateView is one WAIT_OPERATOR or WAIT_CONDITION gate, at its segment's start.
export interface GateView {
  segmentId: string
  label: string
  atNs: number
  mode: SegmentGateMode
  portName?: string
}

// BeatView is one beat marker. downbeat is set on the first beat of a bar.
export interface BeatView {
  atNs: number
  bar: number
  beat: number
  downbeat: boolean
  label: string
}

// TimelineModel is what the viewer draws of a Timeline: its lanes grouped by
// kind, its segments and gates in time order, its beat markers, and the
// duration the ruler spans.
export interface TimelineModel {
  durationNs: number
  lanes: LaneView[]
  segments: SegmentView[]
  gates: GateView[]
  beats: BeatView[]
}

// buildTimelineModel projects a Timeline into the view model. Its arrays are
// fresh, sorted copies the caller may keep.
export function buildTimelineModel(timeline: Timeline): TimelineModel {
  // Project each known track into its lane, in lane-group order.
  const lanes = (timeline.tracks ?? [])
    .flatMap((track): LaneView[] => {
      const kind = laneKind(track.kind)
      if (!kind) return []
      const clips = (track.clips ?? []).map((clip) => ({
        id: clip.id ?? '',
        name: clip.name ?? '',
        startNs: Number(clip.startNs ?? 0n),
        durationNs: Number(clip.durationNs ?? 0n),
        detail: clipDetail(clip.body),
        clip,
      }))
      clips.sort((a, b) => a.startNs - b.startNs)
      return [
        {
          id: track.id ?? '',
          name: track.name ?? '',
          kind,
          muted: track.muted ?? false,
          clips,
          track,
          recordingComparison: compareTrackRecording(track, timeline.timebase),
        },
      ]
    })
    .sort((a, b) => LANE_KINDS.indexOf(a.kind) - LANE_KINDS.indexOf(b.kind))

  // Order the segments by start, then id, as the runner orders its gates.
  const segments = (timeline.segments ?? [])
    .map((segment) => ({
      id: segment.id ?? '',
      name: segment.name ?? '',
      startNs: Number(segment.startNs ?? 0n),
      durationNs: Number(segment.durationNs ?? 0n),
      gate:
        segment.gateMode === SegmentGateMode.WAIT_OPERATOR
          ? {
              label: segment.gateLabel || 'Press GO',
              mode: SegmentGateMode.WAIT_OPERATOR,
            }
          : segment.gateMode === SegmentGateMode.WAIT_CONDITION
            ? {
                label:
                  segment.gateLabel ||
                  segment.conditionGate?.portName ||
                  'Condition gate',
                mode: SegmentGateMode.WAIT_CONDITION,
                portName: segment.conditionGate?.portName || undefined,
              }
            : null,
    }))
    .sort((a, b) => a.startNs - b.startNs || a.id.localeCompare(b.id))
  const gates = segments.flatMap((segment) =>
    segment.gate
      ? [
          {
            segmentId: segment.id,
            label: segment.gate.label,
            atNs: segment.startNs,
            mode: segment.gate.mode,
            ...(segment.gate.portName
              ? { portName: segment.gate.portName }
              : {}),
          },
        ]
      : [],
  )

  // Order the beat markers in time.
  const beats = (timeline.beatMarkers ?? [])
    .map((marker) => ({
      atNs: Number(marker.timeNs ?? 0n),
      bar: marker.bar ?? 0,
      beat: marker.beat ?? 0,
      downbeat: (marker.beat ?? 0) <= 1,
      label: marker.label ?? '',
    }))
    .sort((a, b) => a.atNs - b.atNs)

  // Span the ruler to the last clip, segment, or beat end.
  const ends = [
    ...lanes.flatMap((lane) =>
      lane.clips.map((clip) => clip.startNs + clip.durationNs),
    ),
    ...segments.map((segment) => segment.startNs + segment.durationNs),
    ...beats.map((beat) => beat.atNs),
  ]
  return {
    durationNs: Math.max(0, ...ends),
    lanes,
    segments,
    gates,
    beats,
  }
}

// laneKind maps a track kind to its lane group, or null for an unset kind.
function laneKind(kind: TrackKind | undefined): LaneKind | null {
  switch (kind) {
    case TrackKind.AUDIO:
      return 'audio'
    case TrackKind.SPATIAL:
      return 'spatial'
    case TrackKind.CONTROL:
      return 'control'
    case TrackKind.SIGNAL:
      return 'signal'
    default:
      return null
  }
}

// clipDetail is the short line under a clip's name: the audio file, the
// curve's keyframe count, the control channel and raw lane, or the cue.
function clipDetail(body: Clip['body']): string {
  switch (body?.case) {
    case 'audio':
      return body.value.path ?? ''
    case 'spatial': {
      const keys = body.value.curve?.keyframes?.length ?? 0
      return `${keys} ${keys === 1 ? 'keyframe' : 'keyframes'}`
    }
    case 'control':
      return [body.value.channel, controlLane(body.value.lane?.target)]
        .filter(Boolean)
        .join(' · ')
    case 'signal':
      return body.value.cueId ?? ''
    default:
      return ''
  }
}

// controlLane names a raw device-native control lane, such as "DMX 1.12".
function controlLane(target: ControlLane['target']): string {
  switch (target?.case) {
    case 'dmx':
      return `DMX ${target.value.universe ?? 0}.${target.value.address ?? 0}`
    case 'midi':
      return `MIDI ch${target.value.channel ?? 0} #${target.value.number ?? 0}`
    case 'osc':
      return `OSC ${target.value.address ?? ''}`
    default:
      return ''
  }
}

// nextStop returns where a run's clock stops next after fromNs: the first
// WAIT_OPERATOR gate at or after it this run has not released, or the end.
export function nextStop(
  model: TimelineModel,
  released: readonly string[],
  fromNs: number,
): { atNs: number; gate: GateView | null } {
  const passed = new Set(released)
  const gate = model.gates.find(
    (g) => g.atNs >= fromNs && !passed.has(g.segmentId),
  )
  return gate
    ? { atNs: gate.atNs, gate }
    : { atNs: model.durationNs, gate: null }
}

// segmentAt returns the segment playing at atNs, the latest one to start at or
// before it that has not ended, or null between and outside segments.
export function segmentAt(
  model: TimelineModel,
  atNs: number,
): SegmentView | null {
  let found: SegmentView | null = null
  for (const segment of model.segments) {
    if (segment.startNs > atNs) break
    if (atNs < segment.startNs + segment.durationNs) found = segment
  }
  return found
}
