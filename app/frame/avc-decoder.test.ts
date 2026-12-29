import { afterEach, describe, expect, it, vi } from 'vitest'

import { Codec } from '@s4wave/media/frametrack/frametrack.pb.js'

import { AvcDecoder } from './avc-decoder.js'

const sampleAvcC = new Uint8Array([
  1, 0x42, 0x00, 0x1e, 0xff, 0xe1, 0x00, 0x02, 0x67, 0x42, 0x01, 0x00, 0x02,
  0x68, 0xce,
])

describe('AvcDecoder persistent decoder reuse', () => {
  const origVideoDecoder = globalThis.VideoDecoder
  const origEncodedVideoChunk = globalThis.EncodedVideoChunk

  afterEach(() => {
    globalThis.VideoDecoder = origVideoDecoder
    globalThis.EncodedVideoChunk = origEncodedVideoChunk
    vi.restoreAllMocks()
  })

  it('reuses one VideoDecoder across unchanged GOPs and reopens on format change', () => {
    let constructed = 0
    let closed = 0
    const decodedTypes: string[] = []

    class FakeChunk {
      public readonly type: string
      constructor(init: { type: string }) {
        this.type = init.type
      }
    }
    class FakeDecoder {
      public state: 'unconfigured' | 'configured' | 'closed' = 'unconfigured'
      public decodeQueueSize = 0
      constructor() {
        constructed++
      }
      configure() {
        this.state = 'configured'
      }
      decode(chunk: FakeChunk) {
        decodedTypes.push(chunk.type)
      }
      close() {
        if (this.state !== 'closed') {
          this.state = 'closed'
          closed++
        }
      }
    }

    globalThis.VideoDecoder = FakeDecoder as unknown as typeof VideoDecoder
    globalThis.EncodedVideoChunk =
      FakeChunk as unknown as typeof EncodedVideoChunk

    const fmt1 = {
      codec: Codec.H264_AVC,
      width: 2560,
      height: 1440,
      decoderDescription: sampleAvcC,
    }
    const fmt2 = {
      codec: Codec.H264_AVC,
      width: 1920,
      height: 1080,
      decoderDescription: sampleAvcC,
    }

    const dec = new AvcDecoder(
      () => {},
      () => {},
    )
    const payload = new Uint8Array([0, 0, 0, 1, 0x65])

    // Three consecutive unchanged GOPs must reuse the single VideoDecoder.
    expect(
      dec.push(
        { sequence: 1n, format: fmt1 },
        { keyframe: true, data: payload },
        101,
      ),
    ).toBe(true)
    expect(
      dec.push(
        { sequence: 1n, format: fmt1 },
        { keyframe: false, data: payload },
        102,
      ),
    ).toBe(true)
    expect(
      dec.push(
        { sequence: 2n, format: fmt1 },
        { keyframe: true, data: payload },
        103,
      ),
    ).toBe(true)
    expect(
      dec.push(
        { sequence: 3n, format: fmt1 },
        { keyframe: true, data: payload },
        104,
      ),
    ).toBe(true)
    expect(constructed).toBe(1)
    expect(closed).toBe(0)
    expect(decodedTypes).toEqual(['key', 'delta', 'key', 'key'])

    // A resolution change must close and reopen the decoder cleanly.
    expect(
      dec.push(
        { sequence: 4n, format: fmt2 },
        { keyframe: true, data: payload },
        105,
      ),
    ).toBe(true)
    expect(constructed).toBe(2)
    expect(closed).toBe(1)

    // A leading delta of a new group must be dropped without decoding.
    expect(
      dec.push(
        { sequence: 5n, format: fmt2 },
        { keyframe: false, data: payload },
        106,
      ),
    ).toBe(false)
    expect(decodedTypes).toHaveLength(5)

    // Recovery IDR reopens cleanly after the dropped group.
    expect(
      dec.push(
        { sequence: 6n, format: fmt2 },
        { keyframe: true, data: payload },
        107,
      ),
    ).toBe(true)
    expect(constructed).toBe(3)
    expect(decodedTypes).toHaveLength(6)

    dec.close()
  })

  it('propagates caller correlation timestamps so async outputs match distinct FrameAck tokens', () => {
    const timestamps: number[] = []
    const emitted: number[] = []
    let outputCb: ((frame: VideoFrame) => void) | undefined

    class FakeChunk {
      public readonly timestamp: number
      constructor(init: { timestamp: number }) {
        this.timestamp = init.timestamp
      }
    }
    class FakeDecoder {
      public state: 'unconfigured' | 'configured' | 'closed' = 'unconfigured'
      public decodeQueueSize = 0
      constructor(init: { output: (frame: VideoFrame) => void }) {
        outputCb = init.output
      }
      configure() {
        this.state = 'configured'
      }
      decode(chunk: FakeChunk) {
        timestamps.push(chunk.timestamp)
      }
      close() {
        this.state = 'closed'
      }
    }

    globalThis.VideoDecoder = FakeDecoder as unknown as typeof VideoDecoder
    globalThis.EncodedVideoChunk =
      FakeChunk as unknown as typeof EncodedVideoChunk

    const fmt = {
      codec: Codec.H264_AVC,
      width: 1280,
      height: 720,
      decoderDescription: sampleAvcC,
    }
    const payload = new Uint8Array([0, 0, 0, 1, 0x65])
    const dec = new AvcDecoder(
      (pic) => emitted.push(pic.timestamp),
      () => {},
    )

    // Submit frames N and N+1 before frame N completes async decode.
    dec.push(
      { sequence: 1n, format: fmt },
      { keyframe: true, data: payload },
      1,
    )
    dec.push(
      { sequence: 1n, format: fmt },
      { keyframe: false, data: payload },
      2,
    )
    expect(timestamps).toEqual([1, 2])

    // Async output delivers frame 1 then frame 2 with distinct timestamps intact.
    outputCb?.({ timestamp: 1, close: () => {} } as unknown as VideoFrame)
    outputCb?.({ timestamp: 2, close: () => {} } as unknown as VideoFrame)
    expect(emitted).toEqual([1, 2])
    dec.close()
  })
})
