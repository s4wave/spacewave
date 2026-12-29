import type { AudioFrame } from '@s4wave/media/frametrack/frametrack.pb.js'

/** AudioDebugSnapshot reports live PCM audio reception and scheduling counts. */
interface AudioDebugSnapshot {
  receivedChunks: number
  playedChunks: number
  droppedChunks: number
  sampleRate: number
  channels: number
  state: AudioContextState | 'uninitialized'
}

/** AudioDebugHandle is exposed on globalThis for scripted audio probes. */
interface AudioDebugHandle {
  snapshot: () => AudioDebugSnapshot
  reset: () => void
}

declare global {
  var __spacewaveAudioDebug: AudioDebugHandle | undefined
}

const minLeadSec = 0.025
const maxLeadSec = 0.14
const minScheduleGapSec = 0.004

/**
 * FrameAudioPlayer plays live interleaved s16le PCM AudioFrame chunks through
 * Web Audio with a tight 25–140 ms jitter cushion, snapping back to live edge
 * on underrun or clock drift so audio stays synchronized with 60 fps video.
 */
export class FrameAudioPlayer {
  private ctx: AudioContext | null = null
  private nextPlayTime = 0
  private muted = false
  private closed = false
  private receivedChunks = 0
  private playedChunks = 0
  private droppedChunks = 0
  private lastSampleRate = 0
  private lastChannels = 0
  private readonly prevDebugHandle: AudioDebugHandle | undefined
  private readonly debugHandle: AudioDebugHandle

  constructor() {
    this.prevDebugHandle = globalThis.__spacewaveAudioDebug
    this.debugHandle = {
      snapshot: () => this.snapshot(),
      reset: () => {
        this.receivedChunks = 0
        this.playedChunks = 0
        this.droppedChunks = 0
      },
    }
    globalThis.__spacewaveAudioDebug = this.debugHandle
  }

  /** snapshot returns current chunk counters and Web Audio context state. */
  public snapshot(): AudioDebugSnapshot {
    return {
      receivedChunks: this.receivedChunks,
      playedChunks: this.playedChunks,
      droppedChunks: this.droppedChunks,
      sampleRate: this.lastSampleRate,
      channels: this.lastChannels,
      state: this.ctx ? this.ctx.state : 'uninitialized',
    }
  }

  /** resume creates or resumes the AudioContext on a user interaction gesture. */
  public resume(): void {
    if (this.closed) return
    const ctx = this.ensureContext()
    if (ctx && ctx.state === 'suspended') {
      void ctx.resume().catch(() => {})
    }
  }

  /** setMuted toggles audio playback and resets scheduled lead time. */
  public setMuted(muted: boolean): void {
    this.muted = muted
    this.nextPlayTime = 0
  }

  /** push decodes one interleaved s16le AudioFrame and schedules immediate playback. */
  public push(frame: AudioFrame): void {
    if (this.closed) return
    const sampleRate = frame.sampleRate ?? 0
    const channels = frame.channels ?? 0
    const pcm = frame.pcmS16le
    if (
      sampleRate < 8000 ||
      sampleRate > 192000 ||
      (channels !== 1 && channels !== 2) ||
      !pcm ||
      pcm.byteLength < channels * 2
    ) {
      return
    }
    this.receivedChunks++
    this.lastSampleRate = sampleRate
    this.lastChannels = channels
    if (this.muted) {
      this.droppedChunks++
      return
    }

    // Lazily create AudioContext; drop stale chunks while browser autoplay holds it suspended.
    const ctx = this.ensureContext(sampleRate)
    if (!ctx) {
      this.droppedChunks++
      return
    }
    if (ctx.state === 'suspended') {
      void ctx.resume().catch(() => {})
      this.droppedChunks++
      return
    }

    // Convert interleaved little-endian int16 PCM via DataView (safe for any byteOffset).
    const frameBytes = channels * 2
    const numFrames = Math.floor(pcm.byteLength / frameBytes)
    if (numFrames <= 0) return

    const buffer = ctx.createBuffer(channels, numFrames, sampleRate)
    const view = new DataView(
      pcm.buffer,
      pcm.byteOffset,
      numFrames * frameBytes,
    )
    if (channels === 1) {
      const ch0 = buffer.getChannelData(0)
      for (let i = 0; i < numFrames; i++) {
        ch0[i] = view.getInt16(i * 2, true) / 32768
      }
    } else {
      const ch0 = buffer.getChannelData(0)
      const ch1 = buffer.getChannelData(1)
      for (let i = 0; i < numFrames; i++) {
        const off = i * 4
        ch0[i] = view.getInt16(off, true) / 32768
        ch1[i] = view.getInt16(off + 2, true) / 32768
      }
    }

    // Schedule onto the Web Audio clock, clamping drift to [minLeadSec, maxLeadSec].
    const now = ctx.currentTime
    if (
      this.nextPlayTime < now + minScheduleGapSec ||
      this.nextPlayTime > now + maxLeadSec
    ) {
      this.nextPlayTime = now + minLeadSec
    }
    const source = ctx.createBufferSource()
    source.buffer = buffer
    source.connect(ctx.destination)
    source.start(this.nextPlayTime)
    this.nextPlayTime += buffer.duration
    this.playedChunks++
  }

  /** close tears down the AudioContext and restores any prior debug handle. */
  public close(): void {
    if (this.closed) return
    this.closed = true
    this.nextPlayTime = 0
    const ctx = this.ctx
    this.ctx = null
    if (ctx) {
      void ctx.close().catch(() => {})
    }
    if (globalThis.__spacewaveAudioDebug === this.debugHandle) {
      globalThis.__spacewaveAudioDebug = this.prevDebugHandle
    }
  }

  private ensureContext(sampleRate?: number): AudioContext | null {
    if (this.ctx) return this.ctx
    if (typeof AudioContext === 'undefined') return null
    try {
      this.ctx = sampleRate
        ? new AudioContext({ latencyHint: 'interactive', sampleRate })
        : new AudioContext({ latencyHint: 'interactive' })
      return this.ctx
    } catch {
      try {
        this.ctx = new AudioContext({ latencyHint: 'interactive' })
        return this.ctx
      } catch {
        return null
      }
    }
  }
}
