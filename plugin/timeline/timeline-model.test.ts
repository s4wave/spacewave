import { describe, expect, it } from 'vitest'

import { SegmentGateMode } from '@s4wave/sdk/timeline/timeline.pb.js'

import { sampleTimeline } from './sample-timeline.js'
import { buildTimelineModel, nextStop } from './timeline-model.js'

describe('buildTimelineModel', () => {
  const model = buildTimelineModel(sampleTimeline())

  it('groups lanes by kind and drops tracks without one', () => {
    expect(model.lanes.map((lane) => [lane.kind, lane.name])).toEqual([
      ['audio', 'Score'],
      ['spatial', 'Drone A'],
      ['spatial', 'Drone B'],
      ['control', 'Lights'],
      ['signal', 'Stage cues'],
    ])
    expect(model.lanes.find((lane) => lane.id === 'trk/spare')?.muted).toBe(
      true,
    )
  })

  it('describes each clip body', () => {
    const details = model.lanes.flatMap((lane) =>
      lane.clips.map((clip) => [clip.id, clip.detail]),
    )
    expect(details).toEqual([
      ['clip/score', 'audio/score.wav'],
      ['clip/orbit', '2 keyframes'],
      ['clip/wash', 'intensity · DMX 1.12'],
      ['clip/go', 'cue/doors'],
    ])
  })

  it('orders segments and takes gates from WAIT_OPERATOR segments', () => {
    expect(model.segments.map((s) => s.id)).toEqual([
      'seg/intro',
      'seg/dancers',
      'seg/finale',
    ])
    expect(model.gates).toEqual([
      {
        segmentId: 'seg/dancers',
        label: 'Cue dancers',
        atNs: 4e9,
        mode: SegmentGateMode.WAIT_OPERATOR,
      },
      {
        segmentId: 'seg/finale',
        label: 'Press GO',
        atNs: 10e9,
        mode: SegmentGateMode.WAIT_OPERATOR,
      },
    ])
  })

  it('orders beats, marks downbeats, and spans the last end', () => {
    expect(model.beats.map((b) => [b.atNs, b.downbeat])).toEqual([
      [0, true],
      [5e8, false],
      [2e9, true],
    ])
    expect(model.durationNs).toBe(12e9)
  })

  it('spans nothing for an empty Timeline', () => {
    expect(buildTimelineModel({ name: 'Empty' })).toEqual({
      durationNs: 0,
      lanes: [],
      segments: [],
      gates: [],
      beats: [],
    })
  })
})

describe('nextStop', () => {
  const model = buildTimelineModel(sampleTimeline())

  it('stops at the next unreleased gate, then at the end', () => {
    expect(nextStop(model, [], 0).gate?.segmentId).toBe('seg/dancers')
    expect(nextStop(model, [], 4e9).gate?.segmentId).toBe('seg/dancers')
    expect(nextStop(model, ['seg/dancers'], 4e9).gate?.segmentId).toBe(
      'seg/finale',
    )
    expect(nextStop(model, ['seg/dancers', 'seg/finale'], 4e9)).toEqual({
      atNs: 12e9,
      gate: null,
    })
    expect(nextStop(model, [], 10.5e9)).toEqual({ atNs: 12e9, gate: null })
  })
})
