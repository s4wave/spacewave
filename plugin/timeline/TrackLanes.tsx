import { useEffect, useRef, type PointerEvent } from 'react'
import { LuFlag, LuUndo2 } from 'react-icons/lu'

import {
  CurveInterpolation,
  SegmentGateMode,
  type Clip,
  type ControlKeyframe,
  type SmpteTimebase,
} from '@s4wave/sdk/timeline/timeline.pb.js'
import { cn } from '@s4wave/web/style/utils.js'

import {
  isNormalizedControlClip,
  listPendingEdits,
  type DragPreview,
  type KeyframeSelection,
  type LaneEditorState,
  type PendingTrackEdit,
} from './lane-editor.js'
import type { PlayheadClock } from './playhead-clock.js'
import { PoseGapReplayBand } from './PoseGapReplayBand.js'
import type { PoseReplaySeries } from './pose-gap-replay.js'
import {
  sampleControlKeyframes,
  type RecordingComparisonView,
} from './recording-comparison.js'
import { formatTimecode } from './smpte.js'
import {
  LANE_LABELS,
  type GateView,
  type LaneKind,
  type LaneView,
  type TimelineModel,
} from './timeline-model.js'
import { TimelineRuler } from './TimelineRuler.js'

// SVG_EXTENT is the normalized coordinate span used inside curve and overlay SVGs.
const SVG_EXTENT = 100

// CURVE_STEPS is the uniform sample count per rendered control curve.
const CURVE_STEPS = 24

// CURVE_OPTIONS lists the interpolation buttons shown for a selected keyframe.
const CURVE_OPTIONS: readonly { label: string; mode: CurveInterpolation }[] = [
  { label: 'Step', mode: CurveInterpolation.STEP },
  { label: 'Linear', mode: CurveInterpolation.LINEAR },
  { label: 'Cubic', mode: CurveInterpolation.CUBIC_BEZIER },
]

// clipClasses colors a clip block by its lane kind.
const clipClasses: Record<LaneKind, string> = {
  audio: 'border-success/50 bg-success/15 text-success',
  spatial: 'border-violet/50 bg-violet/15 text-violet',
  control: 'border-warning/50 bg-warning/15 text-warning',
  signal: 'border-brand/50 bg-brand/15 text-brand',
}

// ValueBounds is the shared Y-axis range for a lane's simulated and recorded curves.
interface ValueBounds {
  min: number
  max: number
}

// ActiveDrag tracks one in-progress pointer drag so click-to-select stays distinct
// from an actual move.
interface ActiveDrag {
  drag: DragPreview
  moved: boolean
  startX: number
  startY: number
}

// valueBounds returns the Y-axis range [min, max] for a control curve or overlay.
function valueBounds(
  normalized: boolean,
  values: readonly number[],
): ValueBounds {
  if (normalized) return { min: 0, max: 1 }
  if (values.length === 0) return { min: 0, max: 1 }
  let min = values[0] ?? 0
  let max = min
  for (const v of values) {
    if (v < min) min = v
    if (v > max) max = v
  }
  if (min > 0 && max <= 1) {
    return { min: 0, max: 1 }
  }
  if (max <= min) return { min: min - 1, max: min + 1 }
  return { min, max }
}

// toY maps a scalar value into SVG Y coordinates (top = max, bottom = min).
function toY(value: number, bounds: ValueBounds): number {
  const ratio = (value - bounds.min) / (bounds.max - bounds.min)
  const clamped = Math.max(0, Math.min(1, ratio))
  return (1 - clamped) * SVG_EXTENT
}

// formatDiff formats a recording comparison difference compactly.
function formatDiff(value: number): string {
  return Number(value.toFixed(2)).toString()
}

// formatGapCount formats a recording gap count with singular or plural phrasing.
function formatGapCount(gapCount: number): string {
  return gapCount === 1 ? '1 gap' : `${gapCount} gaps`
}

// formatRecordingBadge formats the compact comparison summary for one lane.
function formatRecordingBadge(cmp: RecordingComparisonView): string {
  const parts = [cmp.label]
  if (cmp.hasMaxDiff) {
    parts.push(`Max diff ${formatDiff(cmp.maxDiff)} at ${cmp.maxDiffTime}`)
  }
  if (cmp.gapCount > 0) {
    parts.push(formatGapCount(cmp.gapCount))
  }
  return parts.join(' · ')
}

// previewKeyframes substitutes the active drag preview into a copy of keyframes
// while keeping handle indices aligned with the original clip array.
function previewKeyframes(
  trackId: string,
  clipId: string,
  keyframes: readonly ControlKeyframe[],
  drag: DragPreview | null | undefined,
): ControlKeyframe[] {
  if (!drag || drag.trackId !== trackId || drag.clipId !== clipId) {
    return [...keyframes]
  }
  return keyframes.map((kf, index) =>
    index === drag.keyframeIndex
      ? { ...kf, offsetNs: drag.offsetNs, value: drag.value }
      : kf,
  )
}

// computeLaneValueBounds calculates one shared Y-scale across all control clip
// keyframes and all present recording samples in a lane.
function computeLaneValueBounds(
  lane: LaneView,
  drag: DragPreview | null | undefined,
): { normalized: boolean; bounds: ValueBounds } {
  const normalized = lane.clips.some(
    (c) => c.clip !== undefined && isNormalizedControlClip(c.clip),
  )
  if (normalized) {
    return { normalized: true, bounds: { min: 0, max: 1 } }
  }
  const values: number[] = []
  for (const c of lane.clips) {
    if (c.clip?.body?.case !== 'control') continue
    const shown = previewKeyframes(
      lane.id,
      c.clip.id ?? '',
      c.clip.body.value.keyframes ?? [],
      drag,
    )
    for (const kf of shown) {
      values.push(kf.value ?? 0)
    }
  }
  if (lane.recordingComparison) {
    for (const seg of lane.recordingComparison.segments) {
      for (const pt of seg) {
        values.push(pt.recorded)
      }
    }
  }
  return { normalized: false, bounds: valueBounds(false, values) }
}

// ControlClipCurve renders one control clip's inline SVG curve and draggable
// keyframe handles.
function ControlClipCurve({
  trackId,
  clip,
  bounds,
  normalized,
  editor,
  editable,
  onSelectKeyframe,
  onDragStart,
  onDragMove,
  onDragEnd,
  onDragCancel,
}: {
  trackId: string
  clip: Clip
  bounds: ValueBounds
  normalized: boolean
  editor?: LaneEditorState
  editable: boolean
  onSelectKeyframe?: (selection: KeyframeSelection) => void
  onDragStart?: (drag: DragPreview) => void
  onDragMove?: (offsetNs: bigint, value: number) => void
  onDragEnd?: (drag: DragPreview) => void
  onDragCancel?: () => void
}) {
  const svgRef = useRef<SVGSVGElement>(null)
  const activeDragRef = useRef<ActiveDrag | null>(null)
  if (clip.body?.case !== 'control') return null
  const rawKeyframes = clip.body.value.keyframes ?? []
  if (rawKeyframes.length === 0) return null

  const clipId = clip.id ?? ''
  const durationNs = clip.durationNs ?? 0n
  const durationNum = Number(durationNs)
  const shown = previewKeyframes(trackId, clipId, rawKeyframes, editor?.drag)
  const sampled = sampleControlKeyframes(shown, durationNs, CURVE_STEPS)

  const toX = (ns: bigint) =>
    durationNum > 0
      ? Math.max(0, Math.min(1, Number(ns) / durationNum)) * SVG_EXTENT
      : 0
  const polyPoints = sampled
    .map((pt) => `${toX(pt.offsetNs)},${toY(pt.value, bounds)}`)
    .join(' ')

  const computeAtPointer = (
    event: PointerEvent<Element>,
  ): { offsetNs: bigint; value: number } | null => {
    const rect = svgRef.current?.getBoundingClientRect()
    if (!rect || rect.width <= 0 || rect.height <= 0) return null
    const rx = Math.max(0, Math.min(1, (event.clientX - rect.left) / rect.width))
    const ry = Math.max(0, Math.min(1, (event.clientY - rect.top) / rect.height))
    const offsetNs =
      durationNum > 0 ? BigInt(Math.round(rx * durationNum)) : 0n
    const rawValue = bounds.min + (1 - ry) * (bounds.max - bounds.min)
    const value = normalized ? Math.max(0, Math.min(1, rawValue)) : rawValue
    return { offsetNs, value }
  }

  const handlePointerDown = (
    event: PointerEvent<SVGCircleElement>,
    index: number,
    kf: ControlKeyframe,
  ) => {
    if (!editable || editor?.saving) return
    event.stopPropagation()
    event.currentTarget.setPointerCapture?.(event.pointerId)
    const startDrag: DragPreview = {
      trackId,
      clipId,
      keyframeIndex: index,
      offsetNs: kf.offsetNs ?? 0n,
      value: kf.value ?? 0,
    }
    activeDragRef.current = {
      drag: startDrag,
      moved: false,
      startX: event.clientX,
      startY: event.clientY,
    }
    onSelectKeyframe?.({ trackId, clipId, keyframeIndex: index })
    onDragStart?.(startDrag)
  }

  const handlePointerMove = (event: PointerEvent<Element>) => {
    const current = activeDragRef.current
    if (!current) return
    const next = computeAtPointer(event)
    if (!next) return
    const didMove =
      current.moved ||
      event.clientX !== current.startX ||
      event.clientY !== current.startY ||
      next.offsetNs !== current.drag.offsetNs ||
      next.value !== current.drag.value
    if (!didMove) return
    activeDragRef.current = {
      ...current,
      moved: true,
      drag: {
        ...current.drag,
        offsetNs: next.offsetNs,
        value: next.value,
      },
    }
    onDragMove?.(next.offsetNs, next.value)
  }

  const handlePointerUp = (event: PointerEvent<Element>) => {
    const current = activeDragRef.current
    if (!current) return
    activeDragRef.current = null
    if (!current.moved) {
      onDragCancel?.()
      return
    }
    const next = computeAtPointer(event)
    const finalDrag = next
      ? { ...current.drag, offsetNs: next.offsetNs, value: next.value }
      : current.drag
    onDragEnd?.(finalDrag)
  }

  const handlePointerCancel = () => {
    if (!activeDragRef.current) return
    activeDragRef.current = null
    onDragCancel?.()
  }

  return (
    <svg
      ref={svgRef}
      data-testid={`curve-svg-${clipId}`}
      viewBox={`0 0 ${SVG_EXTENT} ${SVG_EXTENT}`}
      preserveAspectRatio="none"
      className="pointer-events-auto absolute inset-0 h-full w-full overflow-visible"
      onPointerMove={handlePointerMove}
      onPointerUp={handlePointerUp}
      onPointerCancel={handlePointerCancel}
    >
      <polyline
        data-testid={`simulated-curve-${clipId}`}
        fill="none"
        stroke="currentColor"
        strokeWidth="2"
        vectorEffect="non-scaling-stroke"
        points={polyPoints}
      />
      {shown.map((kf, index) => {
        const isSelected =
          editor?.selected?.trackId === trackId &&
          editor.selected.clipId === clipId &&
          editor.selected.keyframeIndex === index
        return (
          <circle
            key={index}
            data-testid={`keyframe-${clipId}-${index}`}
            role="slider"
            aria-label={`Keyframe ${index + 1}`}
            aria-valuemin={bounds.min}
            aria-valuemax={bounds.max}
            aria-valuenow={kf.value ?? 0}
            cx={toX(kf.offsetNs ?? 0n)}
            cy={toY(kf.value ?? 0, bounds)}
            r={isSelected ? 4 : 3}
            vectorEffect="non-scaling-stroke"
            className={cn(
              'fill-background stroke-current stroke-2',
              editable && 'cursor-grab active:cursor-grabbing',
              isSelected && 'fill-current',
            )}
            onClick={(e) => {
              e.stopPropagation()
              onSelectKeyframe?.({ trackId, clipId, keyframeIndex: index })
            }}
            onPointerDown={(e) => handlePointerDown(e, index, kf)}
            onPointerMove={handlePointerMove}
            onPointerUp={handlePointerUp}
            onPointerCancel={handlePointerCancel}
          />
        )
      })}
    </svg>
  )
}

// RecordingOverlay renders one polyline per multi-point segment and one dot
// per single-point segment on the shared timeline clock so missing-data gaps
// stay visibly disconnected.
function RecordingOverlay({
  trackId,
  comparison,
  durationNs,
  bounds,
}: {
  trackId: string
  comparison: RecordingComparisonView
  durationNs: number
  bounds: ValueBounds
}) {
  if (comparison.segments.length === 0 || durationNs <= 0) return null
  const toX = (ns: bigint) =>
    Math.max(0, Math.min(1, Number(ns) / durationNs)) * SVG_EXTENT

  return (
    <svg
      aria-label={`Recording overlay for ${comparison.label}`}
      viewBox={`0 0 ${SVG_EXTENT} ${SVG_EXTENT}`}
      preserveAspectRatio="none"
      className="pointer-events-none absolute inset-0 z-10 h-full w-full"
    >
      {comparison.segments.map((segment, segIndex) => {
        if (segment.length === 1) {
          const pt = segment[0]
          if (!pt) return null
          return (
            <circle
              key={segIndex}
              data-testid={`recording-segment-${trackId}-${segIndex}`}
              cx={toX(pt.offsetNs)}
              cy={toY(pt.recorded, bounds)}
              r={3}
              vectorEffect="non-scaling-stroke"
              className="fill-brand stroke-brand"
            />
          )
        }
        const points = segment
          .map((pt) => `${toX(pt.offsetNs)},${toY(pt.recorded, bounds)}`)
          .join(' ')
        return (
          <polyline
            key={segIndex}
            data-testid={`recording-segment-${trackId}-${segIndex}`}
            fill="none"
            stroke="currentColor"
            strokeWidth="1.5"
            strokeDasharray="3 2"
            vectorEffect="non-scaling-stroke"
            className="text-brand"
            points={points}
          />
        )
      })}
    </svg>
  )
}

// PendingEditRow renders recovery buttons for one preserved offline or
// conflicted track edit.
function PendingEditRow({
  pending,
  showTrackLabel,
  saving,
  onRetryPending,
  onResolveConflictKeepMine,
  onDiscardPending,
}: {
  pending: PendingTrackEdit
  showTrackLabel: boolean
  saving: boolean
  onRetryPending?: (trackId?: string) => void
  onResolveConflictKeepMine?: (trackId?: string) => void
  onDiscardPending?: (trackId?: string) => void
}) {
  const suffix = showTrackLabel ? ` (${pending.trackId})` : ''
  return (
    <span className="inline-flex items-center gap-1">
      {pending.status === 'queued-offline' && onRetryPending && (
        <button
          type="button"
          disabled={saving}
          className="border-border bg-background text-foreground hover:bg-background-deep rounded border px-2 py-0.5 disabled:opacity-50"
          onClick={() => onRetryPending(pending.trackId)}
        >
          Retry save{suffix}
        </button>
      )}
      {pending.status === 'conflict' && onResolveConflictKeepMine && (
        <button
          type="button"
          disabled={saving}
          className="border-border bg-background text-foreground hover:bg-background-deep rounded border px-2 py-0.5 disabled:opacity-50"
          onClick={() => onResolveConflictKeepMine(pending.trackId)}
        >
          Save over latest{suffix}
        </button>
      )}
      {onDiscardPending && (
        <button
          type="button"
          disabled={saving}
          className="border-border bg-background text-foreground hover:bg-background-deep rounded border px-2 py-0.5 disabled:opacity-50"
          onClick={() => onDiscardPending(pending.trackId)}
        >
          Discard local{suffix}
        </button>
      )}
    </span>
  )
}

// PendingEditActions renders recovery controls for all preserved offline or
// conflicted local track edits.
function PendingEditActions({
  editor,
  onRetryPending,
  onResolveConflictKeepMine,
  onDiscardPending,
}: {
  editor?: LaneEditorState
  onRetryPending?: (trackId?: string) => void
  onResolveConflictKeepMine?: (trackId?: string) => void
  onDiscardPending?: (trackId?: string) => void
}) {
  const list = editor ? listPendingEdits(editor.pendingEdits) : []
  if (list.length === 0) return null
  return (
    <>
      {list.map((pending) => (
        <PendingEditRow
          key={pending.trackId}
          pending={pending}
          showTrackLabel={list.length > 1}
          saving={Boolean(editor?.saving)}
          onRetryPending={onRetryPending}
          onResolveConflictKeepMine={onResolveConflictKeepMine}
          onDiscardPending={onDiscardPending}
        />
      ))}
    </>
  )
}

// LaneToolbar renders curve interpolation buttons, undo, and save notices.
function LaneToolbar({
  editor,
  onChangeInterpolation,
  onUndo,
  onRetryPending,
  onResolveConflictKeepMine,
  onDiscardPending,
}: {
  editor?: LaneEditorState
  onChangeInterpolation?: (mode: CurveInterpolation) => void
  onUndo?: () => void
  onRetryPending?: (trackId?: string) => void
  onResolveConflictKeepMine?: (trackId?: string) => void
  onDiscardPending?: (trackId?: string) => void
}) {
  const show =
    Boolean(onChangeInterpolation || onUndo) ||
    Boolean(editor?.selected || editor?.notice || (editor && Object.keys(editor.pendingEdits).length > 0))
  if (!show) return null
  return (
    <div className="border-border bg-background-secondary flex flex-wrap items-center gap-2 border-b px-2 py-1">
      {editor?.selected && onChangeInterpolation && (
        <div
          className="flex items-center gap-1"
          role="group"
          aria-label="Curve interpolation"
        >
          {CURVE_OPTIONS.map((opt) => (
            <button
              key={opt.mode}
              type="button"
              disabled={editor.saving}
              className="border-border bg-background text-foreground hover:bg-background-deep rounded border px-2 py-0.5 disabled:opacity-50"
              onClick={() => onChangeInterpolation(opt.mode)}
            >
              {opt.label}
            </button>
          ))}
        </div>
      )}
      {onUndo && (
        <button
          type="button"
          disabled={!editor || editor.undoStack.length === 0 || editor.saving}
          className="border-border bg-background text-foreground hover:bg-background-deep inline-flex items-center gap-1 rounded border px-2 py-0.5 disabled:opacity-50"
          onClick={onUndo}
        >
          <LuUndo2 className="h-3 w-3" />
          Undo
        </button>
      )}
      <PendingEditActions
        editor={editor}
        onRetryPending={onRetryPending}
        onResolveConflictKeepMine={onResolveConflictKeepMine}
        onDiscardPending={onDiscardPending}
      />
      {editor?.notice && (
        <div role="alert" className="text-danger text-xs font-medium">
          {editor.notice}
        </div>
      )}
    </div>
  )
}

// GateFlag renders one operator or condition gate marker in the segment band.
function GateFlag({
  gate,
  timebase,
  left,
}: {
  gate: GateView
  timebase: SmpteTimebase | undefined
  left: string
}) {
  const isCondition = gate.mode === SegmentGateMode.WAIT_CONDITION
  const detail =
    isCondition && gate.portName
      ? `${gate.label} (${gate.portName})`
      : gate.label
  return (
    <span
      data-gate={gate.segmentId}
      data-gate-mode={isCondition ? 'condition' : 'operator'}
      className={cn(
        'absolute inset-y-0 left-(--gate-at) z-10 flex -translate-x-1/2 items-center',
        isCondition ? 'text-warning' : 'text-brand',
      )}
      style={{ '--gate-at': left }}
      title={`${detail} at ${formatTimecode(timebase, gate.atNs)}`}
    >
      <LuFlag aria-label={`Gate: ${detail}`} />
    </span>
  )
}

// TrackLanes draws a Timeline's body: optional editing toolbar, the ruler, the
// segment band with its operator gates, one lane per track with its clips,
// inline curves, recording overlays, the beat grid, and the playhead across all
// of them. The playhead follows the clock each display frame through a CSS
// variable set on a ref, so a running playhead never renders the lanes.
export function TrackLanes({
  model,
  timebase,
  clock,
  beats,
  editor,
  onSelectKeyframe,
  onDragStart,
  onDragMove,
  onDragEnd,
  onDragCancel,
  onChangeInterpolation,
  onUndo,
  onRetryPending,
  onResolveConflictKeepMine,
  onDiscardPending,
  loopRange,
  poseReplay,
}: {
  model: TimelineModel
  timebase: SmpteTimebase | undefined
  clock: PlayheadClock
  beats: boolean
  editor?: LaneEditorState
  onSelectKeyframe?: (selection: KeyframeSelection) => void
  onDragStart?: (drag: DragPreview) => void
  onDragMove?: (offsetNs: bigint, value: number) => void
  onDragEnd?: (drag: DragPreview) => void
  onDragCancel?: () => void
  onChangeInterpolation?: (mode: CurveInterpolation) => void
  onUndo?: () => void
  onRetryPending?: (trackId?: string) => void
  onResolveConflictKeepMine?: (trackId?: string) => void
  onDiscardPending?: (trackId?: string) => void
  loopRange?: { startNs: bigint; endNs: bigint } | null
  poseReplay?: PoseReplaySeries
}) {
  const body = useRef<HTMLDivElement>(null)
  const span = model.durationNs
  const at = (ns: number) => `${span > 0 ? (100 * ns) / span : 0}%`
  const shownBeats = beats ? model.beats : null
  const editable = Boolean(onDragEnd || onChangeInterpolation || onUndo)

  // Move the playhead on every clock tick outside React, and after each
  // render so it matches the clock again.
  useEffect(() => {
    const sync = () => {
      const t = clock.time()
      body.current?.style.setProperty(
        '--playhead',
        `${span > 0 ? Math.min(100, (100 * t) / span) : 0}%`,
      )
    }
    sync()
    return clock.subscribeTicks(sync)
  })

  return (
    <div className="flex min-h-0 flex-1 flex-col text-xs">
      <LaneToolbar
        editor={editor}
        onChangeInterpolation={onChangeInterpolation}
        onUndo={onUndo}
        onRetryPending={onRetryPending}
        onResolveConflictKeepMine={onResolveConflictKeepMine}
        onDiscardPending={onDiscardPending}
      />
      <div className="flex min-h-0 flex-1 overflow-auto">
        <div className="border-border bg-background-secondary sticky left-0 z-30 w-32 shrink-0 border-r">
          <div className="border-border h-8 border-b" />
          <div className="border-border text-text-muted flex h-7 items-center border-b px-2">
            Segments
          </div>
          {model.lanes.map((lane) => (
            <div
              key={lane.id}
              className={cn(
                'border-border flex h-10 flex-col justify-center border-b px-2',
                lane.muted && 'opacity-50',
              )}
            >
              <span className="text-foreground truncate">{lane.name}</span>
              <span className="text-text-muted truncate">
                {LANE_LABELS[lane.kind]}
                {lane.muted ? ' · muted' : ''}
              </span>
            </div>
          ))}
        </div>
        <div ref={body} className="relative min-w-lg flex-1">
          <TimelineRuler
            timebase={timebase}
            durationNs={span}
            beats={shownBeats}
          />
          <div
            aria-label="Segments"
            className="border-border relative h-7 border-b"
          >
            {model.segments.map((segment) => (
              <div
                key={segment.id}
                data-segment={segment.id}
                className="border-foreground-alt/30 bg-background-deep text-foreground-alt absolute inset-y-1 left-(--seg-from) w-(--seg-width) truncate rounded border px-1 leading-5"
                style={{
                  '--seg-from': at(segment.startNs),
                  '--seg-width': at(segment.durationNs),
                }}
                title={segment.name}
              >
                {segment.name}
              </div>
            ))}
            {model.gates.map((gate) => (
              <GateFlag
                key={gate.segmentId}
                gate={gate}
                timebase={timebase}
                left={at(gate.atNs)}
              />
            ))}
          </div>
          {model.lanes.map((lane) => {
            const cmp = lane.recordingComparison
            const { normalized, bounds } = computeLaneValueBounds(
              lane,
              editor?.drag,
            )
            const badgeText = cmp ? formatRecordingBadge(cmp) : ''
            return (
              <div
                key={lane.id}
                data-lane={lane.kind}
                className={cn(
                  'border-border relative h-10 border-b',
                  lane.muted && 'opacity-50',
                )}
              >
                {lane.clips.map((clip) => (
                  <div
                    key={clip.id}
                    data-clip={clip.id}
                    className={cn(
                      'absolute inset-y-1 left-(--clip-from) w-(--clip-width) min-w-1 overflow-hidden rounded border px-1',
                      clipClasses[lane.kind],
                    )}
                    style={{
                      '--clip-from': at(clip.startNs),
                      '--clip-width': at(clip.durationNs),
                    }}
                    title={`${clip.name}: ${clip.detail}`}
                  >
                    {clip.clip && (
                      <ControlClipCurve
                        trackId={lane.id}
                        clip={clip.clip}
                        bounds={bounds}
                        normalized={normalized}
                        editor={editor}
                        editable={editable}
                        onSelectKeyframe={onSelectKeyframe}
                        onDragStart={onDragStart}
                        onDragMove={onDragMove}
                        onDragEnd={onDragEnd}
                        onDragCancel={onDragCancel}
                      />
                    )}
                    <div className="pointer-events-none relative truncate font-medium">
                      {clip.name}
                    </div>
                    <div className="pointer-events-none relative truncate opacity-80">
                      {clip.detail}
                    </div>
                  </div>
                ))}
                {cmp && (
                  <RecordingOverlay
                    trackId={lane.id}
                    comparison={cmp}
                    durationNs={span}
                    bounds={bounds}
                  />
                )}
                {cmp && (
                  <span
                    data-testid={`recording-diff-${lane.id}`}
                    title={badgeText}
                    className="bg-background/90 border-border text-brand text-metadata pointer-events-none absolute top-0.5 right-1 z-20 rounded border px-1.5 py-0.5 whitespace-nowrap"
                  >
                    {badgeText}
                  </span>
                )}
              </div>
            )
          })}
          {model.lanes.length === 0 && (
            <div className="text-text-muted p-3">
              This Timeline has no tracks.
            </div>
          )}
          {shownBeats?.map((beat) =>
            beat.downbeat ? (
              <span
                key={beat.atNs}
                aria-hidden
                className="bg-brand/15 pointer-events-none absolute top-8 bottom-0 left-(--beat-at) w-px"
                style={{ '--beat-at': at(beat.atNs) }}
              />
            ) : null,
          )}
          {loopRange && loopRange.endNs > loopRange.startNs && span > 0 && (
            <span
              data-testid="loop-interval"
              aria-label="Loop interval"
              className="border-brand/60 bg-brand/10 pointer-events-none absolute top-8 bottom-0 left-(--loop-from) w-(--loop-width) border-x"
              style={{
                '--loop-from': at(Number(loopRange.startNs)),
                '--loop-width': at(Number(loopRange.endNs - loopRange.startNs)),
              }}
            />
          )}
          <span
            aria-hidden
            data-playhead
            className="bg-foreground pointer-events-none absolute inset-y-0 left-(--playhead) z-20 w-px"
          />
        </div>
      </div>
      {poseReplay && (
        <PoseGapReplayBand
          series={poseReplay}
          durationNs={span}
          clock={clock}
        />
      )}
    </div>
  )
}
