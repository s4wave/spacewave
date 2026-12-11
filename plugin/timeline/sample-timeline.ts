import {
  SegmentGateMode,
  TrackKind,
  type Timeline,
} from '@s4wave/sdk/timeline/timeline.pb.js'

// S is one second in nanoseconds, as the Timeline's uint64 fields carry it.
const S = 1_000_000_000n

// sampleTimeline is a twelve-second show the tests run: an automatic intro,
// two WAIT_OPERATOR gates at 4 s and 10 s, one clip on each lane kind plus a
// muted spatial track, three beat markers, and safety bounds unless the
// caller leaves them out.
export function sampleTimeline(withBounds = true): Timeline {
  return {
    name: 'Stage show',
    timebase: { fpsNum: 30, fpsDen: 1 },
    segments: [
      {
        id: 'seg/finale',
        name: 'Finale',
        startNs: 10n * S,
        durationNs: 2n * S,
        gateMode: SegmentGateMode.WAIT_OPERATOR,
      },
      { id: 'seg/intro', name: 'Intro', startNs: 0n, durationNs: 4n * S },
      {
        id: 'seg/dancers',
        name: 'Dancers',
        startNs: 4n * S,
        durationNs: 6n * S,
        gateMode: SegmentGateMode.WAIT_OPERATOR,
        gateLabel: 'Cue dancers',
      },
    ],
    tracks: [
      {
        id: 'trk/lights',
        name: 'Lights',
        kind: TrackKind.CONTROL,
        clips: [
          {
            id: 'clip/wash',
            name: 'Wash',
            startNs: 1n * S,
            durationNs: 3n * S,
            body: {
              case: 'control',
              value: {
                channel: 'intensity',
                lane: {
                  target: { case: 'dmx', value: { universe: 1, address: 12 } },
                },
              },
            },
          },
        ],
      },
      {
        id: 'trk/score',
        name: 'Score',
        kind: TrackKind.AUDIO,
        clips: [
          {
            id: 'clip/score',
            name: 'Score',
            startNs: 0n,
            durationNs: 12n * S,
            body: { case: 'audio', value: { path: 'audio/score.wav' } },
          },
        ],
      },
      {
        id: 'trk/drone',
        name: 'Drone A',
        kind: TrackKind.SPATIAL,
        clips: [
          {
            id: 'clip/orbit',
            name: 'Orbit',
            startNs: 2n * S,
            durationNs: 6n * S,
            body: {
              case: 'spatial',
              value: {
                frameKey: 'frame/drone-a',
                curve: { keyframes: [{ offsetNs: 0n }, { offsetNs: 6n * S }] },
              },
            },
          },
        ],
      },
      {
        id: 'trk/spare',
        name: 'Drone B',
        kind: TrackKind.SPATIAL,
        muted: true,
        clips: [],
      },
      {
        id: 'trk/cues',
        name: 'Stage cues',
        kind: TrackKind.SIGNAL,
        clips: [
          {
            id: 'clip/go',
            name: 'Doors',
            startNs: 0n,
            durationNs: 1n * S,
            body: { case: 'signal', value: { cueId: 'cue/doors' } },
          },
        ],
      },
      { id: 'trk/unset', name: 'Unset', clips: [] },
    ],
    beatMarkers: [
      { timeNs: 2n * S, bar: 2, beat: 1, label: 'Verse' },
      { timeNs: 0n, bar: 1, beat: 1 },
      { timeNs: S / 2n, bar: 1, beat: 2 },
    ],
    safetyBounds: withBounds
      ? { maxLinearSpeedMps: 2, heartbeatTimeoutMs: 500n }
      : undefined,
  }
}
