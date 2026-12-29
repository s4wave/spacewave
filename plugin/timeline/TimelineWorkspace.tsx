import {
  useCallback,
  useEffect,
  useMemo,
  useReducer,
  useRef,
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
  classifySaveFailure,
  effectiveTracks,
  initialLaneEditorState,
  laneEditorReducer,
  listPendingEdits,
  moveKeyframeInTrackWithIndex,
  preparePendingRetry,
  setKeyframeInterpolationInTrack,
  type DragPreview,
  type KeyframeSelection,
} from './lane-editor.js'
import { OperatorConsole } from './OperatorConsole.js'
import { PlayheadClock, type FrameScheduler } from './playhead-clock.js'
import type { PoseReplaySeries } from './pose-gap-replay.js'
import { buildTimelineModel, type TimelineModel } from './timeline-model.js'
import {
  canEditKeyframes,
  controlBlockedReasons,
  type TransportPress,
} from './timeline-run.js'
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

// useLaneEditor manages keyframe selection, drag previews, undo history,
// offline edit preservation, conflict recovery, and optimistic PutTrack saves.
function useLaneEditor(
  tracks: readonly Track[] | undefined,
  timelineRevision: bigint | undefined,
  onPutTrack: ((track: Track, expectedRevision: bigint) => Promise<void>) | undefined,
  editingAllowed: boolean,
  online: boolean,
) {
  const [editor, dispatch] = useReducer(
    laneEditorReducer,
    initialLaneEditorState,
  )
  const prevOnlineRef = useRef(online)
  const shownTracks = useMemo(
    () => effectiveTracks(tracks, editor.pendingEdits),
    [tracks, editor.pendingEdits],
  )
  const commitTrack = useCallback(
    async (
      nextTrack: Track,
      opts: {
        expectedRevision?: bigint
        previous?: Track
        pushUndo?: Track
        popUndo?: boolean
        selected?: KeyframeSelection
      },
    ): Promise<boolean> => {
      // Skip saves when no writer callback is bound.
      if (!onPutTrack) return false
      const trackId = nextTrack.id ?? ''
      const existing = editor.pendingEdits[trackId]
      const expectedRev =
        opts.expectedRevision ?? existing?.baseRevision ?? timelineRevision ?? 0n
      const previousTrack =
        existing?.previous ?? opts.previous ?? opts.pushUndo ?? nextTrack
      dispatch({ type: 'save-start' })

      // Persist through PutTrackOp, preserving local work on offline or conflict.
      try {
        await onPutTrack(nextTrack, expectedRev)
        const undoEntry = opts.pushUndo
          ? { trackId, previous: opts.pushUndo }
          : undefined
        dispatch({
          type: 'save-ok',
          savedTrackId: trackId,
          pushUndo: undoEntry,
          popUndo: opts.popUndo,
          selected: opts.selected,
        })
        return true
      } catch (err) {
        const failure = classifySaveFailure(err)
        const message = formatSaveError(err)
        if (failure === 'offline') {
          dispatch({
            type: 'save-queued-offline',
            pending: {
              trackId,
              baseRevision: expectedRev,
              previous: previousTrack,
              next: nextTrack,
              popUndo: opts.popUndo,
              selected: opts.selected,
              status: 'queued-offline',
              error: 'Offline: edit saved locally and queued for reconnect.',
            },
            notice: 'Offline: edit saved locally and queued for reconnect.',
          })
          return false
        }
        if (failure === 'conflict') {
          dispatch({
            type: 'save-conflict',
            pending: {
              trackId,
              baseRevision: expectedRev,
              previous: previousTrack,
              next: nextTrack,
              popUndo: opts.popUndo,
              selected: opts.selected,
              status: 'conflict',
              error: message,
            },
            notice: message,
          })
          return false
        }
        dispatch({ type: 'save-error', notice: message })
        return false
      }
    },
    [onPutTrack, timelineRevision, editor.pendingEdits],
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
      const previous = shownTracks.find((t) => t.id === drag.trackId)
      const moved = previous ? resolveMovedTrack(previous, drag) : null
      if (!previous || !moved) {
        dispatch({ type: 'drag-cancel' })
        return
      }
      void commitTrack(moved.track, {
        previous,
        pushUndo: previous,
        selected: {
          trackId: drag.trackId,
          clipId: drag.clipId,
          keyframeIndex: moved.keyframeIndex,
        },
      })
    },
    [shownTracks, commitTrack],
  )
  const onChangeInterpolation = useCallback(
    (mode: CurveInterpolation) => {
      const sel = editor.selected
      const previous = sel
        ? shownTracks.find((t) => t.id === sel.trackId)
        : undefined
      if (!sel || !previous) return
      const nextTrack = setKeyframeInterpolationInTrack(
        previous,
        sel.clipId,
        sel.keyframeIndex,
        mode,
      )
      void commitTrack(nextTrack, { previous, pushUndo: previous })
    },
    [editor.selected, shownTracks, commitTrack],
  )
  const onUndo = useCallback(() => {
    const entry = editor.undoStack[editor.undoStack.length - 1]
    if (!entry) return
    void commitTrack(entry.previous, { previous: entry.previous, popUndo: true })
  }, [editor.undoStack, commitTrack])
  const retryTrack = useCallback(
    async (trackId: string) => {
      const pending = editor.pendingEdits[trackId]
      if (!pending) return
      const remoteTrack = (tracks ?? []).find((t) => t.id === pending.trackId)
      const retry = preparePendingRetry(
        pending,
        timelineRevision ?? 0n,
        remoteTrack,
        'strict',
      )
      await commitTrack(retry.track, {
        expectedRevision: retry.expectedRevision,
        previous: pending.previous,
        pushUndo: retry.pushUndo,
        popUndo: retry.popUndo,
        selected: pending.selected,
      })
    },
    [editor.pendingEdits, tracks, timelineRevision, commitTrack],
  )
  const onRetryPending = useCallback(
    (trackId?: string) => {
      const queued = trackId
        ? editor.pendingEdits[trackId]
          ? [editor.pendingEdits[trackId]!]
          : []
        : listPendingEdits(editor.pendingEdits).filter(
            (p) => p.status === 'queued-offline',
          )
      void queued.reduce<Promise<void>>(
        (chain, item) => chain.then(() => retryTrack(item.trackId)),
        Promise.resolve(),
      )
    },
    [editor.pendingEdits, retryTrack],
  )
  const onResolveConflictKeepMine = useCallback(
    (trackId?: string) => {
      const pending = trackId
        ? editor.pendingEdits[trackId]
        : listPendingEdits(editor.pendingEdits).find(
            (p) => p.status === 'conflict',
          )
      if (!pending) return
      const remoteTrack = (tracks ?? []).find((t) => t.id === pending.trackId)
      const retry = preparePendingRetry(
        pending,
        timelineRevision ?? 0n,
        remoteTrack,
        'overwrite-latest',
      )
      void commitTrack(retry.track, {
        expectedRevision: retry.expectedRevision,
        previous: remoteTrack ?? pending.previous,
        pushUndo: retry.pushUndo,
        popUndo: retry.popUndo,
        selected: pending.selected,
      })
    },
    [editor.pendingEdits, tracks, timelineRevision, commitTrack],
  )
  const onDiscardPending = useCallback((trackId?: string) => {
    dispatch({ type: 'discard-pending', trackId })
  }, [])

  // Flush queued offline edits strictly on an offline-to-online edge so an
  // offline save error while online is already true never loops.
  useEffect(() => {
    const wasOnline = prevOnlineRef.current
    prevOnlineRef.current = online
    if (!wasOnline && online && editingAllowed) {
      onRetryPending()
    }
  }, [online, editingAllowed, onRetryPending])

  const canEdit = Boolean(onPutTrack) && editingAllowed
  return {
    editor,
    shownTracks,
    onSelectKeyframe,
    onDragStart: canEdit ? onDragStart : undefined,
    onDragMove: canEdit ? onDragMove : undefined,
    onDragEnd: canEdit ? onDragEnd : undefined,
    onDragCancel: canEdit ? onDragCancel : undefined,
    onChangeInterpolation: canEdit ? onChangeInterpolation : undefined,
    onUndo: canEdit ? onUndo : undefined,
    onRetryPending: canEdit ? onRetryPending : undefined,
    onResolveConflictKeepMine: canEdit ? onResolveConflictKeepMine : undefined,
    onDiscardPending: canEdit ? onDiscardPending : undefined,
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
  online = true,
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
  online?: boolean
}) {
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
  const lane = useLaneEditor(
    timeline.tracks,
    timelineRevision,
    onPutTrack,
    canEditKeyframes(run),
    online,
  )
  const hasPending = Object.keys(lane.editor.pendingEdits).length > 0
  const displayTimeline = useMemo(
    () =>
      hasPending ? { ...timeline, tracks: lane.shownTracks } : timeline,
    [timeline, hasPending, lane.shownTracks],
  )
  const model = useMemo(
    () => buildTimelineModel(displayTimeline),
    [displayTimeline],
  )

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
            onRetryPending={lane.onRetryPending}
            onResolveConflictKeepMine={lane.onResolveConflictKeepMine}
            onDiscardPending={lane.onDiscardPending}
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
