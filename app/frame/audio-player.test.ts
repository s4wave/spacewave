import { afterEach, describe, expect, it } from 'vitest'

import { FrameAudioPlayer } from './audio-player.js'
import { FrameInput } from './frame-input.js'

interface ScheduledChunk {
  startTime: number
  channels: Float32Array[]
  sampleRate: number
}

function installFakeAudioContext() {
  const scheduled: ScheduledChunk[] = []
  let closed = false
  let state: AudioContextState = 'running'

  class FakeAudioContext {
    public currentTime = 1.0
    public readonly destination = {}
    public get state(): AudioContextState {
      return state
    }
    public async resume(): Promise<void> {
      state = 'running'
    }
    public async close(): Promise<void> {
      closed = true
    }
    public createBuffer(
      numberOfChannels: number,
      length: number,
      sampleRate: number,
    ) {
      const channels = Array.from(
        { length: numberOfChannels },
        () => new Float32Array(length),
      )
      return {
        duration: length / sampleRate,
        sampleRate,
        getChannelData: (idx: number) => channels[idx]!,
        _channels: channels,
      }
    }
    public createBufferSource() {
      let buf: { _channels: Float32Array[]; sampleRate: number } | null = null
      return {
        set buffer(v: { _channels: Float32Array[]; sampleRate: number }) {
          buf = v
        },
        connect: () => {},
        start: (when: number) => {
          if (buf) {
            scheduled.push({
              startTime: when,
              channels: buf._channels,
              sampleRate: buf.sampleRate,
            })
          }
        },
      }
    }
  }

  const prev = globalThis.AudioContext
  // @ts-expect-error fake AudioContext for unit tests
  globalThis.AudioContext = FakeAudioContext
  return {
    scheduled,
    setState: (s: AudioContextState) => {
      state = s
    },
    isClosed: () => closed,
    restore: () => {
      globalThis.AudioContext = prev
    },
  }
}

describe('FrameInput scroll coalescing', () => {
  it('sums consecutive scroll deltas and preserves ordering with key events', async () => {
    const input = new FrameInput()
    input.push({ event: { case: 'scroll', value: { deltaX: 5, deltaY: 12 } } })
    input.push({
      event: { case: 'scroll', value: { deltaX: -2, deltaY: 18 } },
    })
    input.push({
      event: {
        case: 'key',
        value: { code: 'KeyA', key: 'a', pressed: true, repeat: false },
      },
    })
    input.push({
      event: { case: 'scroll', value: { deltaX: 0, deltaY: -40 } },
    })

    const iter = input[Symbol.asyncIterator]()
    const got = [
      (await iter.next()).value,
      (await iter.next()).value,
      (await iter.next()).value,
    ]
    input.close()
    expect(got).toHaveLength(3)
    expect(got[0]?.event).toEqual({
      case: 'scroll',
      value: { deltaX: 3, deltaY: 30 },
    })
    expect(got[1]?.event?.case).toBe('key')
    expect(got[2]?.event).toEqual({
      case: 'scroll',
      value: { deltaX: 0, deltaY: -40 },
    })
  })
})

describe('FrameAudioPlayer', () => {
  let restore: (() => void) | undefined

  afterEach(() => {
    restore?.()
    restore = undefined
  })

  it('decodes stereo s16le at odd byte offsets and schedules contiguous chunks', () => {
    const fake = installFakeAudioContext()
    restore = fake.restore

    const player = new FrameAudioPlayer()
    // Build a 2-frame stereo s16le buffer inside a larger Uint8Array at odd offset 1.
    const backing = new Uint8Array(9)
    const view = new DataView(backing.buffer, 1, 8)
    view.setInt16(0, 16384, true) // frame 0 L = +0.5
    view.setInt16(2, -16384, true) // frame 0 R = -0.5
    view.setInt16(4, 0, true) // frame 1 L = 0
    view.setInt16(6, 32767, true) // frame 1 R ~= +1.0
    const pcm = backing.subarray(1, 9)

    player.push({ sampleRate: 48000, channels: 2, pcmS16le: pcm })
    player.push({ sampleRate: 48000, channels: 2, pcmS16le: pcm })

    expect(fake.scheduled).toHaveLength(2)
    expect(fake.scheduled[0]!.channels[0]![0]).toBeCloseTo(0.5, 4)
    expect(fake.scheduled[0]!.channels[1]![0]).toBeCloseTo(-0.5, 4)
    expect(fake.scheduled[1]!.startTime).toBeGreaterThan(
      fake.scheduled[0]!.startTime,
    )

    player.setMuted(true)
    player.push({ sampleRate: 48000, channels: 2, pcmS16le: pcm })
    expect(fake.scheduled).toHaveLength(2)
    expect(player.snapshot().droppedChunks).toBe(1)

    player.close()
    expect(fake.isClosed()).toBe(true)
  })
})
