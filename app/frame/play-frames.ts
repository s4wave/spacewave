import {
  type AudioFrame,
  Codec,
  type CursorImage,
  type FrameEvent,
  type Input,
} from '@s4wave/media/frametrack/frametrack.pb.js'

import { AvcDecoder, type PictureGroup } from './avc-decoder.js'
import { FrameLatencyRing, unixNowUs } from './latency-stats.js'

// OpenFrameTrack yields the Device's opened event and pictures until canceled.
export type OpenFrameTrack = (signal: AbortSignal) => AsyncIterable<FrameEvent>

// FrameSource binds the player to a view-only track or a two-way display.
export type FrameSource =
  | { kind: 'view'; open: OpenFrameTrack }
  | {
      kind: 'control'
      open: (
        input: AsyncIterable<Input>,
        signal: AbortSignal,
      ) => AsyncIterable<FrameEvent>
    }

// FramePlayEvent is what playing a track reports: the track opened, a
// picture was drawn, no picture came for stallMs, or the track failed.
export type FramePlayEvent =
  | { kind: 'opened' }
  | { kind: 'drawn' }
  | { kind: 'stall' }
  | { kind: 'failed'; detail: string }

// FrameTimingMeta carries arrival, decode, and per-stage timestamps for one frame.
interface FrameTimingMeta {
  groupSequence: bigint
  frameSequence: bigint
  arrivedAtMs: number
  decodeDoneMs: number
  ipcMs: number
  encodeMs: number
  keyframe: boolean
}

// FrameAckReport carries viewer draw/drop timing for closed-loop FrameAck pacing.
interface FrameAckReport {
  groupSequence: bigint
  frameSequence: bigint
  viewerWaitUs: number
  dropped: boolean
}

// PlayFramesCallbacks wires optional cursor-plane, live audio, and closed-loop ACK handlers.
export interface PlayFramesCallbacks {
  onCursor?: (cursor: CursorImage) => void
  onAudio?: (audio: AudioFrame) => void
  onAck?: (ack: FrameAckReport) => void
}

// stallMs is how long a track goes without a picture before it reports a
// stall.
const stallMs = 1000

// watchPixelRatio calls onChange with the device pixels per CSS pixel on the
// initial call and each time the ratio changes, as when the window moves to
// another screen or zooms, until the returned function stops watching the
// ratio.
function watchPixelRatio(onChange: (ratio: number) => void): () => void {
  let query: MediaQueryList | null = null
  const check = () => {
    query?.removeEventListener('change', check)
    const ratio = window.devicePixelRatio || 1
    onChange(ratio)
    query = window.matchMedia(`(resolution: ${ratio}dppx)`)
    query.addEventListener('change', check)
  }
  check()
  return () => query?.removeEventListener('change', check)
}

// playFrames opens the track and draws its pictures on canvas, fitted to pane
// at the picture's aspect and the screen's pixel ratio, until the returned
// function stops playback. emit receives no events after that. JPEG keeps the
// newest waiting picture. AVC feeds a bounded prefix to WebCodecs and recovers
// at the next keyframe after a drop. The last picture stays drawn until a
// newer one replaces it.
export function playFrames(
  open: OpenFrameTrack,
  canvas: HTMLCanvasElement,
  pane: HTMLElement,
  emit: (event: FramePlayEvent) => void,
  callbacks?: PlayFramesCallbacks,
): () => void {
  // The abort signal ends the stream and suppresses decoder callbacks.
  const abort = new AbortController()
  const report = (event: FramePlayEvent) => {
    if (!abort.signal.aborted) emit(event)
  }

  // shown is the picture on the canvas, kept to redraw on a resize.
  // JPEG keeps at most one waiting picture while createImageBitmap runs.
  // AVC correlates async VideoDecoder outputs to arrival metadata via unique
  // EncodedVideoChunk timestamps stored in pendingAvcMeta (bounded <= 16).
  let shown: ImageBitmap | VideoFrame | null = null
  let picturePending = false
  let pendingAck: FrameTimingMeta | undefined
  let nextChunkToken = 0
  const maxPendingAvcMeta = 16
  const pendingAvcMeta = new Map<number, FrameTimingMeta>()
  const latencyRing = new FrameLatencyRing()
  const prevDebugHandle = globalThis.__spacewaveFrameLatency
  const debugHandle = {
    snapshot: () => latencyRing.snapshot(),
    reset: () => latencyRing.reset(),
  }
  globalThis.__spacewaveFrameLatency = debugHandle
  let pendingJPEG: Uint8Array | undefined
  let pendingJPEGMeta: FrameTimingMeta | undefined
  let decodingJPEG = false
  let codec = Codec.UNKNOWN
  let ratio = window.devicePixelRatio || 1
  let frame = 0
  let stall = 0
  let lastPaintedAtMs = 0

  // armStallWatch schedules at most one active stall timer (re-arming only
  // when it fires) instead of creating/canceling 60 timers per second.
  const armStallWatch = (delayMs: number) => {
    if (stall || abort.signal.aborted) return
    stall = window.setTimeout(() => {
      stall = 0
      if (abort.signal.aborted) return
      const elapsed = performance.now() - lastPaintedAtMs
      if (elapsed >= stallMs) {
        report({ kind: 'stall' })
      } else {
        armStallWatch(Math.max(16, Math.ceil(stallMs - elapsed)))
      }
    }, delayMs)
  }

  const emitAck = (
    meta: { groupSequence: bigint; frameSequence: bigint; arrivedAtMs: number },
    dropped: boolean,
  ) => {
    if (abort.signal.aborted || !callbacks?.onAck) return
    const waitUs = Math.min(
      0xffffffff,
      Math.max(0, Math.round((performance.now() - meta.arrivedAtMs) * 1000)),
    )
    callbacks.onAck({
      groupSequence: meta.groupSequence,
      frameSequence: meta.frameSequence,
      viewerWaitUs: waitUs,
      dropped,
    })
  }

  // Cache pane dimensions and 2D context so active frame paints never force
  // synchronous DOM layout reads or style mutations on every frame.
  let paneWidth = pane.clientWidth
  let paneHeight = pane.clientHeight
  let lastCssWidth = ''
  let lastCssHeight = ''
  let ctx: CanvasRenderingContext2D | null =
    canvas.getContext('2d', { desynchronized: true }) ?? canvas.getContext('2d')

  // paintNow fits the canvas only when dimensions or DPR changed and draws the
  // current picture immediately without waiting for requestAnimationFrame.
  const paintNow = () => {
    if (!shown) return
    const [pictureWidth, pictureHeight] =
      'displayWidth' in shown
        ? [shown.displayWidth, shown.displayHeight]
        : [shown.width, shown.height]
    if (!paneWidth || !paneHeight) {
      paneWidth = pane.clientWidth
      paneHeight = pane.clientHeight
    }
    const fit = Math.min(paneWidth / pictureWidth, paneHeight / pictureHeight)
    const width = pictureWidth * fit
    const height = pictureHeight * fit
    if (!width || !height) return

    const cssWidth = `${width}px`
    const cssHeight = `${height}px`
    if (cssWidth !== lastCssWidth) {
      canvas.style.width = cssWidth
      lastCssWidth = cssWidth
    }
    if (cssHeight !== lastCssHeight) {
      canvas.style.height = cssHeight
      lastCssHeight = cssHeight
    }
    const targetWidth = Math.round(width * ratio)
    const targetHeight = Math.round(height * ratio)
    if (canvas.width !== targetWidth || canvas.height !== targetHeight) {
      canvas.width = targetWidth
      canvas.height = targetHeight
    }
    ctx ??=
      canvas.getContext('2d', { desynchronized: true }) ??
      canvas.getContext('2d')
    if (ctx) {
      ctx.imageSmoothingEnabled =
        targetWidth !== pictureWidth || targetHeight !== pictureHeight
      ctx.drawImage(shown, 0, 0, targetWidth, targetHeight)
    }

    // Only a new picture enables live input, records latency, and renews stall.
    if (picturePending) {
      picturePending = false
      const presentedMs = performance.now()
      lastPaintedAtMs = presentedMs
      if (pendingAck) {
        const decodeMs = Math.max(
          0,
          pendingAck.decodeDoneMs - pendingAck.arrivedAtMs,
        )
        const presentMs = Math.max(0, presentedMs - pendingAck.decodeDoneMs)
        const viewerTotalMs = Math.max(0, presentedMs - pendingAck.arrivedAtMs)
        latencyRing.record(
          pendingAck.ipcMs,
          pendingAck.encodeMs,
          decodeMs,
          presentMs,
          viewerTotalMs,
          presentedMs,
          pendingAck.keyframe,
        )
        emitAck(pendingAck, false)
        pendingAck = undefined
      }
      report({ kind: 'drawn' })
      armStallWatch(stallMs)
    }
  }

  // scheduleRedraw coalesces resize and DPR-change repaints onto the next rAF.
  const scheduleRedraw = () => {
    if (frame) return
    frame = requestAnimationFrame(() => {
      frame = 0
      paintNow()
    })
  }

  // Paint the newly decoded picture immediately inside VideoDecoder.output.
  const show = (picture: ImageBitmap | VideoFrame, meta?: FrameTimingMeta) => {
    if (picturePending && pendingAck) {
      emitAck(pendingAck, true)
    }
    shown?.close()
    shown = picture
    picturePending = true
    let target = meta
    if (!target && 'timestamp' in picture) {
      const token = picture.timestamp
      target = pendingAvcMeta.get(token)
      if (target) {
        pendingAvcMeta.delete(token)
      }
    }
    if (target) {
      target.decodeDoneMs = performance.now()
    }
    pendingAck = target
    paintNow()
  }

  // Decode independent JPEGs one at a time, dropping superseded inputs.
  const decodeJPEG = async () => {
    if (decodingJPEG) return
    decodingJPEG = true
    while (pendingJPEG && !abort.signal.aborted) {
      // The generated frame codec returns an ordinary Uint8Array.
      const blob = new Blob([pendingJPEG as BlobPart], { type: 'image/jpeg' })
      const meta = pendingJPEGMeta
      pendingJPEG = undefined
      pendingJPEGMeta = undefined
      const bitmap = await createImageBitmap(blob).catch(() => null)
      if (!bitmap) continue

      // A picture that outlives its track or codec has no canvas to update.
      if (abort.signal.aborted || codec !== Codec.JPEG) bitmap.close()
      else show(bitmap, meta)
    }
    decodingJPEG = false
  }

  // A missing browser codec is a track failure. A damaged group can recover.
  const avc = new AvcDecoder(show, (error) => {
    report({ kind: 'failed', detail: error.message })
    abort.abort()
  })

  // Refit on a pane resize or a pixel ratio change using cached dimensions.
  const observer = new ResizeObserver((entries) => {
    const rect = entries[0]?.contentRect
    if (rect) {
      paneWidth = rect.width
      paneHeight = rect.height
    } else {
      paneWidth = pane.clientWidth
      paneHeight = pane.clientHeight
    }
    scheduleRedraw()
  })
  observer.observe(pane)
  const stopRatio = watchPixelRatio((next) => {
    ratio = next
    scheduleRedraw()
  })

  // Read the track until it ends or fails.
  void (async () => {
    let opened = false
    let group: PictureGroup | undefined
    try {
      for await (const event of open(abort.signal)) {
        if (abort.signal.aborted) return
        if (!opened) {
          opened = true
          report({ kind: 'opened' })
        }
        if (event.state?.case === 'cursor') {
          callbacks?.onCursor?.(event.state.value)
          continue
        }
        if (event.state?.case === 'audio') {
          callbacks?.onAudio?.(event.state.value)
          continue
        }
        if (event.state?.case !== 'frame') continue
        const { format, frame, groupSequence, frameSequence, receivedAtUs } =
          event.state.value
        if (!frame) {
          throw new Error('The Device sent an incomplete picture.')
        }
        if (frame.keyframe) {
          group = format ? { sequence: groupSequence ?? 0n, format } : undefined
          if (!group) avc.close()
        }
        if (!group) continue

        const arrivedAtMs = performance.now()
        const nowUs = unixNowUs()
        const rxUs = Number(receivedAtUs ?? 0n)
        const capUs = Number(frame.capturedAtUs ?? 0n)
        const encUs = Number(frame.encodedAtUs ?? 0n)
        const ipcMs = rxUs > 0 ? Math.max(0, (nowUs - rxUs) / 1000) : -1
        const encodeMs =
          capUs > 0 && encUs >= capUs ? (encUs - capUs) / 1000 : -1
        const meta: FrameTimingMeta = {
          groupSequence: group.sequence,
          frameSequence: frameSequence ?? 0n,
          arrivedAtMs,
          decodeDoneMs: arrivedAtMs,
          ipcMs,
          encodeMs,
          keyframe: Boolean(frame.keyframe),
        }

        // Forward the picture to the decoder selected by the keyframe.
        codec = group.format.codec ?? Codec.UNKNOWN
        switch (codec) {
          case Codec.JPEG:
            avc.close()
            pendingAvcMeta.clear()
            if (pendingJPEG && pendingJPEGMeta) {
              emitAck(pendingJPEGMeta, true)
            }
            pendingJPEG = frame.data
            pendingJPEGMeta = meta
            void decodeJPEG()
            break
          case Codec.H264_AVC: {
            pendingJPEG = undefined
            pendingJPEGMeta = undefined
            const token = ++nextChunkToken
            if (pendingAvcMeta.size >= maxPendingAvcMeta) {
              const oldest = pendingAvcMeta.entries().next().value
              if (oldest) {
                pendingAvcMeta.delete(oldest[0])
                emitAck(oldest[1], true)
              }
            }
            pendingAvcMeta.set(token, meta)
            if (!avc.push(group, frame, token)) {
              pendingAvcMeta.delete(token)
              emitAck(meta, true)
            }
            break
          }
          default:
            throw new Error(
              'The Device sent pictures in an unsupported format.',
            )
        }
      }
      report({ kind: 'failed', detail: 'The Device closed the track.' })
    } catch (err) {
      report({
        kind: 'failed',
        detail: err instanceof Error ? err.message : String(err),
      })
    } finally {
      abort.abort()
      avc.close()
    }
  })()

  return () => {
    // Stop drawing and close the track.
    abort.abort()
    avc.close()
    observer.disconnect()
    stopRatio()
    cancelAnimationFrame(frame)
    clearTimeout(stall)
    shown?.close()
    shown = null
    if (globalThis.__spacewaveFrameLatency === debugHandle) {
      globalThis.__spacewaveFrameLatency = prevDebugHandle
    }
  }
}
