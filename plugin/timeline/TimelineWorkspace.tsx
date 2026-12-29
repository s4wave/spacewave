import {
  useCallback,
  useEffect,
  useMemo,
  useReducer,
  useSyncExternalStore,
  type ReactNode,
} from 'react'

import type {
  CurveInterpolation,
  Timeline,
  Track,
} from '@s4wave/sdk/timeline/timeline.pb.js'
import { useMediaQuery } from '@s4wave/web/hooks/useMediaQuery.js'
import {
  useStateAtom,
  useStateNamespace,
} from '@s4wave/web/state/persist-store.js'

import {
  initialLaneEditorState,
  laneEditorReducer,
  moveKeyframeInTrackWithIndex,
  setKeyframeInterpolationInTrack,
  type DragPreview,
  type KeyframeSelection,
} from './lane-editor.js'
import { OperatorConsole } from './OperatorConsole.js'
import { PlayheadClock, type FrameScheduler } from './playhead-clock.js'
import type { PoseReplaySeries } from './pose-gap-replay.js'
import { buildTimelineModel, type TimelineModel } from './timeline-model.js'
import { controlBlockedReasons, type TransportPress } from './timeline-run.js'
import {
  TimelineTransport,
  type TimelineRunClient,
} from './timeline-transport.js'
import { TrackLanes } from './TrackLanes.js'
import { TransportBar } from './TransportBar.js'

// emptyTimelineModel is a placeholder handed to TimelineTransport before the
// workspace effect syncs the authored TimelineModel.
const emptyTimelineModel: TimelineModel = {
  durationNs: 0,
  lanes: [],
  segments: [],
  gates: [],
  beats: [],
}

// WorkspaceMode is the face a Timeline workspace shows: the editor's lanes or
// the touch-first Operator Console.
export type WorkspaceMode = 'editor' | 'console'

// phoneQuery matches a phone-width viewport, where the workspace opens on the
// Operator Console until the operator picks a mode.
const phoneQuery = '(max-width: 639px)'

// TimelineWorkspace displays one Timeline and watches its standing
// TimelineRunService in either editor or Operator Console mode. Both modes
// share one TimelineTransport subscription, so switching modes keeps the same
// watch stream without mutating run state in the browser.
// formatSaveError formats a failed PutTrack error into a short active-verb
// notice, naming stale concurrent edits explicitly.
function formatSaveError(err: unknown): string {
  const message = err instanceof Error ? err.message : String(err)
  if (/stale|revision/i.test(message)) {
    return 'Refresh before saving: another viewer updated this track.'
  }
  return message
}

// controlKeyframeAt reads one keyframe from a track's control clip.
function controlKeyframeAt(track: Track, clipId: string, index: number) {
  const clip = (track.clips ?? []).find((c) => c.id === clipId)
  return clip?.body?.case === 'control'
    ? clip.body.value.keyframes?.[index]
    : undefined
}

// resolveMovedTrack returns the updated track and post-sort keyframe index,
// or null when the clamped drag leaves the keyframe unchanged.
function resolveMovedTrack(
  previous: Track,
  drag: DragPreview,
): { track: Track; keyframeIndex: number } | null {
  const prevKf = controlKeyframeAt(previous, drag.clipId, drag.keyframeIndex)
  const moved = moveKeyframeInTrackWithIndex(
    previous,
    drag.clipId,
    drag.keyframeIndex,
    drag.offsetNs,
    drag.value,
  )
  const nextKf = controlKeyframeAt(moved.track, drag.clipId, moved.keyframeIndex)
  if (
    prevKf &&
    nextKf &&
    (prevKf.offsetNs ?? 0n) === (nextKf.offsetNs ?? 0n) &&
    (prevKf.value ?? 0) === (nextKf.value ?? 0)
  ) {
    return null
  }
  return moved
}

// useLaneEditor manages keyframe selection, drag previews, undo history, and
// optimistic PutTrack saves for TimelineWorkspace.
function useLaneEditor(
  tracks: readonly Track[] | undefined,
  timelineRevision: bigint | undefined,
  onPutTrack: ((track: Track, expectedRevision: bigint) => Promise<void>) | undefined,
) {
  const [editor, dispatch] = useReducer(
    laneEditorReducer,
    initialLaneEditorState,
  )
  const commitTrack = useCallback(
    async (
      nextTrack: Track,
      opts: {
        pushUndo?: Track
        popUndo?: boolean
        selected?: KeyframeSelection
      },
    ) => {
      if (!onPutTrack) return
      dispatch({ type: 'save-start' })
      try {
        await onPutTrack(nextTrack, timelineRevision ?? 0n)
        const undoEntry = opts.pushUndo
          ? { trackId: nextTrack.id ?? '', previous: opts.pushUndo }
          : undefined
        dispatch({
          type: 'save-ok',
          pushUndo: undoEntry,
          popUndo: opts.popUndo,
          selected: opts.selected,
        })
      } catch (err) {
        dispatch({ type: 'save-error', notice: formatSaveError(err) })
      }
    },
    [onPutTrack, timelineRevision],
  )
  const onSelectKeyframe = useCallback((selection: KeyframeSelection) => {
    dispatch({ type: 'select', selection })
  }, [])
  const onDragStart = useCallback((drag: DragPreview) => {
    dispatch({ type: 'drag-start', drag })
  }, [])
  const onDragMove = useCallback((offsetNs: bigint, value: number) => {
    dispatch({ type: 'drag-move', offsetNs, value })
  }, [])
  const onDragCancel = useCallback(() => {
    dispatch({ type: 'drag-cancel' })
  }, [])
  const onDragEnd = useCallback(
    (drag: DragPreview) => {
      const previous = (tracks ?? []).find((t) => t.id === drag.trackId)
      const moved = previous ? resolveMovedTrack(previous, drag) : null
      if (!previous || !moved) {
        dispatch({ type: 'drag-cancel' })
        return
      }
      void commitTrack(moved.track, {
        pushUndo: previous,
        selected: {
          trackId: drag.trackId,
          clipId: drag.clipId,
          keyframeIndex: moved.keyframeIndex,
        },
      })
    },
    [tracks, commitTrack],
  )
  const onChangeInterpolation = useCallback(
    (mode: CurveInterpolation) => {
      const sel = editor.selected
      const previous = sel
        ? (tracks ?? []).find((t) => t.id === sel.trackId)
        : undefined
      if (!sel || !previous) return
      const nextTrack = setKeyframeInterpolationInTrack(
        previous,
        sel.clipId,
        sel.keyframeIndex,
        mode,
      )
      void commitTrack(nextTrack, { pushUndo: previous })
    },
    [editor.selected, tracks, commitTrack],
  )
  const onUndo = useCallback(() => {
    const entry = editor.undoStack[editor.undoStack.length - 1]
    if (!entry) return
    void commitTrack(entry.previous, { popUndo: true })
  }, [editor.undoStack, commitTrack])

  return {
    editor,
    onSelectKeyframe,
    onDragStart: onPutTrack ? onDragStart : undefined,
    onDragMove: onPutTrack ? onDragMove : undefined,
    onDragEnd: onPutTrack ? onDragEnd : undefined,
    onDragCancel: onPutTrack ? onDragCancel : undefined,
    onChangeInterpolation: onPutTrack ? onChangeInterpolation : undefined,
    onUndo: onPutTrack ? onUndo : undefined,
  }
}

export function TimelineWorkspace({
  timeline,
  timelineRevision,
  onPutTrack,
  runClient = null,
  holderId = 'viewer/local',
  holderName = 'Operator',
  serviceNotice = null,
  scenePane,
  frames,
  poseReplay,
}: {
  timeline: Timeline
  timelineRevision?: bigint
  onPutTrack?: (track: Track, expectedRevision: bigint) => Promise<void>
  runClient?: TimelineRunClient | null
  holderId?: string
  holderName?: string
  serviceNotice?: string | null
  scenePane?: ReactNode
  frames?: FrameScheduler
  poseReplay?: PoseReplaySeries
}) {
  const model = useMemo(() => buildTimelineModel(timeline), [timeline])
  const transport = useMemo(
    () =>
      new TimelineTransport(emptyTimelineModel, runClient, {
        holderId,
        holderName,
        clock: new PlayheadClock(frames),
      }),
    [runClient, holderId, holderName, frames],
  )
  const run = useSyncExternalStore(transport.subscribe, transport.getRun)
  const transportNotice = useSyncExternalStore(
    transport.subscribe,
    transport.getNotice,
  )
  const ns = useStateNamespace(['timeline'])
  const [beats, setBeats] = useStateAtom(ns, 'beats', true)
  const [scene, setScene] = useStateAtom(ns, 'scene-split', false)
  const [picked, setPicked] = useStateAtom<WorkspaceMode | ''>(ns, 'mode', '')
  const phone = useMediaQuery(phoneQuery)
  const mode: WorkspaceMode = picked || (phone ? 'console' : 'editor')
  const lane = useLaneEditor(timeline.tracks, timelineRevision, onPutTrack)

  // Hand an edited Timeline to the watching transport, and abort its watch
  // stream when the workspace unmounts or switches runner clients.
  useEffect(() => transport.setModel(model), [transport, model])
  useEffect(() => () => transport.dispose(), [transport])

  // Merge timeline validation blocks with service connection, lease, and
  // unknown-output blocks so every disabled button states why.
  const connected = transport.isConnected()
  const blocked = useMemo(() => {
    const out: Partial<Record<TransportPress, string>> = {}
    if (model.durationNs <= 0) {
      out.simulate = 'Add clips or segments to run this Timeline'
      out.arm = out.simulate
    } else if (!timeline.safetyBounds) {
      out.arm = 'Set safety bounds before arming'
    }
    const controlBlocks = controlBlockedReasons(run, holderId, connected)
    for (const [press, reason] of Object.entries(controlBlocks) as [
      TransportPress,
      string,
    ][]) {
      if (!out[press]) out[press] = reason
    }
    return out
  }, [model.durationNs, timeline.safetyBounds, run, holderId, connected])

  const onPress = useCallback(
    (press: TransportPress) => {
      void transport.press(press)
    },
    [transport],
  )
  const onRequestControl = useCallback(() => {
    void transport.requestControl()
  }, [transport])
  const onReleaseControl = useCallback(() => {
    void transport.releaseControl()
  }, [transport])
  const onCheckReadiness = useCallback(() => {
    void transport.checkReadiness()
  }, [transport])
  const onSetLoop = useCallback(
    (enabled: boolean, startNs: bigint, endNs: bigint) => {
      void transport.setLoop(enabled, startNs, endNs)
    },
    [transport],
  )
  const loopRange =
    run.loopEnabled && run.loopEndNs > run.loopStartNs
      ? { startNs: run.loopStartNs, endNs: run.loopEndNs }
      : null
  const now = useMemo(() => (frames ? () => frames.now() : undefined), [frames])
  const notice = transportNotice ?? serviceNotice
  const showScene = scenePane !== undefined && scene

  // Show the Operator Console over the watched run.
  if (mode === 'console') {
    return (
      <OperatorConsole
        title={timeline.name || 'Timeline'}
        clock={transport.clock}
        run={run}
        viewerId={holderId}
        connected={connected}
        notice={notice}
        model={model}
        timebase={timeline.timebase}
        blocked={blocked}
        onPress={onPress}
        onRequestControl={onRequestControl}
        onReleaseControl={onReleaseControl}
        onCheckReadiness={onCheckReadiness}
        onEditor={() => setPicked('editor')}
        now={now}
      />
    )
  }

  return (
    <div className="bg-background flex h-full min-h-0 w-full flex-col">
      <TransportBar
        clock={transport.clock}
        run={run}
        viewerId={holderId}
        connected={connected}
        notice={notice}
        timebase={timeline.timebase}
        blocked={blocked}
        onPress={onPress}
        onRequestControl={onRequestControl}
        onReleaseControl={onReleaseControl}
        onCheckReadiness={onCheckReadiness}
        beats={model.beats.length > 0 ? beats : null}
        onBeats={() => setBeats(!beats)}
        scene={scenePane !== undefined ? scene : null}
        onScene={() => setScene(!scene)}
        onConsole={() => setPicked('console')}
        durationNs={BigInt(Math.round(model.durationNs))}
        onSetLoop={connected ? onSetLoop : undefined}
      />
      <div className="flex min-h-0 flex-1">
        <div className="flex min-h-0 min-w-0 flex-1 flex-col">
          <TrackLanes
            model={model}
            timebase={timeline.timebase}
            clock={transport.clock}
            beats={beats}
            editor={lane.editor}
            onSelectKeyframe={lane.onSelectKeyframe}
            onDragStart={lane.onDragStart}
            onDragMove={lane.onDragMove}
            onDragEnd={lane.onDragEnd}
            onDragCancel={lane.onDragCancel}
            onChangeInterpolation={lane.onChangeInterpolation}
            onUndo={lane.onUndo}
            loopRange={loopRange}
            poseReplay={poseReplay}
          />
        </div>
        {showScene && (
          <div
            aria-label="Scene preview"
            className="border-border flex min-h-0 w-2/5 min-w-64 flex-col border-l"
          >
            {scenePane}
          </div>
        )}
      </div>
    </div>
  )
}
