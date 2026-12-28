import { useState } from 'react'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'

import {
  CurveInterpolation,
  TrackKind,
  type Timeline,
  type Track,
} from '@s4wave/sdk/timeline/timeline.pb.js'

import { FakeFrames } from './fake-frames.js'
import { compareTrackRecording } from './recording-comparison.js'
import { TimelineWorkspace } from './TimelineWorkspace.js'

// S is one second in nanoseconds.
const S = 1_000_000_000n

// editableTimeline creates a 4-second Timeline with a linear control curve.
function editableTimeline(withRecording = false): Timeline {
  const track: Track = {
    id: 'trk/dim',
    name: 'Dimmer',
    kind: TrackKind.CONTROL,
    clips: [
      {
        id: 'clip/fade',
        name: 'Fade',
        startNs: 0n,
        durationNs: 4n * S,
        body: {
          case: 'control',
          value: {
            channel: 'dimmer',
            lane: {
              target: { case: 'dmx', value: { universe: 1, address: 1 } },
            },
            keyframes: [
              {
                offsetNs: 0n,
                value: 0,
                interpolation: CurveInterpolation.LINEAR,
              },
              {
                offsetNs: 4n * S,
                value: 1,
                interpolation: CurveInterpolation.LINEAR,
              },
            ],
          },
        },
      },
    ],
    recordingRef: withRecording
      ? {
          sourceKey: 'rec/stage-1',
          label: 'Stage capture',
          channel: 'dimmer',
          clockOffsetNs: 500_000_000n,
          maxGapNs: S,
          samples: [
            // Aligned 0.5 s (sim 0.125, rec 0.15) and 1.0 s (sim 0.25, rec 0.60 -> diff 0.35).
            { offsetNs: 0n, value: 0.15, present: true },
            { offsetNs: 500_000_000n, value: 0.6, present: true },
            // Explicit missing-data gap splits segment 0 and segment 1.
            { offsetNs: S, value: 0, present: false },
            // Aligned 2.0 s (sim 0.50, rec 0.50).
            { offsetNs: 1_500_000_000n, value: 0.5, present: true },
            // Distance gap (1.5 s > maxGapNs 1.0 s) splits segment 1 and segment 2.
            // Aligned 3.5 s (sim 0.875, rec 0.90).
            { offsetNs: 3_000_000_000n, value: 0.9, present: true },
          ],
        }
      : undefined,
  }
  return {
    name: 'Editable show',
    timebase: { fpsNum: 30, fpsDen: 1 },
    tracks: [track],
    segments: [{ id: 'seg/1', name: 'Main', startNs: 0n, durationNs: 4n * S }],
  }
}

// mockSvgRect gives happy-dom SVG coordinates a deterministic drag box.
function mockSvgRect(el: Element) {
  Object.defineProperty(el, 'getBoundingClientRect', {
    configurable: true,
    value: () => ({
      left: 0,
      top: 0,
      width: 400,
      height: 100,
      right: 400,
      bottom: 100,
      x: 0,
      y: 0,
      toJSON: () => ({}),
    }),
  })
}

// flush settles async state updates after mocked onPutTrack calls.
async function flush() {
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 0))
  })
}

describe('Timeline lane editing and recording overlay', () => {
  it('saves once per drag, switches curve interpolation, and restores on undo', async () => {
    const onPutTrack = vi.fn(async (_track: Track, _rev: bigint) => {})
    const timeline = editableTimeline()
    render(
      <TimelineWorkspace
        timeline={timeline}
        timelineRevision={3n}
        onPutTrack={onPutTrack}
        frames={new FakeFrames()}
      />,
    )

    const svg = screen.getByTestId('curve-svg-clip/fade')
    mockSvgRect(svg)
    const handle = screen.getByTestId('keyframe-clip/fade-1')

    // Drag across three move events and confirm only pointerup saves.
    fireEvent.pointerDown(handle, { pointerId: 1, clientX: 400, clientY: 0 })
    fireEvent.pointerMove(handle, { pointerId: 1, clientX: 300, clientY: 20 })
    fireEvent.pointerMove(handle, { pointerId: 1, clientX: 250, clientY: 40 })
    fireEvent.pointerMove(handle, { pointerId: 1, clientX: 200, clientY: 50 })
    expect(onPutTrack).not.toHaveBeenCalled()

    fireEvent.pointerUp(handle, { pointerId: 1, clientX: 200, clientY: 50 })
    await flush()
    expect(onPutTrack).toHaveBeenCalledTimes(1)
    const [draggedTrack, dragRev] = onPutTrack.mock.calls[0]!
    expect(dragRev).toBe(3n)
    const draggedClip = draggedTrack.clips?.[0]
    expect(draggedClip?.body?.case).toBe('control')
    if (draggedClip?.body?.case === 'control') {
      const moved = draggedClip.body.value.keyframes?.[1]
      expect(moved?.offsetNs).toBe(2n * S)
      expect(moved?.value).toBeCloseTo(0.5, 4)
    }

    // Change interpolation of the selected keyframe to Step.
    fireEvent.click(screen.getByRole('button', { name: 'Step' }))
    await flush()
    expect(onPutTrack).toHaveBeenCalledTimes(2)
    const [stepTrack] = onPutTrack.mock.calls[1]!
    const stepClip = stepTrack.clips?.[0]
    if (stepClip?.body?.case === 'control') {
      expect(stepClip.body.value.keyframes?.[1]?.interpolation).toBe(
        CurveInterpolation.STEP,
      )
    }

    // Click Undo to restore the track prior to the Step change.
    fireEvent.click(screen.getByRole('button', { name: 'Undo' }))
    await flush()
    expect(onPutTrack).toHaveBeenCalledTimes(3)
    const [undoneTrack] = onPutTrack.mock.calls[2]!
    const undoneClip = undoneTrack.clips?.[0]
    if (undoneClip?.body?.case === 'control') {
      expect(undoneClip.body.value.keyframes?.[1]?.interpolation).toBe(
        CurveInterpolation.LINEAR,
      )
    }
  })

  it('propagates edits to a second viewer and refuses stale revision writes', async () => {
    const store = {
      timeline: editableTimeline(),
      rev: 1n,
      listeners: new Set<() => void>(),
    }
    const applyTrack = async (track: Track, expectedRev: bigint) => {
      if (expectedRev !== store.rev) {
        throw new Error(
          `timeline revision is stale: at ${store.rev}, expected ${expectedRev}`,
        )
      }
      store.timeline = {
        ...store.timeline,
        tracks: (store.timeline.tracks ?? []).map((t) =>
          t.id === track.id ? track : t,
        ),
      }
      store.rev += 1n
      for (const listener of store.listeners) listener()
    }

    function DualViewer() {
      const [tl, setTl] = useState(store.timeline)
      const [rev, setRev] = useState(store.rev)
      const [staleRev] = useState(store.rev)
      const subscribe = () => {
        setTl(store.timeline)
        setRev(store.rev)
      }
      if (!store.listeners.has(subscribe)) {
        store.listeners.clear()
        store.listeners.add(subscribe)
      }
      return (
        <div>
          <div data-testid="viewer-1">
            <TimelineWorkspace
              timeline={tl}
              timelineRevision={rev}
              onPutTrack={applyTrack}
              frames={new FakeFrames()}
            />
          </div>
          <div data-testid="viewer-2">
            <TimelineWorkspace
              timeline={tl}
              timelineRevision={staleRev}
              onPutTrack={applyTrack}
              frames={new FakeFrames()}
            />
          </div>
        </div>
      )
    }

    render(<DualViewer />)
    const v1 = screen.getByTestId('viewer-1')
    const v2 = screen.getByTestId('viewer-2')
    const svg1 = v1.querySelector('[data-testid="curve-svg-clip/fade"]')!
    mockSvgRect(svg1)
    const handle1 = v1.querySelector('[data-testid="keyframe-clip/fade-1"]')!

    // Viewer 1 drags keyframe 1 to 0.5 at 2s, advancing rev 1 -> 2.
    fireEvent.pointerDown(handle1, { pointerId: 1, clientX: 400, clientY: 0 })
    fireEvent.pointerMove(handle1, { pointerId: 1, clientX: 200, clientY: 50 })
    fireEvent.pointerUp(handle1, { pointerId: 1, clientX: 200, clientY: 50 })
    await flush()
    expect(store.rev).toBe(2n)

    // Viewer 2 sees Viewer 1's updated keyframe value.
    const handle2 = v2.querySelector('[data-testid="keyframe-clip/fade-1"]')!
    expect(handle2.getAttribute('aria-valuenow')).toBe('0.5')

    // Viewer 2 attempts an edit with stale revision 1 and is refused.
    fireEvent.click(handle2)
    const stepButton2 = [...v2.querySelectorAll('button')].find(
      (btn) => btn.textContent === 'Step',
    )!
    fireEvent.click(stepButton2)
    await flush()

    expect(v2.querySelector('[role="alert"]')?.textContent).toContain(
      'Refresh before saving',
    )
    expect(store.rev).toBe(2n)
    const currentClip = store.timeline.tracks?.[0]?.clips?.[0]
    if (currentClip?.body?.case === 'control') {
      expect(currentClip.body.value.keyframes?.[1]?.interpolation).toBe(
        CurveInterpolation.LINEAR,
      )
    }
  })

  it('aligns recording overlays on one clock, keeps gaps open, and reports max diff with time', () => {
    const timeline = editableTimeline(true)
    const track = timeline.tracks![0]!
    const comparison = compareTrackRecording(track, timeline.timebase)
    expect(comparison).not.toBeNull()
    expect(comparison?.gapCount).toBe(2)
    expect(comparison?.segments).toHaveLength(3)
    expect(comparison?.hasMaxDiff).toBe(true)
    expect(comparison?.maxDiff).toBeCloseTo(0.35, 6)
    expect(comparison?.maxDiffOffsetNs).toBe(S)
    expect(comparison?.maxDiffTime).toBe('00:00:01:00')

    render(<TimelineWorkspace timeline={timeline} frames={new FakeFrames()} />)
    const seg0 = screen.getByTestId('recording-segment-trk/dim-0')
    const seg1 = screen.getByTestId('recording-segment-trk/dim-1')
    const seg2 = screen.getByTestId('recording-segment-trk/dim-2')
    expect(seg0.tagName.toLowerCase()).toBe('polyline')
    expect(seg1.tagName.toLowerCase()).toBe('circle')
    expect(seg2.tagName.toLowerCase()).toBe('circle')
    const badge = screen.getByTestId('recording-diff-trk/dim')
    expect(badge.textContent).toContain('Max diff 0.35 at 00:00:01:00')
    expect(badge.textContent).toContain('2 gaps')
    expect(badge.closest('[data-lane="control"]')).not.toBeNull()
  })

  it('selects a keyframe on click without saving or pushing undo, and cancels on pointerCancel', () => {
    const onPutTrack = vi.fn(async (_track: Track, _rev: bigint) => {})
    const timeline = editableTimeline()
    render(
      <TimelineWorkspace
        timeline={timeline}
        timelineRevision={1n}
        onPutTrack={onPutTrack}
        frames={new FakeFrames()}
      />,
    )

    const svg = screen.getByTestId('curve-svg-clip/fade')
    mockSvgRect(svg)
    const handle = screen.getByTestId('keyframe-clip/fade-1')

    // Click without moving: selects keyframe, zero PutTrack calls, Undo stays disabled.
    fireEvent.pointerDown(handle, { pointerId: 1, clientX: 400, clientY: 0 })
    fireEvent.pointerUp(handle, { pointerId: 1, clientX: 400, clientY: 0 })
    expect(onPutTrack).not.toHaveBeenCalled()
    expect(screen.getByRole('button', { name: 'Step' })).toBeTruthy()
    expect(
      (screen.getByRole('button', { name: 'Undo' }) as HTMLButtonElement)
        .disabled,
    ).toBe(true)

    // Cancel mid-drag: zero PutTrack calls and preview cleared.
    fireEvent.pointerDown(handle, { pointerId: 2, clientX: 400, clientY: 0 })
    fireEvent.pointerMove(handle, { pointerId: 2, clientX: 200, clientY: 50 })
    fireEvent.pointerCancel(handle, { pointerId: 2 })
    expect(onPutTrack).not.toHaveBeenCalled()
    expect(handle.getAttribute('aria-valuenow')).toBe('1')
  })

  it('uses singular 1 gap label and keeps the moved keyframe selected after sorting', async () => {
    const oneGapTimeline: Timeline = {
      name: 'One gap OSC show',
      timebase: { fpsNum: 30, fpsDen: 1 },
      segments: [{ id: 'seg/1', name: 'Main', startNs: 0n, durationNs: 4n * S }],
      tracks: [
        {
          id: 'trk/osc',
          name: 'OSC gain',
          kind: TrackKind.CONTROL,
          clips: [
            {
              id: 'clip/osc',
              name: 'Gain',
              startNs: 0n,
              durationNs: 4n * S,
              body: {
                case: 'control',
                value: {
                  channel: 'gain',
                  lane: {
                    target: { case: 'osc', value: { address: '/gain' } },
                  },
                  keyframes: [
                    {
                      offsetNs: 1n * S,
                      value: 2,
                      interpolation: CurveInterpolation.LINEAR,
                    },
                    {
                      offsetNs: 3n * S,
                      value: 10,
                      interpolation: CurveInterpolation.LINEAR,
                    },
                  ],
                },
              },
            },
          ],
          recordingRef: {
            sourceKey: 'rec/osc',
            label: 'Mic',
            channel: 'gain',
            clockOffsetNs: 0n,
            maxGapNs: 0n,
            samples: [
              { offsetNs: 1n * S, value: 2, present: true },
              { offsetNs: 2n * S, value: 0, present: false },
              { offsetNs: 3n * S, value: 18, present: true },
            ],
          },
        },
      ],
    }

    let currentTimeline = oneGapTimeline
    const onPutTrack = vi.fn(async (track: Track) => {
      currentTimeline = { ...currentTimeline, tracks: [track] }
    })
    const { rerender } = render(
      <TimelineWorkspace
        timeline={currentTimeline}
        timelineRevision={1n}
        onPutTrack={onPutTrack}
        frames={new FakeFrames()}
      />,
    )

    // Verify singular gap wording and shared non-normalized Y-scale [2, 18].
    const badge = screen.getByTestId('recording-diff-trk/osc')
    expect(badge.textContent).toContain('1 gap')
    expect(badge.textContent).not.toContain('1 gaps')
    const svg = screen.getByTestId('curve-svg-clip/osc')
    const handle1 = screen.getByTestId('keyframe-clip/osc-1')
    expect(handle1.getAttribute('aria-valuemin')).toBe('2')
    expect(handle1.getAttribute('aria-valuemax')).toBe('18')
    expect(
      screen.getByTestId('recording-segment-trk/osc-0').tagName.toLowerCase(),
    ).toBe('circle')

    // Drag keyframe 1 (at 3s) before keyframe 0 (at 1s) so it sorts to index 0.
    mockSvgRect(svg)
    fireEvent.pointerDown(handle1, { pointerId: 1, clientX: 300, clientY: 50 })
    fireEvent.pointerMove(handle1, { pointerId: 1, clientX: 50, clientY: 50 })
    fireEvent.pointerUp(handle1, { pointerId: 1, clientX: 50, clientY: 50 })
    await flush()
    rerender(
      <TimelineWorkspace
        timeline={currentTimeline}
        timelineRevision={2n}
        onPutTrack={onPutTrack}
        frames={new FakeFrames()}
      />,
    )

    // Changing interpolation to Step must target the moved keyframe at index 0.
    fireEvent.click(screen.getByRole('button', { name: 'Step' }))
    await flush()
    expect(onPutTrack).toHaveBeenCalledTimes(2)
    const [stepTrack] = onPutTrack.mock.calls[1]!
    const stepClip = stepTrack.clips?.[0]
    if (stepClip?.body?.case === 'control') {
      expect(stepClip.body.value.keyframes?.[0]?.interpolation).toBe(
        CurveInterpolation.STEP,
      )
      expect(stepClip.body.value.keyframes?.[1]?.interpolation).toBe(
        CurveInterpolation.LINEAR,
      )
    }
  })
})
