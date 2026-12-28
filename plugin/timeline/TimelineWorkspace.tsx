import {
  useCallback,
  useEffect,
  useMemo,
  useSyncExternalStore,
  type ReactNode,
} from 'react'

import type { Timeline } from '@s4wave/sdk/timeline/timeline.pb.js'
import { useMediaQuery } from '@s4wave/web/hooks/useMediaQuery.js'
import {
  useStateAtom,
  useStateNamespace,
} from '@s4wave/web/state/persist-store.js'

import { OperatorConsole } from './OperatorConsole.js'
import { PlayheadClock, type FrameScheduler } from './playhead-clock.js'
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
export function TimelineWorkspace({
  timeline,
  runClient = null,
  holderId = 'viewer/local',
  holderName = 'Operator',
  serviceNotice = null,
  scenePane,
  frames,
}: {
  timeline: Timeline
  runClient?: TimelineRunClient | null
  holderId?: string
  holderName?: string
  serviceNotice?: string | null
  scenePane?: ReactNode
  frames?: FrameScheduler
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
        beats={model.beats.length > 0 ? beats : null}
        onBeats={() => setBeats(!beats)}
        scene={scenePane !== undefined ? scene : null}
        onScene={() => setScene(!scene)}
        onConsole={() => setPicked('console')}
      />
      <div className="flex min-h-0 flex-1">
        <div className="flex min-h-0 min-w-0 flex-1 flex-col">
          <TrackLanes
            model={model}
            timebase={timeline.timebase}
            clock={transport.clock}
            beats={beats}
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
