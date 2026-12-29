import {
  useEffect,
  useReducer,
  useRef,
  type KeyboardEvent,
  type MouseEvent,
  type PointerEvent,
} from 'react'

import {
  type ViewerMedia,
  ViewerStage,
} from '@s4wave/web/object/ViewerFloat.js'
import { cn } from '@s4wave/web/style/utils.js'
import { LoadingCard } from '@s4wave/web/ui/loading/LoadingCard.js'
import type { LoadingView } from '@s4wave/web/ui/loading/types.js'

import { FrameAudioPlayer } from './audio-player.js'
import { cursorImageToCss, observeDisplayResize } from './cursor-plane.js'
import { FrameInput } from './frame-input.js'
import { FramePictureFloat, FrameStalledNote } from './FramePictureFloat.js'
import {
  type FramePlayEvent,
  type FrameSource,
  playFrames,
} from './play-frames.js'

// FrameTrack is the frame track's state as defined by FrameViewer.tla, for a
// mounted FrameView: the viewer mounts one only on an open handle and an
// online Device, so the spec's none is an unmounted FrameView.
type FrameTrack =
  | { kind: 'connecting' }
  | { kind: 'starting' }
  | { kind: 'live' }
  | { kind: 'stalled' }
  | { kind: 'failed'; detail: string }

// FrameViewState is the track and the connection attempt Retry advances.
interface FrameViewState {
  attempt: number
  track: FrameTrack
}

// frameViewReducer applies FrameViewer.tla's TrackStep and RetryTrack. An
// unhandled event leaves the state unchanged.
function frameViewReducer(
  state: FrameViewState,
  event: FramePlayEvent | { kind: 'retry' },
): FrameViewState {
  const { track } = state
  switch (event.kind) {
    case 'opened':
      return track.kind === 'connecting'
        ? { ...state, track: { kind: 'starting' } }
        : state
    case 'drawn':
      return track.kind === 'starting' || track.kind === 'stalled'
        ? { ...state, track: { kind: 'live' } }
        : state
    case 'stall':
      return track.kind === 'live'
        ? { ...state, track: { kind: 'stalled' } }
        : state
    case 'failed':
      return track.kind === 'failed'
        ? state
        : { ...state, track: { kind: 'failed', detail: event.detail } }
    case 'retry':
      return track.kind === 'failed'
        ? { attempt: state.attempt + 1, track: { kind: 'connecting' } }
        : state
  }
}

// trackView describes a track that shows no picture yet, or null once a
// picture is drawn.
function trackView(track: FrameTrack, retry: () => void): LoadingView | null {
  switch (track.kind) {
    case 'connecting':
      return { state: 'loading', title: 'Connecting to the Device' }
    case 'starting':
      return { state: 'active', title: 'Waiting for the first picture' }
    case 'failed':
      return {
        state: 'error',
        title: 'The picture stopped',
        detail: track.detail,
        onRetry: retry,
      }
    case 'live':
    case 'stalled':
      return null
  }
}

// trackMedia is what the stage's floats follow. A view-only live picture
// moves, so its floats leave while nobody points at it. A controlled display
// counts as still, so the stage never hides the pointer the person drives
// the Device with.
function trackMedia(track: FrameTrack, control: boolean): ViewerMedia {
  if (track.kind === 'failed') return 'failed'
  return track.kind === 'live' && !control ? 'moving' : 'still'
}

export interface FrameViewProps {
  // source opens the frame track. Without one the track stays connecting.
  source?: FrameSource
  // label identifies the picture for assistive technology.
  label: string
  // device names the Device the picture comes from, in a view-only track's
  // float.
  device?: string
  // onOpenFlowgraph opens the producing Flowgraph node without starting work.
  onOpenFlowgraph?: () => void
}

// FrameView draws a frame track's pictures on a canvas fitted to the pane,
// as FrameViewer.tla's track models it: connecting, waiting for the first
// picture, live, paused on the last picture when frames stop, or failed with
// Retry, which opens the track again on a fresh canvas. A view-only track
// floats its Device and Fullscreen over the picture, and the floats leave
// while the picture is live and the pointer is still or gone. A controlled
// display floats nothing, so every point of the picture takes input.
export function FrameView({
  source,
  label,
  device,
  onOpenFlowgraph,
}: FrameViewProps) {
  // Hold the elements, cached canvas geometry, and the track's state.
  const paneRef = useRef<HTMLDivElement | null>(null)
  const canvasRef = useRef<HTMLCanvasElement | null>(null)
  const canvasRectRef = useRef<DOMRect | null>(null)
  const inputRef = useRef<FrameInput | null>(null)
  const audioRef = useRef<FrameAudioPlayer | null>(null)
  const [state, dispatch] = useReducer(frameViewReducer, {
    attempt: 0,
    track: { kind: 'connecting' },
  })
  const { attempt, track } = state

  // Cache canvas bounds across resizes and scrolls so pointermove never forces
  // synchronous layout reads on the 120 Hz input path.
  useEffect(() => {
    const canvas = canvasRef.current
    const pane = paneRef.current
    if (!canvas || !pane) return
    const invalidate = () => {
      canvasRectRef.current = null
    }
    const ro = new ResizeObserver(invalidate)
    ro.observe(canvas)
    ro.observe(pane)
    window.addEventListener('resize', invalidate, { passive: true })
    window.addEventListener('scroll', invalidate, {
      passive: true,
      capture: true,
    })
    return () => {
      ro.disconnect()
      window.removeEventListener('resize', invalidate)
      window.removeEventListener('scroll', invalidate, true)
      canvasRectRef.current = null
    }
  }, [attempt])

  // Play the track on the canvas for each attempt.
  useEffect(() => {
    const canvas = canvasRef.current
    const pane = paneRef.current
    if (!source || !canvas || !pane) return
    canvas.style.cursor = 'auto'
    const audio = new FrameAudioPlayer()
    audioRef.current = audio
    if (source.kind === 'view') {
      const stop = playFrames(source.open, canvas, pane, dispatch, {
        onCursor: (cursor) => {
          canvas.style.cursor = cursorImageToCss(cursor)
        },
        onAudio: (chunk) => audio.push(chunk),
      })
      return () => {
        canvas.style.cursor = 'auto'
        audioRef.current = null
        audio.close()
        stop()
      }
    }

    // Bind the event queue to this connection and release it before retrying.
    const input = new FrameInput()
    inputRef.current = input

    // Push debounced HiDPI DisplayResize updates when the viewer pane resizes.
    const stopResize = observeDisplayResize(pane, (resize) => {
      input.pushControl({
        event: { case: 'resize', value: resize },
      })
    })

    const stop = playFrames(
      (signal) => {
        signal.addEventListener('abort', () => input.close(), { once: true })
        return source.open(input, signal)
      },
      canvas,
      pane,
      dispatch,
      {
        onCursor: (cursor) => {
          canvas.style.cursor = cursorImageToCss(cursor)
        },
        onAudio: (chunk) => audio.push(chunk),
        onAck: (ack) =>
          input.pushControl({
            event: {
              case: 'ack',
              value: {
                groupSequence: ack.groupSequence,
                frameSequence: ack.frameSequence,
                viewerWaitUs: ack.viewerWaitUs,
                dropped: ack.dropped,
              },
            },
          }),
      },
    )
    return () => {
      stopResize()
      canvas.style.cursor = 'auto'
      inputRef.current = null
      audioRef.current = null
      audio.close()
      stop()
    }
  }, [source, attempt])

  // Input is exposed only while this Display has live pictures.
  const control = source?.kind === 'control'
  const interactive = control && track.kind === 'live'

  // Forward mouse wheel and two-finger trackpad gestures with passive: false
  // so scroll events drive the VM instead of scrolling the surrounding pane.
  useEffect(() => {
    const canvas = canvasRef.current
    if (!canvas || !interactive) return
    const onWheel = (event: WheelEvent) => {
      event.preventDefault()
      event.stopPropagation()
      audioRef.current?.resume()
      const scale =
        event.deltaMode === WheelEvent.DOM_DELTA_LINE
          ? 32
          : event.deltaMode === WheelEvent.DOM_DELTA_PAGE
            ? 400
            : 1
      const deltaX = Math.max(-10000, Math.min(10000, event.deltaX * scale))
      const deltaY = Math.max(-10000, Math.min(10000, event.deltaY * scale))
      if (deltaX === 0 && deltaY === 0) return
      inputRef.current?.push({
        event: { case: 'scroll', value: { deltaX, deltaY } },
      })
    }
    canvas.addEventListener('wheel', onWheel, { passive: false })
    return () => canvas.removeEventListener('wheel', onWheel)
  }, [interactive, attempt])
  const sendPointer = (event: PointerEvent<HTMLCanvasElement>) => {
    // Use the cached picture rectangle on pointermove; refresh on entry/down or resize.
    const canvas = event.currentTarget
    let bounds = canvasRectRef.current
    if (!bounds || event.type === 'pointerdown') {
      bounds = canvas.getBoundingClientRect()
      if (bounds.width && bounds.height) {
        canvasRectRef.current = bounds
      }
    }
    if (!bounds.width || !bounds.height) return
    const x = Math.min(
      1,
      Math.max(0, (event.clientX - bounds.left) / bounds.width),
    )
    const y = Math.min(
      1,
      Math.max(0, (event.clientY - bounds.top) / bounds.height),
    )

    // Keep movement and button releases over this surface while dragging.
    if (event.type === 'pointerdown') {
      audioRef.current?.resume()
      canvas.focus({ preventScroll: true })
      canvas.setPointerCapture(event.pointerId)
    }

    // A canceled pointer releases its buttons at the latest position.
    const buttons = event.type === 'pointercancel' ? 0 : event.buttons
    inputRef.current?.push(
      { event: { case: 'pointer', value: { x, y, buttons } } },
      event.type === 'pointermove' ? buttons : undefined,
    )
  }

  const sendKey = (event: KeyboardEvent<HTMLCanvasElement>) => {
    // Keep Tab and Escape available for leaving or releasing the display locally.
    if (event.key === 'Tab' || event.key === 'Escape') return
    if (event.type === 'keydown') {
      audioRef.current?.resume()
    }
    event.preventDefault()
    event.stopPropagation()
    inputRef.current?.push({
      event: {
        case: 'key',
        value: {
          code: event.code,
          key: event.key,
          pressed: event.type === 'keydown',
          repeat: event.repeat,
        },
      },
    })
  }

  // A live display takes focus, the pointer and keys.
  const inputProps = {
    tabIndex: 0,
    onPointerEnter: (event: PointerEvent<HTMLCanvasElement>) => {
      const rect = event.currentTarget.getBoundingClientRect()
      if (rect.width && rect.height) {
        canvasRectRef.current = rect
      }
    },
    onPointerMove: sendPointer,
    onPointerDown: sendPointer,
    onPointerUp: sendPointer,
    onPointerCancel: sendPointer,
    onKeyDown: sendKey,
    onKeyUp: sendKey,
    onContextMenu: (event: MouseEvent<HTMLCanvasElement>) =>
      event.preventDefault(),
  }

  // A track with a picture keeps it on the canvas, paused or live. The pane
  // holds everything drawn over the picture, so fullscreen keeps it.
  const view = trackView(track, () => dispatch({ kind: 'retry' }))
  return (
    <ViewerStage media={trackMedia(track, control)} className="bg-black">
      <div
        ref={paneRef}
        className="absolute inset-0 flex items-center justify-center bg-black"
      >
        <canvas
          key={attempt}
          ref={canvasRef}
          role={interactive ? 'application' : 'img'}
          aria-label={label}
          {...(interactive ? inputProps : null)}
          className={cn(
            view && 'invisible',
            interactive &&
              'focus-visible:outline-primary touch-none focus-visible:outline-2 focus-visible:-outline-offset-2',
          )}
        />
        {view ? (
          <LoadingCard
            // Inset from the stage edge as a viewer body is.
            className="inset-x-viewer-pad absolute mx-auto max-w-sm"
            view={view}
          />
        ) : null}
        {track.kind === 'stalled' ? <FrameStalledNote /> : null}
        {control ? null : (
          <FramePictureFloat
            pane={paneRef}
            device={device}
            onOpenFlowgraph={onOpenFlowgraph}
          />
        )}
      </div>
    </ViewerStage>
  )
}
