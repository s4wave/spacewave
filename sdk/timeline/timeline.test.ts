import { describe, expect, it } from 'vitest'
import {
  CreateTimelineOp,
  CreateTimelineOpTypeID,
  SegmentGateMode,
  Timeline,
  TimelineTypeID,
  TrackKind,
} from './timeline.js'

describe('sdk/timeline proto roundtrip', () => {
  it('roundtrips Timeline and CreateTimelineOp via binary encoding', () => {
    expect(TimelineTypeID).toBe('spacewave/timeline')
    expect(CreateTimelineOpTypeID).toBe('spacewave/timeline/create')

    const tl = Timeline.create({
      name: 'Stage Timeline',
      timebase: { fpsNum: 30, fpsDen: 1, dropFrame: false },
      segments: [
        {
          id: 'seg-1',
          name: 'Hold Gate',
          startNs: 0n,
          durationNs: 5_000_000_000n,
          gateMode: SegmentGateMode.SEGMENT_GATE_MODE_WAIT_OPERATOR,
          gateLabel: 'Press GO',
        },
      ],
      tracks: [
        {
          id: 'trk-sig',
          name: 'Cues',
          kind: TrackKind.TRACK_KIND_SIGNAL,
          clips: [
            {
              id: 'c1',
              name: 'Start',
              startNs: 0n,
              durationNs: 1_000_000n,
              body: { case: 'signal', value: { cueId: 'cue/start' } },
            },
          ],
        },
      ],
    })

    const bytes = Timeline.toBinary(tl)
    const decoded = Timeline.fromBinary(bytes)
    expect(decoded.name).toBe('Stage Timeline')
    expect(decoded.segments[0]?.gateMode).toBe(
      SegmentGateMode.SEGMENT_GATE_MODE_WAIT_OPERATOR,
    )
    expect(decoded.tracks[0]?.kind).toBe(TrackKind.TRACK_KIND_SIGNAL)

    const op = CreateTimelineOp.create({
      objectKey: 'timeline/stage',
      name: 'Stage Timeline',
      timebase: { fpsNum: 30, fpsDen: 1 },
    })
    const opDecoded = CreateTimelineOp.fromBinary(CreateTimelineOp.toBinary(op))
    expect(opDecoded.objectKey).toBe('timeline/stage')
    expect(opDecoded.timebase?.fpsNum).toBe(30)
  })
})
